package ai

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"kudabox/internal/config"
)

// AIConfig — алиас конфигурации ИИ для удобства тестов и вызывающего кода.
type AIConfig = config.AIConfig

// ErrFallback сообщает, что live-объяснение недоступно и использован шаблон.
var ErrFallback = errors.New("ai explanation unavailable")

// Service управляет режимом ИИ и аудитом read-only объяснений.
type Service struct {
	mode  string
	live  *LiveClient
	store *Store
}

// NewService нормализует пустой режим в off и создаёт live-клиент только для live.
func NewService(cfg AIConfig, store *Store) *Service {
	mode := strings.TrimSpace(cfg.Mode)
	if mode == "" {
		mode = config.AIModeOff
	}
	svc := &Service{mode: mode, store: store}
	if mode == config.AIModeLive {
		timeout := time.Duration(cfg.TimeoutSeconds) * time.Second
		if cfg.TimeoutSeconds <= 0 {
			timeout = defaultAITimeout
		}
		svc.live = &LiveClient{
			Client:        &http.Client{Timeout: timeout},
			BaseURL:       strings.TrimSpace(cfg.BaseURL),
			APIKey:        cfg.APIKey,
			Model:         strings.TrimSpace(cfg.Model),
			PromptVersion: defaultPromptVersion,
			Timeout:       timeout,
		}
	}
	return svc
}

// Available сообщает, разрешён ли live-вызов провайдера.
func (s *Service) Available() bool {
	return s != nil && s.mode == config.AIModeLive && s.live != nil
}

// ExplainBrief возвращает short-объяснение фактов или детерминированный шаблон.
// В live-режиме provider вызывается один раз, а результат проходит fact-check.
func (s *Service) ExplainBrief(ctx context.Context, actorID int64, role string, facts []BriefFact) (string, string, error) {
	if !s.Available() {
		return TemplateBrief(facts), "rules", nil
	}
	inputHash := factsHash(facts)
	if ctx == nil {
		ctx = context.Background()
	}

	text, err := s.live.Complete(ctx, facts)
	if err != nil {
		code := "live_provider_error"
		if errors.Is(err, ErrInvalidResponse) {
			code = "live_invalid_response"
		}
		s.audit(ctx, actorID, role, inputHash, len(facts), "rules", code)
		return TemplateBrief(facts), "rules", ErrFallback
	}
	if err := validateBriefText(text); err != nil {
		s.audit(ctx, actorID, role, inputHash, len(facts), "rules", "live_fact_check_failed")
		return TemplateBrief(facts), "rules", ErrFallback
	}
	s.audit(ctx, actorID, role, inputHash, len(facts), "live", "")
	return text, "live", nil
}

func (s *Service) audit(ctx context.Context, actorID int64, role, inputHash string, resultCount int, source, errorCode string) {
	if s == nil || s.store == nil || s.live == nil {
		return
	}
	promptVersion := s.live.PromptVersion
	if promptVersion == "" {
		promptVersion = defaultPromptVersion
	}
	entry := AuditEntry{
		ActorID:       actorID,
		Role:          role,
		Kind:          "summary_brief",
		InputHash:     inputHash,
		Source:        source,
		Provider:      providerLabel(s.live.BaseURL),
		Model:         s.live.Model,
		PromptVersion: promptVersion,
		ResultCount:   resultCount,
		ErrorCode:     errorCode,
	}
	_ = s.store.Log(ctx, entry)
}

func factsHash(facts []BriefFact) string {
	sum := sha256.Sum256(canonicalFactsJSON(facts))
	return hex.EncodeToString(sum[:])
}

func providerLabel(baseURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || parsed.Host == "" {
		return "openai-compatible"
	}
	return parsed.Host
}
