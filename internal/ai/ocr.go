package ai

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
	"unicode"

	"kudabox/internal/config"
	"kudabox/internal/domain"
	"kudabox/internal/photos"
)

const (
	maxOCRCandidates  = 5
	maxOCROutputBytes = 64 * 1024
)

var (
	// ErrOCRDisabled сообщает, что OCR-контур выключен.
	ErrOCRDisabled = errors.New("ocr is disabled")
	// ErrOCRUnavailable сообщает, что OCR-читатель не настроен.
	ErrOCRUnavailable = errors.New("ocr reader is unavailable")
	// ErrOCRProvider сообщает об ошибке локального OCR-провайдера без внутренних деталей.
	ErrOCRProvider = errors.New("ocr provider error")
)

// NumberCandidate описывает одного кандидата номера контейнера, распознанного OCR.
type NumberCandidate struct {
	RawText          string
	Normalized       string
	ValidFormat      bool
	ValidCheckDigit  bool
	HomoglyphWarning bool
	Confidence       float64
}

// NumberReader распознаёт текст на изображении и возвращает кандидатов без записи на диск.
type NumberReader interface {
	Read(ctx context.Context, image []byte) ([]NumberCandidate, error)
}

// OCRService выполняет опциональный локальный скан номера контейнера с аудитом.
type OCRService struct {
	Reader   NumberReader
	Store    *Store
	Mode     string
	Provider string
	Model    string
}

// Scan проверяет и перекодирует изображение в памяти, вызывает reader вне транзакции,
// нормализует/дедуплицирует/валидирует кандидатов и пишет metadata-only аудит.
// В режиме off, для nil-сервиса или без reader возвращает ошибку без вызова и аудита.
func (s *OCRService) Scan(ctx context.Context, actorID int64, role string, image []byte) ([]NumberCandidate, error) {
	if s == nil {
		return nil, ErrOCRDisabled
	}
	mode := strings.TrimSpace(s.Mode)
	if mode == "" {
		mode = config.OCRModeOff
	}
	switch mode {
	case config.OCRModeOff:
		return nil, ErrOCRDisabled
	case config.OCRModeLocal:
	default:
		return nil, fmt.Errorf("ocr: unsupported mode %q", mode)
	}
	if s.Reader == nil {
		return nil, ErrOCRUnavailable
	}
	if ctx == nil {
		ctx = context.Background()
	}

	inputHash := ocrInputHash(image)
	reencoded, err := photos.ValidateAndReencodeImage(image, photos.MaxBytes)
	if err != nil {
		s.audit(ctx, actorID, role, inputHash, 0, "ocr_invalid_image")
		return nil, fmt.Errorf("ocr: %w", err)
	}
	rawCandidates, err := s.Reader.Read(ctx, reencoded)
	if err != nil {
		s.audit(ctx, actorID, role, inputHash, 0, "ocr_reader_error")
		return nil, fmt.Errorf("%w: reader failed", ErrOCRProvider)
	}

	candidates := normalizeOCRCandidates(rawCandidates)
	s.audit(ctx, actorID, role, inputHash, len(candidates), "")
	return candidates, nil
}

func (s *OCRService) audit(ctx context.Context, actorID int64, role, inputHash string, resultCount int, errorCode string) {
	if s == nil || s.Store == nil {
		return
	}
	entry := AuditEntry{
		ActorID:       actorID,
		Role:          role,
		Kind:          "container_scan",
		InputHash:     inputHash,
		Source:        "ocr",
		Provider:      s.Provider,
		Model:         s.Model,
		PromptVersion: "",
		ResultCount:   resultCount,
		ErrorCode:     errorCode,
	}
	_ = s.Store.Log(ctx, entry)
}

func ocrInputHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func normalizeOCRCandidates(raw []NumberCandidate) []NumberCandidate {
	out := make([]NumberCandidate, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, candidate := range raw {
		normalized := normalizeOCRText(candidate.RawText)
		if normalized == "" {
			continue
		}
		if _, ok := seen[normalized]; ok {
			continue
		}
		seen[normalized] = struct{}{}

		result := NumberCandidate{
			RawText:          candidate.RawText,
			Normalized:       normalized,
			HomoglyphWarning: hasCyrillicHomoglyph(candidate.RawText),
			Confidence:       candidate.Confidence,
		}
		_, err := domain.ValidateContainerNumber(normalized)
		var checkDigitErr domain.ErrCheckDigit
		switch {
		case err == nil:
			result.ValidFormat = true
			result.ValidCheckDigit = true
		case errors.As(err, &checkDigitErr):
			result.ValidFormat = true
			result.ValidCheckDigit = false
		case errors.Is(err, domain.ErrFormat), errors.Is(err, domain.ErrCategory):
			result.ValidFormat = false
			result.ValidCheckDigit = false
		default:
			result.ValidFormat = false
			result.ValidCheckDigit = false
		}
		out = append(out, result)
		if len(out) == maxOCRCandidates {
			break
		}
	}
	return out
}

func normalizeOCRText(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if unicode.IsSpace(r) {
			continue
		}
		if r >= 'a' && r <= 'z' {
			r -= 'a' - 'A'
		}
		b.WriteRune(r)
	}
	return b.String()
}

var cyrillicHomoglyphs = map[rune]struct{}{
	'А': {}, 'В': {}, 'Е': {}, 'К': {}, 'М': {}, 'Н': {}, 'О': {}, 'Р': {}, 'С': {}, 'Т': {}, 'У': {}, 'Х': {}, 'І': {}, 'Ј': {}, 'Ѕ': {},
	'а': {}, 'в': {}, 'е': {}, 'к': {}, 'м': {}, 'н': {}, 'о': {}, 'р': {}, 'с': {}, 'т': {}, 'у': {}, 'х': {}, 'і': {}, 'ј': {}, 'ѕ': {},
}

func hasCyrillicHomoglyph(raw string) bool {
	for _, r := range raw {
		if _, ok := cyrillicHomoglyphs[r]; ok {
			return true
		}
	}
	return false
}

// LocalTesseractReader запускает локальный tesseract без shell и передаёт изображение через stdin.
type LocalTesseractReader struct {
	Path    string
	Timeout time.Duration
}

// Read вызывает tesseract stdin stdout --psm 7 -l eng с таймаутом и возвращает строки как кандидатов.
func (r *LocalTesseractReader) Read(ctx context.Context, image []byte) ([]NumberCandidate, error) {
	if r == nil {
		return nil, fmt.Errorf("%w: local tesseract reader is nil", ErrOCRProvider)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = defaultAITimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	bin := strings.TrimSpace(r.Path)
	if bin == "" {
		bin = "tesseract"
	}
	cmd := exec.CommandContext(runCtx, bin, "stdin", "stdout", "--psm", "7", "-l", "eng")
	cmd.Stdin = bytes.NewReader(image)
	stdout := cappedBuffer{max: maxOCROutputBytes}
	stderr := cappedBuffer{max: maxOCROutputBytes}
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.WaitDelay = time.Second

	if err := cmd.Run(); err != nil {
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("%w: local tesseract timed out", ErrOCRProvider)
		}
		return nil, fmt.Errorf("%w: local tesseract failed", ErrOCRProvider)
	}

	lines := strings.Split(stdout.String(), "\n")
	candidates := make([]NumberCandidate, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		candidates = append(candidates, NumberCandidate{RawText: trimmed})
	}
	return candidates, nil
}

type cappedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if b.max > 0 {
		if remaining := b.max - b.buf.Len(); remaining > 0 {
			if len(p) > remaining {
				p = p[:remaining]
			}
			_, _ = b.buf.Write(p)
		}
	}
	return n, nil
}

func (b *cappedBuffer) String() string {
	return b.buf.String()
}
