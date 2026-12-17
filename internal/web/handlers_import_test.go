package web

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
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

type importPreviewRow struct {
	Status  string
	Name    string
	Value   string
	Checked bool
}

var (
	importPreviewRowPattern        = regexp.MustCompile(`(?s)<tr data-status="([^"]+)">(.*?)</tr>`)
	importCheckboxTagPattern       = regexp.MustCompile(`<input[^>]*type="checkbox"[^>]*>`)
	importCheckboxNameValuePattern = regexp.MustCompile(`name="([^"]+)"[^>]*value="([^"]+)"`)
	importBackLinkPattern          = regexp.MustCompile(`<a[^>]*href="/containers"[^>]*>\s*← К парку контейнеров\s*</a>`)
)

func assertImportBackLink(t *testing.T, stage, body string) {
	t.Helper()
	if !importBackLinkPattern.MatchString(body) {
		t.Errorf("%s missing back link to /containers", stage)
	}
}

func importMainContent(t *testing.T, body string) string {
	t.Helper()
	if got := strings.Count(body, "<main"); got != 1 {
		t.Fatalf("page has %d <main> elements, want exactly 1", got)
	}
	const mainOpen = `<main id="main" class="app-main"`
	start := strings.Index(body, mainOpen)
	if start < 0 {
		t.Fatalf("page missing layout main %q", mainOpen)
	}
	rest := body[start:]
	end := strings.Index(rest, "</main>")
	if end < 0 {
		t.Fatalf("layout main is not closed")
	}
	return rest[:end]
}

