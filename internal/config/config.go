// Package config загружает параметры запуска Kudabox из YAML и переменных окружения.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"

	"go.yaml.in/yaml/v4"
)

const (
	// ModeLive включает рабочий адаптер 1С:Фреш.
	ModeLive = "live"
	// ModeMock включает тестовую заглушку 1С для демо.
	ModeMock = "mock"
)

// Legacy1C хранит параметры подключения к 1С:Фреш в режиме live.
type Legacy1C struct {
	URL           string `yaml:"url"`
	User          string `yaml:"user"`
	Password      string `yaml:"password"`
	ExternalField string `yaml:"external_field"`
}

// Config хранит параметры запуска сервиса.
type Config struct {
	DatabaseURL     string   `yaml:"database_url"`
	ListenAddr      string   `yaml:"listen_addr"`
	PhotoDir        string   `yaml:"photo_dir"`
	IntegrationMode string   `yaml:"integration_mode"`
	Mock1CURL       string   `yaml:"mock1c_url"`
	Legacy1C        Legacy1C `yaml:"legacy_1c"`
}

// Load читает конфигурацию из path, применяет env-override и проверяет режим интеграции.
func Load(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read config %q: %w", path, err)
	}

	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse config %q: %w", path, err)
	}
	applyEnvOverrides(&cfg)
	if err := validate(cfg); err != nil {
		return Config{}, fmt.Errorf("invalid config: %w", err)
	}
	return cfg, nil
}

func applyEnvOverrides(cfg *Config) {
	override(&cfg.DatabaseURL, "DATABASE_URL")
	override(&cfg.ListenAddr, "LISTEN_ADDR")
	override(&cfg.PhotoDir, "PHOTO_DIR")
	override(&cfg.IntegrationMode, "INTEGRATION_MODE")
	override(&cfg.Mock1CURL, "MOCK1C_URL")
	override(&cfg.Legacy1C.URL, "LEGACY_1C_URL")
	override(&cfg.Legacy1C.User, "LEGACY_1C_USER")
	override(&cfg.Legacy1C.Password, "LEGACY_1C_PASSWORD")
	override(&cfg.Legacy1C.ExternalField, "LEGACY_1C_EXTERNAL_FIELD")
}

func override(dst *string, key string) {
	if value, ok := os.LookupEnv(key); ok {
		*dst = value
	}
}

func validate(cfg Config) error {
	switch cfg.IntegrationMode {
	case ModeLive:
		if strings.TrimSpace(cfg.Legacy1C.URL) == "" {
			return errors.New("LEGACY_1C_URL is required in live mode")
		}
		if strings.TrimSpace(cfg.Legacy1C.User) == "" {
			return errors.New("LEGACY_1C_USER is required in live mode")
		}
		if strings.TrimSpace(cfg.Legacy1C.Password) == "" {
			return errors.New("LEGACY_1C_PASSWORD is required in live mode")
		}
		if err := validateURL(cfg.Legacy1C.URL, true); err != nil {
			return fmt.Errorf("LEGACY_1C_URL: %w", err)
		}
	case ModeMock:
		if strings.TrimSpace(cfg.Mock1CURL) == "" {
			return errors.New("MOCK1C_URL is required in mock mode")
		}
		if err := validateURL(cfg.Mock1CURL, false); err != nil {
			return fmt.Errorf("MOCK1C_URL: %w", err)
		}
	default:
		return fmt.Errorf("INTEGRATION_MODE must be %q or %q, got %q", ModeLive, ModeMock, cfg.IntegrationMode)
	}
	return nil
}

func validateURL(raw string, requireHTTPS bool) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return errors.New("must be an absolute URL")
	}
	if requireHTTPS {
		if u.Scheme != "https" {
			return errors.New("must be an absolute https URL")
		}
		return nil
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return errors.New("must be an absolute http or https URL")
	}
	return nil
}
