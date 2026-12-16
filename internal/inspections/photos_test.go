package inspections

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"kudabox/internal/containers"
	"kudabox/internal/db"
	"kudabox/internal/domain"
	"kudabox/internal/leases"
	"kudabox/internal/photos"
)

func makeJPEGBytes(t *testing.T, width, height int) []byte {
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

func makePNGBytes(t *testing.T, width, height int) []byte {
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

func withJPEGExif(t *testing.T, jpg []byte, payload string) []byte {
	t.Helper()
	if len(jpg) < 2 || jpg[0] != 0xFF || jpg[1] != 0xD8 {
		t.Fatalf("fixture is not a JPEG")
	}
	body := append([]byte("Exif\x00\x00"), []byte(payload)...)
	if len(body)+2 > 0xFFFF {
		t.Fatalf("Exif payload too large")
	}
	segment := []byte{0xFF, 0xE1, byte((len(body) + 2) >> 8), byte(len(body) + 2)}
	segment = append(segment, body...)
	out := make([]byte, 0, len(jpg)+len(segment))
	out = append(out, jpg[:2]...)
	out = append(out, segment...)
	out = append(out, jpg[2:]...)
	return out
}

func withPNGTextChunk(t *testing.T, pngData []byte, key, text string) []byte {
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

func pngHeaderOnly(width, height uint32) []byte {
	out := append([]byte{}, []byte("\x89PNG\r\n\x1a\n")...)
	var data [13]byte
	binary.BigEndian.PutUint32(data[0:4], width)
	binary.BigEndian.PutUint32(data[4:8], height)
	data[8] = 8 // bit depth
	data[9] = 2 // RGB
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

func heicHeaderBytes() []byte {
	return []byte{
		0, 0, 0, 24, 'f', 't', 'y', 'p',
		'h', 'e', 'i', 'c', 0, 0, 0, 0,
		'm', 'i', 'f', '1', 'h', 'e', 'i', 'c',
	}
}

func saveTempBytes(t *testing.T, store *photos.Store, data []byte) string {
	t.Helper()
	tmpPath, err := store.SaveTemp(bytes.NewReader(data), photos.MaxBytes)
	if err != nil {
		t.Fatalf("SaveTemp() error: %v", err)
	}
	return tmpPath
}

func stagingFileCount(t *testing.T, store *photos.Store) int {
	t.Helper()
	staging := store.StagingDir()
	entries, err := os.ReadDir(staging)
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatalf("read staging dir %s: %v", staging, err)
	}
	count := 0
	for _, entry := range entries {
		if !entry.IsDir() {
			count++
		}
	}
	return count
}

func TestPhotosSaveTempReencodesStripsMetadataAndRejectsUnsafeInputs(t *testing.T) {
	store := photos.NewStore(t.TempDir())

	t.Run("jpeg exif and gps stripped on re-encode", func(t *testing.T) {
		source := withJPEGExif(t, makeJPEGBytes(t, 64, 48), "GPSLatitude=55.7558;ExifCameraModel=Demo")
		if !bytes.Contains(source, []byte("GPSLatitude")) || !bytes.Contains(source, []byte("Exif")) {
			t.Fatal("fixture does not contain injected EXIF/GPS marker")
		}
		tmpPath := saveTempBytes(t, store, source)
		raw, err := os.ReadFile(tmpPath)
		if err != nil {
			t.Fatalf("read normalized temp: %v", err)
		}
		if bytes.Contains(raw, []byte("GPSLatitude")) || bytes.Contains(raw, []byte("Exif")) || bytes.Contains(raw, []byte("GPS")) {
			t.Fatalf("re-encoded JPEG still contains EXIF/GPS metadata: %q", raw[:min(len(raw), 64)])
		}
		cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("decode normalized JPEG config: %v", err)
		}
		if format != "jpeg" || cfg.Width != 64 || cfg.Height != 48 {
			t.Fatalf("normalized JPEG = format %s %dx%d, want jpeg 64x48", format, cfg.Width, cfg.Height)
		}
		finalPath, err := store.Finalize(tmpPath)
		if err != nil {
			t.Fatalf("Finalize() error: %v", err)
		}
		if finalPath == "" || filepath.IsAbs(finalPath) || strings.Contains(finalPath, "..") || !strings.HasSuffix(finalPath, ".jpg") {
			t.Fatalf("Finalize() stored path = %q, want safe relative .jpg", finalPath)
		}
		if _, err := os.Stat(tmpPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("temp file still exists after Finalize: %v", err)
		}
		resolved, err := store.Resolve(finalPath)
		if err != nil {
			t.Fatalf("Resolve(final) error: %v", err)
		}
		if info, err := os.Stat(resolved); err != nil || info.Size() == 0 {
			t.Fatalf("final photo missing or empty: info=%v err=%v", info, err)
		} else if info.Mode().Perm() != 0o600 {
			t.Errorf("final photo mode = %o, want 600", info.Mode().Perm())
		}
		if stagingFileCount(t, store) != 0 {
			t.Fatalf("staging dir not empty after Finalize")
		}
	})

	t.Run("png text metadata stripped on re-encode", func(t *testing.T) {
		source := withPNGTextChunk(t, makePNGBytes(t, 40, 30), "Comment", "GPS:demo-location")
		if !bytes.Contains(source, []byte("GPS:demo-location")) {
			t.Fatal("fixture does not contain injected PNG metadata")
		}
		tmpPath := saveTempBytes(t, store, source)
		raw, err := os.ReadFile(tmpPath)
		if err != nil {
			t.Fatalf("read normalized PNG: %v", err)
		}
		if bytes.Contains(raw, []byte("GPS:demo-location")) || bytes.Contains(raw, []byte("tEXt")) {
			t.Fatal("re-encoded PNG still contains text metadata")
		}
		cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("decode normalized PNG config: %v", err)
		}
		if format != "png" || cfg.Width != 40 || cfg.Height != 30 {
			t.Fatalf("normalized PNG = format %s %dx%d, want png 40x30", format, cfg.Width, cfg.Height)
		}
		finalPath, err := store.Finalize(tmpPath)
		if err != nil {
			t.Fatalf("Finalize() error: %v", err)
		}
		if !strings.HasSuffix(finalPath, ".png") {
			t.Fatalf("Finalize() stored path = %q, want .png", finalPath)
		}
	})

	t.Run("spoofed text under image mime rejected", func(t *testing.T) {
		_, err := store.SaveTemp(strings.NewReader("plain text pretending to be an image"), photos.MaxBytes)
		if !errors.Is(err, photos.ErrInvalidImage) {
			t.Fatalf("SaveTemp(text) error = %v, want ErrInvalidImage", err)
		}
		if stagingFileCount(t, store) != 0 {
			t.Fatal("spoofed upload left staging file")
		}
	})

	t.Run("heic rejected as unsupported with clear message", func(t *testing.T) {
		_, err := store.SaveTemp(bytes.NewReader(heicHeaderBytes()), photos.MaxBytes)
		if !errors.Is(err, photos.ErrUnsupportedImage) {
			t.Fatalf("SaveTemp(HEIC) error = %v, want ErrUnsupportedImage", err)
		}
		msg := err.Error()
		if !strings.Contains(msg, "HEIC") || !strings.Contains(msg, "JPEG") || !strings.Contains(msg, "PNG") {
			t.Fatalf("HEIC error message = %q, want clear Russian JPEG/PNG guidance", msg)
		}
		if stagingFileCount(t, store) != 0 {
			t.Fatal("HEIC rejection left staging file")
		}
	})

	t.Run("heif and avif brands rejected as unsupported", func(t *testing.T) {
		for _, brand := range []string{"heif", "avif"} {
			data := []byte{0, 0, 0, 20, 'f', 't', 'y', 'p'}
			data = append(data, []byte(brand)...)
			data = append(data, 0, 0, 0, 0)
			data = append(data, []byte(brand)...)
			_, err := store.SaveTemp(bytes.NewReader(data), photos.MaxBytes)
			if !errors.Is(err, photos.ErrUnsupportedImage) {
				t.Fatalf("SaveTemp(%s) error = %v, want ErrUnsupportedImage", brand, err)
			}
			if !strings.Contains(err.Error(), "JPEG") || !strings.Contains(err.Error(), "PNG") {
				t.Fatalf("SaveTemp(%s) error = %q, want clear JPEG/PNG guidance", brand, err)
			}
			if stagingFileCount(t, store) != 0 {
				t.Fatalf("%s rejection left staging file", brand)
			}
		}
	})

	t.Run("oversized bytes rejected", func(t *testing.T) {
		oversized := make([]byte, 11<<20)
		copy(oversized, makeJPEGBytes(t, 8, 8))
		_, err := store.SaveTemp(bytes.NewReader(oversized), photos.MaxBytes)
		if !errors.Is(err, photos.ErrImageTooLarge) {
			t.Fatalf("SaveTemp(11MB) error = %v, want ErrImageTooLarge", err)
		}
		if stagingFileCount(t, store) != 0 {
			t.Fatal("oversized rejection left staging file")
		}
	})

	t.Run("pixel bomb rejected before full decode", func(t *testing.T) {
		_, err := store.SaveTemp(bytes.NewReader(pngHeaderOnly(100000, 100000)), photos.MaxBytes)
		if !errors.Is(err, photos.ErrTooManyPixels) {
			t.Fatalf("SaveTemp(huge header) error = %v, want ErrTooManyPixels", err)
		}
		if stagingFileCount(t, store) != 0 {
			t.Fatal("pixel bomb rejection left staging file")
		}
	})
}

func TestPhotosFinalizeAndDeleteOrphansGraceAndReferences(t *testing.T) {
	dir := t.TempDir()
	store := photos.NewStore(dir)
	jpegBytes := makeJPEGBytes(t, 32, 24)

	referencedTmp := saveTempBytes(t, store, jpegBytes)
	referencedPath, err := store.Finalize(referencedTmp)
	if err != nil {
		t.Fatalf("Finalize(referenced): %v", err)
	}
	referencedAbs, err := store.Resolve(referencedPath)
	if err != nil {
		t.Fatalf("Resolve(referenced): %v", err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(referencedAbs, old, old); err != nil {
		t.Fatalf("age referenced file: %v", err)
	}

	oldOrphan := filepath.Join(dir, "orphan-old.jpg")
	if err := os.WriteFile(oldOrphan, []byte("old-orphan"), 0o600); err != nil {
		t.Fatalf("write old orphan: %v", err)
	}
	if err := os.Chtimes(oldOrphan, old, old); err != nil {
		t.Fatalf("age old orphan: %v", err)
	}
	youngOrphan := filepath.Join(dir, "orphan-young.jpg")
	if err := os.WriteFile(youngOrphan, []byte("young-orphan"), 0o600); err != nil {
		t.Fatalf("write young orphan: %v", err)
	}

	staleTmp := saveTempBytes(t, store, jpegBytes)
	if err := os.Chtimes(staleTmp, old, old); err != nil {
		t.Fatalf("age staging temp: %v", err)
	}

	var checkerErr error
	referenced := map[string]bool{referencedPath: true}
	store.SetReferenceChecker(func(storedPath string) (bool, error) {
		if checkerErr != nil {
			return false, checkerErr
		}
		return referenced[storedPath], nil
	})

	deleted, err := store.DeleteOrphans(time.Hour)
	if err != nil {
		t.Fatalf("DeleteOrphans() error: %v", err)
	}
	if deleted != 2 {
		t.Fatalf("DeleteOrphans() deleted = %d, want 2 (old orphan + stale staging)", deleted)
	}
	if _, err := os.Stat(referencedAbs); err != nil {
		t.Fatalf("referenced file was deleted: %v", err)
	}
	if _, err := os.Stat(oldOrphan); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old unreferenced orphan still exists: %v", err)
	}
	if _, err := os.Stat(youngOrphan); err != nil {
		t.Fatalf("young unreferenced orphan was deleted inside grace: %v", err)
	}
	if _, err := os.Stat(staleTmp); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale staging temp still exists: %v", err)
	}

	// A checker failure must never delete a candidate file.
	checkerErr = errors.New("db unavailable")
	oldOrphan2 := filepath.Join(dir, "orphan-old-2.jpg")
	if err := os.WriteFile(oldOrphan2, []byte("old-orphan-2"), 0o600); err != nil {
		t.Fatalf("write second old orphan: %v", err)
	}
	if err := os.Chtimes(oldOrphan2, old, old); err != nil {
		t.Fatalf("age second old orphan: %v", err)
	}
	if _, err := store.DeleteOrphans(time.Hour); err == nil {
		t.Fatal("DeleteOrphans(checker error) returned nil error, want error")
	}
	if _, err := os.Stat(oldOrphan2); err != nil {
		t.Fatalf("file was deleted despite reference checker error: %v", err)
	}

	// Finalize must reject paths outside the staging directory.
	outside := filepath.Join(dir, "outside.jpg")
	if err := os.WriteFile(outside, jpegBytes, 0o600); err != nil {
		t.Fatalf("write outside file: %v", err)
	}
	if _, err := store.Finalize(outside); err == nil {
		t.Fatal("Finalize(outside staging path) error = nil, want error")
	}
}

type inspectionEnv struct {
	pool          *pgxpool.Pool
	gateway       *containers.Gateway
	containerSt   *containers.Store
	leaseStore    *leases.Store
	photoStore    *photos.Store
	inspectionSt  *Store
	photoDir      string
	terminalID    int64
	leaseMgrID    int64
	northID       int64
	nextContainer int
}

func openInspectionTestEnv(t *testing.T) *inspectionEnv {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	pgContainer, err := postgres.Run(ctx,
		"postgres:16-alpine",
		postgres.WithDatabase("kudabox_test"),
		postgres.WithUsername("kudabox"),
		postgres.WithPassword("kudabox"),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).
				WithStartupTimeout(60*time.Second),
		),
	)
	if err != nil {
		t.Skipf("postgres testcontainer unavailable: %v", err)
	}
	t.Cleanup(func() {
		_ = pgContainer.Terminate(context.Background())
	})
	dsn, err := pgContainer.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("connection string: %v", err)
	}
	pool, err := db.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("db.Connect: %v", err)
	}
	t.Cleanup(pool.Close)
	if err := db.Migrate(pool); err != nil {
		t.Fatalf("db.Migrate: %v", err)
	}

	cStore := containers.NewStore(pool)
	gw := containers.NewGateway(pool, cStore)
	photoDir := t.TempDir()
	photoStore := photos.NewStore(photoDir)
	env := &inspectionEnv{
		pool:         pool,
		gateway:      gw,
		containerSt:  cStore,
		leaseStore:   leases.NewStore(pool, gw, cStore, leases.DefaultTerms()),
		photoStore:   photoStore,
		inspectionSt: NewStore(pool, gw, cStore, photoStore),
		photoDir:     photoDir,
	}
	if err := pool.QueryRow(ctx, `SELECT id FROM users WHERE username = 'terminal'`).Scan(&env.terminalID); err != nil {
		t.Fatalf("lookup terminal user: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT id FROM users WHERE username = 'lease_mgr'`).Scan(&env.leaseMgrID); err != nil {
		t.Fatalf("lookup lease_mgr user: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT id FROM facilities WHERE name_normalized = 'terminal-severny'`).Scan(&env.northID); err != nil {
		t.Fatalf("lookup north facility: %v", err)
	}
	return env
}

func (e *inspectionEnv) createReturnedContainer(t *testing.T, number string, issueDay, returnDay int) (int64, int64) {
	t.Helper()
	issued := time.Date(2026, 12, issueDay, 9, 0, 0, 0, time.UTC)
	returned := time.Date(2026, 12, returnDay, 15, 0, 0, 0, time.UTC)
	return e.createReturnedContainerDates(t, number, issued, returned)
}

func (e *inspectionEnv) createReturnedContainerDates(t *testing.T, number string, issued, returned time.Time) (int64, int64) {
	t.Helper()
	ctx := context.Background()
	var containerID int64
	if err := e.pool.QueryRow(ctx, `
		INSERT INTO containers (container_number, size_type_code) VALUES ($1, '42G1') RETURNING id`, number).Scan(&containerID); err != nil {
		t.Fatalf("insert container %s: %v", number, err)
	}
	leaseID, err := e.leaseStore.Issue(ctx, containerID, "ООО Тестовый арендатор", issued, 0, 120000, e.leaseMgrID)
	if err != nil {
		t.Fatalf("Issue(%s): %v", number, err)
	}
	res, err := e.leaseStore.Return(ctx, leaseID, returned, e.northID, "empty", e.terminalID)
	if err != nil {
		t.Fatalf("Return(%s): %v", number, err)
	}
	return containerID, res.ReturnEventID
}

func countTableRows(t *testing.T, pool *pgxpool.Pool, table string) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM "+table).Scan(&count); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return count
}

