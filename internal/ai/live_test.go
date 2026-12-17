package ai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func newLiveTestServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv
}

func TestLiveClientSendsOpenAICompatibleRequestAndParsesContent(t *testing.T) {
	facts := []BriefFact{
		{Key: "on_review", Label: "контейнеры на сверке/конфликте", Count: 2},
		{Key: "awaiting_survey", Label: "контейнеры, ждущие осмотра", Count: 5},
	}
	srv := newLiveTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("request method = %q, want POST", r.Method)
		}
		if r.URL.Path != "/chat/completions" {
			t.Errorf("request path = %q, want /chat/completions", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer test-api-key" {
			t.Errorf("Authorization = %q, want Bearer test-api-key", got)
		}
		if got := r.Header.Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
			t.Errorf("Content-Type = %q, want application/json", got)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		var payload struct {
			Model    string `json:"model"`
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			t.Errorf("decode request JSON: %v; body=%s", err, body)
		}
		if payload.Model != "demo-model" {
			t.Errorf("model = %q, want demo-model", payload.Model)
		}
		if len(payload.Messages) != 2 {
			t.Fatalf("messages count = %d, want 2", len(payload.Messages))
		}
		if payload.Messages[0].Role != "system" || payload.Messages[1].Role != "user" {
			t.Errorf("message roles = %q/%q, want system/user", payload.Messages[0].Role, payload.Messages[1].Role)
		}
		system := strings.ToLower(payload.Messages[0].Content)
		for _, want := range []string{"только", "факт", "цифр", "валют", "дат", "идентификатор", "совет"} {
			if !strings.Contains(system, want) {
				t.Errorf("system instruction missing %q: %s", want, payload.Messages[0].Content)
			}
		}
		user := payload.Messages[1].Content
		for _, want := range []string{"on_review", "контейнеры на сверке/конфликте", "awaiting_survey", `"count":2`} {
			if !strings.Contains(user, want) {
				t.Errorf("user message missing %q: %s", want, user)
			}
		}
		if strings.Contains(user, "ООО") || strings.Contains(user, "₽") {
			t.Errorf("user message contains sensitive/non-aggregate data: %s", user)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"  Безопасный пересказ фактов.  "}}]}`))
	})

	client := &LiveClient{
		Client:        srv.Client(),
		BaseURL:       srv.URL + "/",
		APIKey:        "test-api-key",
		Model:         "demo-model",
		PromptVersion: "brief-v1",
		Timeout:       2 * time.Second,
	}
	got, err := client.Complete(context.Background(), facts)
	if err != nil {
		t.Fatalf("Complete() error = %v", err)
	}
	if got != "Безопасный пересказ фактов." {
		t.Errorf("Complete() = %q, want trimmed content", got)
	}
}

func TestLiveClientResponseErrorsAreSentinelsAndDoNotLeakKey(t *testing.T) {
	const apiKey = "super-secret-api-key"
	cases := []struct {
		name       string
		status     int
		body       string
		wantErr    error
		delay      bool
		timeout    time.Duration
		wantKeyOut bool
	}{
		{
			name:    "invalid json",
			status:  http.StatusOK,
			body:    `{broken`,
			wantErr: ErrInvalidResponse,
		},
		{
			name:    "trailing json",
			status:  http.StatusOK,
			body:    `{"choices":[{"message":{"content":"Текст"}}]} trailing`,
			wantErr: ErrInvalidResponse,
		},
		{
			name:    "missing choices",
			status:  http.StatusOK,
			body:    `{}`,
			wantErr: ErrInvalidResponse,
		},
		{
			name:    "empty content",
			status:  http.StatusOK,
			body:    `{"choices":[{"message":{"content":"   "}}]}`,
			wantErr: ErrInvalidResponse,
		},
		{
			name:    "content too long",
			status:  http.StatusOK,
			body:    `{"choices":[{"message":{"content":"` + strings.Repeat("а", 601) + `"}}]}`,
			wantErr: ErrInvalidResponse,
		},
		{
			name:    "response body too large",
			status:  http.StatusOK,
			body:    strings.Repeat("x", 70*1024),
			wantErr: ErrInvalidResponse,
		},
		{
			name:    "provider status 500",
			status:  http.StatusInternalServerError,
			body:    `{"error":"provider exploded"}`,
			wantErr: ErrProvider,
		},
		{
			name:    "provider timeout",
			status:  http.StatusOK,
			body:    `{"choices":[{"message":{"content":"Текст"}}]}`,
			wantErr: ErrProvider,
			delay:   true,
			timeout: 50 * time.Millisecond,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newLiveTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.delay {
					select {
					case <-r.Context().Done():
					case <-time.After(300 * time.Millisecond):
					}
					return
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			timeout := tc.timeout
			if timeout == 0 {
				timeout = 2 * time.Second
			}
			client := &LiveClient{
				Client:        srv.Client(),
				BaseURL:       srv.URL,
				APIKey:        apiKey,
				Model:         "demo-model",
				PromptVersion: "brief-v1",
				Timeout:       timeout,
			}
			_, err := client.Complete(context.Background(), []BriefFact{{Key: "damaged", Label: "повреждённые контейнеры", Count: 1}})
			if err == nil {
				t.Fatal("Complete() error = nil, want error")
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Complete() error = %v, want errors.Is(%v)", err, tc.wantErr)
			}
			if strings.Contains(err.Error(), apiKey) {
				t.Errorf("Complete() error leaked API key: %v", err)
			}
			if strings.Contains(err.Error(), "provider exploded") {
				t.Errorf("Complete() error leaked provider body: %v", err)
			}
		})
	}
}

func TestLiveClientEmptyBaseURLIsProviderError(t *testing.T) {
	client := &LiveClient{APIKey: "key", Model: "model"}
	_, err := client.Complete(context.Background(), nil)
	if err == nil {
		t.Fatal("Complete() error = nil, want error")
	}
	if !errors.Is(err, ErrProvider) {
		t.Fatalf("Complete() error = %v, want ErrProvider", err)
	}
}
