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
