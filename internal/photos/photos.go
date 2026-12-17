// Package photos хранит приватные фотографии осмотров: ограниченный приём,
// проверка формата и размеров, перекодирование без EXIF/GPS и атомарная
// публикация файла в закрытом каталоге.
package photos

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// MaxBytes задаёт контрактный предел размера фото: 10 МБ.
	MaxBytes int64 = 10 << 20
	// MaxPixels ограничивает число пикселей до полного декодирования.
	MaxPixels int64 = 25_000_000
	// MaxDimension ограничивает сторону изображения до полного декодирования.
	MaxDimension int64 = 12_000

	stagingDirName = ".staging"
)

// Ошибки приёма и проверки изображений. Тексты понятны пользователю на русском.
var (
	ErrUnsupportedImage = errors.New("формат HEIC/HEIF/AVIF не поддерживается: выберите фото в формате JPEG или PNG")
	ErrImageTooLarge    = errors.New("фото больше допустимого размера 10 МБ")
	ErrInvalidImage     = errors.New("файл не является корректным изображением JPEG или PNG")
	ErrTooManyPixels    = errors.New("изображение слишком большое по числу пикселей")
)

// Store управляет временными и опубликованными файлами в PHOTO_DIR.
type Store struct {
	dir        string
	stagingDir string
	now        func() time.Time

	mu               sync.RWMutex
	referenceChecker func(storedPath string) (bool, error)
}

// NewStore создаёт хранилище для каталога dir. Пустой каталог означает
// недоступное хранилище: методы вернут ошибку.
func NewStore(dir string) *Store {
	clean := strings.TrimSpace(dir)
	if clean != "" {
		if abs, err := filepath.Abs(clean); err == nil {
			clean = abs
		}
	}
	s := &Store{dir: clean, now: time.Now}
	if clean != "" {
		s.stagingDir = filepath.Join(clean, stagingDirName)
	}
	return s
}

// Dir возвращает абсолютный путь закрытого каталога фото.
func (s *Store) Dir() string {
	if s == nil {
		return ""
	}
	return s.dir
}

// StagingDir возвращает каталог временных загрузок на том же файловом томе.
func (s *Store) StagingDir() string {
	if s == nil {
		return ""
	}
	return s.stagingDir
}

// SetReferenceChecker задаёт проверку ссылки из БД перед удалением сирот.
// Без проверки опубликованные файлы не удаляются вообще (fail-safe).
func (s *Store) SetReferenceChecker(fn func(storedPath string) (bool, error)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.referenceChecker = fn
	s.mu.Unlock()
}

// ValidateAndReencodeImage проверяет изображение JPEG/PNG в памяти по тем же
// лимитам, что и загрузка фотографии, и возвращает перекодированные байты без
// EXIF/GPS и прочих метаданных. Файлы и каталоги на диске не создаются.
func ValidateAndReencodeImage(data []byte, maxBytes int64) ([]byte, error) {
	normalized, _, _, err := validateAndReencodeImage(data, maxBytes)
	return normalized, err
}