func TestCreateSurveyCommitsSurveyPhotoEventProjectionAndReplays(t *testing.T) {
	env := openInspectionTestEnv(t)
	ctx := context.Background()
	containerID, returnEventID := env.createReturnedContainer(t, "CSQU3054383", 3, 10)
	jpegFixture := makeJPEGBytes(t, 64, 48)

	tmp1 := saveTempBytes(t, env.photoStore, jpegFixture)
	surveyID, err := env.inspectionSt.CreateSurvey(ctx, containerID, returnEventID, "damage", "SCF-10", "CEDEX-42", "Вмятина на двери", env.terminalID, "op-survey-1", tmp1)
	if err != nil {
		t.Fatalf("CreateSurvey() error: %v", err)
	}
	if surveyID <= 0 {
		t.Fatalf("CreateSurvey() surveyID = %d, want positive", surveyID)
	}
	if stagingFileCount(t, env.photoStore) != 0 {
		t.Fatal("staging temp not cleaned after successful survey")
	}

	survey, err := env.inspectionSt.GetSurvey(ctx, surveyID)
	if err != nil {
		t.Fatalf("GetSurvey() error: %v", err)
	}
	if survey.ContainerID != containerID || survey.ReturnEventID != returnEventID ||
		survey.Verdict != "damage" || survey.DamageType != "SCF-10" || survey.CedexCode != "CEDEX-42" ||
		survey.Description != "Вмятина на двери" || survey.AuthorID != env.terminalID {
		t.Fatalf("survey row = %+v", survey)
	}
	if survey.Mime != "image/jpeg" || survey.SizeBytes <= 0 || survey.OperationID != "op-survey-1" || len(survey.PayloadHash) != 64 {
		t.Fatalf("photo row fields = mime %q size %d op %q hash %q", survey.Mime, survey.SizeBytes, survey.OperationID, survey.PayloadHash)
	}
	finalAbs, err := env.photoStore.Resolve(survey.StoredPath)
	if err != nil {
		t.Fatalf("Resolve(stored_path): %v", err)
	}
	info, err := os.Stat(finalAbs)
	if err != nil {
		t.Fatalf("stored photo missing after survey: %v", err)
	}
	if info.Size() != survey.SizeBytes {
		t.Fatalf("stored file size = %d, survey size_bytes = %d", info.Size(), survey.SizeBytes)
	}
	if _, err := os.ReadFile(finalAbs); err != nil {
		t.Fatalf("read stored photo: %v", err)
	}

	var (
		techCondition string
		techEventID   int64
		version       int64
	)
	if err := env.pool.QueryRow(ctx, `
		SELECT tech_condition, tech_event_id, version FROM container_state WHERE container_id = $1`, containerID).
		Scan(&techCondition, &techEventID, &version); err != nil {
		t.Fatalf("load projection: %v", err)
	}
	if techCondition != "damaged" || techEventID <= 0 || version <= 0 {
		t.Fatalf("projection = tech %q event %d version %d, want damaged with event", techCondition, techEventID, version)
	}
	var eventType, planned, payloadText string
	var eventAuthorID int64
	if err := env.pool.QueryRow(ctx, `
		SELECT event_type, planned_or_actual, author_id, payload::text
		FROM container_events WHERE id = $1`, techEventID).Scan(&eventType, &planned, &eventAuthorID, &payloadText); err != nil {
		t.Fatalf("load survey event: %v", err)
	}
	if eventType != "SURVEY_COMPLETED" || planned != "actual" || eventAuthorID != env.terminalID {
		t.Fatalf("survey event = %s/%s author %d", eventType, planned, eventAuthorID)
	}
	var payloadMap map[string]any
	if err := json.Unmarshal([]byte(payloadText), &payloadMap); err != nil {
		t.Fatalf("decode survey event payload %s: %v", payloadText, err)
	}
	if int64(payloadMap["survey_id"].(float64)) != surveyID || payloadMap["verdict"] != "damage" {
		t.Fatalf("survey event payload = %s, want survey_id %d and verdict damage", payloadText, surveyID)
	}
	mismatch, err := env.containerSt.RebuildAndCompare(ctx, containerID)
	if err != nil {
		t.Fatalf("RebuildAndCompare() error: %v", err)
	}
	if mismatch {
		t.Fatal("projection mismatch after survey")
	}

	surveysBefore := countTableRows(t, env.pool, "surveys")
	photosBefore := countTableRows(t, env.pool, "photos")
	eventsBefore := countTableRows(t, env.pool, "container_events")

	// Exact replay after state change returns the existing survey and cleans the new temp.
	tmpreplay := saveTempBytes(t, env.photoStore, jpegFixture)
	replayID, err := env.inspectionSt.CreateSurvey(ctx, containerID, returnEventID, "damage", "SCF-10", "CEDEX-42", "Вмятина на двери", env.terminalID, "op-survey-1", tmpreplay)
	if err != nil {
		t.Fatalf("CreateSurvey(replay) error: %v", err)
	}
	if replayID != surveyID {
		t.Fatalf("replay surveyID = %d, want %d", replayID, surveyID)
	}
	if got := countTableRows(t, env.pool, "surveys"); got != surveysBefore {
		t.Fatalf("surveys after replay = %d, want %d", got, surveysBefore)
	}
	if got := countTableRows(t, env.pool, "photos"); got != photosBefore {
		t.Fatalf("photos after replay = %d, want %d", got, photosBefore)
	}
	if got := countTableRows(t, env.pool, "container_events"); got != eventsBefore {
		t.Fatalf("events after replay = %d, want %d", got, eventsBefore)
	}
	if stagingFileCount(t, env.photoStore) != 0 {
		t.Fatal("replay did not clean temporary upload")
	}

	// Same operation_id with changed data is a conflict.
	tmpChanged := saveTempBytes(t, env.photoStore, jpegFixture)
	if _, err := env.inspectionSt.CreateSurvey(ctx, containerID, returnEventID, "damage", "SCF-10", "CEDEX-42", "Другое описание", env.terminalID, "op-survey-1", tmpChanged); !errors.Is(err, ErrOperationConflict) {
		t.Fatalf("CreateSurvey(changed payload) error = %v, want ErrOperationConflict", err)
	}
	if stagingFileCount(t, env.photoStore) != 0 {
		t.Fatal("changed payload conflict did not clean temporary upload")
	}
	if got := countTableRows(t, env.pool, "surveys"); got != surveysBefore {
		t.Fatalf("surveys after changed payload = %d, want %d", got, surveysBefore)
	}

	// Authorization check runs before replay and can deny an exact replay.
	tmpForbidden := saveTempBytes(t, env.photoStore, jpegFixture)
	forbidden := errors.New("forbidden replay")
	_, err = env.inspectionSt.CreateSurveyWithOptions(ctx, containerID, returnEventID, "damage", "SCF-10", "CEDEX-42", "Вмятина на двери", env.terminalID, "op-survey-1", tmpForbidden, SurveyOptions{
		BeforeWrite: func(context.Context, *containers.Tx, containers.Container) error {
			return forbidden
		},
	})
	if !errors.Is(err, forbidden) {
		t.Fatalf("CreateSurvey(forbidden replay) error = %v, want forbidden", err)
	}
	if stagingFileCount(t, env.photoStore) != 0 {
		t.Fatal("forbidden replay did not clean temporary upload")
	}
	if replayID, err := env.inspectionSt.CreateSurvey(ctx, containerID, returnEventID, "damage", "SCF-10", "CEDEX-42", "Вмятина на двери", env.terminalID, "op-survey-1", saveTempBytes(t, env.photoStore, jpegFixture)); err != nil || replayID != surveyID {
		t.Fatalf("authorized replay after denied attempt = (%d, %v), want (%d, nil)", replayID, err, surveyID)
	}

	// A new survey after the state has changed is rejected without creating rows.
	tmpStale := saveTempBytes(t, env.photoStore, jpegFixture)
	if _, err := env.inspectionSt.CreateSurvey(ctx, containerID, returnEventID, "wear", "", "", "Ещё осмотр", env.terminalID, "op-survey-stale", tmpStale); !errors.Is(err, ErrSurveyConflict) {
		t.Fatalf("CreateSurvey(stale state) error = %v, want ErrSurveyConflict", err)
	}
	if got := countTableRows(t, env.pool, "surveys"); got != surveysBefore {
		t.Fatalf("surveys after stale state = %d, want %d", got, surveysBefore)
	}
	if stagingFileCount(t, env.photoStore) != 0 {
		t.Fatal("stale state rejection did not clean temporary upload")
	}
}

