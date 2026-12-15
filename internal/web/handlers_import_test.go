package web

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/xuri/excelize/v2"

	"kudabox/internal/imports"
)

type countingReadCloser struct {
	reader *strings.Reader
	reads  int
}

func (c *countingReadCloser) Read(p []byte) (int, error) {
	c.reads++
	return c.reader.Read(p)
}

func (c *countingReadCloser) Close() error {
	return nil
}

func TestRegistryImportHandlerRequiresDispatcher(t *testing.T) {
	newHandler := func(t *testing.T, id int64, role string) *RegistryImportHandler {
		t.Helper()
		handler, err := NewRegistryImportHandler(imports.NewRegistryImporter(nil), func(*http.Request) (int64, string, error) {
			return id, role, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return handler
	}

	dispatcher := newHandler(t, 1, "dispatcher")
	res := httptest.NewRecorder()
	dispatcher.Handler().ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/imports/registry", nil))
	if res.Code != http.StatusOK {
		t.Fatalf("GET dispatcher status = %d, want 200", res.Code)
	}
	dispatcherBody := res.Body.String()
	if !strings.Contains(dispatcherBody, "<form") || !strings.Contains(dispatcherBody, `action="/imports/registry/preview"`) {
		t.Fatalf("GET dispatcher body does not contain upload form")
	}

	leaseManager := newHandler(t, 2, "lease_manager")
	res = httptest.NewRecorder()
	leaseManager.Handler().ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/imports/registry", nil))
	if res.Code != http.StatusForbidden {
		t.Fatalf("GET lease_manager status = %d, want 403", res.Code)
	}
	if strings.Contains(res.Body.String(), "<form") || strings.Contains(res.Body.String(), `action="/imports/registry/preview"`) {
		t.Fatalf("GET lease_manager 403 body must not render upload form: %s", res.Body.String())
	}

	body := &countingReadCloser{reader: strings.NewReader("multipart-body-must-not-be-read")}
	req := httptest.NewRequest(http.MethodPost, "/imports/registry/preview", nil)
	req.Body = body
	req.Header.Set("Content-Type", "multipart/form-data; boundary=unused")
	res = httptest.NewRecorder()
	leaseManager.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusForbidden {
		t.Fatalf("POST preview lease_manager status = %d, want 403", res.Code)
	}
	if body.reads != 0 {
		t.Fatalf("POST preview lease_manager read body %d times, want 0", body.reads)
	}

	confirmBody := &countingReadCloser{reader: strings.NewReader("batch_id=1&row_id=1")}
	req = httptest.NewRequest(http.MethodPost, "/imports/registry/confirm", nil)
	req.Body = confirmBody
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res = httptest.NewRecorder()
	leaseManager.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusForbidden {
		t.Fatalf("POST confirm lease_manager status = %d, want 403", res.Code)
	}
	if confirmBody.reads != 0 {
		t.Fatalf("POST confirm lease_manager read body %d times, want 0", confirmBody.reads)
	}

	unauthenticated := newHandler(t, 0, "dispatcher")
	authBody := &countingReadCloser{reader: strings.NewReader("must-not-read")}
	req = httptest.NewRequest(http.MethodPost, "/imports/registry/preview", nil)
	req.Body = authBody
	res = httptest.NewRecorder()
	unauthenticated.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusUnauthorized {
		t.Fatalf("POST preview unauthenticated status = %d, want 401", res.Code)
	}
	if authBody.reads != 0 {
		t.Fatalf("POST preview unauthenticated read body %d times, want 0", authBody.reads)
	}
}

func registryHandlerWorkbook(t *testing.T) []byte {
	t.Helper()
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()
	const sheet = "БПК Репозиция"
	if err := f.SetSheetName("Sheet1", sheet); err != nil {
		t.Fatalf("rename sheet: %v", err)
	}
	for cell, value := range map[string]string{
		"A1": "№",
		"B1": "Тип",
		"C1": "Номер контейнера",
		"B2": "20'DC",
		"C2": "CSQU3054383",
	} {
		if err := f.SetCellValue(sheet, cell, value); err != nil {
			t.Fatalf("set %s: %v", cell, err)
		}
	}
	buf, err := f.WriteToBuffer()
	if err != nil {
		t.Fatalf("write workbook: %v", err)
	}
	return buf.Bytes()
}

func registryMultipartPreviewRequest(t *testing.T, data []byte) *http.Request {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", "registry.xlsx")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/imports/registry/preview", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	return req
}

// testMigrationAdvisoryLock совпадает с блокировкой в internal/imports тестах:
// пакеты запускаются параллельно на одной одноразовой БД, а CREATE EXTENSION
// btree_gist нельзя выполнять одновременно или повторно без IF NOT EXISTS.
const testMigrationAdvisoryLock int64 = 7740202501

func registryHandlerTestPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("KUDABOX_TEST_DSN")
	if dsn == "" {
		t.Skip("set KUDABOX_TEST_DSN to run against disposable PostgreSQL")
	}
	ctx := context.Background()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid KUDABOX_TEST_DSN")
	}
	// Do not share the public schema reset by the importer package tests,
	// but keep public in search_path for extensions already installed there.
	schema := fmt.Sprintf("test_web_registry_%d", time.Now().UnixNano())
	cfg.ConnConfig.RuntimeParams["search_path"] = schema + ", public"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("could not initialize registry test database pool")
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(ctx); err != nil {
		t.Fatal("could not connect to registry test database")
	}
	lockConn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal("could not acquire registry test migration connection")
	}
	if _, err := lockConn.Exec(ctx, "SELECT pg_advisory_lock($1)", testMigrationAdvisoryLock); err != nil {
		lockConn.Release()
		t.Fatalf("lock registry test migrations: %v", err)
	}
	schemaCreated := false
	t.Cleanup(func() {
		if schemaCreated {
			if _, err := pool.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
				t.Errorf("drop registry test schema: %v", err)
			}
		}
		if _, err := lockConn.Exec(ctx, "SELECT pg_advisory_unlock($1)", testMigrationAdvisoryLock); err != nil {
			t.Errorf("unlock registry test migrations: %v", err)
		}
		lockConn.Release()
	})
	if _, err := lockConn.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatalf("create registry test schema: %v", err)
	}
	schemaCreated = true
	for _, name := range []string{"0001_schema.sql", "0002_seed_users_facilities.sql", "0003_gateway_schema.sql", "0004_review_dedup.sql"} {
		data, err := os.ReadFile(filepath.Join("..", "db", "migrations", name))
		if err != nil {
			t.Fatal(err)
		}
		up, _, _ := strings.Cut(string(data), "-- +goose Down")
		if name == "0001_schema.sql" {
			up = strings.ReplaceAll(up, "CREATE EXTENSION btree_gist;", "CREATE EXTENSION IF NOT EXISTS btree_gist;")
		}
		if _, err := lockConn.Exec(ctx, up); err != nil {
			t.Fatalf("apply migration %s: %v", name, err)
		}
	}
	return pool
}

