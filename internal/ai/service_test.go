package ai

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"kudabox/internal/config"
)

type testCanonicalFact struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Count int    `json:"count"`
}

func testFactsHash(t *testing.T, facts []BriefFact) string {
	t.Helper()
	sorted := append([]BriefFact(nil), facts...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Key != sorted[j].Key {
			return sorted[i].Key < sorted[j].Key
		}
		if sorted[i].Label != sorted[j].Label {
			return sorted[i].Label < sorted[j].Label
		}
		return sorted[i].Count < sorted[j].Count
	})
	canonical := make([]testCanonicalFact, 0, len(sorted))
	for _, fact := range sorted {
		canonical = append(canonical, testCanonicalFact{Key: fact.Key, Label: fact.Label, Count: fact.Count})
	}
	raw, err := json.Marshal(canonical)
	if err != nil {
		t.Fatalf("marshal canonical facts: %v", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func providerHost(t *testing.T, rawURL string) string {
	t.Helper()
	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse provider URL: %v", err)
	}
	return parsed.Host
}

func newProviderServer(t *testing.T, status int, body string, calls *int32) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls != nil {
			atomic.AddInt32(calls, 1)
		}
		if status != 0 {
			w.WriteHeader(status)
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func chatCompletionBody(content string) string {
	raw, _ := json.Marshal(map[string]any{
		"choices": []any{
			map[string]any{"message": map[string]any{"role": "assistant", "content": content}},
		},
	})
	return string(raw)
}

func TestNewServiceNormalizesModeTimeoutAndConfig(t *testing.T) {
	for _, mode := range []string{"", "   ", config.AIModeOff} {
		svc := NewService(AIConfig{Mode: mode, BaseURL: "https://example.invalid/v1", APIKey: "key", Model: "model"}, nil)
		if svc == nil {
			t.Fatalf("NewService(%q) = nil", mode)
		}
		if svc.mode != config.AIModeOff {
			t.Errorf("NewService(%q).mode = %q, want off", mode, svc.mode)
		}
		if svc.live != nil {
			t.Errorf("NewService(%q).live = %+v, want nil in off mode", mode, svc.live)
		}
		if svc.Available() {
			t.Errorf("NewService(%q).Available() = true, want false", mode)
		}
	}

	defaultLive := NewService(AIConfig{
		Mode:           "live",
		BaseURL:        "  https://example.invalid/v1/  ",
		APIKey:         "key",
		Model:          "model",
		TimeoutSeconds: 0,
	}, nil)
	if !defaultLive.Available() {
		t.Fatal("live service Available() = false, want true")
	}
	if defaultLive.live == nil {
		t.Fatal("live service live client = nil")
	}
	if got := defaultLive.live.Timeout; got != 10*time.Second {
		t.Errorf("default live Timeout = %v, want 10s", got)
	}
	if defaultLive.live.Client == nil || defaultLive.live.Client.Timeout != 10*time.Second {
		t.Errorf("default live http.Client timeout = %v, want 10s", defaultLive.live.Client)
	}
	if defaultLive.live.BaseURL != "https://example.invalid/v1/" {
		t.Errorf("live BaseURL = %q, want trimmed URL", defaultLive.live.BaseURL)
	}
	if defaultLive.live.PromptVersion != "brief-v1" {
		t.Errorf("live PromptVersion = %q, want brief-v1", defaultLive.live.PromptVersion)
	}

	configured := NewService(AIConfig{
		Mode:           "live",
		BaseURL:        "http://127.0.0.1:18127/v1",
		APIKey:         "key",
		Model:          "model",
		TimeoutSeconds: 2,
	}, nil)
	if !configured.Available() {
		t.Fatal("configured live service Available() = false, want true")
	}
	if configured.live.Timeout != 2*time.Second || configured.live.Client.Timeout != 2*time.Second {
		t.Errorf("configured live timeouts = %v/%v, want 2s", configured.live.Timeout, configured.live.Client.Timeout)
	}
}

func TestExplainBriefOffAndNilServiceUseTemplateWithoutCallOrAudit(t *testing.T) {
	var calls int32
	srv := newProviderServer(t, http.StatusOK, chatCompletionBody("Текст без чисел."), &calls)
	facts := []BriefFact{{Key: "off_case", Label: "повреждённые контейнеры", Count: 7}}
	wantHash := testFactsHash(t, facts)
	cleanAuditHash(t, wantHash)
	actorID := lookupUserID(t, "dispatcher")

	offSvc := NewService(AIConfig{
		Mode:           "off",
		BaseURL:        srv.URL,
		APIKey:         "secret-key",
		Model:          "demo-model",
		TimeoutSeconds: 2,
	}, NewStore(testPool))
	text, source, err := offSvc.ExplainBrief(context.Background(), actorID, "dispatcher", facts)
	if err != nil {
		t.Fatalf("off ExplainBrief() error = %v, want nil", err)
	}
	if source != "rules" || text != TemplateBrief(facts) {
		t.Errorf("off ExplainBrief() = (%q, %q), want template/rules", text, source)
	}

	blankSvc := NewService(AIConfig{
		Mode:           "   ",
		BaseURL:        srv.URL,
		APIKey:         "secret-key",
		Model:          "demo-model",
		TimeoutSeconds: 2,
	}, NewStore(testPool))
	text, source, err = blankSvc.ExplainBrief(context.Background(), actorID, "dispatcher", facts)
	if err != nil || source != "rules" || text != TemplateBrief(facts) {
		t.Errorf("blank-mode ExplainBrief() = (%q, %q, %v), want template/rules/nil", text, source, err)
	}

	var nilSvc *Service
	text, source, err = nilSvc.ExplainBrief(context.Background(), actorID, "dispatcher", facts)
	if err != nil || source != "rules" || text != TemplateBrief(facts) {
		t.Errorf("nil-service ExplainBrief() = (%q, %q, %v), want template/rules/nil", text, source, err)
	}

	if got := atomic.LoadInt32(&calls); got != 0 {
		t.Errorf("provider calls = %d, want 0", got)
	}
	var auditCount int
	if err := testPool.QueryRow(context.Background(), `SELECT count(*) FROM ai_audit_log WHERE input_hash = $1`, wantHash).Scan(&auditCount); err != nil {
		t.Fatalf("count audit rows: %v", err)
	}
	if auditCount != 0 {
		t.Errorf("audit rows for off/nil = %d, want 0", auditCount)
	}
}

func TestExplainBriefLiveSuccessAuditsCanonicalHashAndMetadata(t *testing.T) {
	const content = "На сверке есть спорные записи, часть контейнеров ждёт осмотра, повреждённым нужен ремонт."
	var calls int32
	srv := newProviderServer(t, http.StatusOK, chatCompletionBody(content), &calls)
	facts := []BriefFact{
		{Key: "on_review", Label: "контейнеры на сверке/конфликте", Count: 2},
		{Key: "awaiting_survey", Label: "контейнеры, ждущие осмотра", Count: 5},
		{Key: "damaged", Label: "повреждённые контейнеры", Count: 1},
	}
	wantHash := testFactsHash(t, facts)
	cleanAuditHash(t, wantHash)
	actorID := lookupUserID(t, "dispatcher")
	store := NewStore(testPool)
	svc := NewService(AIConfig{
		Mode:           "live",
		BaseURL:        srv.URL,
		APIKey:         "secret-test-key",
		Model:          "demo-model",
		TimeoutSeconds: 2,
	}, store)

	text, source, err := svc.ExplainBrief(context.Background(), actorID, "dispatcher", facts)
	if err != nil {
		t.Fatalf("ExplainBrief() error = %v, want nil", err)
	}
	if source != "live" {
		t.Errorf("ExplainBrief() source = %q, want live", source)
	}
	if text != content {
		t.Errorf("ExplainBrief() text = %q, want %q", text, content)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Errorf("provider calls = %d, want 1", got)
	}

	_, entry, createdAt := queryAuditRow(t, wantHash)
	if createdAt.IsZero() {
		t.Error("audit created_at is zero")
	}
	wantEntry := AuditEntry{
		ActorID:       actorID,
		Role:          "dispatcher",
		Kind:          "summary_brief",
		InputHash:     wantHash,
		Source:        "live",
		Provider:      providerHost(t, srv.URL),
		Model:         "demo-model",
		PromptVersion: "brief-v1",
		ResultCount:   len(facts),
		ErrorCode:     "",
	}
	if entry != wantEntry {
		t.Errorf("audit entry = %+v, want %+v", entry, wantEntry)
	}
	if len(entry.InputHash) != 64 || entry.InputHash != strings.ToLower(entry.InputHash) {
		t.Errorf("audit input_hash = %q, want 64 lowercase hex chars", entry.InputHash)
	}

	var rawRow string
	if err := testPool.QueryRow(context.Background(), `SELECT row_to_json(t)::text FROM ai_audit_log t WHERE input_hash = $1`, wantHash).Scan(&rawRow); err != nil {
		t.Fatalf("read raw audit row: %v", err)
	}
	for _, forbidden := range []string{"контейнеры на сверке/конфликте", "повреждённым нужен ремонт", "awaiting_survey"} {
		if strings.Contains(rawRow, forbidden) {
			t.Errorf("audit row contains raw fact/text %q: %s", forbidden, rawRow)
		}
	}

	// The canonical hash is order-independent: reversed facts reuse the same hash.
	if _, err := testPool.Exec(context.Background(), `DELETE FROM ai_audit_log WHERE input_hash = $1`, wantHash); err != nil {
		t.Fatalf("delete audit row before reversed call: %v", err)
	}
	reversed := []BriefFact{facts[2], facts[1], facts[0]}
	text, source, err = svc.ExplainBrief(context.Background(), actorID, "dispatcher", reversed)
	if err != nil || source != "live" || text != content {
		t.Fatalf("reversed ExplainBrief() = (%q, %q, %v), want live/content", text, source, err)
	}
	_, reversedEntry, _ := queryAuditRow(t, wantHash)
	if reversedEntry.InputHash != wantHash || reversedEntry.Source != "live" {
		t.Errorf("reversed facts audit = %+v, want same canonical hash and live source", reversedEntry)
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Errorf("provider calls after reversed call = %d, want 2", got)
	}
}

func TestExplainBriefFactCheckAndProviderFallbacksAuditFailureCode(t *testing.T) {
	actorID := lookupUserID(t, "accountant")
	cases := []struct {
		name       string
		status     int
		body       string
		errCode    string
		stepMarker string
	}{
		{
			name:    "new digit",
			status:  http.StatusOK,
			body:    chatCompletionBody("На сверке 3 спорные записи."),
			errCode: "live_fact_check_failed",
		},
		{
			name:    "swapped numbers between facts",
			status:  http.StatusOK,
			body:    chatCompletionBody("На сверке 5 контейнеров, а осмотра ждут 2."),
			errCode: "live_fact_check_failed",
		},
		{
			name:    "currency sign",
			status:  http.StatusOK,
			body:    chatCompletionBody("Два контейнера, 2 ₽."),
			errCode: "live_fact_check_failed",
		},
		{
			name:    "date",
			status:  http.StatusOK,
			body:    chatCompletionBody("Проверка назначена на 17.12.2026."),
			errCode: "live_fact_check_failed",
		},
		{
			name:    "hash id",
			status:  http.StatusOK,
			body:    chatCompletionBody("Проверьте контейнер #42."),
			errCode: "live_fact_check_failed",
		},
		{
			name:    "unicode digit",
			status:  http.StatusOK,
			body:    chatCompletionBody("На сверке ٢ контейнера."),
			errCode: "live_fact_check_failed",
		},
		{
			name:       "provider 500",
			status:     http.StatusInternalServerError,
			body:       `{"error":"provider exploded"}`,
			errCode:    "live_provider_error",
			stepMarker: "provider exploded",
		},
		{
			name:       "invalid json",
			status:     http.StatusOK,
			body:       `{broken`,
			errCode:    "live_invalid_response",
			stepMarker: "{broken",
		},
		{
			name:    "empty content",
			status:  http.StatusOK,
			body:    chatCompletionBody(""),
			errCode: "live_invalid_response",
		},
		{
			name:    "too long content",
			status:  http.StatusOK,
			body:    chatCompletionBody(strings.Repeat("а", 601)),
			errCode: "live_invalid_response",
		},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls int32
			srv := newProviderServer(t, tc.status, tc.body, &calls)
			facts := []BriefFact{{
				Key:   "fallback_case",
				Label: "повреждённые контейнеры",
				Count: i + 1,
			}}
			wantHash := testFactsHash(t, facts)
			cleanAuditHash(t, wantHash)
			svc := NewService(AIConfig{
				Mode:           "live",
				BaseURL:        srv.URL,
				APIKey:         "secret-fallback-key",
				Model:          "demo-model",
				TimeoutSeconds: 2,
			}, NewStore(testPool))

			text, source, err := svc.ExplainBrief(context.Background(), actorID, "accountant", facts)
			if !errors.Is(err, ErrFallback) {
				t.Fatalf("ExplainBrief() error = %v, want ErrFallback", err)
			}
			if source != "rules" {
				t.Errorf("ExplainBrief() source = %q, want rules", source)
			}
			if text != TemplateBrief(facts) {
				t.Errorf("ExplainBrief() text = %q, want deterministic template %q", text, TemplateBrief(facts))
			}
			if strings.Contains(err.Error(), "secret-fallback-key") || strings.Contains(err.Error(), srv.URL) {
				t.Errorf("ExplainBrief() error leaked provider details: %v", err)
			}
			if tc.stepMarker != "" && strings.Contains(err.Error(), tc.stepMarker) {
				t.Errorf("ExplainBrief() error leaked provider body: %v", err)
			}
			if got := atomic.LoadInt32(&calls); got != 1 {
				t.Errorf("provider calls = %d, want 1", got)
			}

			_, entry, _ := queryAuditRow(t, wantHash)
			if entry.Source != "rules" {
				t.Errorf("audit source = %q, want rules", entry.Source)
			}
			if entry.ErrorCode != tc.errCode {
				t.Errorf("audit error_code = %q, want %q", entry.ErrorCode, tc.errCode)
			}
			if entry.ActorID != actorID || entry.Role != "accountant" || entry.Kind != "summary_brief" {
				t.Errorf("audit actor/role/kind = %d/%q/%q, want %d/accountant/summary_brief", entry.ActorID, entry.Role, entry.Kind, actorID)
			}
			if entry.Provider != providerHost(t, srv.URL) || entry.Model != "demo-model" || entry.PromptVersion != "brief-v1" {
				t.Errorf("audit provider/model/prompt = %q/%q/%q", entry.Provider, entry.Model, entry.PromptVersion)
			}
			if entry.ResultCount != len(facts) || entry.InputHash != wantHash {
				t.Errorf("audit result_count/hash = %d/%q, want %d/%q", entry.ResultCount, entry.InputHash, len(facts), wantHash)
			}
		})
	}
}

