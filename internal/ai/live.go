package ai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	defaultAITimeout     = 10 * time.Second
	maxBriefRunes        = 600
	maxResponseBytes     = 64 * 1024
	defaultPromptVersion = "brief-v1"
)

var (
	// ErrProvider означает ошибку транспорта, таймаут или не-2xx ответ провайдера.
	ErrProvider = errors.New("ai provider error")
	// ErrInvalidResponse означает невалидный JSON, пустой или слишком длинный ответ.
	ErrInvalidResponse = errors.New("ai invalid response")
)

// LiveClient вызывает OpenAI-совместимый chat completions endpoint.
// API key используется только в заголовке Authorization и не логируется.
type LiveClient struct {
	Client        *http.Client
	BaseURL       string
	APIKey        string
	Model         string
	PromptVersion string
	Timeout       time.Duration
}

const briefSystemPrompt = "Ты read-only помощник Kudabox. Перескажи только переданные агрегированные факты кратким нейтральным текстом на русском языке. Не используй цифры, числа, валюты, даты и идентификаторы. Не давай советов и не предлагай действий. Не придумывай новых фактов."

type liveChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type liveChatRequest struct {
	Model    string            `json:"model"`
	Messages []liveChatMessage `json:"messages"`
}

type liveChatResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
}

// Complete выполняет один запрос к провайдеру и возвращает короткий текст объяснения.
func (l *LiveClient) Complete(ctx context.Context, facts []BriefFact) (string, error) {
	if l == nil {
		return "", fmt.Errorf("%w: live client is nil", ErrProvider)
	}
	baseURL := strings.TrimSpace(l.BaseURL)
	if baseURL == "" {
		return "", fmt.Errorf("%w: provider base URL is empty", ErrProvider)
	}
	timeout := l.Timeout
	if timeout <= 0 {
		timeout = defaultAITimeout
	}

	payload, err := json.Marshal(liveChatRequest{
		Model: l.Model,
		Messages: []liveChatMessage{
			{Role: "system", Content: briefSystemPrompt},
			{Role: "user", Content: string(canonicalFactsJSON(facts))},
		},
	})
	if err != nil {
		return "", fmt.Errorf("%w: build request payload", ErrProvider)
	}

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	endpoint := strings.TrimRight(baseURL, "/") + "/chat/completions"
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", fmt.Errorf("%w: build request", ErrProvider)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+l.APIKey)

	client := l.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w: request failed: %v", ErrProvider, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return "", fmt.Errorf("%w: unexpected status %d", ErrProvider, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return "", fmt.Errorf("%w: read response", ErrProvider)
	}
	if len(data) > maxResponseBytes {
		return "", fmt.Errorf("%w: response too large", ErrInvalidResponse)
	}

	decoder := json.NewDecoder(bytes.NewReader(data))
	var parsed liveChatResponse
	if err := decoder.Decode(&parsed); err != nil {
		return "", fmt.Errorf("%w: malformed json", ErrInvalidResponse)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		return "", fmt.Errorf("%w: trailing json", ErrInvalidResponse)
	}
	if len(parsed.Choices) == 0 {
		return "", fmt.Errorf("%w: missing choices", ErrInvalidResponse)
	}
	content := strings.TrimSpace(parsed.Choices[0].Message.Content)
	if content == "" {
		return "", fmt.Errorf("%w: empty content", ErrInvalidResponse)
	}
	if utf8.RuneCountInString(content) > maxBriefRunes {
		return "", fmt.Errorf("%w: content too long", ErrInvalidResponse)
	}
	return content, nil
}
