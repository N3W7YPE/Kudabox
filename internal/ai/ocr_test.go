package ai

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"kudabox/internal/photos"
)

func ocrTestJPEG(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.SetRGBA(x, y, color.RGBA{
				R: uint8((x*7 + 11) % 256),
				G: uint8((y*5 + 17) % 256),
				B: uint8((x + y) % 256),
				A: 255,
			})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("encode jpeg fixture: %v", err)
	}
	return buf.Bytes()
}

func ocrTestJPEGWithExif(t *testing.T, jpg []byte, payload string) []byte {
	t.Helper()
	if len(jpg) < 2 || jpg[0] != 0xFF || jpg[1] != 0xD8 {
		t.Fatalf("fixture is not a JPEG")
	}
	body := append([]byte("Exif\x00\x00"), []byte(payload)...)
	segment := []byte{0xFF, 0xE1, byte((len(body) + 2) >> 8), byte(len(body) + 2)}
	segment = append(segment, body...)
	out := make([]byte, 0, len(jpg)+len(segment))
	out = append(out, jpg[:2]...)
	out = append(out, segment...)
	out = append(out, jpg[2:]...)
	return out
}

func ocrTestHEICHeader() []byte {
	return []byte{
		0, 0, 0, 24, 'f', 't', 'y', 'p',
		'h', 'e', 'i', 'c', 0, 0, 0, 0,
		'm', 'i', 'f', '1', 'h', 'e', 'i', 'c',
	}
}

func ocrTestPNGHeaderOnly(width, height uint32) []byte {
	out := append([]byte{}, []byte("\x89PNG\r\n\x1a\n")...)
	var data [13]byte
	binary.BigEndian.PutUint32(data[0:4], width)
	binary.BigEndian.PutUint32(data[4:8], height)
	data[8] = 8
	data[9] = 2
	chunkType := []byte("IHDR")
	chunk := make([]byte, 0, 12+len(data))
	var buf [4]byte
	binary.BigEndian.PutUint32(buf[:], uint32(len(data)))
	chunk = append(chunk, buf[:]...)
	chunk = append(chunk, chunkType...)
	chunk = append(chunk, data[:]...)
	binary.BigEndian.PutUint32(buf[:], crc32.ChecksumIEEE(append(append([]byte{}, chunkType...), data[:]...)))
	chunk = append(chunk, buf[:]...)
	out = append(out, chunk...)
	return out
}

func ocrImageHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func ocrTableRowCount(t *testing.T, table string) int {
	t.Helper()
	var count int
	if err := testPool.QueryRow(context.Background(), "SELECT count(*) FROM "+table).Scan(&count); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return count
}

func ocrAuditCount(t *testing.T, hash string) int {
	t.Helper()
	var count int
	if err := testPool.QueryRow(context.Background(), `SELECT count(*) FROM ai_audit_log WHERE input_hash = $1`, hash).Scan(&count); err != nil {
		t.Fatalf("count audit rows for hash %s: %v", hash, err)
	}
	return count
}

type ocrFakeReader struct {
	candidates []NumberCandidate
	err        error
	calls      int
	received   [][]byte
}

func (r *ocrFakeReader) Read(ctx context.Context, image []byte) ([]NumberCandidate, error) {
	r.calls++
	r.received = append(r.received, append([]byte(nil), image...))
	if r.err != nil {
		return nil, r.err
	}
	return r.candidates, nil
}

func writeOCRExecutable(t *testing.T, dir, content string) string {
	t.Helper()
	path := filepath.Join(dir, "fake-tesseract")
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatalf("write fake executable: %v", err)
	}
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatalf("chmod fake executable: %v", err)
	}
	return path
}

