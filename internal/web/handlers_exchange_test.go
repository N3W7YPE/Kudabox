package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"kudabox/internal/containers"
	"kudabox/internal/domain"
	"kudabox/internal/exchange"
	"kudabox/internal/leases"
)

func TestExchangeRBACAccountantOnly(t *testing.T) {
	tests := []struct {
		role   string
		action string
		wantOK bool
	}{
		{RoleAccountant, ActionSendExchange, true},
		{RoleAccountant, ActionRefreshExchange, true},
		{RoleLeaseManager, ActionSendExchange, false},
		{RoleLeaseManager, ActionRefreshExchange, false},
		{RoleTerminalWorker, ActionSendExchange, false},
		{RoleTerminalWorker, ActionRefreshExchange, false},
		{RoleDispatcher, ActionSendExchange, false},
		{RoleDispatcher, ActionRefreshExchange, false},
	}

	for _, tc := range tests {
		err := Authorize(tc.role, tc.action, RecordScope{})
		if tc.wantOK && err != nil {
			t.Fatalf("Authorize(%s, %s) unexpected error: %v", tc.role, tc.action, err)
		}
		if !tc.wantOK && err == nil {
			t.Fatalf("Authorize(%s, %s) = nil, want ErrForbidden", tc.role, tc.action)
		}
	}
}

func TestAccrualsTemplateExchangeControlsZeroAndNonZero(t *testing.T) {
	var buf bytes.Buffer
	err := accrualsTemplate.ExecuteTemplate(&buf, "layout", accrualsPageData{
		Title:           "Начисления — Kudabox",
		RoleLabel:       "Бухгалтер",
		IntegrationMode: "mock",
		CanExchange:     true,
		CSRFToken:       "csrf-tok",
		FormToken:       "form-tok",
		Accruals: []accrualRowView{
			{
				ID:               1,
				Number:           "A-0001",
				Kind:             "ORIGINAL",
				KindLabel:        "Исходное",
				ContainerNumber:  "CSQU3054383",
				Lessee:           "ООО Альфа",
				PeriodText:       "2026-12-03 — 2026-12-10 (до возврата)",
				TotalText:        "7 320,00 ₽",
				TotalMinor:       732000,
				CanSendExchange:  true,
				OperationVersion: 0,
			},
			{
				ID:                   2,
				Number:               "A-0002",
				Kind:                 "ORIGINAL",
				KindLabel:            "Исходное",
				ContainerNumber:      "MSCU1234567",
				Lessee:               "ООО Нулевая",
				PeriodText:           "2026-12-03 (0 дн.)",
				TotalText:            "0,00 ₽",
				TotalMinor:           0,
				CanSendExchange:      false,
				HasExchange:          true,
				ExchangeMode:         "mock",
				CorrelationID:        "corr-zero",
				TransportStatusLabel: "Требует сверки",
				DocumentStatusLabel:  "Не найден",
				OperationVersion:     3,
			},
		},
	})
	if err != nil {
		t.Fatalf("render accruals template: %v", err)
	}
	body := buf.String()

	for _, want := range []string{
		`data-integration-mode="mock"`,
		`Режим 1С: mock (демо-заглушка)`,
		`action="/accruals/1/exchange/send"`,
		`Передать в 1С`,
		`name="csrf_token" value="csrf-tok"`,
		`name="operation_version" value="0"`,
		`name="form_token" value="form-tok"`,
		`Нулевое начисление (в 1С не передаётся)`,
		`action="/accruals/2/exchange/refresh"`,
		`Обновить статус`,
		`name="operation_version" value="3"`,
		`Требует сверки`,
		`Режим: mock`,
		`Не найден`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("rendered accruals page missing %q", want)
		}
	}
	if strings.Contains(body, `action="/accruals/2/exchange/send"`) {
		t.Errorf("zero accrual unexpectedly rendered send form: %s", body)
	}
}