func TestCreateSurveyVerdictMapping(t *testing.T) {
	env := openInspectionTestEnv(t)
	ctx := context.Background()
	jpegFixture := makeJPEGBytes(t, 24, 24)
	cases := []struct {
		number        string
		issueDay      int
		returnDay     int
		verdict       string
		wantCondition string
	}{
		{"CSQU3054383", 1, 2, "wear", "ok"},
		{"CSQU3050080", 3, 4, "damage", "damaged"},
		{"TGHU1234567", 5, 6, "bad_repair", "damaged"},
	}
	for i, tc := range cases {
		t.Run(tc.verdict, func(t *testing.T) {
			containerID, returnEventID := env.createReturnedContainer(t, tc.number, tc.issueDay, tc.returnDay)
			tmp := saveTempBytes(t, env.photoStore, jpegFixture)
			surveyID, err := env.inspectionSt.CreateSurvey(ctx, containerID, returnEventID, tc.verdict, "", "", "Осмотр", env.terminalID, fmt.Sprintf("op-verdict-%d", i), tmp)
			if err != nil {
				t.Fatalf("CreateSurvey(%s) error: %v", tc.verdict, err)
			}
			var condition string
			if err := env.pool.QueryRow(ctx, `SELECT tech_condition FROM container_state WHERE container_id = $1`, containerID).Scan(&condition); err != nil {
				t.Fatalf("load tech condition: %v", err)
			}
			if condition != tc.wantCondition {
				t.Fatalf("verdict %s tech_condition = %q, want %q (survey %d)", tc.verdict, condition, tc.wantCondition, surveyID)
			}
		})
	}
}