func TestOCRServiceNilOffAndNilReaderDoNotCallReaderOrAudit(t *testing.T) {
	ctx := context.Background()
	image := ocrTestJPEG(t, 18, 14)
	hash := ocrImageHash(image)
	cleanAuditHash(t, hash)
	actorID := lookupUserID(t, "dispatcher")

	var nilSvc *OCRService
	if got, err := nilSvc.Scan(ctx, actorID, "dispatcher", image); err == nil {
		t.Fatal("nil OCRService.Scan() error = nil, want error")
	} else if len(got) != 0 {
		t.Errorf("nil OCRService.Scan() candidates = %v, want none", got)
	}

	for _, mode := range []string{"", "   ", "off", " off "} {
		t.Run("mode_"+strings.ReplaceAll(mode, " ", "_"), func(t *testing.T) {
			reader := &ocrFakeReader{candidates: []NumberCandidate{{RawText: "CSQU3054383"}}}
			svc := &OCRService{
				Reader:   reader,
				Store:    NewStore(testPool),
				Mode:     mode,
				Provider: "local-tesseract",
				Model:    "tesseract",
			}
			got, err := svc.Scan(ctx, actorID, "dispatcher", image)
			if err == nil {
				t.Fatal("off OCRService.Scan() error = nil, want error")
			}
			if len(got) != 0 {
				t.Errorf("off OCRService.Scan() candidates = %v, want none", got)
			}
			if reader.calls != 0 {
				t.Errorf("reader calls = %d, want 0 in off mode", reader.calls)
			}
		})
	}

	t.Run("reader nil", func(t *testing.T) {
		svc := &OCRService{
			Store:    NewStore(testPool),
			Mode:     "local",
			Provider: "local-tesseract",
			Model:    "tesseract",
		}
		got, err := svc.Scan(ctx, actorID, "dispatcher", image)
		if err == nil {
			t.Fatal("nil-reader OCRService.Scan() error = nil, want error")
		}
		if len(got) != 0 {
			t.Errorf("nil-reader OCRService.Scan() candidates = %v, want none", got)
		}
	})

	if count := ocrAuditCount(t, hash); count != 0 {
		t.Errorf("audit rows for disabled/nil scans = %d, want 0", count)
	}
}