type fakeMock1CForWeb struct {
	mu            sync.Mutex
	postCalls     atomic.Int64
	byKey         map[string]map[string]any
	seq           int
	forceMissing  bool
	forceMismatch bool
}

func newFakeMock1CForWeb() *fakeMock1CForWeb {
	return &fakeMock1CForWeb{
		byKey: make(map[string]map[string]any),
	}
}

func (m *fakeMock1CForWeb) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /accruals", func(w http.ResponseWriter, r *http.Request) {
		m.postCalls.Add(1)
		raw, _ := io.ReadAll(r.Body)
		var payload map[string]any
		if err := json.Unmarshal(raw, &payload); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		idemKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
		corrID := strings.TrimSpace(r.Header.Get("X-Correlation-Id"))
		extID, _ := payload["externalId"].(string)
		sum := sha256.Sum256(raw)
		hash := hex.EncodeToString(sum[:])

		m.mu.Lock()
		defer m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")

		if m.forceMismatch {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"mode":            "mock",
				"correlationId":   corrID,
				"externalId":      extID,
				"transportStatus": "needs_reconciliation",
				"documentStatus":  "unknown",
				"code":            "payload_mismatch",
				"error":           "idempotency key reused with different payload",
			})
			return
		}

		if existing, ok := m.byKey[idemKey]; ok {
			if existing["payloadHash"] != hash {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"mode":            "mock",
					"correlationId":   corrID,
					"externalId":      extID,
					"transportStatus": "needs_reconciliation",
					"code":            "payload_mismatch",
					"error":           "payload mismatch",
				})
				return
			}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(existing)
			return
		}

		m.seq++
		inv := fmt.Sprintf("DEMO-%04d", m.seq)
		ref := fmt.Sprintf("mock-invoice-%04d", m.seq)
		item := map[string]any{
			"mode":                       "mock",
			"correlationId":              corrID,
			"externalId":                 extID,
			"payloadHash":                hash,
			"transportStatus":            "accepted_by_transport",
			"documentStatus":             "issued",
			"firstObservedInvoiceNumber": inv,
			"firstObservedRefKey":        ref,
			"currentInvoiceNumber":       inv,
			"currentRefKey":              ref,
		}
		m.byKey[idemKey] = item
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(item)
	})

	mux.HandleFunc("GET /invoices/by-accrual/{external_id}", func(w http.ResponseWriter, r *http.Request) {
		extID := strings.TrimSpace(r.PathValue("external_id"))
		m.mu.Lock()
		defer m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if m.forceMissing {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"mode":           "mock",
				"externalId":     extID,
				"code":           "not_found",
				"documentStatus": "missing",
				"error":          "invoice not found",
			})
			return
		}
		item, ok := m.byKey[extID]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"mode":           "mock",
				"externalId":     extID,
				"code":           "not_found",
				"documentStatus": "missing",
				"error":          "invoice not found",
			})
			return
		}
		_ = json.NewEncoder(w).Encode(item)
	})
	return mux
}

func startExchangeTestServer(t *testing.T, pool *pgxpool.Pool, exSvc *exchange.Service) string {
	t.Helper()
	store := containers.NewStore(pool)
	gw := containers.NewGateway(pool, store)
	deps := Deps{
		DB:       pool,
		Store:    store,
		Gateway:  gw,
		Leases:   leases.NewStore(pool, gw, store, leases.DefaultTerms()),
		Exchange: exSvc,
		PhotoDir: t.TempDir(),
	}
	ts := startTestServer(t, withMiddleware(deps, routesMux(deps)))
	return ts.URL
}

