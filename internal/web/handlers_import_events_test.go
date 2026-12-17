package web

import (
	"bytes"
	"context"
	"encoding/json"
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

func TestEventsImportPreviewSummaryAndSafeSelection(t *testing.T) {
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
	mux := handler.Handler()

	upload := httptest.NewRecorder()
	mux.ServeHTTP(upload, httptest.NewRequest(http.MethodGet, "/imports/events", nil))
	if upload.Code != http.StatusOK {
		t.Fatalf("GET /imports/events status = %d, want 200", upload.Code)
	}
	uploadBody := upload.Body.String()
	assertImportBackLink(t, "events upload", uploadBody)
	assertImportShell(t, uploadBody, "Диспетчер")
	assertImportSubnav(t, importMainContent(t, uploadBody), "/imports/events")

	data := eventsHandlerWorkbook(t,
		[]string{"CSQU3054383", "GATE_OUT", "actual", "2026-12-01", "", "", "", "", "", "summary-ok-1"},
		[]string{"CSQU3054383", "GATE_IN", "planned", "2026-12-01", "", "Терминал Северный", "full", "", "", "summary-invalid-1"},
		[]string{"CSQU3054383", "GATE_OUT", "actual", "2026-12-02", "", "", "", "", "", "summary-ok-2"},
		[]string{"CSQU3054383", "BAD_EVENT", "actual", "2026-12-01", "", "", "", "", "", "summary-error-1"},
	)
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, eventsMultipartPreviewRequest(t, data))
	if res.Code != http.StatusOK {
		t.Fatalf("events preview status = %d, want 200; body=%s", res.Code, res.Body.String())
	}
	previewBody := res.Body.String()
	assertImportShell(t, previewBody, "Диспетчер")
	previewMain := importMainContent(t, previewBody)
	assertImportSubnav(t, previewMain, "/imports/events")
	for _, want := range []string{
		`action="/imports/events/confirm"`,
		"data-import-summary",
		`<div class="scroll">`,
	} {
		if !strings.Contains(previewMain, want) {
			t.Errorf("events preview layout main missing %q", want)
		}
	}
	for _, want := range []string{
		"data-import-summary",
		`data-import-count="ok"`,
		`data-import-count="error"`,
		`data-import-count="invalid"`,
		"Готова: 2",
		"Ошибка: 1",
		"Некорректная строка: 1",
	} {
		if !strings.Contains(previewBody, want) {
			t.Errorf("events preview missing %q", want)
		}
	}
	for _, unwanted := range []string{`data-import-count="duplicate"`, "Дубль:", "Дубль"} {
		if strings.Contains(previewBody, unwanted) {
			t.Errorf("events preview unexpectedly contains %q before confirm", unwanted)
		}
	}
	assertImportBackLink(t, "events preview", previewBody)

	rows := parseImportPreviewRows(t, previewBody, "row_ids")
	if len(rows) != 4 {
		t.Fatalf("events preview checkboxes = %d, want 4", len(rows))
	}
	statusCounts := make(map[string]int)
	var okRowIDs []string
	for _, row := range rows {
		statusCounts[row.Status]++
		if row.Value == "" {
			t.Errorf("row status=%s checkbox missing value", row.Status)
		}
		wantChecked := row.Status == imports.StatusOK
		if row.Checked != wantChecked {
			t.Errorf("row status=%s checked=%v, want %v", row.Status, row.Checked, wantChecked)
		}
		if row.Checked {
			okRowIDs = append(okRowIDs, row.Value)
		}
	}
	if statusCounts[imports.StatusOK] != 2 || statusCounts[imports.StatusInvalid] != 1 ||
		statusCounts[imports.StatusError] != 1 || len(statusCounts) != 3 {
		t.Fatalf("events preview row statuses = %v, want ok=2 invalid=1 error=1", statusCounts)
	}
	if len(okRowIDs) != 2 {
		t.Fatalf("events checked ok rows = %d, want 2", len(okRowIDs))
	}

	form := url.Values{"batch_id": {hiddenInputValue(t, previewBody, "batch_id")}}
	form.Add("row_ids", okRowIDs[0])
	req := httptest.NewRequest(http.MethodPost, "/imports/events/confirm", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	confirm := httptest.NewRecorder()
	mux.ServeHTTP(confirm, req)
	if confirm.Code != http.StatusOK {
		t.Fatalf("events confirm status = %d, want 200; body=%s", confirm.Code, confirm.Body.String())
	}
	confirmBody := confirm.Body.String()
	assertImportBackLink(t, "events confirm", confirmBody)
	assertImportShell(t, confirmBody, "Диспетчер")
	confirmMain := importMainContent(t, confirmBody)
	assertImportSubnav(t, confirmMain, "/imports/events")
	for _, want := range []string{
		`data-status="created"`,
		`<div class="scroll">`,
		`href="/imports/events"`,
	} {
		if !strings.Contains(confirmMain, want) {
			t.Errorf("events confirm layout main missing %q", want)
		}
	}
	if !strings.Contains(confirmBody, `data-status="created"`) {
		t.Errorf("events confirm missing created outcome")
	}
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
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `<form method="post" action="/imports/events/preview"`) {
		t.Fatalf("GET dispatcher status = %d, want 200 upload form", res.Code)
	}

	leaseManager := newHandler(t, 2, "lease_manager")
	res = httptest.NewRecorder()
	leaseManager.Handler().ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/imports/events", nil))
	if res.Code != http.StatusForbidden || strings.Contains(res.Body.String(), "<form") ||
		strings.Contains(res.Body.String(), "/imports/events/preview") {
		t.Errorf("GET lease_manager status = %d, want 403 without any upload form; body=%s", res.Code, res.Body.String())
	}

	unauthenticated := newHandler(t, 0, "dispatcher")
	for _, path := range []string{"/imports/events/preview", "/imports/events/confirm", "/reviews/7/accept", "/reviews/7/reject"} {
		body := &eventsCountingReadCloser{reader: strings.NewReader("request-body-must-not-be-read")}
		req := httptest.NewRequest(http.MethodPost, path, nil)
		req.Body = body
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		res = httptest.NewRecorder()
		leaseManager.Handler().ServeHTTP(res, req)
		if res.Code != http.StatusForbidden {
			t.Errorf("POST %s lease_manager status = %d, want 403", path, res.Code)
		}
		if body.reads != 0 {
			t.Errorf("POST %s lease_manager read body %d times, want 0", path, body.reads)
		}

		authBody := &eventsCountingReadCloser{reader: strings.NewReader("must-not-read")}
		req = httptest.NewRequest(http.MethodPost, path, nil)
		req.Body = authBody
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		res = httptest.NewRecorder()
		unauthenticated.Handler().ServeHTTP(res, req)
		if res.Code != http.StatusUnauthorized {
			t.Errorf("POST %s unauthenticated status = %d, want 401", path, res.Code)
		}
		if authBody.reads != 0 {
			t.Errorf("POST %s unauthenticated read body %d times, want 0", path, authBody.reads)
		}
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

	confirmRequest := func(ctx context.Context, batchID, rowID int64) *http.Request {
		form := url.Values{
			"batch_id": {strconv.FormatInt(batchID, 10)},
			"row_ids":  {strconv.FormatInt(rowID, 10)},
		}
		req := httptest.NewRequest(http.MethodPost, "/imports/events/confirm", strings.NewReader(form.Encode())).WithContext(ctx)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return req
	}
	confirm := func(batchID, rowID int64) string {
		t.Helper()
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, confirmRequest(ctx, batchID, rowID))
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
SELECT to_jsonb(s)::text FROM container_state s WHERE container_id = $1`, containerID).Scan(&snapshot); err != nil {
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
	acceptPath := fmt.Sprintf("/reviews/%d/accept", acceptReviewID)
	postReview := func(ctx context.Context, mux http.Handler, path string, form url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode())).WithContext(ctx)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		return res
	}
	pendingSnapshot := projectionSnapshot(acceptContainerID)
	for _, field := range []string{"tech_condition", "cost_minor", "survey_id", "repair_job_id"} {
		badForm := url.Values{
			"reason":             {"исправление"},
			"correction_payload": {fmt.Sprintf(`%s,%q:1}`, strings.TrimSuffix(correctionPayload, "}"), field)},
		}
		bad := postReview(ctx, mux, acceptPath, badForm)
		if bad.Code != http.StatusBadRequest || !strings.Contains(bad.Body.String(), field) ||
			strings.Contains(bad.Body.String(), "только диспетчеру") {
			t.Errorf("dispatcher correction with %s: status = %d, want 400 naming field; body=%s", field, bad.Code, bad.Body.String())
		}
	}
	leaseHandler, err := NewEventsImportHandler(handler.Importer, func(*http.Request) (int64, string, error) {
		return 2, "lease_manager", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	leaseRes := postReview(ctx, leaseHandler.Handler(), acceptPath, acceptForm)
	if leaseRes.Code != http.StatusForbidden {
		t.Errorf("accept by lease_manager = %d, want 403", leaseRes.Code)
	}
	var untouched bool
	if err := pool.QueryRow(ctx, `SELECT status = 'pending' AND reviewed_by IS NULL AND reviewed_at IS NULL AND accepted_event_id IS NULL FROM event_reviews WHERE id = $1`, acceptReviewID).Scan(&untouched); err != nil {
		t.Fatal(err)
	}
	if events, reviews := counts(acceptContainerID); !untouched || events != 1 || reviews != 1 || projectionSnapshot(acceptContainerID) != pendingSnapshot {
		t.Fatalf("invalid review requests changed decision, events, or projection: pending=%v events=%d reviews=%d", untouched, events, reviews)
	}

	// Pause confirm at the final batch update, after it has loaded the pending
	// review. Observe the actual lock wait before starting accept, not a sleep.
	raceCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := pool.Exec(raceCtx, `UPDATE import_batches SET confirmed_at = NULL, confirmed_by = NULL WHERE id = $1`, acceptBatchID); err != nil {
		t.Fatal(err)
	}
	lock, err := pool.Begin(raceCtx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Rollback(ctx) }()
	var blockerPID int32
	if err := lock.QueryRow(raceCtx, `SELECT pg_backend_pid() FROM import_batches WHERE id = $1 FOR NO KEY UPDATE`, acceptBatchID).Scan(&blockerPID); err != nil {
		t.Fatal(err)
	}
	raceResponse := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		mux.ServeHTTP(raceResponse, confirmRequest(raceCtx, acceptBatchID, acceptRowID))
	}()
	defer func() { cancel(); <-done }()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var blocked bool
		err := pool.QueryRow(raceCtx, `SELECT EXISTS (
SELECT 1 FROM pg_stat_activity
WHERE wait_event_type = 'Lock' AND query LIKE '%UPDATE import_batches b%' AND $1 = ANY(pg_blocking_pids(pid)))`, blockerPID).Scan(&blocked)
		if err != nil {
			t.Fatalf("wait for confirm to block after reading reviews: %v", err)
		}
		if blocked {
			break
		}
		select {
		case <-done:
			t.Fatalf("confirm finished before accept: %d %s", raceResponse.Code, raceResponse.Body.String())
		case <-raceCtx.Done():
			t.Fatal("confirm did not reach batch update")
		case <-ticker.C:
		}
	}
	res := postReview(raceCtx, mux, acceptPath, acceptForm)
	if res.Code != http.StatusOK {
		t.Fatalf("review accept status = %d, want 200; body=%s", res.Code, res.Body.String())
	}
	acceptEvents, acceptReviews := counts(acceptContainerID)
	acceptSnapshot := projectionSnapshot(acceptContainerID)
	if err := lock.Commit(raceCtx); err != nil {
		t.Fatal(err)
	}
	<-done
	if raceResponse.Code != http.StatusOK {
		t.Fatalf("concurrent confirm = %d, want 200; body=%s", raceResponse.Code, raceResponse.Body.String())
	}
	resolvedAcceptBody := raceResponse.Body.String()
	if strings.Contains(resolvedAcceptBody, fmt.Sprintf(`/reviews/%d/accept`, acceptReviewID)) ||
		strings.Contains(resolvedAcceptBody, fmt.Sprintf(`/reviews/%d/reject`, acceptReviewID)) {
		t.Errorf("concurrent confirm still renders review forms: %s", resolvedAcceptBody)
	}
	if !strings.Contains(resolvedAcceptBody, `data-review-status="accepted"`) ||
		!strings.Contains(resolvedAcceptBody, "accepted") || !strings.Contains(resolvedAcceptBody, "Принято") {
		t.Errorf("concurrent confirm missing final status: %s", resolvedAcceptBody)
	}
	acceptEventsAfter, acceptReviewsAfter := counts(acceptContainerID)
	if acceptEventsAfter != acceptEvents || acceptReviewsAfter != acceptReviews || acceptEvents != 2 || acceptReviews != 1 {
		t.Fatalf("repeat accepted confirm changed counts: events %d->%d reviews %d->%d", acceptEvents, acceptEventsAfter, acceptReviews, acceptReviewsAfter)
	}
	if got := projectionSnapshot(acceptContainerID); got != acceptSnapshot {
		t.Fatalf("repeat accepted confirm changed projection: %q -> %q", acceptSnapshot, got)
	}
	replaySame := postReview(ctx, mux, acceptPath, acceptForm)
	if replaySame.Code != http.StatusOK {
		t.Errorf("repeat accept with same payload status = %d, want 200; body=%s", replaySame.Code, replaySame.Body.String())
	}
	differentPayload := strings.Replace(correctionPayload, `"load_status":"empty"`, `"load_status":"full"`, 1)
	replayDifferent := postReview(ctx, mux, acceptPath, url.Values{
		"reason":             {"другое исправление"},
		"correction_payload": {differentPayload},
	})
	if replayDifferent.Code != http.StatusConflict {
		t.Errorf("repeat accept with different payload status = %d, want 409; body=%s", replayDifferent.Code, replayDifferent.Body.String())
	}
	replayReject := postReview(ctx, mux, fmt.Sprintf("/reviews/%d/reject", acceptReviewID), url.Values{"reason": {"отменить принятое"}})
	if replayReject.Code != http.StatusConflict {
		t.Errorf("reject after accept status = %d, want 409; body=%s", replayReject.Code, replayReject.Body.String())
	}
	acceptEventsReplay, acceptReviewsReplay := counts(acceptContainerID)
	if acceptEventsReplay != acceptEvents || acceptReviewsReplay != acceptReviews {
		t.Errorf("repeat decisions changed counts: events %d->%d reviews %d->%d", acceptEvents, acceptEventsReplay, acceptReviews, acceptReviewsReplay)
	}
	if got := projectionSnapshot(acceptContainerID); got != acceptSnapshot {
		t.Errorf("repeat decisions changed projection: %q -> %q", acceptSnapshot, got)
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
	res = postReview(ctx, mux, fmt.Sprintf("/reviews/%d/reject", rejectReviewID), rejectForm)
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

func TestEventsPreviewAndConfirmRejectPlannedGates(t *testing.T) {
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
	mux := handler.Handler()
	data := eventsHandlerWorkbook(t,
		[]string{"CSQU3054383", "GATE_IN", "planned", "2026-12-01", "", "Терминал Северный", "full", "", "", "planned-in"},
		[]string{"CSQU3054383", "GATE_OUT", "planned", "2026-12-02", "", "", "", "", "", "planned-out"},
	)
	assertInvalid := func(stage string, res *httptest.ResponseRecorder) {
		t.Helper()
		body := res.Body.String()
		if res.Code != http.StatusOK || strings.Count(body, `<tr data-status="invalid"`) != 2 ||
			!strings.Contains(body, "для GATE_IN planned_or_actual должен быть actual") ||
			!strings.Contains(body, "для GATE_OUT planned_or_actual должен быть actual") {
			t.Errorf("%s: expected both planned gates to be invalid with the same row-specific reason; status=%d body=%s", stage, res.Code, body)
		}
	}
	preview := httptest.NewRecorder()
	mux.ServeHTTP(preview, eventsMultipartPreviewRequest(t, data))
	assertInvalid("preview", preview)

	var batchID, firstID, lastID int64
	if err := pool.QueryRow(ctx, `SELECT batch_id, min(id), max(id) FROM import_rows GROUP BY batch_id`).Scan(&batchID, &firstID, &lastID); err != nil {
		t.Fatal(err)
	}
	form := url.Values{
		"batch_id": {strconv.FormatInt(batchID, 10)},
		"row_ids":  {strconv.FormatInt(firstID, 10), strconv.FormatInt(lastID, 10)},
	}
	req := httptest.NewRequest(http.MethodPost, "/imports/events/confirm", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	confirm := httptest.NewRecorder()
	mux.ServeHTTP(confirm, req)
	assertInvalid("confirm", confirm)
	var events, reviews, projections int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM container_events), (SELECT count(*) FROM event_reviews), (SELECT count(*) FROM container_state)`).Scan(&events, &reviews, &projections); err != nil {
		t.Fatal(err)
	}
	if events != 0 || reviews != 0 || projections != 0 {
		t.Errorf("planned gate created events=%d reviews=%d projections=%d", events, reviews, projections)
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
	for _, name := range []string{"0001_schema.sql", "0002_seed_users_facilities.sql", "0003_gateway_schema.sql", "0004_review_dedup.sql", "0005_ai_audit.sql"} {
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

func TestEventsCrossContainerConflictHandlerRejectOnly(t *testing.T) {
	ctx := context.Background()
	pool := eventsHandlerTestPool(t)
	var dispatcherID int64
	if err := pool.QueryRow(ctx, `SELECT id FROM users WHERE username = 'dispatcher'`).Scan(&dispatcherID); err != nil {
		t.Fatal(err)
	}
	var containerAID, containerBID int64
	if err := pool.QueryRow(ctx, `INSERT INTO containers (container_number, size_type_code) VALUES ('CSQU3054383', '22G1') RETURNING id`).Scan(&containerAID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `INSERT INTO containers (container_number, size_type_code) VALUES ('CSQU3050080', '22G1') RETURNING id`).Scan(&containerBID); err != nil {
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
	uploadAndConfirm := func(row []string) (int64, int64, string) {
		t.Helper()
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
		form := url.Values{
			"batch_id": {strconv.FormatInt(batchID, 10)},
			"row_ids":  {strconv.FormatInt(rowID, 10)},
		}
		req := httptest.NewRequest(http.MethodPost, "/imports/events/confirm", strings.NewReader(form.Encode())).WithContext(ctx)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		res = httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		if res.Code != http.StatusOK {
			t.Fatalf("confirm status = %d, want 200; body=%s", res.Code, res.Body.String())
		}
		return batchID, rowID, res.Body.String()
	}
	_, _, bodyA := uploadAndConfirm([]string{"CSQU3054383", "GATE_IN", "actual", "2026-12-01", "", "Терминал Северный", "full", "", "", "handler-cross"})
	if !strings.Contains(bodyA, `data-status="created"`) {
		t.Fatalf("container A confirm missing created outcome: %s", bodyA)
	}
	var eventAID int64
	if err := pool.QueryRow(ctx, `SELECT id FROM container_events WHERE container_id = $1 ORDER BY id LIMIT 1`, containerAID).Scan(&eventAID); err != nil {
		t.Fatal(err)
	}
	_, _, bodyB := uploadAndConfirm([]string{"CSQU3050080", "GATE_IN", "actual", "2026-12-01", "", "Терминал Южный", "empty", "", "", "handler-cross"})
	if !strings.Contains(bodyB, `data-status="conflict"`) {
		t.Fatalf("container B confirm missing conflict outcome: %s", bodyB)
	}
	var reviewID int64
	if err := pool.QueryRow(ctx, `
SELECT er.id
FROM event_reviews er
JOIN import_rows r ON r.event_review_id = er.id
WHERE er.container_id = $1
ORDER BY er.id DESC LIMIT 1`, containerBID).Scan(&reviewID); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(bodyB, `data-review-reject-only="true"`) ||
		!strings.Contains(bodyB, "только отклонить") ||
		!strings.Contains(bodyB, fmt.Sprintf(`action="/reviews/%d/reject"`, reviewID)) ||
		strings.Contains(bodyB, fmt.Sprintf(`action="/reviews/%d/accept"`, reviewID)) {
		t.Fatalf("cross-container confirm body does not show reject-only UI: %s", bodyB)
	}
	payloadBytes, err := json.Marshal(map[string]any{
		"target_event_id":  eventAID,
		"location_mode":    "at_facility",
		"facility_id":      southID,
		"last_facility_id": southID,
		"load_status":      "empty",
		"trip_status":      "none",
		"trip_number":      "",
	})
	if err != nil {
		t.Fatal(err)
	}
	postReview := func(path string, form url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode())).WithContext(ctx)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		return res
	}
	res := postReview(fmt.Sprintf("/reviews/%d/accept", reviewID), url.Values{
		"reason":             {"попытка принять"},
		"correction_payload": {string(payloadBytes)},
	})
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "только отклонить") ||
		strings.Contains(res.Body.String(), "только диспетчеру") {
		t.Fatalf("cross-container accept handler = %d; body=%s", res.Code, res.Body.String())
	}
	var status string
	var reviewedBy, acceptedEventID *int64
	var reviewedAt *time.Time
	if err := pool.QueryRow(ctx, `SELECT status, reviewed_by, reviewed_at, accepted_event_id FROM event_reviews WHERE id = $1`, reviewID).Scan(&status, &reviewedBy, &reviewedAt, &acceptedEventID); err != nil {
		t.Fatal(err)
	}
	if status != "pending" || reviewedBy != nil || reviewedAt != nil || acceptedEventID != nil {
		t.Fatalf("cross review changed after handler accept: status=%q by=%v at=%v accepted=%v", status, reviewedBy, reviewedAt, acceptedEventID)
	}
	var eventsB int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM container_events WHERE container_id = $1`, containerBID).Scan(&eventsB); err != nil {
		t.Fatal(err)
	}
	var projectionsB int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM container_state WHERE container_id = $1`, containerBID).Scan(&projectionsB); err != nil {
		t.Fatal(err)
	}
	if eventsB != 0 || projectionsB != 0 {
		t.Fatalf("cross receive accept changed B: events=%d projections=%d", eventsB, projectionsB)
	}
	res = postReview(fmt.Sprintf("/reviews/%d/reject", reviewID), url.Values{"reason": {"отклоняю cross-container"}})
	if res.Code != http.StatusOK {
		t.Fatalf("cross-container reject handler = %d; body=%s", res.Code, res.Body.String())
	}
}