func TestRegistryImportHandlerMultipartLimits(t *testing.T) {
	ctx := context.Background()
	pool := registryHandlerTestPool(t)
	var dispatcherID int64
	if err := pool.QueryRow(ctx, `SELECT id FROM users WHERE username = 'dispatcher'`).Scan(&dispatcherID); err != nil {
		t.Fatal(err)
	}
	handler, err := NewRegistryImportHandler(imports.NewRegistryImporter(pool), func(*http.Request) (int64, string, error) {
		return dispatcherID, "dispatcher", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	xlsx := registryHandlerWorkbook(t)
	handler.Limit.MaxBytes = int64(len(xlsx))
	mux := handler.Handler()

	res := httptest.NewRecorder()
	mux.ServeHTTP(res, registryMultipartPreviewRequest(t, xlsx))
	if res.Code != http.StatusOK {
		t.Fatalf("preview exact MaxBytes status = %d, want 200; body=%s", res.Code, res.Body.String())
	}
	var batchCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM import_batches WHERE kind = 'registry'`).Scan(&batchCount); err != nil {
		t.Fatal(err)
	}
	if batchCount != 1 {
		t.Fatalf("registry batches after exact MaxBytes = %d, want 1", batchCount)
	}

	over := append(append([]byte(nil), xlsx...), 0)
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, registryMultipartPreviewRequest(t, over))
	if res.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("preview MaxBytes+1 status = %d, want 413; body=%s", res.Code, res.Body.String())
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM import_batches WHERE kind = 'registry'`).Scan(&batchCount); err != nil {
		t.Fatal(err)
	}
	if batchCount != 1 {
		t.Fatalf("registry batches after MaxBytes+1 = %d, want 1", batchCount)
	}

	malformedBody := "--broken\r\nContent-Disposition: form-data; name=\"file\"; filename=\"bad.xlsx\"\r\n\r\npartial"
	req := httptest.NewRequest(http.MethodPost, "/imports/registry/preview", strings.NewReader(malformedBody))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=broken")
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, req)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("preview malformed multipart status = %d, want 400; body=%s", res.Code, res.Body.String())
	}

	huge := make([]byte, int(handler.Limit.MaxBytes)+2*(1<<20))
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, registryMultipartPreviewRequest(t, huge))
	if res.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("preview request body over cap status = %d, want 413; body=%s", res.Code, res.Body.String())
	}
}

var _ io.Closer = (*countingReadCloser)(nil)