func seedAccrualForWebExchange(t *testing.T, pool *pgxpool.Pool, containerNum string, rateMinor int64, issuedOn, returnedOn time.Time) int64 {
	t.Helper()
	ctx := context.Background()
	store := containers.NewStore(pool)
	gw := containers.NewGateway(pool, store)
	lStore := leases.NewStore(pool, gw, store, leases.DefaultTerms())
	authorID := lookupUserID(t, pool, "lease_mgr")
	facilityID := lookupFacilityID(t, pool, "terminal-severny")
	containerID := createFixtureContainer(t, pool, containerNum, "45G1")

	invPayload, err := json.Marshal(domain.InventoryConfirmedPayload{
		LocationMode:   "at_facility",
		FacilityID:     &facilityID,
		LastFacilityID: &facilityID,
		LoadStatus:     "empty",
		TripStatus:     "none",
		TechCondition:  "ok",
	})
	if err != nil {
		t.Fatalf("marshal inventory payload: %v", err)
	}
	if err := gw.WithCommand(ctx, containerID, containers.Actor{ID: authorID, Role: RoleDispatcher}, func(tx *containers.Tx, locked containers.Container) error {
		_, _, appendErr := store.AppendEvent(ctx, tx, locked.ID, authorID, "inventory", "exch-web-seed-"+containerNum, "exch-web-seed-"+containerNum, domain.Event{
			Type:     domain.EventInventoryConfirmed,
			Planned:  domain.Actual,
			FactDate: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
			Reason:   "Начальная сверка",
			Payload:  invPayload,
		})
		return appendErr
	}); err != nil {
		t.Fatalf("seed inventory: %v", err)
	}

	leaseID, err := lStore.Issue(ctx, containerID, "ООО Тест 1С", issuedOn, 2, rateMinor, authorID)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	res, err := lStore.Return(ctx, leaseID, returnedOn, facilityID, "empty", authorID)
	if err != nil {
		t.Fatalf("Return: %v", err)
	}
	return res.AccrualID
}

func formFieldForAction(t *testing.T, body, actionPath, fieldName string) string {
	t.Helper()
	formRe := regexp.MustCompile(`(?s)<form[^>]*action="` + regexp.QuoteMeta(actionPath) + `"[^>]*>(.*?)</form>`)
	m := formRe.FindStringSubmatch(body)
	if len(m) != 2 {
		t.Fatalf("form with action %q not found in body", actionPath)
	}
	return hiddenInputValue(t, m[1], fieldName)
}

