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

type eventsCountingReadCloser struct {
	reader *strings.Reader
	reads  int
}

func (c *eventsCountingReadCloser) Read(p []byte) (int, error) {
	c.reads++
	return c.reader.Read(p)
}

func (c *eventsCountingReadCloser) Close() error {
	return nil
}

func TestEventsImportHandlerRequiresDispatcherBeforeBody(t *testing.T) {
	newHandler := func(t *testing.T, id int64, role string) *EventsImportHandler {
		t.Helper()
		handler, err := NewEventsImportHandler(imports.NewEventsImporter(nil), func(*http.Request) (int64, string, error) {
			return id, role, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return handler
	}

	dispatcher := newHandler(t, 1, "dispatcher")
	res := httptest.NewRecorder()
	dispatcher.Handler().ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/imports/events", nil))
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "/imports/events/preview") {
		t.Fatalf("GET dispatcher status = %d, want 200 upload form", res.Code)
	}

	leaseManager := newHandler(t, 2, "lease_manager")
	res = httptest.NewRecorder()
	leaseManager.Handler().ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/imports/events", nil))
	if res.Code != http.StatusForbidden {
		t.Fatalf("GET lease_manager status = %d, want 403", res.Code)
	}

	body := &eventsCountingReadCloser{reader: strings.NewReader("multipart-body-must-not-be-read")}
	req := httptest.NewRequest(http.MethodPost, "/imports/events/preview", nil)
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

	unauthenticated := newHandler(t, 0, "dispatcher")
	authBody := &eventsCountingReadCloser{reader: strings.NewReader("must-not-read")}
	req = httptest.NewRequest(http.MethodPost, "/imports/events/preview", nil)
	req.Body = authBody
	req.Header.Set("Content-Type", "multipart/form-data; boundary=unused")
	res = httptest.NewRecorder()
	unauthenticated.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusUnauthorized {
		t.Fatalf("POST preview unauthenticated status = %d, want 401", res.Code)
	}
	if authBody.reads != 0 {
		t.Fatalf("POST preview unauthenticated read body %d times, want 0", authBody.reads)
	}
}

func eventsHandlerWorkbook(t *testing.T, rows ...[]string) []byte {
	t.Helper()
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()
	header := []string{"container_number", "event_type", "planned_or_actual", "fact_date", "fact_time", "facility", "load_status", "trip_number", "reason", "row_id"}
	if err := f.SetSheetRow("Sheet1", "A1", &header); err != nil {
		t.Fatal(err)
	}
	for i, row := range rows {
		cell := fmt.Sprintf("A%d", i+2)
		if err := f.SetSheetRow("Sheet1", cell, &row); err != nil {
			t.Fatal(err)
		}
	}
	buf, err := f.WriteToBuffer()
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func eventsMultipartPreviewRequest(t *testing.T, data []byte) *http.Request {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", "events.xlsx")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/imports/events/preview", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	return req
}

func TestEventsImportHandlerMultipartLimits(t *testing.T) {
	ctx := context.Background()
	pool := eventsHandlerTestPool(t)
	var dispatcherID int64
	if err := pool.QueryRow(ctx, `SELECT id FROM users WHERE username = 'dispatcher'`).Scan(&dispatcherID); err != nil {
		t.Fatal(err)
	}
	handler, err := NewEventsImportHandler(imports.NewEventsImporter(pool), func(*http.Request) (int64, string, error) {
		return dispatcherID, "dispatcher", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	xlsx := eventsHandlerWorkbook(t, []string{"CSQU3054383", "GATE_OUT", "actual", "2026-12-01", "", "", "", "", "", "limit-1"})
	handler.Limit.MaxBytes = int64(len(xlsx))
	mux := handler.Handler()

	res := httptest.NewRecorder()
	mux.ServeHTTP(res, eventsMultipartPreviewRequest(t, xlsx))
	if res.Code != http.StatusOK {
		t.Fatalf("preview exact MaxBytes status = %d, want 200; body=%s", res.Code, res.Body.String())
	}
	var batchCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM import_batches WHERE kind = 'events'`).Scan(&batchCount); err != nil {
		t.Fatal(err)
	}
	if batchCount != 1 {
		t.Fatalf("event batches after exact MaxBytes = %d, want 1", batchCount)
	}

	over := append(append([]byte(nil), xlsx...), 0)
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, eventsMultipartPreviewRequest(t, over))
	if res.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("preview MaxBytes+1 status = %d, want 413; body=%s", res.Code, res.Body.String())
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM import_batches WHERE kind = 'events'`).Scan(&batchCount); err != nil {
		t.Fatal(err)
	}
	if batchCount != 1 {
		t.Fatalf("event batches after MaxBytes+1 = %d, want 1", batchCount)
	}

	malformedBody := "--broken\r\nContent-Disposition: form-data; name=\"file\"; filename=\"bad.xlsx\"\r\n\r\npartial"
	req := httptest.NewRequest(http.MethodPost, "/imports/events/preview", strings.NewReader(malformedBody))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=broken")
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, req)
	if res.Code != http.StatusBadRequest {
		t.Fatalf("preview malformed multipart status = %d, want 400; body=%s", res.Code, res.Body.String())
	}

	huge := make([]byte, int(handler.Limit.MaxBytes)+2*(1<<20))
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, eventsMultipartPreviewRequest(t, huge))
	if res.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("preview request body over cap status = %d, want 413; body=%s", res.Code, res.Body.String())
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM import_batches WHERE kind = 'events'`).Scan(&batchCount); err != nil {
		t.Fatal(err)
	}
	if batchCount != 1 {
		t.Fatalf("event batches after oversized body = %d, want 1", batchCount)
	}
}

func TestEventsConfirmHandlerResolvedReviewHidesForms(t *testing.T) {
	ctx := context.Background()
	pool := eventsHandlerTestPool(t)
	var dispatcherID int64
	if err := pool.QueryRow(ctx, `SELECT id FROM users WHERE username = 'dispatcher'`).Scan(&dispatcherID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO containers (container_number, size_type_code) VALUES ('CSQU3054383', '22G1'), ('CSQU3050080', '22G1')`); err != nil {
		t.Fatal(err)
	}
	var southID int64
	if err := pool.QueryRow(ctx, `SELECT id FROM facilities WHERE name_normalized = 'terminal-yuzhny'`).Scan(&southID); err != nil {
		t.Fatal(err)
	}
	handler, err := NewEventsImportHandler(imports.NewEventsImporter(pool), func(*http.Request) (int64, string, error) {
		return dispatcherID, "dispatcher", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := handler.Handler()

	confirm := func(batchID, rowID int64) string {
		t.Helper()
		form := url.Values{
			"batch_id": {strconv.FormatInt(batchID, 10)},
			"row_ids":  {strconv.FormatInt(rowID, 10)},
		}
		req := httptest.NewRequest(http.MethodPost, "/imports/events/confirm", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		if res.Code != http.StatusOK {
			t.Fatalf("confirm status = %d, want 200; body=%s", res.Code, res.Body.String())
		}
		return res.Body.String()
	}
	uploadAndConfirm := func(row []string) (int64, int64, string) {
		t.Helper()
		before := 0
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM import_rows`).Scan(&before); err != nil {
			t.Fatal(err)
		}
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, eventsMultipartPreviewRequest(t, eventsHandlerWorkbook(t, row)))
		if res.Code != http.StatusOK {
			t.Fatalf("preview status = %d, want 200; body=%s", res.Code, res.Body.String())
		}
		var batchID, rowID int64
		if err := pool.QueryRow(ctx, `
SELECT b.id, r.id
FROM import_batches b JOIN import_rows r ON r.batch_id = b.id
ORDER BY r.id DESC LIMIT 1`).Scan(&batchID, &rowID); err != nil {
			t.Fatal(err)
		}
		var after int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM import_rows`).Scan(&after); err != nil {
			t.Fatal(err)
		}
		if after != before+1 {
			t.Fatalf("preview staged %d new rows, want 1", after-before)
		}
		return batchID, rowID, confirm(batchID, rowID)
	}
	projectionSnapshot := func(containerID int64) string {
		t.Helper()
		var snapshot string
		if err := pool.QueryRow(ctx, `
SELECT concat_ws('|', version, location_mode, COALESCE(facility_id::text, ''), load_status, tech_condition, availability_reason)
FROM container_state WHERE container_id = $1`, containerID).Scan(&snapshot); err != nil {
			t.Fatal(err)
		}
		return snapshot
	}
	counts := func(containerID int64) (int, int) {
		t.Helper()
		var events, reviews int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM container_events WHERE container_id = $1`, containerID).Scan(&events); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM event_reviews WHERE container_id = $1`, containerID).Scan(&reviews); err != nil {
			t.Fatal(err)
		}
		return events, reviews
	}

	// Accept flow: pending shows forms, accepted hides forms.
	var acceptContainerID int64
	if err := pool.QueryRow(ctx, `SELECT id FROM containers WHERE container_number = 'CSQU3054383'`).Scan(&acceptContainerID); err != nil {
		t.Fatal(err)
	}
	_, createdRow, createdBody := uploadAndConfirm([]string{"CSQU3054383", "GATE_IN", "actual", "2026-12-01", "", "Терминал Северный", "full", "", "", "handler-accept-1"})
	if !strings.Contains(createdBody, `data-status="created"`) {
		t.Fatalf("created confirm body missing created status")
	}
	var acceptTargetEventID int64
	if err := pool.QueryRow(ctx, `SELECT created_event_id FROM import_rows WHERE id = $1`, createdRow).Scan(&acceptTargetEventID); err != nil {
		t.Fatal(err)
	}
	acceptBatchID, acceptRowID, acceptConflictBody := uploadAndConfirm([]string{"CSQU3054383", "GATE_IN", "actual", "2026-12-01", "", "Терминал Южный", "empty", "", "", "handler-accept-1"})
	if !strings.Contains(acceptConflictBody, `data-status="conflict"`) {
		t.Fatalf("accept conflict confirm body missing conflict status")
	}
	var acceptReviewID int64
	if err := pool.QueryRow(ctx, `SELECT event_review_id FROM import_rows WHERE id = $1`, acceptRowID).Scan(&acceptReviewID); err != nil {
		t.Fatal(err)
	}
	pendingAcceptBody := confirm(acceptBatchID, acceptRowID)
	if !strings.Contains(pendingAcceptBody, fmt.Sprintf(`action="/reviews/%d/accept"`, acceptReviewID)) ||
		!strings.Contains(pendingAcceptBody, fmt.Sprintf(`action="/reviews/%d/reject"`, acceptReviewID)) ||
		!strings.Contains(pendingAcceptBody, `data-review-status="pending"`) {
		t.Fatalf("pending repeat confirm does not show review forms: %s", pendingAcceptBody)
	}
	correctionPayload := fmt.Sprintf(`{"target_event_id":%d,"location_mode":"at_facility","facility_id":%d,"last_facility_id":%d,"load_status":"empty","trip_status":"none","trip_number":""}`, acceptTargetEventID, southID, southID)
	acceptForm := url.Values{
		"reason":             {"исправление диспетчера"},
		"correction_payload": {correctionPayload},
	}
	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/reviews/%d/accept", acceptReviewID), strings.NewReader(acceptForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("review accept status = %d, want 200; body=%s", res.Code, res.Body.String())
	}
	acceptEvents, acceptReviews := counts(acceptContainerID)
	acceptSnapshot := projectionSnapshot(acceptContainerID)
	resolvedAcceptBody := confirm(acceptBatchID, acceptRowID)
	if strings.Contains(resolvedAcceptBody, fmt.Sprintf(`/reviews/%d/accept`, acceptReviewID)) ||
		strings.Contains(resolvedAcceptBody, fmt.Sprintf(`/reviews/%d/reject`, acceptReviewID)) {
		t.Fatalf("resolved accepted confirm still renders review forms: %s", resolvedAcceptBody)
	}
	if !strings.Contains(resolvedAcceptBody, `data-review-status="accepted"`) ||
		!strings.Contains(resolvedAcceptBody, "accepted") || !strings.Contains(resolvedAcceptBody, "Принято") {
		t.Fatalf("resolved accepted confirm missing final status: %s", resolvedAcceptBody)
	}
	acceptEventsAfter, acceptReviewsAfter := counts(acceptContainerID)
	if acceptEventsAfter != acceptEvents || acceptReviewsAfter != acceptReviews || acceptEvents != 2 || acceptReviews != 1 {
		t.Fatalf("repeat accepted confirm changed counts: events %d->%d reviews %d->%d", acceptEvents, acceptEventsAfter, acceptReviews, acceptReviewsAfter)
	}
	if got := projectionSnapshot(acceptContainerID); got != acceptSnapshot {
		t.Fatalf("repeat accepted confirm changed projection: %q -> %q", acceptSnapshot, got)
	}

	// Reject flow: pending shows forms, rejected hides forms.
	var rejectContainerID int64
	if err := pool.QueryRow(ctx, `SELECT id FROM containers WHERE container_number = 'CSQU3050080'`).Scan(&rejectContainerID); err != nil {
		t.Fatal(err)
	}
	if _, _, body := uploadAndConfirm([]string{"CSQU3050080", "GATE_IN", "actual", "2026-12-01", "", "Терминал Северный", "full", "", "", "handler-reject-1"}); !strings.Contains(body, `data-status="created"`) {
		t.Fatalf("reject container created confirm body missing created status")
	}
	rejectBatchID, rejectRowID, rejectConflictBody := uploadAndConfirm([]string{"CSQU3050080", "GATE_IN", "actual", "2026-12-01", "", "Терминал Южный", "empty", "", "", "handler-reject-1"})
	if !strings.Contains(rejectConflictBody, `data-status="conflict"`) {
		t.Fatalf("reject conflict confirm body missing conflict status")
	}
	var rejectReviewID int64
	if err := pool.QueryRow(ctx, `SELECT event_review_id FROM import_rows WHERE id = $1`, rejectRowID).Scan(&rejectReviewID); err != nil {
		t.Fatal(err)
	}
	pendingRejectBody := confirm(rejectBatchID, rejectRowID)
	if !strings.Contains(pendingRejectBody, fmt.Sprintf(`action="/reviews/%d/accept"`, rejectReviewID)) ||
		!strings.Contains(pendingRejectBody, fmt.Sprintf(`action="/reviews/%d/reject"`, rejectReviewID)) {
		t.Fatalf("pending reject repeat confirm does not show review forms: %s", pendingRejectBody)
	}
	rejectForm := url.Values{"reason": {"дубль отклонён"}}
	req = httptest.NewRequest(http.MethodPost, fmt.Sprintf("/reviews/%d/reject", rejectReviewID), strings.NewReader(rejectForm.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res = httptest.NewRecorder()
	mux.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("review reject status = %d, want 200; body=%s", res.Code, res.Body.String())
	}
	rejectEvents, rejectReviews := counts(rejectContainerID)
	rejectSnapshot := projectionSnapshot(rejectContainerID)
	resolvedRejectBody := confirm(rejectBatchID, rejectRowID)
	if strings.Contains(resolvedRejectBody, fmt.Sprintf(`/reviews/%d/accept`, rejectReviewID)) ||
		strings.Contains(resolvedRejectBody, fmt.Sprintf(`/reviews/%d/reject`, rejectReviewID)) {
		t.Fatalf("resolved rejected confirm still renders review forms: %s", resolvedRejectBody)
	}
	if !strings.Contains(resolvedRejectBody, `data-review-status="rejected"`) ||
		!strings.Contains(resolvedRejectBody, "rejected") || !strings.Contains(resolvedRejectBody, "Отклонено") {
		t.Fatalf("resolved rejected confirm missing final status: %s", resolvedRejectBody)
	}
	rejectEventsAfter, rejectReviewsAfter := counts(rejectContainerID)
	if rejectEventsAfter != rejectEvents || rejectReviewsAfter != rejectReviews || rejectEvents != 1 || rejectReviews != 1 {
		t.Fatalf("repeat rejected confirm changed counts: events %d->%d reviews %d->%d", rejectEvents, rejectEventsAfter, rejectReviews, rejectReviewsAfter)
	}
	if got := projectionSnapshot(rejectContainerID); got != rejectSnapshot {
		t.Fatalf("repeat rejected confirm changed projection: %q -> %q", rejectSnapshot, got)
	}
}

// eventsTestMigrationLock совпадает с блокировкой в internal/imports тестах:
// пакеты запускаются параллельно на одной одноразовой БД, а CREATE EXTENSION
// btree_gist нельзя выполнять одновременно или повторно без IF NOT EXISTS.
const eventsTestMigrationLock int64 = 7740202501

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
	// Do not share the public schema reset by the importer package tests,
	// but keep public in search_path for extensions already installed there.
	schema := fmt.Sprintf("test_web_events_%d", time.Now().UnixNano())
	cfg.ConnConfig.RuntimeParams["search_path"] = schema + ", public"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal("could not initialize events test database pool")
	}
	t.Cleanup(pool.Close)
	if err := pool.Ping(ctx); err != nil {
		t.Fatal("could not connect to events test database")
	}
	lockConn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal("could not acquire events test migration connection")
	}
	if _, err := lockConn.Exec(ctx, "SELECT pg_advisory_lock($1)", eventsTestMigrationLock); err != nil {
		lockConn.Release()
		t.Fatalf("lock events test migrations: %v", err)
	}
	schemaCreated := false
	t.Cleanup(func() {
		if schemaCreated {
			if _, err := pool.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
				t.Errorf("drop events test schema: %v", err)
			}
		}
		if _, err := lockConn.Exec(ctx, "SELECT pg_advisory_unlock($1)", eventsTestMigrationLock); err != nil {
			t.Errorf("unlock events test migrations: %v", err)
		}
		lockConn.Release()
	})
	if _, err := lockConn.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatalf("create events test schema: %v", err)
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