func TestOCRServiceScanNormalizesDedupesAndValidatesCandidates(t *testing.T) {
	imageData := ocrTestJPEG(t, 24, 18)
	reader := &ocrFakeReader{candidates: []NumberCandidate{
		{RawText: "csqu 305438 3", Confidence: 0.91},
		{RawText: "  CSQU\t305438\n3\u00a0", Confidence: 0.42},
		{RawText: "CSQU3054380", Confidence: 0.77},
		{RawText: "\u0421SQU3054383", Confidence: 0.66},
		{RawText: "CSQX3054383", Confidence: 0.55},
		{RawText: "   ", Confidence: 0.1},
	}}
	svc := &OCRService{
		Reader:   reader,
		Mode:     "local",
		Provider: "local-tesseract",
		Model:    "tesseract",
	}

	got, err := svc.Scan(context.Background(), 0, "dispatcher", imageData)
	if err != nil {
		t.Fatalf("Scan() error = %v", err)
	}
	if reader.calls != 1 {
		t.Fatalf("reader calls = %d, want 1", reader.calls)
	}
	if len(reader.received) != 1 || len(reader.received[0]) == 0 {
		t.Fatalf("reader received %d images, want 1 non-empty reencoded image", len(reader.received))
	}
	if bytes.Equal(reader.received[0], imageData) {
		t.Fatal("reader received original image bytes, want reencoded image")
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(reader.received[0]))
	if err != nil || format != "jpeg" || cfg.Width != 24 || cfg.Height != 18 {
		t.Fatalf("reader image = format %q %dx%d err %v, want decodable jpeg 24x18", format, cfg.Width, cfg.Height, err)
	}

	if len(got) != 4 {
		t.Fatalf("Scan() returned %d candidates, want 4 unique non-empty: %+v", len(got), got)
	}
	want := []NumberCandidate{
		{
			RawText:          "csqu 305438 3",
			Normalized:       "CSQU3054383",
			ValidFormat:      true,
			ValidCheckDigit:  true,
			HomoglyphWarning: false,
			Confidence:       0.91,
		},
		{
			RawText:          "CSQU3054380",
			Normalized:       "CSQU3054380",
			ValidFormat:      true,
			ValidCheckDigit:  false,
			HomoglyphWarning: false,
			Confidence:       0.77,
		},
		{
			RawText:          "\u0421SQU3054383",
			Normalized:       "\u0421SQU3054383",
			ValidFormat:      false,
			ValidCheckDigit:  false,
			HomoglyphWarning: true,
			Confidence:       0.66,
		},
		{
			RawText:          "CSQX3054383",
			Normalized:       "CSQX3054383",
			ValidFormat:      false,
			ValidCheckDigit:  false,
			HomoglyphWarning: false,
			Confidence:       0.55,
		},
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("candidate[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
	if got[2].Normalized == "CSQU3054383" {
		t.Error("Cyrillic homoglyph candidate was silently transliterated to Latin")
	}
}

func TestOCRServiceScanLimitsToFiveUniqueCandidatesAfterDedupe(t *testing.T) {
	reader := &ocrFakeReader{candidates: []NumberCandidate{
		{RawText: "CSQU0000001", Confidence: 0.01},
		{RawText: "csqu 0000002", Confidence: 0.02},
		{RawText: "CSQU0000001", Confidence: 0.99},
		{RawText: "CSQU0000003", Confidence: 0.03},
		{RawText: "CSQU0000004", Confidence: 0.04},
		{RawText: "CSQU0000005", Confidence: 0.05},
		{RawText: "CSQU0000006", Confidence: 0.06},
		{RawText: "CSQU0000007", Confidence: 0.07},
	}}
	svc := &OCRService{Reader: reader, Mode: "local"}

	got, err := svc.Scan(context.Background(), 0, "dispatcher", ocrTestJPEG(t, 20, 16))
	if err != nil {
		t.Fatalf("Scan() error = %v", err)
	}
	if len(got) != 5 {
		t.Fatalf("Scan() returned %d candidates, want 5: %+v", len(got), got)
	}
	wantNormalized := []string{"CSQU0000001", "CSQU0000002", "CSQU0000003", "CSQU0000004", "CSQU0000005"}
	for i, want := range wantNormalized {
		if got[i].Normalized != want {
			t.Errorf("candidate[%d].Normalized = %q, want %q", i, got[i].Normalized, want)
		}
	}
	if got[0].Confidence != 0.01 {
		t.Errorf("first duplicate confidence = %v, want first occurrence 0.01", got[0].Confidence)
	}
}

func TestOCRServiceScanReaderErrorIsGenericAndAuditedWithoutSecrets(t *testing.T) {
	ctx := context.Background()
	actorID := lookupUserID(t, "dispatcher")
	image := ocrTestJPEG(t, 22, 16)
	hash := ocrImageHash(image)
	cleanAuditHash(t, hash)

	const secret = "synthetic-secret-stderr-marker-42"
	reader := &ocrFakeReader{err: errors.New(secret)}
	svc := &OCRService{
		Reader:   reader,
		Store:    NewStore(testPool),
		Mode:     "local",
		Provider: "local-tesseract",
		Model:    "tesseract",
	}

	got, err := svc.Scan(ctx, actorID, "dispatcher", image)
	if err == nil {
		t.Fatal("Scan(reader error) error = nil, want error")
	}
	if len(got) != 0 {
		t.Errorf("Scan(reader error) candidates = %+v, want none", got)
	}
	if strings.Contains(err.Error(), secret) {
		t.Errorf("Scan(reader error) leaked internal reader details: %v", err)
	}
	if !errors.Is(err, ErrOCRProvider) {
		t.Errorf("Scan(reader error) error = %v, want ErrOCRProvider", err)
	}
	if reader.calls != 1 {
		t.Errorf("reader calls = %d, want 1", reader.calls)
	}

	_, entry, _ := queryAuditRow(t, hash)
	wantEntry := AuditEntry{
		ActorID:       actorID,
		Role:          "dispatcher",
		Kind:          "container_scan",
		InputHash:     hash,
		Source:        "ocr",
		Provider:      "local-tesseract",
		Model:         "tesseract",
		PromptVersion: "",
		ResultCount:   0,
		ErrorCode:     "ocr_reader_error",
	}
	if entry != wantEntry {
		t.Errorf("audit entry = %+v, want %+v", entry, wantEntry)
	}
	if len(entry.InputHash) != 64 || entry.InputHash != strings.ToLower(entry.InputHash) {
		t.Errorf("audit input_hash = %q, want 64 lowercase hex chars", entry.InputHash)
	}
	var rawRow string
	if err := testPool.QueryRow(ctx, `SELECT row_to_json(t)::text FROM ai_audit_log t WHERE input_hash = $1`, hash).Scan(&rawRow); err != nil {
		t.Fatalf("read raw audit row: %v", err)
	}
	if strings.Contains(rawRow, secret) {
		t.Errorf("audit row contains raw reader error %q: %s", secret, rawRow)
	}
}

func TestOCRServiceScanAuditsMetadataOnlyAndWritesNoEventsOrProjection(t *testing.T) {
	ctx := context.Background()
	actorID := lookupUserID(t, "terminal")
	imageData := ocrTestJPEGWithExif(t, ocrTestJPEG(t, 32, 24), "GPSLatitude=55.0;ExifCameraModel=Demo")
	hash := ocrImageHash(imageData)
	cleanAuditHash(t, hash)

	reader := &ocrFakeReader{candidates: []NumberCandidate{
		{RawText: "csqu 305438 3", Confidence: 0.9},
		{RawText: "CSQU3054380", Confidence: 0.5},
	}}

	eventsBefore := ocrTableRowCount(t, "container_events")
	stateBefore := ocrTableRowCount(t, "container_state")
	photosBefore := ocrTableRowCount(t, "photos")

	workDir := t.TempDir()
	t.Chdir(workDir)
	t.Setenv("TMPDIR", workDir)

	svc := &OCRService{
		Reader:   reader,
		Store:    NewStore(testPool),
		Mode:     " local ",
		Provider: "local-tesseract",
		Model:    "tesseract",
	}
	got, err := svc.Scan(ctx, actorID, "terminal_worker", imageData)
	if err != nil {
		t.Fatalf("Scan() error = %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("Scan() returned %d candidates, want 2: %+v", len(got), got)
	}
	if reader.calls != 1 || len(reader.received) != 1 {
		t.Fatalf("reader calls = %d received = %d, want 1/1", reader.calls, len(reader.received))
	}
	reencoded := reader.received[0]
	if bytes.Contains(reencoded, []byte("GPSLatitude")) || bytes.Contains(reencoded, []byte("ExifCameraModel")) || bytes.Contains(reencoded, []byte("Exif")) {
		t.Fatal("reader received image with EXIF/GPS metadata")
	}
	if _, format, err := image.DecodeConfig(bytes.NewReader(reencoded)); err != nil || format != "jpeg" {
		t.Fatalf("reader received image = format %q err %v, want decodable jpeg", format, err)
	}

	entries, err := os.ReadDir(workDir)
	if err != nil {
		t.Fatalf("read work dir after scan: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("OCR scan created files or directories: %v", entries)
	}

	_, entry, _ := queryAuditRow(t, hash)
	wantEntry := AuditEntry{
		ActorID:       actorID,
		Role:          "terminal_worker",
		Kind:          "container_scan",
		InputHash:     hash,
		Source:        "ocr",
		Provider:      "local-tesseract",
		Model:         "tesseract",
		PromptVersion: "",
		ResultCount:   2,
		ErrorCode:     "",
	}
	if entry != wantEntry {
		t.Errorf("audit entry = %+v, want %+v", entry, wantEntry)
	}
	if len(entry.InputHash) != 64 || entry.InputHash != strings.ToLower(entry.InputHash) {
		t.Errorf("audit input_hash = %q, want 64 lowercase hex chars", entry.InputHash)
	}

	var rawRow string
	if err := testPool.QueryRow(ctx, `SELECT row_to_json(t)::text FROM ai_audit_log t WHERE input_hash = $1`, hash).Scan(&rawRow); err != nil {
		t.Fatalf("read raw audit row: %v", err)
	}
	for _, forbidden := range []string{"csqu 305438 3", "CSQU3054383", "CSQU3054380", "GPSLatitude", "ExifCameraModel"} {
		if strings.Contains(rawRow, forbidden) {
			t.Errorf("audit row contains raw candidate/image text %q: %s", forbidden, rawRow)
		}
	}

	if eventsAfter := ocrTableRowCount(t, "container_events"); eventsAfter != eventsBefore {
		t.Errorf("container_events count = %d, want unchanged %d", eventsAfter, eventsBefore)
	}
	if stateAfter := ocrTableRowCount(t, "container_state"); stateAfter != stateBefore {
		t.Errorf("container_state count = %d, want unchanged %d", stateAfter, stateBefore)
	}
	if photosAfter := ocrTableRowCount(t, "photos"); photosAfter != photosBefore {
		t.Errorf("photos count = %d, want unchanged %d", photosAfter, photosBefore)
	}
}

func TestOCRServiceScanRejectsInvalidImagesBeforeReaderAndAuditsError(t *testing.T) {
	ctx := context.Background()
	actorID := lookupUserID(t, "dispatcher")
	oversized := append(ocrTestJPEG(t, 8, 8), make([]byte, 11<<20)...)
	cases := []struct {
		name    string
		image   []byte
		wantErr error
	}{
		{name: "broken image", image: []byte("not an image"), wantErr: photos.ErrInvalidImage},
		{name: "heic unsupported", image: ocrTestHEICHeader(), wantErr: photos.ErrUnsupportedImage},
		{name: "oversized", image: oversized, wantErr: photos.ErrImageTooLarge},
		{name: "pixel bomb", image: ocrTestPNGHeaderOnly(100000, 100000), wantErr: photos.ErrTooManyPixels},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			hash := ocrImageHash(tt.image)
			cleanAuditHash(t, hash)
			reader := &ocrFakeReader{candidates: []NumberCandidate{{RawText: "CSQU3054383"}}}
			svc := &OCRService{
				Reader:   reader,
				Store:    NewStore(testPool),
				Mode:     "local",
				Provider: "local-tesseract",
				Model:    "tesseract",
			}
			got, err := svc.Scan(ctx, actorID, "dispatcher", tt.image)
			if err == nil {
				t.Fatal("Scan(invalid image) error = nil, want error")
			}
			if len(got) != 0 {
				t.Errorf("Scan(invalid image) candidates = %+v, want none", got)
			}
			if !errors.Is(err, tt.wantErr) {
				t.Errorf("Scan(invalid image) error = %v, want %v", err, tt.wantErr)
			}
			if reader.calls != 0 {
				t.Errorf("reader calls = %d, want 0 for invalid image", reader.calls)
			}
			_, entry, _ := queryAuditRow(t, hash)
			if entry.Kind != "container_scan" || entry.Source != "ocr" || entry.ErrorCode != "ocr_invalid_image" ||
				entry.ResultCount != 0 || entry.ActorID != actorID || entry.Role != "dispatcher" ||
				entry.Provider != "local-tesseract" || entry.Model != "tesseract" {
				t.Errorf("invalid-image audit entry = %+v", entry)
			}
		})
	}
}

func TestOCRServiceScanNilStoreAndStoreErrorsAreSafe(t *testing.T) {
	image := ocrTestJPEG(t, 28, 20)
	reader := &ocrFakeReader{candidates: []NumberCandidate{{RawText: "csqu 305438 3"}}}

	svcNilStore := &OCRService{Reader: reader, Mode: "local"}
	got, err := svcNilStore.Scan(context.Background(), 1, "dispatcher", image)
	if err != nil {
		t.Fatalf("nil-store Scan() error = %v", err)
	}
	if len(got) != 1 || got[0].Normalized != "CSQU3054383" {
		t.Fatalf("nil-store Scan() candidates = %+v, want CSQU3054383", got)
	}

	svcErrorStore := &OCRService{Reader: reader, Store: NewStore(testPool), Mode: "local"}
	got, err = svcErrorStore.Scan(context.Background(), 999999999, "dispatcher", image)
	if err != nil {
		t.Fatalf("store-error Scan() error = %v", err)
	}
	if len(got) != 1 || got[0].Normalized != "CSQU3054383" {
		t.Fatalf("store-error Scan() candidates = %+v, want CSQU3054383", got)
	}
}

func TestLocalTesseractReaderUsesFakeBinaryStdinArgsAndOutput(t *testing.T) {
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args.txt")
	stdinFile := filepath.Join(dir, "stdin.bin")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$@\" > %q\ncat > %q\nprintf 'csqu 305438 3\\n\\n  CSQU3054383  \\n'\n",
		argsFile, stdinFile)
	bin := writeOCRExecutable(t, dir, script)
	input := []byte("synthetic-image-payload-bytes")
	reader := &LocalTesseractReader{Path: bin, Timeout: 2 * time.Second}

	candidates, err := reader.Read(context.Background(), input)
	if err != nil {
		t.Fatalf("Read() error = %v", err)
	}
	want := []NumberCandidate{
		{RawText: "csqu 305438 3"},
		{RawText: "CSQU3054383"},
	}
	if len(candidates) != len(want) {
		t.Fatalf("Read() candidates = %+v, want %+v", candidates, want)
	}
	for i := range want {
		if candidates[i] != want[i] {
			t.Errorf("candidate[%d] = %+v, want %+v", i, candidates[i], want[i])
		}
	}

	argsRaw, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatalf("read recorded args: %v", err)
	}
	gotArgs := strings.Split(strings.TrimRight(string(argsRaw), "\n"), "\n")
	wantArgs := []string{"stdin", "stdout", "--psm", "7", "-l", "eng"}
	if len(gotArgs) != len(wantArgs) {
		t.Fatalf("tesseract args = %q, want %q", gotArgs, wantArgs)
	}
	for i := range wantArgs {
		if gotArgs[i] != wantArgs[i] {
			t.Errorf("arg[%d] = %q, want %q", i, gotArgs[i], wantArgs[i])
		}
	}

	stdinRaw, err := os.ReadFile(stdinFile)
	if err != nil {
		t.Fatalf("read recorded stdin: %v", err)
	}
	if !bytes.Equal(stdinRaw, input) {
		t.Errorf("stdin = %q, want input bytes %q", stdinRaw, input)
	}
}

