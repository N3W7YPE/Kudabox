// Package config загружает параметры запуска Kudabox из YAML и переменных окружения.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v4"
)

const (
	// ModeLive включает рабочий адаптер 1С:Фреш.
	ModeLive = "live"
	// ModeMock включает тестовую заглушку 1С для демо.
	ModeMock = "mock"

	// AIModeOff отключает внешние ИИ-вызовы; детерминированные шаблоны продолжают работать.
	AIModeOff = "off"
	// AIModeLive включает внешнего ИИ-провайдера для read-only объяснений.
	AIModeLive = "live"

	// OCRModeOff отключает скан номера контейнера; форма недоступна.
	OCRModeOff = "off"
	// OCRModeLocal включает локальный OCR через tesseract на хосте.
	OCRModeLocal = "local"

	defaultAITimeoutSeconds = 10
	minAITimeoutSeconds     = 1
	maxAITimeoutSeconds     = 60

	defaultOCRTimeoutSeconds = 10
	minOCRTimeoutSeconds     = 1
	maxOCRTimeoutSeconds     = 60
)

// Legacy1C хранит параметры подключения к 1С:Фреш в режиме live.
type Legacy1C struct {
	URL           string `yaml:"url"`
	User          string `yaml:"user"`
	Password      string `yaml:"password"`
	ExternalField string `yaml:"external_field"`
}

// AIConfig хранит параметры read-only ИИ-помощников Kudabox.
type AIConfig struct {
	Mode           string `yaml:"mode"`
	BaseURL        string `yaml:"base_url"`
	APIKey         string `yaml:"api_key"`
	Model          string `yaml:"model"`
	TimeoutSeconds int    `yaml:"timeout_seconds"`
}

// OCRConfig хранит параметры опционального локального OCR-контура.
type OCRConfig struct {
	Mode           string `yaml:"mode"`
	TesseractPath  string `yaml:"tesseract_path"`
	TimeoutSeconds int    `yaml:"timeout_seconds"`
}

// Config хранит параметры запуска сервиса.
type Config struct {
	DatabaseURL     string    `yaml:"database_url"`
	ListenAddr      string    `yaml:"listen_addr"`
	PhotoDir        string    `yaml:"photo_dir"`
	IntegrationMode string    `yaml:"integration_mode"`
	Mock1CURL       string    `yaml:"mock1c_url"`
	Legacy1C        Legacy1C  `yaml:"legacy_1c"`
	AI              AIConfig  `yaml:"ai"`
	OCR             OCRConfig `yaml:"ocr"`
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
	if err := applyEnvOverrides(&cfg); err != nil {
		return Config{}, err
	}
	if err := validate(&cfg); err != nil {
		return Config{}, fmt.Errorf("invalid config: %w", err)
	}
	return cfg, nil
}

func applyEnvOverrides(cfg *Config) error {
	override(&cfg.DatabaseURL, "DATABASE_URL")
	override(&cfg.ListenAddr, "LISTEN_ADDR")
	override(&cfg.PhotoDir, "PHOTO_DIR")
	override(&cfg.IntegrationMode, "INTEGRATION_MODE")
	override(&cfg.Mock1CURL, "MOCK1C_URL")
	override(&cfg.Legacy1C.URL, "LEGACY_1C_URL")
	override(&cfg.Legacy1C.User, "LEGACY_1C_USER")
	override(&cfg.Legacy1C.Password, "LEGACY_1C_PASSWORD")
	override(&cfg.Legacy1C.ExternalField, "LEGACY_1C_EXTERNAL_FIELD")
	override(&cfg.AI.Mode, "AI_MODE")
	override(&cfg.AI.BaseURL, "AI_BASE_URL")
	override(&cfg.AI.APIKey, "AI_API_KEY")
	override(&cfg.AI.Model, "AI_MODEL")
	if value, ok := os.LookupEnv("AI_TIMEOUT_SECONDS"); ok {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			cfg.AI.TimeoutSeconds = 0
		} else {
			timeout, err := strconv.Atoi(trimmed)
			if err != nil {
				return fmt.Errorf("AI_TIMEOUT_SECONDS must be an integer: %w", err)
			}
			cfg.AI.TimeoutSeconds = timeout
		}
	}
	override(&cfg.OCR.Mode, "OCR_MODE")
	override(&cfg.OCR.TesseractPath, "OCR_TESSERACT_PATH")
	if value, ok := os.LookupEnv("OCR_TIMEOUT_SECONDS"); ok {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			cfg.OCR.TimeoutSeconds = 0
		} else {
			timeout, err := strconv.Atoi(trimmed)
			if err != nil {
				return fmt.Errorf("OCR_TIMEOUT_SECONDS must be an integer: %w", err)
			}
			cfg.OCR.TimeoutSeconds = timeout
		}
	}
	return nil
}