func validateAndReencodeImage(data []byte, maxBytes int64) ([]byte, string, string, error) {
	if maxBytes <= 0 {
		maxBytes = MaxBytes
	}
	if int64(len(data)) > maxBytes {
		return nil, "", "", ErrImageTooLarge
	}
	if len(data) == 0 {
		return nil, "", "", ErrInvalidImage
	}
	if isHEIC(data) {
		return nil, "", "", ErrUnsupportedImage
	}

	format, _, ext, ok := detectSupportedFormat(data)
	if !ok {
		return nil, "", "", ErrInvalidImage
	}

	var (
		cfg image.Config
		err error
	)
	switch format {
	case "jpeg":
		cfg, err = jpeg.DecodeConfig(bytes.NewReader(data))
	case "png":
		cfg, err = png.DecodeConfig(bytes.NewReader(data))
	}
	if err != nil {
		return nil, "", "", fmt.Errorf("%w: %v", ErrInvalidImage, err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, "", "", ErrInvalidImage
	}
	if int64(cfg.Width) > MaxDimension || int64(cfg.Height) > MaxDimension ||
		int64(cfg.Width)*int64(cfg.Height) > MaxPixels {
		return nil, "", "", ErrTooManyPixels
	}

	var img image.Image
	switch format {
	case "jpeg":
		img, err = jpeg.Decode(bytes.NewReader(data))
	case "png":
		img, err = png.Decode(bytes.NewReader(data))
	}
	if err != nil {
		return nil, "", "", fmt.Errorf("%w: %v", ErrInvalidImage, err)
	}

	var normalized bytes.Buffer
	switch format {
	case "jpeg":
		err = jpeg.Encode(&normalized, img, &jpeg.Options{Quality: 85})
	case "png":
		err = png.Encode(&normalized, img)
	}
	if err != nil {
		return nil, "", "", fmt.Errorf("encode normalized photo: %w", err)
	}
	if int64(normalized.Len()) > maxBytes {
		return nil, "", "", ErrImageTooLarge
	}
	return normalized.Bytes(), format, ext, nil
}

// SaveTemp читает загрузку с ограничением байт, проверяет формат и размеры до
// полного декодирования, перекодирует JPEG/PNG стандартной библиотекой (с
// удалением метаданных) и сохраняет временный файл на том же томе, что PHOTO_DIR.
func (s *Store) SaveTemp(r io.Reader, maxBytes int64) (string, error) {
	if s == nil || s.dir == "" {
		return "", errors.New("photos: store dir is empty")
	}
	if maxBytes <= 0 {
		maxBytes = MaxBytes
	}
	if r == nil {
		return "", fmt.Errorf("%w: empty upload", ErrInvalidImage)
	}
	data, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return "", fmt.Errorf("read photo upload: %w", err)
	}
	if int64(len(data)) > maxBytes {
		return "", ErrImageTooLarge
	}
	normalized, _, ext, err := validateAndReencodeImage(data, maxBytes)
	if err != nil {
		return "", err
	}

	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return "", fmt.Errorf("create photo dir: %w", err)
	}
	if err := os.MkdirAll(s.stagingDir, 0o700); err != nil {
		return "", fmt.Errorf("create photo staging dir: %w", err)
	}
	f, err := os.CreateTemp(s.stagingDir, "upload-*"+ext)
	if err != nil {
		return "", fmt.Errorf("create staged photo: %w", err)
	}
	tmpPath := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("chmod staged photo: %w", err)
	}
	if _, err := f.Write(normalized); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("write staged photo: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("sync staged photo: %w", err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("close staged photo: %w", err)
	}
	cleanup = false
	return tmpPath, nil
}