func TestLocalTesseractReaderFailureAndTimeoutAreGeneric(t *testing.T) {
	t.Run("non-zero exit hides stderr", func(t *testing.T) {
		dir := t.TempDir()
		bin := writeOCRExecutable(t, dir, "#!/bin/sh\necho 'secret-stderr-token' >&2\nexit 3\n")
		reader := &LocalTesseractReader{Path: bin, Timeout: 2 * time.Second}

		candidates, err := reader.Read(context.Background(), []byte("image"))
		if err == nil {
			t.Fatal("Read(failing binary) error = nil, want error")
		}
		if len(candidates) != 0 {
			t.Errorf("Read(failing binary) candidates = %+v, want none", candidates)
		}
		if !errors.Is(err, ErrOCRProvider) {
			t.Errorf("Read(failing binary) error = %v, want ErrOCRProvider", err)
		}
		if strings.Contains(err.Error(), "secret-stderr-token") {
			t.Errorf("Read(failing binary) error leaked stderr: %v", err)
		}
	})

	t.Run("timeout kills process and returns generic error", func(t *testing.T) {
		dir := t.TempDir()
		bin := writeOCRExecutable(t, dir, "#!/bin/sh\nexec sleep 5\n")
		reader := &LocalTesseractReader{Path: bin, Timeout: 100 * time.Millisecond}

		start := time.Now()
		candidates, err := reader.Read(context.Background(), []byte("image"))
		elapsed := time.Since(start)
		if err == nil {
			t.Fatal("Read(timeout) error = nil, want error")
		}
		if len(candidates) != 0 {
			t.Errorf("Read(timeout) candidates = %+v, want none", candidates)
		}
		if !errors.Is(err, ErrOCRProvider) {
			t.Errorf("Read(timeout) error = %v, want ErrOCRProvider", err)
		}
		if elapsed > 3*time.Second {
			t.Errorf("Read(timeout) took %v, want prompt timeout", elapsed)
		}
	})
}