func TestCreateSurveyRejectsInvalidInputsForeignWrongAndEarlierReturnEvents(t *testing.T) {
	env := openInspectionTestEnv(t)
	ctx := context.Background()
	containerID, returnEventID := env.createReturnedContainer(t, "CSQU3054383", 3, 10)
	otherContainerID, otherReturnEventID := env.createReturnedContainer(t, "CSQU3050080", 1, 2)
	_ = otherContainerID
	jpegFixture := makeJPEGBytes(t, 32, 32)

	counts := func() (int, int, int) {
		return countTableRows(t, env.pool, "surveys"), countTableRows(t, env.pool, "photos"), countTableRows(t, env.pool, "container_events")
	}
	s0, p0, e0 := counts()

	tmpInvalid := saveTempBytes(t, env.photoStore, jpegFixture)
	if _, err := env.inspectionSt.CreateSurvey(ctx, containerID, returnEventID, "broken", "", "", "bad verdict", env.terminalID, "op-invalid-verdict", tmpInvalid); !errors.Is(err, ErrInvalid) {
		t.Fatalf("CreateSurvey(invalid verdict) error = %v, want ErrInvalid", err)
	}
	if stagingFileCount(t, env.photoStore) != 0 {
		t.Fatal("invalid verdict did not clean temp")
	}

	tmpForeign := saveTempBytes(t, env.photoStore, jpegFixture)
	if _, err := env.inspectionSt.CreateSurvey(ctx, containerID, otherReturnEventID, "wear", "", "", "foreign event", env.terminalID, "op-foreign", tmpForeign); !errors.Is(err, ErrSurveyConflict) {
		t.Fatalf("CreateSurvey(foreign return event) error = %v, want ErrSurveyConflict", err)
	}
	if stagingFileCount(t, env.photoStore) != 0 {
		t.Fatal("foreign event conflict did not clean temp")
	}

	// Find an existing non-LEASE_RETURNED event for this container and point
	// the projection at it to exercise the confirmed event type check.
	var wrongEventID int64
	if err := env.pool.QueryRow(ctx, `
		SELECT id FROM container_events
		WHERE container_id = $1 AND event_type <> 'LEASE_RETURNED'
		ORDER BY id LIMIT 1`, containerID).Scan(&wrongEventID); err != nil {
		t.Fatalf("load wrong-type event: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE container_state SET tech_condition = 'awaiting_survey', tech_event_id = $1 WHERE container_id = $2`, wrongEventID, containerID); err != nil {
		t.Fatalf("corrupt projection for wrong event test: %v", err)
	}
	tmpWrongType := saveTempBytes(t, env.photoStore, jpegFixture)
	if _, err := env.inspectionSt.CreateSurvey(ctx, containerID, wrongEventID, "wear", "", "", "wrong event type", env.terminalID, "op-wrong-type", tmpWrongType); !errors.Is(err, ErrSurveyConflict) {
		t.Fatalf("CreateSurvey(wrong event type) error = %v, want ErrSurveyConflict", err)
	}
	if stagingFileCount(t, env.photoStore) != 0 {
		t.Fatal("wrong event type conflict did not clean temp")
	}
	// Restore the projection to the confirmed return event.
	if _, err := env.pool.Exec(ctx, `UPDATE container_state SET tech_condition = 'awaiting_survey', tech_event_id = $1 WHERE container_id = $2`, returnEventID, containerID); err != nil {
		t.Fatalf("restore projection: %v", err)
	}

	tmpMissingEvent := saveTempBytes(t, env.photoStore, jpegFixture)
	if _, err := env.inspectionSt.CreateSurvey(ctx, containerID, 99999999, "wear", "", "", "missing event", env.terminalID, "op-missing-event", tmpMissingEvent); !errors.Is(err, ErrSurveyConflict) {
		t.Fatalf("CreateSurvey(missing event) error = %v, want ErrSurveyConflict", err)
	}

	if s, p, e := counts(); s != s0 || p != p0 || e != e0 {
		t.Fatalf("failed attempts created rows: surveys/photos/events = %d/%d/%d, want %d/%d/%d", s, p, e, s0, p0, e0)
	}
	if stagingFileCount(t, env.photoStore) != 0 {
		t.Fatal("failed attempts left staging temp file")
	}

	// Two confirmed returns: the projection points at the newer confirmed
	// LEASE_RETURNED; a request referencing the earlier confirmed return must be rejected.
	var secondReturn int64
	if err := env.pool.QueryRow(ctx, `
		INSERT INTO container_events (
			container_id, append_seq, event_type, planned_or_actual, fact_date,
			date_only, author_id, source, source_ref, external_id, reason, payload, payload_hash
		)
		SELECT $1,
		       COALESCE(MAX(append_seq), 0) + 1,
		       'LEASE_RETURNED', 'actual', $2,
		       FALSE, $3, 'form', 'seed-second-return', 'seed-second-return',
		       'Повторный подтверждённый возврат', $4::jsonb, $5
		FROM container_events
		WHERE container_id = $1
		RETURNING id`,
		containerID, time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC), env.terminalID,
		fmt.Sprintf(`{"lease_id":999,"facility_id":%d,"load_status":"empty"}`, env.northID),
		strings.Repeat("e", 64)).Scan(&secondReturn); err != nil {
		t.Fatalf("insert second confirmed return event: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `
		UPDATE container_state
		SET tech_condition = 'awaiting_survey', tech_event_id = $1, version = version + 1
		WHERE container_id = $2`, secondReturn, containerID); err != nil {
		t.Fatalf("point projection at second confirmed return: %v", err)
	}
	s1, p1, e1 := counts()
	tmpOld := saveTempBytes(t, env.photoStore, jpegFixture)
	if _, err := env.inspectionSt.CreateSurvey(ctx, containerID, returnEventID, "damage", "", "", "Старый возврат", env.terminalID, "op-old-return", tmpOld); !errors.Is(err, ErrSurveyConflict) {
		t.Fatalf("CreateSurvey(old return event) error = %v, want ErrSurveyConflict", err)
	}
	if s, p, e := counts(); s != s1 || p != p1 || e != e1 {
		t.Fatalf("old return attempt created rows: %d/%d/%d, want %d/%d/%d", s, p, e, s1, p1, e1)
	}
	tmpNew := saveTempBytes(t, env.photoStore, jpegFixture)
	if _, err := env.inspectionSt.CreateSurvey(ctx, containerID, secondReturn, "damage", "", "", "Новый возврат", env.terminalID, "op-new-return", tmpNew); err != nil {
		t.Fatalf("CreateSurvey(current return event) error: %v", err)
	}
	_ = otherContainerID
}

func TestCreateSurveySameDayAndFutureReturnDatesSucceedWithoutReviewOrOrphan(t *testing.T) {
	env := openInspectionTestEnv(t)
	ctx := context.Background()
	loc, err := time.LoadLocation(domain.DefaultOperatorTimezone)
	if err != nil {
		t.Fatalf("load operator timezone: %v", err)
	}
	nowLocal := time.Now().In(loc)
	today := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, time.UTC)
	jpegFixture := makeJPEGBytes(t, 36, 28)

	cases := []struct {
		name          string
		number        string
		issueDate     time.Time
		returnDate    time.Time
		verdict       string
		wantCondition string
	}{
		{
			name:          "date-only return today Europe/Kaliningrad -> survey today",
			number:        "CSQU3054383",
			issueDate:     today.AddDate(0, 0, -1),
			returnDate:    today,
			verdict:       "damage",
			wantCondition: "damaged",
		},
		{
			name:          "future date-only return -> survey today uses actual command time",
			number:        "CSQU3050080",
			issueDate:     today.AddDate(0, 0, -1),
			returnDate:    today.AddDate(0, 0, 3),
			verdict:       "wear",
			wantCondition: "ok",
		},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			containerID, returnEventID := env.createReturnedContainerDates(t, tc.number, tc.issueDate, tc.returnDate)
			tmpPath := saveTempBytes(t, env.photoStore, jpegFixture)
			before := time.Now().UTC()
			surveyID, err := env.inspectionSt.CreateSurvey(ctx, containerID, returnEventID, tc.verdict, "", "", "Осмотр в день возврата", env.terminalID, fmt.Sprintf("op-relative-date-%d", i), tmpPath)
			after := time.Now().UTC()
			if err != nil {
				t.Fatalf("CreateSurvey(%s) error: %v", tc.name, err)
			}
			if surveyID <= 0 {
				t.Fatalf("CreateSurvey(%s) surveyID = %d, want positive", tc.name, surveyID)
			}
			var pendingReviews int
			if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM event_reviews WHERE container_id = $1 AND status = 'pending'`, containerID).Scan(&pendingReviews); err != nil {
				t.Fatalf("count pending reviews: %v", err)
			}
			if pendingReviews != 0 {
				t.Fatalf("pending reviews after survey = %d, want 0", pendingReviews)
			}
			var (
				techCondition string
				techEventID   int64
				eventType     string
				dateOnly      bool
				factDate      time.Time
			)
			if err := env.pool.QueryRow(ctx, `
				SELECT tech_condition, tech_event_id FROM container_state WHERE container_id = $1`, containerID).
				Scan(&techCondition, &techEventID); err != nil {
				t.Fatalf("load projection: %v", err)
			}
			if techCondition != tc.wantCondition || techEventID <= 0 {
				t.Fatalf("projection after survey = %q/%d, want %q with event", techCondition, techEventID, tc.wantCondition)
			}
			if err := env.pool.QueryRow(ctx, `
				SELECT event_type, date_only, fact_date FROM container_events WHERE id = $1`, techEventID).
				Scan(&eventType, &dateOnly, &factDate); err != nil {
				t.Fatalf("load survey event: %v", err)
			}
			if eventType != "SURVEY_COMPLETED" || dateOnly {
				t.Fatalf("survey event = type %q date_only %v, want SURVEY_COMPLETED datetime", eventType, dateOnly)
			}
			if factDate.Before(before.Add(-2*time.Second)) || factDate.After(after.Add(2*time.Second)) {
				t.Fatalf("survey event fact_date = %v, want actual current time in [%v, %v]", factDate, before, after)
			}
			if stagingFileCount(t, env.photoStore) != 0 {
				t.Fatal("survey left staging temp file")
			}
			var storedPath string
			if err := env.pool.QueryRow(ctx, `SELECT stored_path FROM photos WHERE survey_id = $1`, surveyID).Scan(&storedPath); err != nil {
				t.Fatalf("load survey photo path: %v", err)
			}
			if _, err := os.Stat(filepath.Join(env.photoDir, storedPath)); err != nil {
				t.Fatalf("survey photo missing: %v", err)
			}
			// No unreferenced finalized orphan may remain after a successful transaction.
			referenced := map[string]bool{}
			rows, err := env.pool.Query(ctx, `SELECT stored_path FROM photos`)
			if err != nil {
				t.Fatalf("list referenced photos: %v", err)
			}
			for rows.Next() {
				var p string
				if err := rows.Scan(&p); err != nil {
					rows.Close()
					t.Fatalf("scan referenced photo: %v", err)
				}
				referenced[p] = true
			}
			rows.Close()
			entries, err := os.ReadDir(env.photoDir)
			if err != nil {
				t.Fatalf("read photo dir: %v", err)
			}
			for _, entry := range entries {
				if entry.IsDir() {
					continue
				}
				if !referenced[entry.Name()] {
					t.Fatalf("unreferenced orphan file %q remained after successful survey", entry.Name())
				}
			}
		})
	}
}

