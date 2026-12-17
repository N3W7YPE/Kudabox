package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var configEnvKeys = []string{
	"DATABASE_URL",
	"LISTEN_ADDR",
	"PHOTO_DIR",
	"INTEGRATION_MODE",
	"MOCK1C_URL",
	"LEGACY_1C_URL",
	"LEGACY_1C_USER",
	"LEGACY_1C_PASSWORD",
	"LEGACY_1C_EXTERNAL_FIELD",
	"AI_MODE",
	"AI_BASE_URL",
	"AI_API_KEY",
	"AI_MODEL",
	"AI_TIMEOUT_SECONDS",
}

const validConfigYAML = `database_url: postgres://kudabox:kudabox@localhost:5432/kudabox?sslmode=disable
listen_addr: ":8080"
photo_dir: ./data/photos
`

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

func clearConfigEnv(t *testing.T) {
	t.Helper()
	for _, key := range configEnvKeys {
		oldValue, existed := os.LookupEnv(key)
		if err := os.Unsetenv(key); err != nil {
			t.Fatalf("unset %s: %v", key, err)
		}
		t.Cleanup(func() {
			if existed {
				_ = os.Setenv(key, oldValue)
			} else {
				_ = os.Unsetenv(key)
			}
		})
	}
}

func setMockIntegrationEnv(t *testing.T) {
	t.Helper()
	clearConfigEnv(t)
	t.Setenv("INTEGRATION_MODE", "mock")
	t.Setenv("MOCK1C_URL", "http://mock-1c.invalid:8080")
}

func TestLoadMockValidWithEnvOverride(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("INTEGRATION_MODE", "mock")
	t.Setenv("MOCK1C_URL", "http://mock-1c.invalid:8080")
	t.Setenv("LISTEN_ADDR", ":9090")

	path := writeConfig(t, validConfigYAML)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.IntegrationMode != ModeMock {
		t.Errorf("IntegrationMode = %q, want %q", cfg.IntegrationMode, ModeMock)
	}
	if cfg.Mock1CURL != "http://mock-1c.invalid:8080" {
		t.Errorf("Mock1CURL = %q", cfg.Mock1CURL)
	}
	if cfg.ListenAddr != ":9090" {
		t.Errorf("ListenAddr = %q, want env override :9090", cfg.ListenAddr)
	}
	if cfg.DatabaseURL != "postgres://kudabox:kudabox@localhost:5432/kudabox?sslmode=disable" {
		t.Errorf("DatabaseURL = %q", cfg.DatabaseURL)
	}
	if cfg.PhotoDir != "./data/photos" {
		t.Errorf("PhotoDir = %q", cfg.PhotoDir)
	}
}