// syntheticOCRNumberPNGBase64 is a synthetic 1-bit PNG with the text
// "CSQU3054383" for the optional real-tesseract smoke test only.
const syntheticOCRNumberPNGBase64 = "" +
	"iVBORw0KGgoAAAANSUhEUgAAAegAAAB5AQAAAADaZo/zAAAEvUlEQVR42u2YsY7cNhCGP0qbkwAbkEp3qzfIlS4MiEjeI8gjpEzl" +
	"pbuUeYR7koBBUri8R6CBFFekkIMzQN9p+acgtavbsxEHVwQBlo1W4vz6Z4bDf6g14gmj4ow+o8/oM/qMPqPP6P8M/e453FfA+75M" +
	"3BsAs7bVGwv8auHDQipJEkiBreSMErvZyNFJM1tFqCWFRoFaStQSbDNMkjTDKJef7xKaTYJammgUwUjynRxIEaMZGklSdmEG5Ejs" +
	"wYMDIMHEvITnI4AjIlcQS9w32RhmCKag5Qj5KQAtwBVTvtuv0GGVm0m4JV2exQtcxBZTXz1esRkgQgQHAjwOFSPR4snMIVGiqw4c" +
	"Ecps8ZyHv2O++M6drrdrJjAJqP2c425mgni1eJ5oMSLCpZ3oYg6qeP7iOVTGEzaX5Lh/rB3wLdAowUzkOwJgB6qpWXGLoWba8BLa" +
	"NmVvXfHb52RDy5Cf9McKLNwWT8sG+mOslvyimKOOlNlVOqplRfKNZ7POlIFQuPv2NI1H7sOjAZkHBkNZjCF+wQ4N5KwtwxbuxYVP" +
	"cZtlQd2wNphXC20Lt3uEng+2juqIHvJsC+B/aMtvt+T5gef9Un/mkPOczg8XgOsjcA34qSfvswdxy5ZrRu+xVDAx3zswtIDty5a6" +
	"W9d5HteZ0OGA/aa4BHhUTTGnx17bgY/tSplirSwaYkwkNBvNGMVavovQKdVTJ8FOAUZF6qMyRSMpwk7sEq/ZzUYztWL9W9hGaDQ3" +
	"U5PVb8ry1KzQdda2rRgTKtxbxfqN7yLUik3oJBppxkiRcaVrADVMYGFXcn4D7A661EfgDqqcqutVzlOukduiRRl9d6ieROxps9Td" +
	"ZUm7PcmaArXYJVKJG8Uav42jR2EbGglGBdjlDD+IWxEjxsTrEjdjrJ3v7hVRGHPOO3lyh9gd404AFwgsvMEB9QxgBjZsIFhikcqt" +
	"gyaud0kFYDwOf8ha7QJ8E3qocD6Xe4gwfD9Bs9a1LA8vly14qHNeLervpqItzvYn2lLG5kSFJxL0uUDN8NHmfejylg2n6GqRI1c2" +
	"6CPtaFHZsfaI2Cww70hrbUlrqOVRR8/qsHzC27U69MdQloazAWUZGR5xk7kXz6fHKjiDyebhM6poFs/7eOyixfPN0qYZpgO6wmUq" +
	"WyKbAaa25E4Hz+cKFe7+Abe/BbwtCrlIxz8dmiQpMWp8p8TOd9GIMdZ7yXcJMUozkqZOO0210NTcS257qHPD9R7ZBMRYQbhBFg/s" +
	"sH8eZP1nJoSb2LuHtRb/gLe3MMzX4G4C/L53PfwCX/m3pVL+clcbgwd+2pclkyQ5GAOgAI0cNDOwFbAL+cQVGgGN6OgiZGmqVmW0" +
	"tFi77rOuzw4uPdS9/1wXNLSljJfFwhyKJh6e9yedaFi9ql/usNhsu1kBLRw7ZUa/WLboBgZ6uMwGAxVTnp5iphkyrVl5vslvaKnB" +
	"0maDGnqe02eyHLfnRaa9ODkjJxglx6iEUVqfkSVpanRFLc3U2j88Iys8k6Za0sRW8p10yzJ99SzbaM/Xkvwo3ZjdGn0cvtOXj0df" +
	"Fp883Xzxd0k/PwXdpid9E108Bb1pn4KuLp+CNvZfoM3539gz+ow+o8/oM/qM/t+h/wbpmf3INBh+CgAAAABJRU5ErkJggg=="