// InspectTemp проверяет временный файл на принадлежность staging-каталогу и
// возвращает MIME, размер и SHA-256 его содержимого.
func (s *Store) InspectTemp(tmpPath string) (mime string, size int64, sha256Hex string, err error) {
	absTmp, err := s.validatedStagingPath(tmpPath)
	if err != nil {
		return "", 0, "", err
	}
	ext := strings.ToLower(filepath.Ext(absTmp))
	mime, _, detectExt, ok := mimeForExt(ext)
	if !ok {
		return "", 0, "", fmt.Errorf("%w: unsupported staged extension %q", ErrInvalidImage, ext)
	}
	info, err := os.Stat(absTmp)
	if err != nil {
		return "", 0, "", fmt.Errorf("stat staged photo: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", 0, "", fmt.Errorf("%w: staged photo is not a regular file", ErrInvalidImage)
	}
	if info.Size() <= 0 || info.Size() > MaxBytes {
		return "", 0, "", ErrImageTooLarge
	}
	data, err := os.ReadFile(absTmp)
	if err != nil {
		return "", 0, "", fmt.Errorf("read staged photo: %w", err)
	}
	format, _, detectedExt, ok := detectSupportedFormat(data)
	if !ok || detectedExt != detectExt || format == "" {
		return "", 0, "", ErrInvalidImage
	}
	sum := sha256.Sum256(data)
	return mime, info.Size(), hex.EncodeToString(sum[:]), nil
}

// Finalize атомарно переносит временный файл в PHOTO_DIR и возвращает
// служебный относительный путь stored_path для записи в БД.
func (s *Store) Finalize(tmpPath string) (string, error) {
	if s == nil || s.dir == "" {
		return "", errors.New("photos: store dir is empty")
	}
	absTmp, err := s.validatedStagingPath(tmpPath)
	if err != nil {
		return "", err
	}
	ext := strings.ToLower(filepath.Ext(absTmp))
	if ext != ".jpg" && ext != ".png" {
		return "", fmt.Errorf("photos: unsupported staged extension %q", ext)
	}
	info, err := os.Stat(absTmp)
	if err != nil {
		return "", fmt.Errorf("stat staged photo: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("photos: staged photo is not a regular file")
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return "", fmt.Errorf("create photo dir: %w", err)
	}
	randBytes := make([]byte, 16)
	if _, err := rand.Read(randBytes); err != nil {
		return "", fmt.Errorf("generate photo name: %w", err)
	}
	finalRel := hex.EncodeToString(randBytes) + ext
	finalAbs := filepath.Join(s.dir, finalRel)
	if err := os.Rename(absTmp, finalAbs); err != nil {
		return "", fmt.Errorf("finalize photo: %w", err)
	}
	if err := os.Chmod(finalAbs, 0o600); err != nil {
		return "", fmt.Errorf("chmod final photo: %w", err)
	}
	return filepath.ToSlash(finalRel), nil
}

// DiscardTemp удаляет только временный файл внутри staging-каталога.
func (s *Store) DiscardTemp(tmpPath string) error {
	if s == nil || s.stagingDir == "" || strings.TrimSpace(tmpPath) == "" {
		return nil
	}
	absTmp, err := s.validatedStagingPath(tmpPath)
	if err != nil {
		return err
	}
	if err := os.Remove(absTmp); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("discard staged photo: %w", err)
	}
	return nil
}

// DiscardStored удаляет опубликованный файл при детерминированном откате
// команды до фиксации ссылки в БД. Временные файлы staging не затрагивает.
func (s *Store) DiscardStored(storedPath string) error {
	if s == nil || s.dir == "" {
		return errors.New("photos: store dir is empty")
	}
	absPath, err := s.Resolve(storedPath)
	if err != nil {
		return err
	}
	if s.isInStaging(absPath) {
		return errors.New("photos: stored path points into staging")
	}
	if err := os.Remove(absPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("discard stored photo: %w", err)
	}
	return nil
}

// Resolve возвращает безопасный абсолютный путь для относительного stored_path.
func (s *Store) Resolve(storedPath string) (string, error) {
	if s == nil || s.dir == "" {
		return "", errors.New("photos: store dir is empty")
	}
	cleanRel := filepath.Clean(filepath.FromSlash(strings.TrimSpace(storedPath)))
	if cleanRel == "." || cleanRel == ".." || filepath.IsAbs(cleanRel) ||
		strings.HasPrefix(cleanRel, ".."+string(os.PathSeparator)) {
		return "", errors.New("photos: invalid stored path")
	}
	fullAbs := filepath.Join(s.dir, cleanRel)
	rel, err := filepath.Rel(s.dir, fullAbs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return "", errors.New("photos: stored path escapes photo dir")
	}
	return fullAbs, nil
}

// DeleteOrphans удаляет устаревшие (старше grace) неопубликованные временные
// файлы и опубликованные файлы, которые проверка ссылок не считает нужными.
// При ошибке проверки или отсутствии проверки файл не удаляется.
func (s *Store) DeleteOrphans(grace time.Duration) (int, error) {
	if s == nil || s.dir == "" {
		return 0, errors.New("photos: store dir is empty")
	}
	if _, err := os.Stat(s.dir); errors.Is(err, os.ErrNotExist) {
		return 0, nil
	} else if err != nil {
		return 0, fmt.Errorf("stat photo dir: %w", err)
	}
	if grace < 0 {
		grace = 0
	}
	now := time.Now
	if s.now != nil {
		now = s.now
	}
	cutoff := now().Add(-grace)
	s.mu.RLock()
	checker := s.referenceChecker
	s.mu.RUnlock()

	deleted := 0
	var firstErr error
	walkErr := filepath.WalkDir(s.dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			return nil
		}
		if d.IsDir() || d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			return nil
		}
		if !info.Mode().IsRegular() || info.ModTime().After(cutoff) {
			return nil
		}
		absPath, err := filepath.Abs(path)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			return nil
		}
		if s.isInStaging(absPath) {
			if err := os.Remove(absPath); err == nil {
				deleted++
			} else if !errors.Is(err, os.ErrNotExist) && firstErr == nil {
				firstErr = err
			}
			return nil
		}
		rel, err := filepath.Rel(s.dir, absPath)
		if err != nil || rel == "." || rel == ".." ||
			strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			return nil
		}
		storedPath := filepath.ToSlash(rel)
		if checker == nil {
			return nil
		}
		referenced, err := checker(storedPath)
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("check photo reference %q: %w", storedPath, err)
			}
			return nil
		}
		if referenced {
			return nil
		}
		if err := os.Remove(absPath); err == nil {
			deleted++
		} else if !errors.Is(err, os.ErrNotExist) && firstErr == nil {
			firstErr = err
		}
		return nil
	})
	if walkErr != nil {
		return deleted, walkErr
	}
	return deleted, firstErr
}

