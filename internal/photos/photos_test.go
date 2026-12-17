package photos

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"strings"
	"testing"
)

func testJPEGBytes(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.SetRGBA(x, y, color.RGBA{
				R: uint8((x * 7) % 256),
				G: uint8((y * 5) % 256),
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

func testPNGBytes(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.SetRGBA(x, y, color.RGBA{
				R: uint8((x * 3) % 256),
				G: uint8((y * 11) % 256),
				B: uint8((x * y) % 256),
				A: 255,
			})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png fixture: %v", err)
	}
	return buf.Bytes()
}

func testJPEGWithExif(t *testing.T, jpg []byte, payload string) []byte {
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

func testPNGWithText(t *testing.T, pngData []byte, key, text string) []byte {
	t.Helper()
	const ihdrEnd = 8 + 4 + 4 + 13 + 4
	if len(pngData) < ihdrEnd {
		t.Fatalf("fixture PNG is too short")
	}
	data := append([]byte(key), 0)
	data = append(data, []byte(text)...)
	chunkType := []byte("tEXt")
	chunk := make([]byte, 0, 12+len(data))
	var buf [4]byte
	binary.BigEndian.PutUint32(buf[:], uint32(len(data)))
	chunk = append(chunk, buf[:]...)
	chunk = append(chunk, chunkType...)
	chunk = append(chunk, data...)
	crcInput := append(append([]byte{}, chunkType...), data...)
	binary.BigEndian.PutUint32(buf[:], crc32.ChecksumIEEE(crcInput))
	chunk = append(chunk, buf[:]...)

	out := make([]byte, 0, len(pngData)+len(chunk))
	out = append(out, pngData[:ihdrEnd]...)
	out = append(out, chunk...)
	out = append(out, pngData[ihdrEnd:]...)
	return out
}

func testPNGHeaderOnly(width, height uint32) []byte {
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

func testHEICHeader() []byte {
	return []byte{
		0, 0, 0, 24, 'f', 't', 'y', 'p',
		'h', 'e', 'i', 'c', 0, 0, 0, 0,
		'm', 'i', 'f', '1', 'h', 'e', 'i', 'c',
	}
}

func TestValidateAndReencodeImageStripsMetadataAndWritesNoFiles(t *testing.T) {
	workDir := t.TempDir()
	t.Chdir(workDir)
	t.Setenv("TMPDIR", workDir)

	t.Run("jpeg exif and gps stripped with default max bytes", func(t *testing.T) {
		source := testJPEGWithExif(t, testJPEGBytes(t, 64, 48), "GPSLatitude=55.7558;ExifCameraModel=Demo")
		if !bytes.Contains(source, []byte("GPSLatitude")) {
			t.Fatal("fixture does not contain injected EXIF/GPS marker")
		}
		out, err := ValidateAndReencodeImage(source, 0)
		if err != nil {
			t.Fatalf("ValidateAndReencodeImage() error = %v", err)
		}
		if len(out) == 0 {
			t.Fatal("ValidateAndReencodeImage() returned empty bytes")
		}
		if bytes.Contains(out, []byte("GPSLatitude")) || bytes.Contains(out, []byte("ExifCameraModel")) || bytes.Contains(out, []byte("Exif")) {
			t.Fatal("re-encoded JPEG still contains EXIF/GPS metadata")
		}
		cfg, format, err := image.DecodeConfig(bytes.NewReader(out))
		if err != nil {
			t.Fatalf("decode normalized JPEG config: %v", err)
		}
		if format != "jpeg" || cfg.Width != 64 || cfg.Height != 48 {
			t.Fatalf("normalized JPEG = format %s %dx%d, want jpeg 64x48", format, cfg.Width, cfg.Height)
		}
		img, _, err := image.Decode(bytes.NewReader(out))
		if err != nil {
			t.Fatalf("decode normalized JPEG: %v", err)
		}
		if img.Bounds().Dx() != 64 || img.Bounds().Dy() != 48 {
			t.Fatalf("normalized JPEG bounds = %v, want 64x48", img.Bounds())
		}
	})

	t.Run("png text metadata stripped", func(t *testing.T) {
		source := testPNGWithText(t, testPNGBytes(t, 40, 30), "Comment", "GPS:demo-location")
		if !bytes.Contains(source, []byte("GPS:demo-location")) {
			t.Fatal("fixture does not contain injected PNG metadata")
		}
		out, err := ValidateAndReencodeImage(source, MaxBytes)
		if err != nil {
			t.Fatalf("ValidateAndReencodeImage() error = %v", err)
		}
		if bytes.Contains(out, []byte("GPS:demo-location")) || bytes.Contains(out, []byte("tEXt")) {
			t.Fatal("re-encoded PNG still contains text metadata")
		}
		cfg, format, err := image.DecodeConfig(bytes.NewReader(out))
		if err != nil {
			t.Fatalf("decode normalized PNG config: %v", err)
		}
		if format != "png" || cfg.Width != 40 || cfg.Height != 30 {
			t.Fatalf("normalized PNG = format %s %dx%d, want png 40x30", format, cfg.Width, cfg.Height)
		}
	})

	entries, err := os.ReadDir(workDir)
	if err != nil {
		t.Fatalf("read work dir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("ValidateAndReencodeImage created files: %v", entries)
	}
}

func TestValidateAndReencodeImageRejectsUnsupportedOversizedAndMalformedInputs(t *testing.T) {
	cases := []struct {
		name     string
		data     []byte
		maxBytes int64
		wantErr  error
	}{
		{name: "nil bytes", data: nil, maxBytes: MaxBytes, wantErr: ErrInvalidImage},
		{name: "empty bytes", data: []byte{}, maxBytes: MaxBytes, wantErr: ErrInvalidImage},
		{name: "plain text", data: []byte("plain text pretending to be an image"), maxBytes: MaxBytes, wantErr: ErrInvalidImage},
		{name: "truncated jpeg", data: []byte{0xFF, 0xD8, 0xFF, 0xE0}, maxBytes: MaxBytes, wantErr: ErrInvalidImage},
		{name: "heic header", data: testHEICHeader(), maxBytes: MaxBytes, wantErr: ErrUnsupportedImage},
		{name: "heic oversized", data: append(testHEICHeader(), make([]byte, 16)...), maxBytes: 8, wantErr: ErrImageTooLarge},
		{name: "oversized bytes", data: append(testJPEGBytes(t, 8, 8), make([]byte, 11<<20)...), maxBytes: MaxBytes, wantErr: ErrImageTooLarge},
		{name: "small max bytes", data: testJPEGBytes(t, 16, 16), maxBytes: 8, wantErr: ErrImageTooLarge},
		{name: "pixel bomb", data: testPNGHeaderOnly(100000, 100000), maxBytes: MaxBytes, wantErr: ErrTooManyPixels},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ValidateAndReencodeImage(tt.data, tt.maxBytes)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("ValidateAndReencodeImage() error = %v, want %v", err, tt.wantErr)
			}
		})
	}

	_, err := ValidateAndReencodeImage(testHEICHeader(), MaxBytes)
	if err == nil {
		t.Fatal("ValidateAndReencodeImage(HEIC) error = nil, want error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "HEIC") || !strings.Contains(msg, "JPEG") || !strings.Contains(msg, "PNG") {
		t.Fatalf("HEIC error message = %q, want clear JPEG/PNG guidance", msg)
	}
}

func TestSaveTempSharesValidationWithoutChangingOnDiskFlow(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir)
	source := testJPEGWithExif(t, testJPEGBytes(t, 32, 24), "GPSLatitude=55.7558")

	if _, err := ValidateAndReencodeImage(source, MaxBytes); err != nil {
		t.Fatalf("ValidateAndReencodeImage() error = %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read photo dir after in-memory helper: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("in-memory helper created photo dir entries: %v", entries)
	}

	tmpPath, err := store.SaveTemp(bytes.NewReader(source), MaxBytes)
	if err != nil {
		t.Fatalf("SaveTemp() error = %v", err)
	}
	if _, err := os.Stat(tmpPath); err != nil {
		t.Fatalf("SaveTemp() did not write temp file: %v", err)
	}
	raw, err := os.ReadFile(tmpPath)
	if err != nil {
		t.Fatalf("read temp file: %v", err)
	}
	if bytes.Contains(raw, []byte("GPSLatitude")) || bytes.Contains(raw, []byte("ExifCameraModel")) {
		t.Fatal("SaveTemp output still contains EXIF/GPS metadata")
	}
	if _, err := store.Finalize(tmpPath); err != nil {
		t.Fatalf("Finalize() error = %v", err)
	}
	entries, err = os.ReadDir(store.StagingDir())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read staging dir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("staging dir not empty after Finalize: %v", entries)
	}
}