func TestLocalTesseractReaderRealTesseractSyntheticPNG(t *testing.T) {
	if _, err := exec.LookPath("tesseract"); err != nil {
		t.Skipf("tesseract is not installed on host: %v", err)
	}
	imageData, err := base64.StdEncoding.DecodeString(syntheticOCRNumberPNGBase64)
	if err != nil {
		t.Fatalf("decode synthetic PNG fixture: %v", err)
	}
	if !bytes.HasPrefix(imageData, []byte("\x89PNG\r\n\x1a\n")) {
		t.Fatal("synthetic OCR fixture is not a PNG")
	}
	reader := &LocalTesseractReader{Timeout: 10 * time.Second}
	svc := &OCRService{
		Reader:   reader,
		Mode:     "local",
		Provider: "local-tesseract",
		Model:    "tesseract",
	}

	candidates, err := svc.Scan(context.Background(), 0, "test", imageData)
	if err != nil {
		t.Fatalf("Scan(real tesseract) error = %v", err)
	}
	for _, candidate := range candidates {
		if candidate.Normalized == "CSQU3054383" {
			if !candidate.ValidFormat || !candidate.ValidCheckDigit {
				t.Fatalf("real tesseract candidate = %+v, want valid format and check digit", candidate)
			}
			if candidate.HomoglyphWarning {
				t.Errorf("real tesseract candidate = %+v, unexpected homoglyph warning", candidate)
			}
			return
		}
	}
	t.Fatalf("real tesseract candidates = %+v, want normalized CSQU3054383", candidates)
}