func (s *Store) validatedStagingPath(tmpPath string) (string, error) {
	if s == nil || s.stagingDir == "" {
		return "", errors.New("photos: store dir is empty")
	}
	trimmed := strings.TrimSpace(tmpPath)
	if trimmed == "" {
		return "", errors.New("photos: empty temp path")
	}
	absTmp := trimmed
	if !filepath.IsAbs(absTmp) {
		abs, err := filepath.Abs(absTmp)
		if err != nil {
			return "", fmt.Errorf("resolve temp path: %w", err)
		}
		absTmp = abs
	}
	rel, err := filepath.Rel(s.stagingDir, absTmp)
	if err != nil || rel == "." || rel == ".." ||
		strings.HasPrefix(rel, ".."+string(os.PathSeparator)) ||
		strings.ContainsRune(rel, os.PathSeparator) {
		return "", errors.New("photos: temp path is outside staging directory")
	}
	return absTmp, nil
}

func (s *Store) isInStaging(absPath string) bool {
	if s == nil || s.stagingDir == "" {
		return false
	}
	rel, err := filepath.Rel(s.stagingDir, absPath)
	if err != nil || rel == "." || rel == ".." ||
		strings.HasPrefix(rel, ".."+string(os.PathSeparator)) ||
		strings.ContainsRune(rel, os.PathSeparator) {
		return false
	}
	return true
}

func detectSupportedFormat(data []byte) (format, mime, ext string, ok bool) {
	if len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
		return "jpeg", "image/jpeg", ".jpg", true
	}
	pngSig := []byte("\x89PNG\r\n\x1a\n")
	if len(data) >= len(pngSig) && bytes.Equal(data[:len(pngSig)], pngSig) {
		return "png", "image/png", ".png", true
	}
	return "", "", "", false
}

func mimeForExt(ext string) (mime, format, canonicalExt string, ok bool) {
	switch strings.ToLower(ext) {
	case ".jpg", ".jpeg":
		return "image/jpeg", "jpeg", ".jpg", true
	case ".png":
		return "image/png", "png", ".png", true
	default:
		return "", "", "", false
	}
}

func isHEIC(data []byte) bool {
	if len(data) < 12 || string(data[4:8]) != "ftyp" {
		return false
	}
	brands := map[string]struct{}{
		"heic": {}, "heix": {}, "hevc": {}, "hevx": {},
		"heim": {}, "heis": {}, "hevm": {}, "hevs": {},
		"heif": {}, "avif": {}, "mif1": {}, "msf1": {},
	}
	if _, ok := brands[string(data[8:12])]; ok {
		return true
	}
	limit := len(data)
	if limit > 64 {
		limit = 64
	}
	for i := 8; i+4 <= limit; i += 4 {
		if _, ok := brands[string(data[i:i+4])]; ok {
			return true
		}
	}
	return false
}