func override(dst *string, key string) {
	if value, ok := os.LookupEnv(key); ok {
		*dst = value
	}
}

func validate(cfg *Config) error {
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
	if err := validateAI(cfg); err != nil {
		return err
	}
	return validateOCR(cfg)
}

func validateAI(cfg *Config) error {
	cfg.AI.Mode = strings.TrimSpace(cfg.AI.Mode)
	if cfg.AI.Mode == "" {
		cfg.AI.Mode = AIModeOff
	}
	if cfg.AI.TimeoutSeconds == 0 {
		cfg.AI.TimeoutSeconds = defaultAITimeoutSeconds
	}
	if cfg.AI.TimeoutSeconds < minAITimeoutSeconds || cfg.AI.TimeoutSeconds > maxAITimeoutSeconds {
		return fmt.Errorf("AI_TIMEOUT_SECONDS must be between %d and %d seconds, got %d",
			minAITimeoutSeconds, maxAITimeoutSeconds, cfg.AI.TimeoutSeconds)
	}
	switch cfg.AI.Mode {
	case AIModeOff:
		return nil
	case AIModeLive:
		if strings.TrimSpace(cfg.AI.BaseURL) == "" {
			return errors.New("AI_BASE_URL is required in live AI mode")
		}
		if err := validateURL(cfg.AI.BaseURL, true); err != nil {
			return fmt.Errorf("AI_BASE_URL: %w", err)
		}
		if strings.TrimSpace(cfg.AI.APIKey) == "" {
			return errors.New("AI_API_KEY is required in live AI mode")
		}
		if strings.TrimSpace(cfg.AI.Model) == "" {
			return errors.New("AI_MODEL is required in live AI mode")
		}
		return nil
	default:
		return fmt.Errorf("AI_MODE must be %q or %q, got %q", AIModeOff, AIModeLive, cfg.AI.Mode)
	}
}

func validateOCR(cfg *Config) error {
	cfg.OCR.Mode = strings.TrimSpace(cfg.OCR.Mode)
	if cfg.OCR.Mode == "" {
		cfg.OCR.Mode = OCRModeOff
	}
	cfg.OCR.TesseractPath = strings.TrimSpace(cfg.OCR.TesseractPath)
	if cfg.OCR.TimeoutSeconds == 0 {
		cfg.OCR.TimeoutSeconds = defaultOCRTimeoutSeconds
	}
	if cfg.OCR.TimeoutSeconds < minOCRTimeoutSeconds || cfg.OCR.TimeoutSeconds > maxOCRTimeoutSeconds {
		return fmt.Errorf("OCR_TIMEOUT_SECONDS must be between %d and %d seconds, got %d",
			minOCRTimeoutSeconds, maxOCRTimeoutSeconds, cfg.OCR.TimeoutSeconds)
	}
	switch cfg.OCR.Mode {
	case OCRModeOff:
		return nil
	case OCRModeLocal:
		return validateOCRBinary(cfg.OCR.TesseractPath, ocrLookPath)
	default:
		return fmt.Errorf("OCR_MODE must be %q or %q, got %q", OCRModeOff, OCRModeLocal, cfg.OCR.Mode)
	}
}

var ocrLookPath = exec.LookPath

func validateOCRBinary(path string, lookPath func(string) (string, error)) error {
	if path != "" {
		info, err := os.Stat(path)
		if err != nil {
			return fmt.Errorf("OCR_TESSERACT_PATH %q is not accessible: %w", path, err)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("OCR_TESSERACT_PATH %q must be a regular file", path)
		}
		if info.Mode().Perm()&0o111 == 0 {
			return fmt.Errorf("OCR_TESSERACT_PATH %q is not executable", path)
		}
		return nil
	}
	if lookPath == nil {
		return errors.New("OCR_MODE=local requires tesseract in PATH or an executable OCR_TESSERACT_PATH")
	}
	if _, err := lookPath("tesseract"); err != nil {
		return errors.New("OCR_MODE=local requires tesseract in PATH or an executable OCR_TESSERACT_PATH")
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