func TestAccrualsPageShowsExchangeHistoryAndPayloadsOnlyForFinancialRoles(t *testing.T) {
	pool := startWebTestDB(t)
	ctx := context.Background()
	accrualID := seedAccrualForWebExchange(t, pool, "CSQU3054383", 120000,
		time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC))

	fakeMock := newFakeMock1CForWeb()
	mockSrv := httptest.NewServer(fakeMock.handler())
	defer mockSrv.Close()

	exSvc, err := exchange.NewService(pool, exchange.Config{
		Mode:    exchange.ModeMock,
		MockURL: mockSrv.URL,
	})
	if err != nil {
		t.Fatalf("exchange.NewService: %v", err)
	}
	baseURL := startExchangeTestServer(t, pool, exSvc)

	acc := newBrowser()
	loginClient(t, acc, baseURL, "accountant", testDemoPassword)
	csrf := sessionCSRFForUser(t, pool, "accountant")

	sendPath := "/accruals/" + strconv.FormatInt(accrualID, 10) + "/exchange/send"
	refreshPath := "/accruals/" + strconv.FormatInt(accrualID, 10) + "/exchange/refresh"
	filterURL := baseURL + "/accruals?container=CSQU3054383"

	// Before send: responsive card shows breakdown and explicit not-sent state.
	resp, initialBody := getWithClient(t, acc, filterURL)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("initial GET /accruals status = %d, want 200", resp.StatusCode)
	}
	for _, want := range []string{
		`class="accrual-card"`,
		`Не отправлялось`,
		`2026-12-03 — 2026-12-10 (до возврата)`,
		`5 / 2`,
		`1 200,00 ₽`,
		`6 000,00 ₽`,
		`1 320,00 ₽`,
		`7 320,00 ₽`,
		`action="` + sendPath + `"`,
	} {
		if !strings.Contains(initialBody, want) {
			t.Fatalf("initial GET /accruals missing %q", want)
		}
	}
	if strings.Contains(initialBody, "request_payload") || strings.Contains(initialBody, "response_payload") {
		t.Fatalf("unsent accrual rendered exchange payload blocks")
	}

	sendVersion := formFieldForAction(t, initialBody, sendPath, "operation_version")
	sendFormToken := formFieldForAction(t, initialBody, sendPath, "form_token")
	resp = postForm(t, acc, baseURL+sendPath, url.Values{
		"csrf_token":        {csrf},
		"operation_version": {sendVersion},
		"form_token":        {sendFormToken},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("valid send status = %d, want 303", resp.StatusCode)
	}

	rec, err := exSvc.GetByAccrualID(ctx, accrualID)
	if err != nil {
		t.Fatalf("GetByAccrualID: %v", err)
	}
	if rec.CorrelationID == "" {
		t.Fatalf("exchange correlation id is empty")
	}

	resp, afterSendBody := getWithClient(t, acc, filterURL)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /accruals after send status = %d, want 200", resp.StatusCode)
	}
	for _, want := range []string{
		`data-integration-mode="mock"`,
		`class="accrual-card"`,
		`data-exchange-mode="mock"`,
		`badge-mock`,
		`Выставлен`,
		`Документ получен`,
		`Режим: mock`,
		`Счёт: DEMO-0001`,
		rec.CorrelationID,
		`<details>`,
		`Запрос в 1С (request_payload)`,
		`Ответ 1С (response_payload)`,
		`ответ не сохранён`,
		`action="` + refreshPath + `"`,
		`Обновить статус`,
	} {
		if !strings.Contains(afterSendBody, want) {
			t.Fatalf("GET /accruals after send missing %q", want)
		}
	}
	if !regexp.MustCompile(`Счёт: DEMO-[^< (]+`).MatchString(afterSendBody) {
		t.Fatalf("smoke invoice extraction pattern «Счёт: DEMO-…» not found")
	}
	unescapedSend := html.UnescapeString(afterSendBody)
	for _, want := range []string{
		"\n  \"",
		`"externalId": "accrual-`,
		`"containerNumber": "CSQU3054383"`,
		`"documentStatus": "issued"`,
		`"correlationId": "` + rec.CorrelationID + `"`,
	} {
		if !strings.Contains(unescapedSend, want) {
			t.Fatalf("GET /accruals after send missing pretty payload content %q", want)
		}
	}

	refreshVersion := formFieldForAction(t, afterSendBody, refreshPath, "operation_version")
	refreshFormToken := formFieldForAction(t, afterSendBody, refreshPath, "form_token")
	resp = postForm(t, acc, baseURL+refreshPath, url.Values{
		"csrf_token":        {csrf},
		"operation_version": {refreshVersion},
		"form_token":        {refreshFormToken},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("valid refresh status = %d, want 303", resp.StatusCode)
	}

	resp, finalBody := getWithClient(t, acc, filterURL)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /accruals after refresh status = %d, want 200", resp.StatusCode)
	}
	if strings.Count(finalBody, "<details>") < 3 {
		t.Fatalf("final /accruals expected request + 2 response payload <details>, got %d", strings.Count(finalBody, "<details>"))
	}
	if strings.Count(finalBody, "Ответ 1С (response_payload)") < 2 {
		t.Fatalf("final /accruals expected 2 response payload entries, got %d", strings.Count(finalBody, "Ответ 1С (response_payload)"))
	}

	// Legacy/NULL response_payload rows show «ответ не сохранён».
	var nullResponses int
	if err := pool.QueryRow(ctx, `
SELECT count(*)
FROM exchange_record_history h
JOIN exchange_records r ON r.id = h.exchange_record_id
WHERE r.accrual_id = $1 AND h.response_payload IS NULL`, accrualID).Scan(&nullResponses); err != nil {
		t.Fatalf("count NULL response_payload rows: %v", err)
	}
	if nullResponses == 0 {
		t.Fatalf("expected initial claim history row with NULL response_payload")
	}
	if !strings.Contains(finalBody, "ответ не сохранён") {
		t.Fatalf("final /accruals missing «ответ не сохранён» for NULL response_payload row")
	}

	// Non-financial roles keep getting 403 and never receive payload content.
	for _, username := range []string{"dispatcher", "terminal"} {
		client := newBrowser()
		loginClient(t, client, baseURL, username, testDemoPassword)
		resp, deniedBody := getWithClient(t, client, filterURL)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("%s GET /accruals status = %d, want 403", username, resp.StatusCode)
		}
		for _, forbidden := range []string{"request_payload", "response_payload", rec.CorrelationID} {
			if strings.Contains(deniedBody, forbidden) {
				t.Fatalf("%s 403 /accruals body leaked %q", username, forbidden)
			}
		}
	}
}