func TestExplainBriefTimeoutFallsBackWithProviderErrorCode(t *testing.T) {
	actorID := lookupUserID(t, "dispatcher")
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		select {
		case <-r.Context().Done():
		case <-time.After(300 * time.Millisecond):
		}
	}))
	t.Cleanup(srv.Close)

	facts := []BriefFact{{Key: "timeout_case", Label: "повреждённые контейнеры", Count: 4}}
	wantHash := testFactsHash(t, facts)
	cleanAuditHash(t, wantHash)
	svc := &Service{
		mode: config.AIModeLive,
		live: &LiveClient{
			BaseURL:       srv.URL,
			APIKey:        "secret-timeout-key",
			Model:         "demo-model",
			PromptVersion: "brief-v1",
			Timeout:       50 * time.Millisecond,
		},
		store: NewStore(testPool),
	}

	text, source, err := svc.ExplainBrief(context.Background(), actorID, "dispatcher", facts)
	if !errors.Is(err, ErrFallback) {
		t.Fatalf("ExplainBrief() error = %v, want ErrFallback", err)
	}
	if source != "rules" || text != TemplateBrief(facts) {
		t.Errorf("ExplainBrief() = (%q, %q), want template/rules", text, source)
	}
	if strings.Contains(err.Error(), "secret-timeout-key") || strings.Contains(err.Error(), srv.URL) {
		t.Errorf("ExplainBrief() error leaked provider details: %v", err)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Errorf("provider calls = %d, want 1", got)
	}
	_, entry, _ := queryAuditRow(t, wantHash)
	if entry.Source != "rules" || entry.ErrorCode != "live_provider_error" {
		t.Errorf("audit source/error_code = %q/%q, want rules/live_provider_error", entry.Source, entry.ErrorCode)
	}
}