func assertImportShell(t *testing.T, body, roleLabel string) {
	t.Helper()
	for _, want := range []string{
		`<div class="app-shell">`,
		`<aside class="sidebar" aria-label="Боковая навигация">`,
		`<header class="topbar">`,
		`class="topbar-search" role="search" action="/containers" method="get"`,
		`id="shell_q" name="q"`,
		`action="/logout" method="post"`,
		`data-theme-toggle`,
		roleLabel,
		`href="/containers"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("import page missing shell markup %q", want)
		}
	}
}

func assertImportSubnav(t *testing.T, inner, currentHref string) {
	t.Helper()
	const navOpen = `<nav class="top-nav" aria-label="Импорт">`
	start := strings.Index(inner, navOpen)
	if start < 0 {
		t.Fatalf("import content missing shared import subnav")
	}
	rest := inner[start:]
	end := strings.Index(rest, "</nav>")
	if end < 0 {
		t.Fatalf("import subnav is not closed")
	}
	nav := rest[:end]
	if currentHref == "/imports/registry" {
		for _, want := range []string{
			`<a href="/imports/registry" aria-current="page">Реестр</a>`,
			`<a href="/imports/events">События</a>`,
		} {
			if !strings.Contains(nav, want) {
				t.Errorf("registry subnav missing %q: %s", want, nav)
			}
		}
		return
	}
	for _, want := range []string{
		`<a href="/imports/registry">Реестр</a>`,
		`<a href="/imports/events" aria-current="page">События</a>`,
	} {
		if !strings.Contains(nav, want) {
			t.Errorf("events subnav missing %q: %s", want, nav)
		}
	}
}

func TestImportPagesRenderInsideAppShell(t *testing.T) {
	registryHandler, err := NewRegistryImportHandler(imports.NewRegistryImporter(nil), func(*http.Request) (int64, string, error) {
		return 1, "dispatcher", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	eventsHandler, err := NewEventsImportHandler(imports.NewEventsImporter(nil), func(*http.Request) (int64, string, error) {
		return 1, "dispatcher", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name        string
		handler     http.Handler
		path        string
		title       string
		formAction  string
		currentHref string
	}{
		{"registry", registryHandler.Handler(), "/imports/registry", "Импорт реестра контейнеров", "/imports/registry/preview", "/imports/registry"},
		{"events", eventsHandler.Handler(), "/imports/events", "Импорт событий контейнеров", "/imports/events/preview", "/imports/events"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := httptest.NewRecorder()
			tc.handler.ServeHTTP(res, httptest.NewRequest(http.MethodGet, tc.path, nil))
			if res.Code != http.StatusOK {
				t.Fatalf("GET %s status = %d, want 200; body=%s", tc.path, res.Code, res.Body.String())
			}
			body := res.Body.String()
			if got := strings.Count(body, "<title>"); got != 1 {
				t.Errorf("GET %s <title> count = %d, want 1", tc.path, got)
			}
			if !strings.Contains(body, `<title>`+tc.title+`</title>`) {
				t.Errorf("GET %s missing title %q", tc.path, tc.title)
			}
			if !strings.Contains(body, `<link rel="stylesheet" href="/static/styles.css">`) {
				t.Errorf("GET %s missing stylesheet link", tc.path)
			}
			if !strings.Contains(body, `<meta name="htmx-config" content='{"includeIndicatorStyles":false}'>`) {
				t.Errorf("GET %s missing htmx config meta", tc.path)
			}
			assertImportShell(t, body, "Диспетчер")
			inner := importMainContent(t, body)
			if strings.Contains(inner, `<header class="topbar">`) {
				t.Errorf("GET %s shell topbar nested inside layout main", tc.path)
			}
			assertImportSubnav(t, inner, tc.currentHref)
			for _, want := range []string{
				`<div class="import-page">`,
				`<h1>`,
				`<a href="/containers">← К парку контейнеров</a>`,
				`<form method="post" action="` + tc.formAction + `"`,
				`enctype="multipart/form-data"`,
				`hx-target="main"`,
				`hx-select="main"`,
				`name="csrf_token"`,
			} {
				if !strings.Contains(inner, want) {
					t.Errorf("GET %s layout main missing import content %q", tc.path, want)
				}
			}
			for _, banned := range []string{
				`<script src="/static/survey.js"`,
				`<script src="/static/scan.js"`,
			} {
				if strings.Contains(body, banned) {
					t.Errorf("GET %s must not include %s", tc.path, banned)
				}
			}
		})
	}

	darkReq := httptest.NewRequest(http.MethodGet, "/imports/registry", nil)
	darkReq.AddCookie(&http.Cookie{Name: ThemeCookieName, Value: "dark"})
	darkRes := httptest.NewRecorder()
	registryHandler.Handler().ServeHTTP(darkRes, darkReq)
	if darkRes.Code != http.StatusOK || !strings.Contains(darkRes.Body.String(), `data-theme="dark"`) {
		t.Errorf("GET /imports/registry with dark cookie status=%d missing data-theme=dark", darkRes.Code)
	}
}

func TestImportForbiddenPagesRenderWithoutShellForms(t *testing.T) {
	registryHandler, err := NewRegistryImportHandler(imports.NewRegistryImporter(nil), func(*http.Request) (int64, string, error) {
		return 2, "lease_manager", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	eventsHandler, err := NewEventsImportHandler(imports.NewEventsImporter(nil), func(*http.Request) (int64, string, error) {
		return 2, "lease_manager", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		handler http.Handler
		path    string
	}{
		{"registry", registryHandler.Handler(), "/imports/registry"},
		{"events", eventsHandler.Handler(), "/imports/events"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := httptest.NewRecorder()
			tc.handler.ServeHTTP(res, httptest.NewRequest(http.MethodGet, tc.path, nil))
			if res.Code != http.StatusForbidden {
				t.Fatalf("GET %s status = %d, want 403", tc.path, res.Code)
			}
			body := res.Body.String()
			for _, banned := range []string{
				"<form",
				`action="/logout"`,
				`id="shell_q"`,
				`class="topbar-search"`,
				`class="app-shell"`,
				`survey.js`,
				`scan.js`,
			} {
				if strings.Contains(body, banned) {
					t.Errorf("GET %s forbidden body must not contain %q", tc.path, banned)
				}
			}
			if !strings.Contains(body, "Недостаточно прав") {
				t.Errorf("GET %s forbidden body missing error message", tc.path)
			}
			if !strings.Contains(body, `← К парку контейнеров`) {
				t.Errorf("GET %s forbidden body missing back link", tc.path)
			}
			_ = importMainContent(t, body)
		})
	}
}

func parseImportPreviewRows(t *testing.T, body, checkboxName string) []importPreviewRow {
	t.Helper()
	var rows []importPreviewRow
	for _, match := range importPreviewRowPattern.FindAllStringSubmatch(body, -1) {
		tag := importCheckboxTagPattern.FindString(match[2])
		if tag == "" {
			continue
		}
		nameValue := importCheckboxNameValuePattern.FindStringSubmatch(tag)
		if len(nameValue) != 3 {
			t.Fatalf("checkbox tag %q missing name/value", tag)
		}
		if nameValue[1] != checkboxName {
			t.Fatalf("checkbox name = %q, want %q", nameValue[1], checkboxName)
		}
		rows = append(rows, importPreviewRow{
			Status:  match[1],
			Name:    nameValue[1],
			Value:   nameValue[2],
			Checked: strings.Contains(tag, " checked"),
		})
	}
	return rows
}

func TestRegistryImportPreviewSummaryAndSafeSelection(t *testing.T) {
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
	mux := handler.Handler()

	upload := httptest.NewRecorder()
	mux.ServeHTTP(upload, httptest.NewRequest(http.MethodGet, "/imports/registry", nil))
	if upload.Code != http.StatusOK {
		t.Fatalf("GET /imports/registry status = %d, want 200", upload.Code)
	}
	uploadBody := upload.Body.String()
	assertImportBackLink(t, "registry upload", uploadBody)
	assertImportShell(t, uploadBody, "Диспетчер")
	assertImportSubnav(t, importMainContent(t, uploadBody), "/imports/registry")

	res := httptest.NewRecorder()
	mux.ServeHTTP(res, registryMultipartPreviewRequest(t, registryPreviewSummaryWorkbook(t)))
	if res.Code != http.StatusOK {
		t.Fatalf("preview status = %d, want 200; body=%s", res.Code, res.Body.String())
	}
	previewBody := res.Body.String()
	assertImportShell(t, previewBody, "Диспетчер")
	previewMain := importMainContent(t, previewBody)
	assertImportSubnav(t, previewMain, "/imports/registry")
	for _, want := range []string{
		`action="/imports/registry/confirm"`,
		"data-import-summary",
		`<div class="scroll">`,
	} {
		if !strings.Contains(previewMain, want) {
			t.Errorf("registry preview layout main missing %q", want)
		}
	}
	for _, want := range []string{
		"data-import-summary",
		`data-import-count="ok"`,
		`data-import-count="duplicate"`,
		`data-import-count="error"`,
		"Готова: 2",
		"Дубль: 1",
		"Ошибка: 1",
		`<div class="scroll">`,
	} {
		if !strings.Contains(previewBody, want) {
			t.Errorf("registry preview missing %q", want)
		}
	}
	for _, unwanted := range []string{
		`data-import-count="conflict"`,
		`data-import-count="invalid"`,
		"Конфликт:",
		"Некорректная строка:",
	} {
		if strings.Contains(previewBody, unwanted) {
			t.Errorf("registry preview unexpectedly contains %q", unwanted)
		}
	}
	assertImportBackLink(t, "registry preview", previewBody)
	if !regexp.MustCompile(`(?s)<div class="scroll">\s*<table`).MatchString(previewBody) {
		t.Error("registry preview table is not wrapped in .scroll")
	}

	rows := parseImportPreviewRows(t, previewBody, "row_id")
	if len(rows) != 4 {
		t.Fatalf("registry preview checkboxes = %d, want 4", len(rows))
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
	if statusCounts[imports.StatusOK] != 2 || statusCounts[imports.StatusDuplicate] != 1 ||
		statusCounts[imports.StatusError] != 1 || len(statusCounts) != 3 {
		t.Fatalf("registry preview row statuses = %v, want ok=2 duplicate=1 error=1", statusCounts)
	}
	if len(okRowIDs) != 2 {
		t.Fatalf("checked ok rows = %d, want 2", len(okRowIDs))
	}

	form := url.Values{"batch_id": {hiddenInputValue(t, previewBody, "batch_id")}}
	for _, id := range okRowIDs {
		form.Add("row_id", id)
	}
	req := httptest.NewRequest(http.MethodPost, "/imports/registry/confirm", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	confirm := httptest.NewRecorder()
	mux.ServeHTTP(confirm, req)
	if confirm.Code != http.StatusOK {
		t.Fatalf("confirm status = %d, want 200; body=%s", confirm.Code, confirm.Body.String())
	}
	confirmBody := confirm.Body.String()
	assertImportBackLink(t, "registry confirm", confirmBody)
	assertImportShell(t, confirmBody, "Диспетчер")
	confirmMain := importMainContent(t, confirmBody)
	assertImportSubnav(t, confirmMain, "/imports/registry")
	for _, want := range []string{
		`data-status="created"`,
		`<div class="scroll">`,
		`href="/imports/registry"`,
	} {
		if !strings.Contains(confirmMain, want) {
			t.Errorf("registry confirm layout main missing %q", want)
		}
	}
	if !strings.Contains(confirmBody, `data-status="created"`) {
		t.Errorf("registry confirm missing created outcome")
	}
	if !regexp.MustCompile(`(?s)<div class="scroll">\s*<table`).MatchString(confirmBody) {
		t.Errorf("registry confirm table is not wrapped in .scroll")
	}
}

func registryPreviewSummaryWorkbook(t *testing.T) []byte {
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
	} {
		if err := f.SetCellValue(sheet, cell, value); err != nil {
			t.Fatalf("set %s: %v", cell, err)
		}
	}
	for i, row := range [][2]string{
		{"20'DC", "CSQU3054383"},
		{"20'DC", "CSQU3050080"},
		{"20'DC", "CSQU3054383"},
		{"20'DC", "CSQU3054384"},
	} {
		if err := f.SetCellValue(sheet, fmt.Sprintf("B%d", i+2), row[0]); err != nil {
			t.Fatalf("set type row %d: %v", i+2, err)
		}
		if err := f.SetCellValue(sheet, fmt.Sprintf("C%d", i+2), row[1]); err != nil {
			t.Fatalf("set number row %d: %v", i+2, err)
		}
	}
	buf, err := f.WriteToBuffer()
	if err != nil {
		t.Fatalf("write workbook: %v", err)
	}
	return buf.Bytes()
}

func TestImportStatusCounts(t *testing.T) {
	got := importStatusCounts([]string{
		imports.StatusInvalid,
		imports.StatusError,
		imports.StatusConflict,
		imports.StatusDuplicate,
		imports.StatusOK,
		imports.StatusDuplicate,
		imports.StatusOK,
	})
	want := []importStatusCount{
		{Status: imports.StatusOK, Label: "Готова", Count: 2},
		{Status: imports.StatusDuplicate, Label: "Дубль", Count: 2},
		{Status: imports.StatusConflict, Label: "Конфликт", Count: 1},
		{Status: imports.StatusError, Label: "Ошибка", Count: 1},
		{Status: imports.StatusInvalid, Label: "Некорректная строка", Count: 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("importStatusCounts(all) = %+v, want %+v", got, want)
	}

	got = importStatusCounts([]string{imports.StatusError, imports.StatusOK, imports.StatusError})
	want = []importStatusCount{
		{Status: imports.StatusOK, Label: "Готова", Count: 1},
		{Status: imports.StatusError, Label: "Ошибка", Count: 2},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("importStatusCounts(nonzero) = %+v, want %+v", got, want)
	}

	if got := importStatusCounts(nil); len(got) != 0 {
		t.Fatalf("importStatusCounts(nil) = %+v, want empty", got)
	}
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
