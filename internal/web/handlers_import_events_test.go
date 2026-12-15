package web

import (
	"bytes"
	"context"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/xuri/excelize/v2"

	"kudabox/internal/imports"
)

func TestEventsPreviewUsesServerProducer(t *testing.T) {
	ctx := context.Background()
	pool := eventsHandlerTestPool(t)
	var dispatcherID int64
	if err := pool.QueryRow(ctx, `SELECT id FROM users WHERE username = 'dispatcher'`).Scan(&dispatcherID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO containers (container_number, size_type_code) VALUES ('CSQU3054383', '22G1')`); err != nil {
		t.Fatal(err)
	}
	handler, err := NewEventsImportHandler(imports.NewEventsImporter(pool), func(*http.Request) (int64, string, error) {
		return dispatcherID, "dispatcher", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// Exercise the handler in isolation, not the unintegrated application routes.
	mux := handler.Handler()
	upload := httptest.NewRecorder()
	mux.ServeHTTP(upload, httptest.NewRequest(http.MethodGet, "/imports/events", nil))
	if upload.Code != http.StatusOK || strings.Contains(upload.Body.String(), `name="producer"`) {
		t.Errorf("upload status = %d; expected an upload form without a producer field", upload.Code)
	}

	f := excelize.NewFile()
	defer f.Close()
	header := []string{"container_number", "event_type", "planned_or_actual", "fact_date", "fact_time", "facility", "load_status", "trip_number", "reason", "row_id"}
	row := []string{"CSQU3054383", "GATE_OUT", "actual", "2026-12-01", "", "", "", "", "", "handler-1"}
	if err := f.SetSheetRow("Sheet1", "A1", &header); err != nil {
		t.Fatal(err)
	}
	if err := f.SetSheetRow("Sheet1", "A2", &row); err != nil {
		t.Fatal(err)
	}
	xlsx, err := f.WriteToBuffer()
	if err != nil {
		t.Fatal(err)
	}

	for _, step := range []struct{ field, outcome string }{
		{"", "created"},
		{"attacker", "duplicate"},
	} {
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		if step.field != "" {
			if err := writer.WriteField("producer", step.field); err != nil {
				t.Fatal(err)
			}
		}
		part, err := writer.CreateFormFile("file", "events.xlsx")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(xlsx.Bytes()); err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/imports/events/preview", &body)
		req.Header.Set("Content-Type", writer.FormDataContentType())
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		if res.Code != http.StatusOK {
			t.Fatalf("preview status = %d, want 200", res.Code)
		}
		var batchID, rowID int64
		var producer, template string
		err = pool.QueryRow(ctx, `
SELECT b.id, r.id, b.profile->>'producer', b.profile->>'template'
FROM import_batches b JOIN import_rows r ON r.batch_id = b.id ORDER BY b.id DESC LIMIT 1
`).Scan(&batchID, &rowID, &producer, &template)
		if err != nil {
			t.Fatal(err)
		}
		if producer != "excel-v1" || template != "v1" {
			t.Errorf("staged profile producer=%q template=%q, want excel-v1 and v1", producer, template)
		}
		form := url.Values{
			"batch_id": {strconv.FormatInt(batchID, 10)},
			"row_ids":  {strconv.FormatInt(rowID, 10)},
		}
		req = httptest.NewRequest(http.MethodPost, "/imports/events/confirm", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		res = httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `data-status="`+step.outcome+`"`) {
			t.Errorf("confirm status = %d, want 200 with outcome %q", res.Code, step.outcome)
		}
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM container_events`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Errorf("events after repeat upload = %d, want 1", count)
	}
}

func eventsHandlerTestPool(t *testing.T) *pgxpool.Pool {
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
	// Do not share the public schema reset by the importer package tests.
	schema := fmt.Sprintf("test_web_events_%d", time.Now().UnixNano())
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("could not initialize events test database pool")
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(ctx); err != nil {
		t.Fatal("could not connect to events test database")
	}
	if _, err := pool.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatalf("create events test schema: %v", err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Errorf("drop events test schema: %v", err)
		}
	})
	for _, name := range []string{"0001_schema.sql", "0002_seed_users_facilities.sql", "0003_gateway_schema.sql", "0004_review_dedup.sql"} {
		data, err := os.ReadFile(filepath.Join("..", "db", "migrations", name))
		if err != nil {
			t.Fatal(err)
		}
		up, _, _ := strings.Cut(string(data), "-- +goose Down")
		if _, err := pool.Exec(ctx, up); err != nil {
			t.Fatalf("apply migration %s: %v", name, err)
		}
	}
	return pool
}