func TestExplainBriefNilStoreAndStoreErrorsAreSafe(t *testing.T) {
	const content = "На сверке есть спорные записи."
	var calls int32
	srv := newProviderServer(t, http.StatusOK, chatCompletionBody(content), &calls)
	facts := []BriefFact{{Key: "nil_store_case", Label: "повреждённые контейнеры", Count: 1}}

	nilStoreSvc := NewService(AIConfig{
		Mode:           "live",
		BaseURL:        srv.URL,
		APIKey:         "secret-key",
		Model:          "demo-model",
		TimeoutSeconds: 2,
	}, nil)
	text, source, err := nilStoreSvc.ExplainBrief(context.Background(), 1, "dispatcher", facts)
	if err != nil || source != "live" || text != content {
		t.Fatalf("nil-store ExplainBrief() = (%q, %q, %v), want live/content/nil", text, source, err)
	}

	// A failing Store.Log (FK violation for a nonexistent actor) must not panic or leak.
	errorStoreSvc := NewService(AIConfig{
		Mode:           "live",
		BaseURL:        srv.URL,
		APIKey:         "secret-key",
		Model:          "demo-model",
		TimeoutSeconds: 2,
	}, NewStore(testPool))
	text, source, err = errorStoreSvc.ExplainBrief(context.Background(), 999999999, "dispatcher", facts)
	if err != nil || source != "live" || text != content {
		t.Fatalf("store-error ExplainBrief() = (%q, %q, %v), want live/content/nil", text, source, err)
	}
}