func TestCreateSurveyPhotoBoundaryDBFailureAndOrphanCleanup(t *testing.T) {
	env := openInspectionTestEnv(t)
	ctx := context.Background()
	containerID, returnEventID := env.createReturnedContainer(t, "CSQU3054383", 3, 10)
	jpegFixture := makeJPEGBytes(t, 40, 30)

	// Finalize/rename failure: a temp path outside staging is rejected before DB rows.
	outside := filepath.Join(env.photoDir, "outside-tmp.jpg")
	if err := os.WriteFile(outside, jpegFixture, 0o600); err != nil {
		t.Fatalf("write outside temp: %v", err)
	}
	before := countTableRows(t, env.pool, "surveys")
	if _, err := env.inspectionSt.CreateSurvey(ctx, containerID, returnEventID, "wear", "", "", "rename failure", env.terminalID, "op-rename-fail", outside); err == nil {
		t.Fatal("CreateSurvey(outside temp) error = nil, want rename validation error")
	}
	if got := countTableRows(t, env.pool, "surveys"); got != before {
		t.Fatalf("surveys after rename failure = %d, want %d", got, before)
	}

	if err := os.Remove(outside); err != nil {
		t.Fatalf("remove outside temp fixture: %v", err)
	}

	// DB failure after finalize rolls the command back and cleans the finalized
	// file; no partial rows or orphan remain.
	if _, err := env.pool.Exec(ctx, `
		CREATE FUNCTION test_fail_photo_insert() RETURNS trigger AS $$
		BEGIN
			RAISE EXCEPTION 'forced photo insert failure' USING ERRCODE = 'P0001';
		END;
		$$ LANGUAGE plpgsql`); err != nil {
		t.Fatalf("create failure function: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `CREATE TRIGGER test_fail_photo_insert BEFORE INSERT ON photos FOR EACH ROW EXECUTE FUNCTION test_fail_photo_insert()`); err != nil {
		t.Fatalf("create failure trigger: %v", err)
	}
	tmpFail := saveTempBytes(t, env.photoStore, jpegFixture)
	surveysBefore := countTableRows(t, env.pool, "surveys")
	photosBefore := countTableRows(t, env.pool, "photos")
	eventsBefore := countTableRows(t, env.pool, "container_events")
	if _, err := env.inspectionSt.CreateSurvey(ctx, containerID, returnEventID, "wear", "", "", "db failure", env.terminalID, "op-db-fail", tmpFail); err == nil {
		t.Fatal("CreateSurvey(with failing photos trigger) error = nil, want error")
	}
	if got := countTableRows(t, env.pool, "surveys"); got != surveysBefore {
		t.Fatalf("surveys after DB failure = %d, want %d", got, surveysBefore)
	}
	if got := countTableRows(t, env.pool, "photos"); got != photosBefore {
		t.Fatalf("photos after DB failure = %d, want %d", got, photosBefore)
	}
	if got := countTableRows(t, env.pool, "container_events"); got != eventsBefore {
		t.Fatalf("events after DB failure = %d, want %d", got, eventsBefore)
	}
	if stagingFileCount(t, env.photoStore) != 0 {
		t.Fatal("DB failure left staging temp")
	}
	var projectedEventID int64
	var projectedCondition string
	if err := env.pool.QueryRow(ctx, `SELECT tech_condition, tech_event_id FROM container_state WHERE container_id = $1`, containerID).Scan(&projectedCondition, &projectedEventID); err != nil {
		t.Fatalf("load projection after DB failure: %v", err)
	}
	if projectedCondition != "awaiting_survey" || projectedEventID != returnEventID {
		t.Fatalf("projection after DB failure = %s/or %d, want awaiting_survey/%d", projectedCondition, projectedEventID, returnEventID)
	}
	entries, err := os.ReadDir(env.photoDir)
	if err != nil {
		t.Fatalf("read photo dir: %v", err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			t.Fatalf("finalized file %q remained after rolled-back command", entry.Name())
		}
	}
	if _, err := env.pool.Exec(ctx, `DROP TRIGGER test_fail_photo_insert ON photos`); err != nil {
		t.Fatalf("drop failure trigger: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `DROP FUNCTION test_fail_photo_insert()`); err != nil {
		t.Fatalf("drop failure function: %v", err)
	}

	// Complete a real survey so there is a referenced file protected from cleanup.
	tmpOK := saveTempBytes(t, env.photoStore, jpegFixture)
	surveyID, err := env.inspectionSt.CreateSurvey(ctx, containerID, returnEventID, "wear", "", "", "ok survey", env.terminalID, "op-ok", tmpOK)
	if err != nil {
		t.Fatalf("CreateSurvey(ok): %v", err)
	}
	status, err := env.inspectionSt.GetSurvey(ctx, surveyID)
	if err != nil {
		t.Fatalf("GetSurvey(ok): %v", err)
	}
	referencedAbs, err := env.photoStore.Resolve(status.StoredPath)
	if err != nil {
		t.Fatalf("Resolve(referenced): %v", err)
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(referencedAbs, old, old); err != nil {
		t.Fatalf("age referenced file: %v", err)
	}

	// Grace cleanup still protects referenced and young files, and removes old orphans.
	oldOrphan := filepath.Join(env.photoDir, "manual-old-orphan.jpg")
	if err := os.WriteFile(oldOrphan, jpegFixture, 0o600); err != nil {
		t.Fatalf("write old orphan: %v", err)
	}
	if err := os.Chtimes(oldOrphan, old, old); err != nil {
		t.Fatalf("age old orphan: %v", err)
	}
	youngOrphan := filepath.Join(env.photoDir, "manual-young-orphan.jpg")
	if err := os.WriteFile(youngOrphan, jpegFixture, 0o600); err != nil {
		t.Fatalf("write young orphan: %v", err)
	}
	if _, err := env.inspectionSt.DeleteOrphans(time.Hour); err != nil {
		t.Fatalf("DeleteOrphans(grace) error: %v", err)
	}
	if _, err := os.Stat(youngOrphan); err != nil {
		t.Fatalf("young orphan was deleted inside grace: %v", err)
	}
	if _, err := os.Stat(oldOrphan); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old orphan still exists after cleanup: %v", err)
	}
	if _, err := os.Stat(referencedAbs); err != nil {
		t.Fatalf("referenced file was deleted: %v", err)
	}

	// One photo per survey is enforced by DB uniqueness.
	if _, err := env.pool.Exec(ctx, `
		INSERT INTO photos (survey_id, stored_path, mime, size_bytes, operation_id, payload_hash)
		VALUES ($1, 'another-file.jpg', 'image/jpeg', 10, 'op-second-photo', $2)`,
		surveyID, strings.Repeat("c", 64)); err == nil {
		t.Fatal("second photo for the same survey was inserted, want unique constraint error")
	}
}