func TestLoadFromYAML(t *testing.T) {
	clearConfigEnv(t)

	path := writeConfig(t, validConfigYAML+`integration_mode: mock
mock1c_url: https://mocks.example.invalid:8443
legacy_1c:
  url: https://1c.example.invalid/odata/standard.odata
  user: yaml-user
  password: yaml-password
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.IntegrationMode != ModeMock {
		t.Errorf("IntegrationMode = %q, want %q", cfg.IntegrationMode, ModeMock)
	}
	if cfg.Mock1CURL != "https://mocks.example.invalid:8443" {
		t.Errorf("Mock1CURL = %q", cfg.Mock1CURL)
	}
	if cfg.Legacy1C.URL != "https://1c.example.invalid/odata/standard.odata" {
		t.Errorf("Legacy1C.URL = %q", cfg.Legacy1C.URL)
	}
}

func TestLoadMockRequiresURL(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("INTEGRATION_MODE", "mock")

	path := writeConfig(t, validConfigYAML)
	if _, err := Load(path); err == nil {
		t.Fatal("Load() error = nil, want error when MOCK1C_URL is missing")
	}
}

func TestLoadRejectsInvalidMockURL(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("INTEGRATION_MODE", "mock")
	t.Setenv("MOCK1C_URL", "not-a-url")

	path := writeConfig(t, validConfigYAML)
	if _, err := Load(path); err == nil {
		t.Fatal("Load() error = nil, want error for invalid MOCK1C_URL")
	}
}

func TestLoadLiveRequiresAllLegacySettings(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("INTEGRATION_MODE", "live")

	path := writeConfig(t, validConfigYAML)
	if _, err := Load(path); err == nil {
		t.Fatal("Load() error = nil, want error when LEGACY_1C_* are missing")
	}

	t.Setenv("LEGACY_1C_URL", "https://1c.example.invalid/odata/standard.odata")
	t.Setenv("LEGACY_1C_USER", "demo-service-user")
	if _, err := Load(path); err == nil {
		t.Fatal("Load() error = nil, want error when LEGACY_1C_PASSWORD is missing")
	}
	t.Setenv("LEGACY_1C_PASSWORD", " ")
	if _, err := Load(path); err == nil {
		t.Fatal("Load() error = nil, want error when LEGACY_1C_PASSWORD is blank")
	}
}

func TestLoadLiveRejectsHTTPURL(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("INTEGRATION_MODE", "live")
	t.Setenv("LEGACY_1C_URL", "http://1c.example.invalid/odata/standard.odata")
	t.Setenv("LEGACY_1C_USER", "demo-service-user")
	t.Setenv("LEGACY_1C_PASSWORD", "synthetic-demo-password")

	path := writeConfig(t, validConfigYAML)
	if _, err := Load(path); err == nil {
		t.Fatal("Load() error = nil, want error for non-HTTPS LEGACY_1C_URL in live mode")
	}
}

func TestLoadLiveValid(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("INTEGRATION_MODE", "live")
	t.Setenv("LEGACY_1C_URL", "https://1c.example.invalid/odata/standard.odata")
	t.Setenv("LEGACY_1C_USER", "demo-service-user")
	t.Setenv("LEGACY_1C_PASSWORD", "synthetic-demo-password")
	t.Setenv("LEGACY_1C_EXTERNAL_FIELD", "CustomExternalKey")
	t.Setenv("MOCK1C_URL", "")

	path := writeConfig(t, validConfigYAML)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.IntegrationMode != ModeLive {
		t.Errorf("IntegrationMode = %q, want %q", cfg.IntegrationMode, ModeLive)
	}
	if cfg.Legacy1C.URL == "" || cfg.Legacy1C.User == "" || cfg.Legacy1C.Password == "" {
		t.Errorf("Legacy1C = %+v, want all fields populated", cfg.Legacy1C)
	}
	if cfg.Legacy1C.ExternalField != "CustomExternalKey" {
		t.Errorf("Legacy1C.ExternalField = %q, want CustomExternalKey", cfg.Legacy1C.ExternalField)
	}
}

func TestLoadRejectsInvalidMode(t *testing.T) {
	for _, mode := range []string{"", "staging", "MOCK"} {
		t.Run("mode_"+strings.ReplaceAll(mode, " ", "_"), func(t *testing.T) {
			clearConfigEnv(t)
			t.Setenv("INTEGRATION_MODE", mode)
			t.Setenv("MOCK1C_URL", "http://mock-1c.invalid:8080")

			path := writeConfig(t, validConfigYAML+"integration_mode: "+mode+"\n")
			if _, err := Load(path); err == nil {
				t.Fatalf("Load() error = nil, want error for mode %q", mode)
			}
		})
	}
}

func TestLoadMissingFile(t *testing.T) {
	clearConfigEnv(t)
	t.Setenv("INTEGRATION_MODE", "mock")
	t.Setenv("MOCK1C_URL", "http://mock-1c.invalid:8080")

	if _, err := Load(filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Fatal("Load() error = nil, want error for missing file")
	}
}

func TestLoadAIDefaultsToOffWithDefaultTimeout(t *testing.T) {
	setMockIntegrationEnv(t)

	path := writeConfig(t, validConfigYAML)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.AI.Mode != AIModeOff {
		t.Errorf("AI.Mode = %q, want %q", cfg.AI.Mode, AIModeOff)
	}
	if cfg.AI.TimeoutSeconds != 10 {
		t.Errorf("AI.TimeoutSeconds = %d, want 10", cfg.AI.TimeoutSeconds)
	}
	if cfg.AI.BaseURL != "" || cfg.AI.APIKey != "" || cfg.AI.Model != "" {
		t.Errorf("AI = %+v, want empty settings in off mode", cfg.AI)
	}
}

func TestLoadAIOffModeNormalizes(t *testing.T) {
	cases := []struct {
		name string
		mode string
	}{
		{name: "empty", mode: ""},
		{name: "whitespace", mode: "   "},
		{name: "explicit off with spaces", mode: " off "},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			setMockIntegrationEnv(t)
			t.Setenv("AI_MODE", tt.mode)

			path := writeConfig(t, validConfigYAML)
			cfg, err := Load(path)
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if cfg.AI.Mode != AIModeOff {
				t.Errorf("AI.Mode = %q, want %q", cfg.AI.Mode, AIModeOff)
			}
			if cfg.AI.TimeoutSeconds != 10 {
				t.Errorf("AI.TimeoutSeconds = %d, want 10", cfg.AI.TimeoutSeconds)
			}
		})
	}
}

func TestLoadAILiveRequiresValidSettings(t *testing.T) {
	cases := []struct {
		name    string
		baseURL string
		apiKey  string
		model   string
		wantErr bool
	}{
		{name: "all missing", wantErr: true},
		{name: "missing base url", apiKey: "synthetic-ai-key", model: "demo-model", wantErr: true},
		{name: "blank base url", baseURL: " ", apiKey: "synthetic-ai-key", model: "demo-model", wantErr: true},
		{name: "missing api key", baseURL: "https://ai.example.invalid/v1", model: "demo-model", wantErr: true},
		{name: "blank api key", baseURL: "https://ai.example.invalid/v1", apiKey: " \t", model: "demo-model", wantErr: true},
		{name: "missing model", baseURL: "https://ai.example.invalid/v1", apiKey: "synthetic-ai-key", wantErr: true},
		{name: "blank model", baseURL: "https://ai.example.invalid/v1", apiKey: "synthetic-ai-key", model: "  ", wantErr: true},
		{name: "http base url", baseURL: "http://ai.example.invalid/v1", apiKey: "synthetic-ai-key", model: "demo-model", wantErr: true},
		{name: "invalid base url", baseURL: "not-a-url", apiKey: "synthetic-ai-key", model: "demo-model", wantErr: true},
		{name: "valid live", baseURL: "https://ai.example.invalid/v1", apiKey: "synthetic-ai-key", model: "demo-model"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			setMockIntegrationEnv(t)
			t.Setenv("AI_MODE", "live")
			t.Setenv("AI_BASE_URL", tt.baseURL)
			t.Setenv("AI_API_KEY", tt.apiKey)
			t.Setenv("AI_MODEL", tt.model)

			path := writeConfig(t, validConfigYAML)
			cfg, err := Load(path)
			if tt.wantErr {
				if err == nil {
					t.Fatal("Load() error = nil, want error for invalid live AI settings")
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if cfg.AI.Mode != AIModeLive {
				t.Errorf("AI.Mode = %q, want %q", cfg.AI.Mode, AIModeLive)
			}
			if cfg.AI.BaseURL != tt.baseURL || cfg.AI.APIKey != tt.apiKey || cfg.AI.Model != tt.model {
				t.Errorf("AI = %+v, want base_url=%q api_key=%q model=%q", cfg.AI, tt.baseURL, tt.apiKey, tt.model)
			}
		})
	}
}

func TestLoadAILiveFromYAML(t *testing.T) {
	setMockIntegrationEnv(t)

	path := writeConfig(t, validConfigYAML+`ai:
  mode: live
  base_url: https://ai.example.invalid/v1
  api_key: synthetic-ai-key
  model: demo-model
  timeout_seconds: 30
`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.AI.Mode != AIModeLive {
		t.Errorf("AI.Mode = %q, want %q", cfg.AI.Mode, AIModeLive)
	}
	if cfg.AI.BaseURL != "https://ai.example.invalid/v1" {
		t.Errorf("AI.BaseURL = %q", cfg.AI.BaseURL)
	}
	if cfg.AI.APIKey != "synthetic-ai-key" {
		t.Errorf("AI.APIKey = %q", cfg.AI.APIKey)
	}
	if cfg.AI.Model != "demo-model" {
		t.Errorf("AI.Model = %q", cfg.AI.Model)
	}
	if cfg.AI.TimeoutSeconds != 30 {
		t.Errorf("AI.TimeoutSeconds = %d, want 30", cfg.AI.TimeoutSeconds)
	}
}

func TestLoadAITimeoutValidation(t *testing.T) {
	cases := []struct {
		name       string
		envTimeout string
		want       int
		wantErr    bool
	}{
		{name: "zero defaults to 10", envTimeout: "0", want: 10},
		{name: "minimum 1", envTimeout: "1", want: 1},
		{name: "maximum 60", envTimeout: "60", want: 60},
		{name: "negative rejected", envTimeout: "-1", wantErr: true},
		{name: "above maximum rejected", envTimeout: "61", wantErr: true},
		{name: "non numeric rejected", envTimeout: "ten", wantErr: true},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			setMockIntegrationEnv(t)
			t.Setenv("AI_TIMEOUT_SECONDS", tt.envTimeout)

			path := writeConfig(t, validConfigYAML)
			cfg, err := Load(path)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("Load() error = nil, want error for AI_TIMEOUT_SECONDS=%q", tt.envTimeout)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if cfg.AI.TimeoutSeconds != tt.want {
				t.Errorf("AI.TimeoutSeconds = %d, want %d", cfg.AI.TimeoutSeconds, tt.want)
			}
			if cfg.AI.Mode != AIModeOff {
				t.Errorf("AI.Mode = %q, want %q", cfg.AI.Mode, AIModeOff)
			}
		})
	}
}

func TestLoadRejectsInvalidAIMode(t *testing.T) {
	for _, mode := range []string{"mock", "staging", "LIVE"} {
		t.Run(strings.ToLower(mode), func(t *testing.T) {
			setMockIntegrationEnv(t)
			t.Setenv("AI_MODE", mode)

			path := writeConfig(t, validConfigYAML)
			if _, err := Load(path); err == nil {
				t.Fatalf("Load() error = nil, want error for AI_MODE %q", mode)
			}
		})
	}
}