func TestExchangeHTTPFlowZeroAccrualTokensStaleNotFoundAndPayloadMismatch(t *testing.T) {
	pool := startWebTestDB(t)
	ctx := context.Background()

	// Seed 1) non-zero accrual, 2) zero-total accrual (same-day return within 0 paid days), 3) accrual for missing/mismatch tests.
	nonZeroID := seedAccrualForWebExchange(t, pool, "CSQU3054383", 120000,
		time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC))
	zeroID := seedAccrualForWebExchange(t, pool, "MSCU1234567", 120000,
		time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 3, 14, 0, 0, 0, time.UTC))
	extraID := seedAccrualForWebExchange(t, pool, "TEMU1234560", 120000,
		time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC))

	fakeMock := newFakeMock1CForWeb()
	mockSrv := httptest.NewServer(fakeMock.handler())
	defer mockSrv.Close()

	exSvc, err := exchange.NewService(pool, exchange.Config{
		Mode:    exchange.ModeMock,
		MockURL: mockSrv.URL,
	})
	if err != nil {
		t.Fatalf("exchange.NewService: %v", err)
	}
	baseURL := startExchangeTestServer(t, pool, exSvc)

	acc := newBrowser()
	loginClient(t, acc, baseURL, "accountant", testDemoPassword)
	csrf := sessionCSRFForUser(t, pool, "accountant")

	// 1. Zero accrual & mock badge: send button hidden in /accruals, mock badge rendered, direct POST rejected with 400 and clear Russian message.
	_, listBody := getWithClient(t, acc, baseURL+"/accruals")
	for _, want := range []string{
		`data-integration-mode="mock"`,
		`Режим 1С: mock (демо-заглушка)`,
		`Не отправлялось`,
		`Передать в 1С`,
		`Нулевое начисление (в 1С не передаётся)`,
	} {
		if !strings.Contains(listBody, want) {
			t.Fatalf("GET /accruals missing %q", want)
		}
	}
	zeroSendPath := "/accruals/" + strconv.FormatInt(zeroID, 10) + "/exchange/send"
	if strings.Contains(listBody, `action="`+zeroSendPath+`"`) {
		t.Fatalf("zero accrual must not expose send form")
	}

	// 1a. Non-accountant role (terminal_worker) gets 403 on both send and refresh.
	sendPath := "/accruals/" + strconv.FormatInt(nonZeroID, 10) + "/exchange/send"
	refreshPath := "/accruals/" + strconv.FormatInt(nonZeroID, 10) + "/exchange/refresh"
	terminal := newBrowser()
	loginClient(t, terminal, baseURL, "terminal", testDemoPassword)
	terminalCSRF := sessionCSRFForUser(t, pool, "terminal")

	for _, endpoint := range []string{sendPath, refreshPath} {
		resp := postForm(t, terminal, baseURL+endpoint, url.Values{
			"csrf_token":        {terminalCSRF},
			"operation_version": {"0"},
			"form_token":        {"term-tok"},
		})
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("terminal_worker POST %s status = %d, want 403", endpoint, resp.StatusCode)
		}
	}

	// 1b. Missing or invalid csrf_token gets 403 on both send and refresh.
	for _, endpoint := range []string{sendPath, refreshPath} {
		for _, tc := range []struct {
			name string
			vals url.Values
		}{
			{
				name: "missing csrf_token",
				vals: url.Values{
					"operation_version": {"0"},
					"form_token":        {"no-csrf-tok"},
				},
			},
			{
				name: "invalid csrf_token",
				vals: url.Values{
					"csrf_token":        {"invalid-csrf-token"},
					"operation_version": {"0"},
					"form_token":        {"bad-csrf-tok"},
				},
			},
		} {
			resp := postForm(t, acc, baseURL+endpoint, tc.vals)
			resp.Body.Close()
			if resp.StatusCode != http.StatusForbidden {
				t.Fatalf("%s POST %s status = %d, want 403", tc.name, endpoint, resp.StatusCode)
			}
		}
	}

	resp := postForm(t, acc, baseURL+zeroSendPath, url.Values{
		"csrf_token":        {csrf},
		"operation_version": {"0"},
		"form_token":        {"zero-tok-1"},
	})
	zeroErrBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("zero accrual send status = %d, want 400", resp.StatusCode)
	}
	if !strings.Contains(string(zeroErrBytes), "Нулевое начисление") {
		t.Fatalf("zero accrual error missing Russian explanation: %s", string(zeroErrBytes))
	}
	if fakeMock.postCalls.Load() != 0 {
		t.Fatalf("mock1c called %d times on zero accrual, want 0", fakeMock.postCalls.Load())
	}

	// 2. Non-zero accrual: form carries csrf_token, operation_version, form_token; missing/invalid tokens rejected.
	sendVersion := formFieldForAction(t, listBody, sendPath, "operation_version")
	sendFormToken := formFieldForAction(t, listBody, sendPath, "form_token")
	if sendVersion != "0" {
		t.Fatalf("initial operation_version = %q, want 0", sendVersion)
	}

	// Missing form_token -> 400.
	resp = postForm(t, acc, baseURL+sendPath, url.Values{
		"csrf_token":        {csrf},
		"operation_version": {sendVersion},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("missing form_token status = %d, want 400", resp.StatusCode)
	}

	// Missing operation_version -> 400.
	resp = postForm(t, acc, baseURL+sendPath, url.Values{
		"csrf_token": {csrf},
		"form_token": {sendFormToken},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("missing operation_version status = %d, want 400", resp.StatusCode)
	}

	// Valid send -> 303 redirect to /accruals, mock1c called once.
	resp = postForm(t, acc, baseURL+sendPath, url.Values{
		"csrf_token":        {csrf},
		"operation_version": {sendVersion},
		"form_token":        {sendFormToken},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("valid send status = %d, want 303", resp.StatusCode)
	}
	if fakeMock.postCalls.Load() != 1 {
		t.Fatalf("mock1c postCalls = %d, want 1", fakeMock.postCalls.Load())
	}

	// Stale operation_version (0) on send -> 409 Conflict, NO duplicate send.
	resp = postForm(t, acc, baseURL+sendPath, url.Values{
		"csrf_token":        {csrf},
		"operation_version": {"0"},
		"form_token":        {"stale-tok-2"},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("stale send status = %d, want 409", resp.StatusCode)
	}
	if fakeMock.postCalls.Load() != 1 {
		t.Fatalf("stale send triggered duplicate mock1c POST: postCalls=%d", fakeMock.postCalls.Load())
	}

	// 3. Refresh with valid tokens vs stale version -> 409; remote missing -> 303 + /accruals shows "Не найден" (no 404).
	_, afterSendBody := getWithClient(t, acc, baseURL+"/accruals")
	for _, want := range []string{
		`data-integration-mode="mock"`,
		`Режим 1С: mock (демо-заглушка)`,
		`Выставлен`,
		`Документ получен`,
		`Режим: mock`,
		`DEMO-0001`,
		`action="` + refreshPath + `"`,
		`Обновить статус`,
	} {
		if !strings.Contains(afterSendBody, want) {
			t.Fatalf("GET /accruals after send missing %q", want)
		}
	}
	refreshVersion := formFieldForAction(t, afterSendBody, refreshPath, "operation_version")
	refreshFormToken := formFieldForAction(t, afterSendBody, refreshPath, "form_token")

	// Stale refresh version -> 409.
	resp = postForm(t, acc, baseURL+refreshPath, url.Values{
		"csrf_token":        {csrf},
		"operation_version": {"0"},
		"form_token":        {refreshFormToken},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("stale refresh status = %d, want 409", resp.StatusCode)
	}

	// Valid refresh -> 303 redirect to /accruals.
	resp = postForm(t, acc, baseURL+refreshPath, url.Values{
		"csrf_token":        {csrf},
		"operation_version": {refreshVersion},
		"form_token":        {refreshFormToken},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("valid refresh status = %d, want 303", resp.StatusCode)
	}

	// Local missing exchange record on refresh -> 404.
	localMissingRefresh := "/accruals/" + strconv.FormatInt(extraID, 10) + "/exchange/refresh"
	resp = postForm(t, acc, baseURL+localMissingRefresh, url.Values{
		"csrf_token":        {csrf},
		"operation_version": {"0"},
		"form_token":        {"local-missing-tok"},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("refresh for missing local exchange record status = %d, want 404", resp.StatusCode)
	}

	// Payload mismatch (409 from 1C) on extraID -> 409 Conflict from HTTP handler, creating local exchange record.
	fakeMock.forceMismatch = true
	extraSendPath := "/accruals/" + strconv.FormatInt(extraID, 10) + "/exchange/send"
	resp = postForm(t, acc, baseURL+extraSendPath, url.Values{
		"csrf_token":        {csrf},
		"operation_version": {"0"},
		"form_token":        {"mismatch-tok"},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("payload_mismatch send status = %d, want 409", resp.StatusCode)
	}
	fakeMock.forceMismatch = false

	// Now extraID has a local exchange_records row, and 1C has no invoice for it (not_found / missing).
	// Refresh must NOT return 404; it redirects 303 to /accruals where "Не найден" is shown.
	_, beforeMissingRefresh := getWithClient(t, acc, baseURL+"/accruals")
	extraRefreshPath := "/accruals/" + strconv.FormatInt(extraID, 10) + "/exchange/refresh"
	extraRefreshVersion := formFieldForAction(t, beforeMissingRefresh, extraRefreshPath, "operation_version")
	extraRefreshToken := formFieldForAction(t, beforeMissingRefresh, extraRefreshPath, "form_token")

	fakeMock.forceMissing = true
	resp = postForm(t, acc, baseURL+extraRefreshPath, url.Values{
		"csrf_token":        {csrf},
		"operation_version": {extraRefreshVersion},
		"form_token":        {extraRefreshToken},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("remote not_found refresh status = %d, want 303 redirect (no 404)", resp.StatusCode)
	}
	fakeMock.forceMissing = false

	resp, afterMissingBody := getWithClient(t, acc, baseURL+"/accruals")
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /accruals after missing refresh = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(afterMissingBody, "Не найден") {
		t.Fatalf("/accruals missing expected status «Не найден» after 1C 404")
	}
	if _, err := exSvc.GetByAccrualID(ctx, extraID); err != nil {
		t.Fatalf("GetByAccrualID(extraID) = %v", err)
	}
}
