package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"kudabox/internal/containers"
	"kudabox/internal/domain"
	"kudabox/internal/exchange"
)

func TestLeaseRBACBoundaries(t *testing.T) {
	tests := []struct {
		name   string
		role   string
		action string
		wantOK bool
	}{
		{"lease_manager can issue lease", RoleLeaseManager, ActionIssueLease, true},
		{"terminal_worker cannot issue lease", RoleTerminalWorker, ActionIssueLease, false},
		{"dispatcher cannot issue lease", RoleDispatcher, ActionIssueLease, false},
		{"accountant cannot issue lease", RoleAccountant, ActionIssueLease, false},

		{"terminal_worker can return lease", RoleTerminalWorker, ActionReturnLease, true},
		{"lease_manager cannot return lease", RoleLeaseManager, ActionReturnLease, false},
		{"dispatcher cannot return lease", RoleDispatcher, ActionReturnLease, false},
		{"accountant cannot return lease", RoleAccountant, ActionReturnLease, false},

		{"lease_manager can read accruals", RoleLeaseManager, ActionReadAccrual, true},
		{"accountant can read accruals", RoleAccountant, ActionReadAccrual, true},
		{"terminal_worker cannot read accruals", RoleTerminalWorker, ActionReadAccrual, false},
		{"dispatcher cannot read accruals", RoleDispatcher, ActionReadAccrual, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := Authorize(tc.role, tc.action, RecordScope{})
			if tc.wantOK && err != nil {
				t.Fatalf("Authorize(%s, %s) unexpected error: %v", tc.role, tc.action, err)
			}
			if !tc.wantOK && err == nil {
				t.Fatalf("Authorize(%s, %s) = nil, want ErrForbidden", tc.role, tc.action)
			}
		})
	}
}

func TestFormatMoneyMinor(t *testing.T) {
	cases := []struct {
		minor int64
		want  string
	}{
		{732000, "7 320,00 ₽"},
		{108197, "1 081,97 ₽"},
		{600000, "6 000,00 ₽"},
		{132000, "1 320,00 ₽"},
		{480000, "4 800,00 ₽"},
		{0, "0,00 ₽"},
	}
	for _, tc := range cases {
		if got := formatMoneyMinor(tc.minor, "RUB"); got != tc.want {
			t.Errorf("formatMoneyMinor(%d, RUB) = %q, want %q", tc.minor, got, tc.want)
		}
	}
}

func TestContainerCardTemplateRendersLeaseFormsByRole(t *testing.T) {
	baseData := containerCardPage{
		Title:        "CSQU3054383 - Kudabox",
		Number:       "CSQU3054383",
		RoleLabel:    "Менеджер по аренде",
		CSRFToken:    "csrf-1",
		FormToken:    "form-1",
		Version:      7,
		Facilities:   []facilityOption{{ID: 1, NameDisplay: "Терминал Северный", TypeLabel: "Терминал"}},
		FormErrors:   map[string]string{},
		LocationAxis: cardAxis{ValueCode: "at_facility", ValueLabel: "На площадке"},
		LoadAxis:     cardAxis{ValueCode: "empty", ValueLabel: "Порожний"},
		TripAxis:     cardAxis{ValueCode: "none", ValueLabel: "Нет"},
		TechAxis:     cardAxis{ValueCode: "ok", ValueLabel: "Исправен"},
	}

	t.Run("fresh lease issue form shows ruble input and empty hidden legacy", func(t *testing.T) {
		data := baseData
		data.CanIssueLease = true

		var buf bytes.Buffer
		if err := containerCardTemplate.ExecuteTemplate(&buf, "layout", data); err != nil {
			t.Fatalf("render fresh lease card template: %v", err)
		}
		body := buf.String()
		for _, want := range []string{
			`name="rate_rub" type="text" inputmode="decimal"`,
			`name="rate_minor" value=""`,
			"Ставка в день, ₽",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("fresh lease form missing %q", want)
			}
		}
		if strings.Contains(body, `value="120000"`) {
			t.Errorf("fresh lease form prefilled legacy minor value: %s", body)
		}
	})

	t.Run("lease manager sees issue form with csrf and version token and accruals link", func(t *testing.T) {
		data := baseData
		data.CanIssueLease = true
		data.CanReadAccrual = true
		data.LeaseIssueForm = leaseIssueFormState{
			Submitted: true,
			Lessee:    "ООО Тест",
			IssuedOn:  "2026-12-03",
			FreeDays:  "2",
			RateMinor: "120000",
			RateRub:   "1 200,00",
		}
		data.FormErrors = map[string]string{"lease-issue": "Ошибка проверки"}

		var buf bytes.Buffer
		if err := containerCardTemplate.ExecuteTemplate(&buf, "layout", data); err != nil {
			t.Fatalf("render card template: %v", err)
		}
		body := buf.String()
		for _, want := range []string{
			`action="/containers/CSQU3054383/lease/issue"`,
			`name="csrf_token" value="csrf-1"`,
			`name="operation_version" value="7"`,
			`name="form_token" value="form-1"`,
			`value="ООО Тест"`,
			`value="2026-12-03"`,
			`name="rate_rub" type="text" inputmode="decimal"`,
			`value="1 200,00"`,
			`name="rate_minor" value=""`,
			`Ошибка проверки`,
			`/accruals?container=CSQU3054383`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("rendered issue card missing %q", want)
			}
		}
		if strings.Contains(body, `value="120000"`) {
			t.Errorf("rendered issue card exposed legacy rate_minor value: %s", body)
		}
		if strings.Contains(body, `/return"`) {
			t.Errorf("lease manager card unexpectedly contains return form")
		}
	})

	t.Run("terminal worker sees return form without lease_id input or money exposure", func(t *testing.T) {
		data := baseData
		data.RoleLabel = "Сотрудник терминала"
		data.CanReturnLease = true
		data.ActiveLease = &activeLeaseView{ID: 42, IssuedOn: "2026-12-03"}
		data.LeaseReturnForm = leaseReturnFormState{
			ReturnedOn: "2026-12-10",
			FacilityID: 1,
			LoadStatus: "empty",
		}

		var buf bytes.Buffer
		if err := containerCardTemplate.ExecuteTemplate(&buf, "layout", data); err != nil {
			t.Fatalf("render card template: %v", err)
		}
		body := buf.String()
		for _, want := range []string{
			`action="/leases/42/return"`,
			`name="csrf_token" value="csrf-1"`,
			`name="operation_version" value="7"`,
			`name="returned_on"`,
			`name="facility_id"`,
			`name="load_status"`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("rendered return card missing %q", want)
			}
		}
		for _, forbidden := range []string{`lease/issue`, `/accruals`, `rate_minor`, `rate_rub`, `cost_minor`, `cost_rub`, `company_share_minor`, `company_share_rub`, `Финансы`} {
			if strings.Contains(body, forbidden) {
				t.Errorf("terminal return card exposed %q", forbidden)
			}
		}
	})

	t.Run("lease manager sees unavailability reason hints on card", func(t *testing.T) {
		tripData := baseData
		tripData.CanIssueLease = true
		tripData.TripAxis = cardAxis{ValueCode: "active", ValueLabel: "Активна", Extra: "Перевозка TRIP-2048"}
		var buf bytes.Buffer
		if err := containerCardTemplate.ExecuteTemplate(&buf, "layout", tripData); err != nil {
			t.Fatalf("render trip card: %v", err)
		}
		if !strings.Contains(buf.String(), "активное назначение на перевозку") {
			t.Errorf("trip card missing lease unavailability hint")
		}

		dmgData := baseData
		dmgData.CanIssueLease = true
		dmgData.TechAxis = cardAxis{ValueCode: "damaged", ValueLabel: "Повреждён"}
		buf.Reset()
		if err := containerCardTemplate.ExecuteTemplate(&buf, "layout", dmgData); err != nil {
			t.Fatalf("render damaged card: %v", err)
		}
		if !strings.Contains(buf.String(), "техническое состояние «Повреждён»") {
			t.Errorf("damaged card missing lease unavailability hint")
		}
	})
}

func TestAccrualsTemplateRendersFilters(t *testing.T) {
	var buf bytes.Buffer
	err := accrualsTemplate.ExecuteTemplate(&buf, "layout", accrualsPageData{
		Title:           "Начисления — Kudabox",
		RoleLabel:       "Бухгалтер",
		FilterContainer: "CSQU3054383",
		FilterKind:      "ORIGINAL",
		HasFilters:      true,
		Accruals: []accrualRowView{{
			ID:              1,
			Number:          "A-0001",
			Kind:            "ORIGINAL",
			KindLabel:       "Исходное",
			ContainerNumber: "CSQU3054383",
			Lessee:          "ООО Демо",
			DateFrom:        "2026-12-03",
			DateToExclusive: "2026-12-10",
			PeriodText:      "2026-12-03 — 2026-12-10 (до возврата)",
			PaidDays:        5,
			FreeDaysApplied: 2,
			RateText:        "1 200,00 ₽",
			BaseText:        "6 000,00 ₽",
			VatText:         "1 320,00 ₽",
			TotalText:       "7 320,00 ₽",
			DayRule:         "return_day_free",
			DayRuleLabel:    "День возврата не оплачивается",
			VatMode:         "vat_on_top",
			VatModeLabel:    "НДС сверху",
			TermsVersion:    "demo-return-day-free-v1",
			IssueEventID:    11,
			ReturnEventID:   12,
		}},
	})
	if err != nil {
		t.Fatalf("render accruals template: %v", err)
	}
	body := buf.String()
	for _, want := range []string{
		`action="/accruals"`,
		`name="container"`,
		`value="CSQU3054383"`,
		`name="kind"`,
		`A-0001`,
		`Исходное`,
		`2026-12-03 — 2026-12-10 (до возврата)`,
		`День возврата не оплачивается`,
		`НДС сверху`,
		`7 320,00 ₽`,
		`#event-11`,
		`#event-12`,
		`Сбросить`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("accruals page missing %q", want)
		}
	}
}

func TestAccrualsTemplateRendersCardBreakdownAndExchangePayloads(t *testing.T) {
	var buf bytes.Buffer
	err := accrualsTemplate.ExecuteTemplate(&buf, "layout", accrualsPageData{
		Title:           "Начисления — Kudabox",
		RoleLabel:       "Бухгалтер",
		IntegrationMode: "mock",
		CanExchange:     true,
		CSRFToken:       "csrf-tok",
		FormToken:       "form-tok",
		Accruals: []accrualRowView{{
			ID:                   7,
			Number:               "A-0007",
			Kind:                 "ORIGINAL",
			KindLabel:            "Исходное",
			ContainerNumber:      "CSQU3054383",
			Lessee:               "ООО Демо",
			PeriodText:           "2026-12-03 — 2026-12-10 (до возврата)",
			PaidDays:             5,
			FreeDaysApplied:      2,
			RateText:             "1 200,00 ₽",
			BaseText:             "6 000,00 ₽",
			VatText:              "1 320,00 ₽",
			TotalText:            "7 320,00 ₽",
			TotalMinor:           732000,
			CanSendExchange:      true,
			OperationVersion:     2,
			DayRule:              "return_day_free",
			DayRuleLabel:         "День возврата не оплачивается",
			VatMode:              "vat_on_top",
			VatModeLabel:         "НДС сверху",
			TermsVersion:         "demo-return-day-free-v1",
			IssueEventID:         11,
			ReturnEventID:        12,
			HasExchange:          true,
			ExchangeMode:         "mock",
			CorrelationID:        "exch-7-abcdef",
			TransportStatusLabel: "Документ получен",
			DocumentStatusLabel:  "Выставлен",
			FirstInvoiceNumber:   "DEMO-0007",
			CurrentInvoiceNumber: "DEMO-0007",
			Details: &exchange.ExchangeDetails{
				Record: exchange.Record{
					AccrualID:            7,
					ExternalID:           "accrual-7",
					Mode:                 exchange.ModeMock,
					CorrelationID:        "exch-7-abcdef",
					TransportState:       exchange.TransportDocumentKnown,
					DocumentState:        exchange.DocumentIssued,
					CurrentInvoiceNumber: "DEMO-0007",
				},
				RequestPayload: []byte(`{"externalId":"accrual-7","containerNumber":"CSQU3054383"}`),
				History: []exchange.ExchangeHistoryRow{
					{
						ObservedAt:     time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC),
						TransportState: exchange.TransportRequestInProgress,
						DocumentState:  exchange.DocumentUnknown,
						CorrelationID:  "exch-7-abcdef",
					},
					{
						ObservedAt:      time.Date(2026, 12, 17, 10, 1, 0, 0, time.UTC),
						TransportState:  exchange.TransportDocumentKnown,
						DocumentState:   exchange.DocumentIssued,
						InvoiceNumber:   "DEMO-0007",
						RefKey:          "mock-invoice-0007",
						CorrelationID:   "exch-7-abcdef",
						ResponsePayload: []byte(`{"mode":"mock","documentStatus":"issued","note":"<script>alert(1)</script>"}`),
					},
				},
			},
		}},
	})
	if err != nil {
		t.Fatalf("render accruals template: %v", err)
	}
	body := buf.String()
	for _, want := range []string{
		`<article class="accrual-card"`,
		`data-integration-mode="mock"`,
		`data-exchange-mode="mock"`,
		`badge-mock`,
		`A-0007`,
		`2026-12-03 — 2026-12-10 (до возврата)`,
		`5 / 2`,
		`1 200,00 ₽`,
		`6 000,00 ₽`,
		`1 320,00 ₽`,
		`7 320,00 ₽`,
		`#event-11`,
		`#event-12`,
		`Выставлен`,
		`Документ получен`,
		`Счёт: DEMO-0007`,
		`exch-7-abcdef`,
		`<details>`,
		`Запрос в 1С (request_payload)`,
		`Ответ 1С (response_payload)`,
		`ответ не сохранён`,
		`action="/accruals/7/exchange/send"`,
		`action="/accruals/7/exchange/refresh"`,
		`Обновить статус`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("accruals card missing %q", want)
		}
	}
	if strings.Contains(body, "<script>alert(1)</script>") {
		t.Errorf("response payload was not HTML-escaped")
	}
	if strings.Contains(body, "<style") || regexp.MustCompile(`(?i)\sstyle\s*=`).MatchString(body) {
		t.Errorf("accruals card contains inline style markup")
	}
	unescaped := html.UnescapeString(body)
	if !strings.Contains(unescaped, "{\n  \"externalId\": \"accrual-7\"") {
		t.Errorf("request payload not pretty-printed in <details>: %s", unescaped)
	}
	if !strings.Contains(unescaped, "\"documentStatus\": \"issued\"") {
		t.Errorf("response payload not pretty-printed in <details>")
	}
	if strings.Count(body, "<details>") < 2 {
		t.Errorf("expected request and response payload <details> blocks, got %d", strings.Count(body, "<details>"))
	}
}

func TestLeaseBrowserFlowRBACCSRFAndStaleVersion(t *testing.T) {
	pool := startWebTestDB(t)
	ctx := context.Background()

	store := containers.NewStore(pool)
	gw := containers.NewGateway(pool, store)
	dispatcherID := lookupUserID(t, pool, "dispatcher")
	northID := lookupFacilityID(t, pool, "terminal-severny")
	containerID := createFixtureContainer(t, pool, "CSQU3054383", "45G1")

	invPayload, err := json.Marshal(domain.InventoryConfirmedPayload{
		LocationMode:   "at_facility",
		FacilityID:     &northID,
		LastFacilityID: &northID,
		LoadStatus:     "empty",
		TripStatus:     "none",
		TechCondition:  "ok",
	})
	if err != nil {
		t.Fatalf("marshal inventory payload: %v", err)
	}
	if err := gw.WithCommand(ctx, containerID, containers.Actor{ID: dispatcherID, Role: RoleDispatcher}, func(tx *containers.Tx, locked containers.Container) error {
		_, _, appendErr := store.AppendEvent(ctx, tx, locked.ID, dispatcherID, "inventory", "lease-web-seed", "lease-web-seed", domain.Event{
			Type:     domain.EventInventoryConfirmed,
			Planned:  domain.Actual,
			FactDate: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
			Reason:   "Начальная сверка для аренды",
			Payload:  invPayload,
		})
		return appendErr
	}); err != nil {
		t.Fatalf("seed inventory event: %v", err)
	}

	baseURL := startContainerTestServer(t, pool)

	leaseMgr := newBrowser()
	loginClient(t, leaseMgr, baseURL, "lease_mgr", testDemoPassword)
	leaseMgrCSRF := sessionCSRFForUser(t, pool, "lease_mgr")

	terminal := newBrowser()
	loginClient(t, terminal, baseURL, "terminal", testDemoPassword)
	terminalCSRF := sessionCSRFForUser(t, pool, "terminal")

	// lease_mgr sees issue form on the container card with current operation_version.
	_, cardBody := getWithClient(t, leaseMgr, baseURL+"/containers/CSQU3054383")
	if !strings.Contains(cardBody, `action="/containers/CSQU3054383/lease/issue"`) {
		t.Fatalf("lease_mgr card missing issue form")
	}
	v1 := parseOperationVersion(t, cardBody)

	// Missing CSRF on issue -> 403.
	resp := postForm(t, leaseMgr, baseURL+"/containers/CSQU3054383/lease/issue", url.Values{
		"lessee":            {"ООО Демо Арендатор"},
		"issued_on":         {"2026-12-03"},
		"free_days":         {"2"},
		"rate_minor":        {"120000"},
		"operation_version": {v1},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("issue without CSRF status = %d, want 403", resp.StatusCode)
	}

	// Wrong role (terminal) cannot issue -> 403.
	resp = postForm(t, terminal, baseURL+"/containers/CSQU3054383/lease/issue", url.Values{
		"csrf_token":        {terminalCSRF},
		"lessee":            {"ООО Чужая Роль"},
		"issued_on":         {"2026-12-03"},
		"free_days":         {"2"},
		"rate_minor":        {"120000"},
		"operation_version": {v1},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("terminal issue status = %d, want 403", resp.StatusCode)
	}

	// Stale version on issue -> 409.
	resp = postForm(t, leaseMgr, baseURL+"/containers/CSQU3054383/lease/issue", url.Values{
		"csrf_token":        {leaseMgrCSRF},
		"lessee":            {"ООО Устаревшая Версия"},
		"issued_on":         {"2026-12-03"},
		"free_days":         {"2"},
		"rate_minor":        {"120000"},
		"operation_version": {"0"},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("issue stale version status = %d, want 409", resp.StatusCode)
	}

	// Bad date on issue -> 400 with preserved form input.
	resp = postForm(t, leaseMgr, baseURL+"/containers/CSQU3054383/lease/issue", url.Values{
		"csrf_token":        {leaseMgrCSRF},
		"lessee":            {"ООО Черновик"},
		"issued_on":         {"bad-date"},
		"free_days":         {"2"},
		"rate_minor":        {"120000"},
		"operation_version": {v1},
	})
	badIssueBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("issue bad date status = %d, want 400", resp.StatusCode)
	}
	if !strings.Contains(string(badIssueBody), "ООО Черновик") {
		t.Errorf("bad issue response did not preserve lessee input")
	}

	// Invalid form_token on issue -> 400.
	resp = postForm(t, leaseMgr, baseURL+"/containers/CSQU3054383/lease/issue", url.Values{
		"csrf_token":        {leaseMgrCSRF},
		"lessee":            {"ООО Битый Токен"},
		"issued_on":         {"2026-12-03"},
		"free_days":         {"2"},
		"rate_minor":        {"120000"},
		"operation_version": {v1},
		"form_token":        {"bad token!"},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("issue invalid form_token status = %d, want 400", resp.StatusCode)
	}

	// Missing operation_version on issue -> 400.
	resp = postForm(t, leaseMgr, baseURL+"/containers/CSQU3054383/lease/issue", url.Values{
		"csrf_token": {leaseMgrCSRF},
		"lessee":     {"ООО Без Версии"},
		"issued_on":  {"2026-12-03"},
		"free_days":  {"2"},
		"rate_minor": {"120000"},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("issue missing operation_version status = %d, want 400", resp.StatusCode)
	}

	// Valid issue with form_token -> 303 redirect, card updated, external_id bound to form_token.
	issueFormToken := hiddenInputValue(t, cardBody, "form_token")
	resp = postForm(t, leaseMgr, baseURL+"/containers/CSQU3054383/lease/issue", url.Values{
		"csrf_token":        {leaseMgrCSRF},
		"lessee":            {"ООО Демо Арендатор"},
		"issued_on":         {"2026-12-03"},
		"free_days":         {"2"},
		"rate_minor":        {"120000"},
		"operation_version": {v1},
		"form_token":        {issueFormToken},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/containers/CSQU3054383" {
		t.Fatalf("valid issue = %d Location=%q, want 303 /containers/CSQU3054383", resp.StatusCode, resp.Header.Get("Location"))
	}
	var issueExternalID string
	if err := pool.QueryRow(ctx, `
		SELECT external_id FROM container_events
		WHERE container_id = $1 AND event_type = 'LEASE_ISSUED'
		ORDER BY id DESC LIMIT 1`, containerID).Scan(&issueExternalID); err != nil {
		t.Fatalf("load LEASE_ISSUED external_id: %v", err)
	}
	if issueExternalID != "form-lease-issue-"+issueFormToken {
		t.Fatalf("LEASE_ISSUED external_id = %q, want %q", issueExternalID, "form-lease-issue-"+issueFormToken)
	}

	// Unknown container and unknown lease -> 404.
	resp = postForm(t, leaseMgr, baseURL+"/containers/CSQU3054384/lease/issue", url.Values{
		"csrf_token":        {leaseMgrCSRF},
		"lessee":            {"ООО Несуществующий"},
		"issued_on":         {"2026-12-03"},
		"free_days":         {"0"},
		"rate_minor":        {"120000"},
		"operation_version": {"0"},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown container issue status = %d, want 404", resp.StatusCode)
	}
	resp = postForm(t, terminal, baseURL+"/leases/999999/return", url.Values{
		"csrf_token":        {terminalCSRF},
		"returned_on":       {"2026-12-10"},
		"facility_id":       {strconv.FormatInt(northID, 10)},
		"load_status":       {"empty"},
		"operation_version": {"0"},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown lease return status = %d, want 404", resp.StatusCode)
	}

	// Second active issue even with fresh version -> 409.
	_, lmAfterIssue := getWithClient(t, leaseMgr, baseURL+"/containers/CSQU3054383")
	v2LM := parseOperationVersion(t, lmAfterIssue)
	resp = postForm(t, leaseMgr, baseURL+"/containers/CSQU3054383/lease/issue", url.Values{
		"csrf_token":        {leaseMgrCSRF},
		"lessee":            {"ООО Второй Арендатор"},
		"issued_on":         {"2026-12-04"},
		"free_days":         {"0"},
		"rate_minor":        {"100000"},
		"operation_version": {v2LM},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("duplicate active lease issue status = %d, want 409", resp.StatusCode)
	}

	// terminal opens card and discovers return action without knowing lease_id or seeing money.
	_, termCard := getWithClient(t, terminal, baseURL+"/containers/CSQU3054383")
	returnActionRe := regexp.MustCompile(`action="(/leases/([0-9]+)/return)"`)
	match := returnActionRe.FindStringSubmatch(termCard)
	if match == nil {
		t.Fatalf("terminal card missing active lease return form: %s", termCard)
	}
	returnPath := match[1]
	v2 := parseOperationVersion(t, termCard)
	returnFormToken := hiddenInputValue(t, termCard, "form_token")
	for _, forbidden := range []string{"Финансы", "ООО Демо Арендатор", "120000", "1 200,00", "rate_rub", "rate_minor", "cost_rub", "cost_minor", "company_share_rub", "company_share_minor"} {
		if strings.Contains(termCard, forbidden) {
			t.Fatalf("terminal card exposed protected field %q", forbidden)
		}
	}

	// lease_mgr cannot return -> 403.
	resp = postForm(t, leaseMgr, baseURL+returnPath, url.Values{
		"csrf_token":        {leaseMgrCSRF},
		"returned_on":       {"2026-12-10"},
		"facility_id":       {strconv.FormatInt(northID, 10)},
		"load_status":       {"empty"},
		"operation_version": {v2},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("lease_mgr return status = %d, want 403", resp.StatusCode)
	}

	// Stale version on return -> 409 without closing lease.
	resp = postForm(t, terminal, baseURL+returnPath, url.Values{
		"csrf_token":        {terminalCSRF},
		"returned_on":       {"2026-12-10"},
		"facility_id":       {strconv.FormatInt(northID, 10)},
		"load_status":       {"empty"},
		"operation_version": {v1},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("return stale version status = %d, want 409", resp.StatusCode)
	}

	// Invalid form_token and unknown facility on return -> 400.
	resp = postForm(t, terminal, baseURL+returnPath, url.Values{
		"csrf_token":        {terminalCSRF},
		"returned_on":       {"2026-12-10"},
		"facility_id":       {strconv.FormatInt(northID, 10)},
		"load_status":       {"empty"},
		"operation_version": {v2},
		"form_token":        {"bad token!"},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("return invalid form_token status = %d, want 400", resp.StatusCode)
	}
	resp = postForm(t, terminal, baseURL+returnPath, url.Values{
		"csrf_token":        {terminalCSRF},
		"returned_on":       {"2026-12-10"},
		"facility_id":       {"999999"},
		"load_status":       {"empty"},
		"operation_version": {v2},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("return unknown facility status = %d, want 400", resp.StatusCode)
	}

	// Return earlier than issued_on -> 400.
	resp = postForm(t, terminal, baseURL+returnPath, url.Values{
		"csrf_token":        {terminalCSRF},
		"returned_on":       {"2026-12-01"},
		"facility_id":       {strconv.FormatInt(northID, 10)},
		"load_status":       {"empty"},
		"operation_version": {v2},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("return before issue status = %d, want 400", resp.StatusCode)
	}

	// Valid return with form_token -> 303 redirect, awaiting_survey on card, ORIGINAL accrual created.
	resp = postForm(t, terminal, baseURL+returnPath, url.Values{
		"csrf_token":        {terminalCSRF},
		"returned_on":       {"2026-12-10"},
		"facility_id":       {strconv.FormatInt(northID, 10)},
		"load_status":       {"empty"},
		"operation_version": {v2},
		"form_token":        {returnFormToken},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/containers/CSQU3054383" {
		t.Fatalf("valid return = %d Location=%q, want 303 /containers/CSQU3054383", resp.StatusCode, resp.Header.Get("Location"))
	}
	var returnExternalID string
	if err := pool.QueryRow(ctx, `
		SELECT external_id FROM container_events
		WHERE container_id = $1 AND event_type = 'LEASE_RETURNED'
		ORDER BY id DESC LIMIT 1`, containerID).Scan(&returnExternalID); err != nil {
		t.Fatalf("load LEASE_RETURNED external_id: %v", err)
	}
	if returnExternalID != "form-lease-return-"+returnFormToken {
		t.Fatalf("LEASE_RETURNED external_id = %q, want %q", returnExternalID, "form-lease-return-"+returnFormToken)
	}

	// Stale replay on return (old v2) -> 409.
	resp = postForm(t, terminal, baseURL+returnPath, url.Values{
		"csrf_token":        {terminalCSRF},
		"returned_on":       {"2026-12-10"},
		"facility_id":       {strconv.FormatInt(northID, 10)},
		"load_status":       {"empty"},
		"operation_version": {v2},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("stale replay return status = %d, want 409", resp.StatusCode)
	}

	_, afterReturnCard := getWithClient(t, terminal, baseURL+"/containers/CSQU3054383")
	if !strings.Contains(afterReturnCard, `data-availability-reason="awaiting_survey"`) {
		t.Fatalf("card after return missing awaiting_survey")
	}
	var v3Int int64
	if err := pool.QueryRow(ctx, `SELECT version FROM container_state WHERE container_id = $1`, containerID).Scan(&v3Int); err != nil {
		t.Fatalf("load container_state version after return: %v", err)
	}
	v3 := strconv.FormatInt(v3Int, 10)

	// Modified replay with current version -> 409; exact replay with current version -> 303.
	resp = postForm(t, terminal, baseURL+returnPath, url.Values{
		"csrf_token":        {terminalCSRF},
		"returned_on":       {"2026-12-10"},
		"facility_id":       {strconv.FormatInt(northID, 10)},
		"load_status":       {"full"},
		"operation_version": {v3},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("modified replay return status = %d, want 409", resp.StatusCode)
	}
	resp = postForm(t, terminal, baseURL+returnPath, url.Values{
		"csrf_token":        {terminalCSRF},
		"returned_on":       {"2026-12-10"},
		"facility_id":       {strconv.FormatInt(northID, 10)},
		"load_status":       {"empty"},
		"operation_version": {v3},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("exact replay return status = %d, want 303", resp.StatusCode)
	}

	// Accruals page accessible to lease_mgr and accountant, forbidden to terminal and dispatcher.
	dispatcher := newBrowser()
	loginClient(t, dispatcher, baseURL, "dispatcher", testDemoPassword)
	accountant := newBrowser()
	loginClient(t, accountant, baseURL, "accountant", testDemoPassword)

	termAccResp, _ := getWithClient(t, terminal, baseURL+"/accruals")
	if termAccResp.StatusCode != http.StatusForbidden {
		t.Fatalf("terminal GET /accruals status = %d, want 403", termAccResp.StatusCode)
	}
	dispAccResp, _ := getWithClient(t, dispatcher, baseURL+"/accruals")
	if dispAccResp.StatusCode != http.StatusForbidden {
		t.Fatalf("dispatcher GET /accruals status = %d, want 403", dispAccResp.StatusCode)
	}
	acctAccResp, _ := getWithClient(t, accountant, baseURL+"/accruals")
	if acctAccResp.StatusCode != http.StatusOK {
		t.Fatalf("accountant GET /accruals status = %d, want 200", acctAccResp.StatusCode)
	}
	accResp, accBody := getWithClient(t, leaseMgr, baseURL+"/accruals?container=CSQU3054383")
	if accResp.StatusCode != http.StatusOK {
		t.Fatalf("lease_mgr GET /accruals status = %d, want 200", accResp.StatusCode)
	}
	for _, want := range []string{"CSQU3054383", "ООО Демо Арендатор", "1 200,00 ₽", "6 000,00 ₽", "1 320,00 ₽", "7 320,00 ₽", "#event-"} {
		if !strings.Contains(accBody, want) {
			t.Errorf("accruals page missing %q: %s", want, accBody)
		}
	}
	partialAccResp, partialAccBody := getWithClient(t, leaseMgr, baseURL+"/accruals?container=csqu+3054")
	if partialAccResp.StatusCode != http.StatusOK || !strings.Contains(partialAccBody, "CSQU3054383") {
		t.Fatalf("partial accruals search status=%d missing CSQU3054383", partialAccResp.StatusCode)
	}

	// Role change in DB mid-session is rejected inside lease command.
	if _, err := pool.Exec(ctx, `UPDATE users SET role = 'dispatcher' WHERE username = 'lease_mgr'`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = pool.Exec(context.Background(), `UPDATE users SET role = 'lease_manager' WHERE username = 'lease_mgr'`)
	}()
	resp = postForm(t, leaseMgr, baseURL+"/containers/CSQU3054383/lease/issue", url.Values{
		"csrf_token":        {leaseMgrCSRF},
		"lessee":            {"ООО Смена Роли"},
		"issued_on":         {"2026-12-12"},
		"free_days":         {"0"},
		"rate_minor":        {"120000"},
		"operation_version": {v3},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("demoted lease_mgr issue status = %d, want 403", resp.StatusCode)
	}
}

func TestLeaseIssueRubleAndLegacyMoneyInputs(t *testing.T) {
	pool := startWebTestDB(t)
	env := newWebFixtureEnv(t, pool)
	baseURL := startContainerTestServer(t, pool)
	ctx := context.Background()
	fact := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	rubContainerID, _ := createInventoryFixtureContainer(t, env, "CSQU3054383", "at_facility", &env.northID, "empty", "none", "", "ok", fact)
	legacyContainerID, _ := createInventoryFixtureContainer(t, env, "CSQU3050080", "at_facility", &env.northID, "empty", "none", "", "ok", fact)

	leaseMgr := newBrowser()
	loginClient(t, leaseMgr, baseURL, "lease_mgr", testDemoPassword)
	csrf := sessionCSRFForUser(t, pool, "lease_mgr")

	_, card := getWithClient(t, leaseMgr, baseURL+"/containers/CSQU3054383")
	for _, want := range []string{
		`name="rate_rub" type="text" inputmode="decimal"`,
		`name="rate_minor" value=""`,
		"Ставка в день, ₽",
	} {
		if !strings.Contains(card, want) {
			t.Errorf("fresh lease card missing %q", want)
		}
	}
	version := parseOperationVersion(t, card)
	formToken := hiddenInputValue(t, card, "form_token")

	// Invalid visible rubles preserve the raw string and win over conflicting legacy minor.
	resp, errorBody := postFormRead(t, leaseMgr, baseURL+"/containers/CSQU3054383/lease/issue", url.Values{
		"csrf_token":        {csrf},
		"operation_version": {version},
		"form_token":        {formToken},
		"lessee":            {"ООО Черновик"},
		"issued_on":         {"2026-12-03"},
		"free_days":         {"2"},
		"rate_rub":          {"1 200,505"},
		"rate_minor":        {"999999"},
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid ruble lease issue status = %d, want 400; body=%s", resp.StatusCode, errorBody)
	}
	for _, want := range []string{`value="1 200,505"`, `name="rate_minor" value=""`, "в рублях"} {
		if !strings.Contains(errorBody, want) {
			t.Errorf("invalid ruble lease error body missing %q: %s", want, errorBody)
		}
	}
	if strings.Contains(errorBody, `value="999999"`) {
		t.Errorf("lease error body leaked legacy minor value: %s", errorBody)
	}
	if got := countLeasesForContainer(t, pool, rubContainerID); got != 0 {
		t.Fatalf("lease rows after invalid ruble input = %d, want 0", got)
	}

	// Valid visible rubles take priority over a conflicting legacy minor field.
	_, card = getWithClient(t, leaseMgr, baseURL+"/containers/CSQU3054383")
	version = parseOperationVersion(t, card)
	formToken = hiddenInputValue(t, card, "form_token")
	resp = postForm(t, leaseMgr, baseURL+"/containers/CSQU3054383/lease/issue", url.Values{
		"csrf_token":        {csrf},
		"operation_version": {version},
		"form_token":        {formToken},
		"lessee":            {"ООО Рубли"},
		"issued_on":         {"2026-12-03"},
		"free_days":         {"2"},
		"rate_rub":          {"1200"},
		"rate_minor":        {"999999"},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/containers/CSQU3054383" {
		t.Fatalf("valid ruble lease issue = %d Location=%q, want 303 /containers/CSQU3054383", resp.StatusCode, resp.Header.Get("Location"))
	}
	var storedRate int64
	if err := pool.QueryRow(ctx, `SELECT daily_rate_minor FROM leases WHERE container_id = $1 AND status = 'active'`, rubContainerID).Scan(&storedRate); err != nil {
		t.Fatalf("load lease rate after ruble issue: %v", err)
	}
	if storedRate != 120000 {
		t.Fatalf("stored daily_rate_minor after rate_rub=1200 = %d, want 120000", storedRate)
	}
	_, cardAfterRub := getWithClient(t, leaseMgr, baseURL+"/containers/CSQU3054383")
	if !strings.Contains(cardAfterRub, "1 200,00 ₽") {
		t.Errorf("lease card after ruble issue missing grouped rate 1 200,00 ₽")
	}

	// Invalid legacy input fails without fallback or accidental lease creation.
	_, legacyCard := getWithClient(t, leaseMgr, baseURL+"/containers/CSQU3050080")
	legacyVersion := parseOperationVersion(t, legacyCard)
	legacyToken := hiddenInputValue(t, legacyCard, "form_token")
	resp, legacyErrorBody := postFormRead(t, leaseMgr, baseURL+"/containers/CSQU3050080/lease/issue", url.Values{
		"csrf_token":        {csrf},
		"operation_version": {legacyVersion},
		"form_token":        {legacyToken},
		"lessee":            {"ООО Ошибка"},
		"issued_on":         {"2026-12-03"},
		"free_days":         {"2"},
		"rate_minor":        {"120000.5"},
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid legacy lease issue status = %d, want 400; body=%s", resp.StatusCode, legacyErrorBody)
	}
	if !strings.Contains(legacyErrorBody, `name="rate_minor" value=""`) {
		t.Errorf("legacy error form did not keep hidden legacy empty")
	}
	if got := countLeasesForContainer(t, pool, legacyContainerID); got != 0 {
		t.Fatalf("lease rows after invalid legacy input = %d, want 0", got)
	}

	// Legacy rate_minor without rate_rub remains supported.
	_, legacyCard = getWithClient(t, leaseMgr, baseURL+"/containers/CSQU3050080")
	legacyVersion = parseOperationVersion(t, legacyCard)
	legacyToken = hiddenInputValue(t, legacyCard, "form_token")
	resp = postForm(t, leaseMgr, baseURL+"/containers/CSQU3050080/lease/issue", url.Values{
		"csrf_token":        {csrf},
		"operation_version": {legacyVersion},
		"form_token":        {legacyToken},
		"lessee":            {"ООО Легаси"},
		"issued_on":         {"2026-12-03"},
		"free_days":         {"2"},
		"rate_minor":        {"120000"},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/containers/CSQU3050080" {
		t.Fatalf("legacy lease issue = %d Location=%q, want 303 /containers/CSQU3050080", resp.StatusCode, resp.Header.Get("Location"))
	}
	if err := pool.QueryRow(ctx, `SELECT daily_rate_minor FROM leases WHERE container_id = $1 AND status = 'active'`, legacyContainerID).Scan(&storedRate); err != nil {
		t.Fatalf("load lease rate after legacy issue: %v", err)
	}
	if storedRate != 120000 {
		t.Fatalf("stored daily_rate_minor after legacy rate_minor=120000 = %d, want 120000", storedRate)
	}
}

func countLeasesForContainer(t *testing.T, pool *pgxpool.Pool, containerID int64) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM leases WHERE container_id = $1`, containerID).Scan(&count); err != nil {
		t.Fatalf("count leases for container %d: %v", containerID, err)
	}
	return count
}

func TestSafeContainerCardReturnPath(t *testing.T) {
	tests := []struct {
		raw  string
		want string
	}{
		{"/containers/CSQU3054383", "/containers/CSQU3054383"},
		{"/containers/csqu%203054383", "/containers/CSQU3054383"},
		{"https://evil.example/containers/CSQU3054383", ""},
		{"//evil.example/containers/CSQU3054383", ""},
		{"/containers/CSQU3054383?next=evil", ""},
		{"/containers/CSQU3054383/extra", ""},
		{"/imports/events", ""},
		{"", ""},
	}
	for _, tc := range tests {
		if got := safeContainerCardReturnPath(tc.raw); got != tc.want {
			t.Errorf("safeContainerCardReturnPath(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestContainerCardTemplateRendersPendingReviewsByRole(t *testing.T) {
	baseData := containerCardPage{
		Title:              "CSQU3054383 - Kudabox",
		Number:             "CSQU3054383",
		CSRFToken:          "csrf-1",
		FormToken:          "form-1",
		Version:            3,
		AvailabilityReason: "needs_review",
		AvailabilityLabel:  "На сверке",
		FormErrors:         map[string]string{},
		LocationAxis:       cardAxis{ValueCode: "at_facility", ValueLabel: "На площадке"},
		LoadAxis:           cardAxis{ValueCode: "empty", ValueLabel: "Порожний"},
		TripAxis:           cardAxis{ValueCode: "none", ValueLabel: "Нет"},
		TechAxis:           cardAxis{ValueCode: "ok", ValueLabel: "Исправен"},
	}

	t.Run("dispatcher sees LEASE_RETURNED pending review with reject-only form and no accept form", func(t *testing.T) {
		data := baseData
		data.RoleLabel = "Диспетчер"
		data.CanReviewConflict = true
		data.PendingReviews = []pendingReviewView{{
			ID:              77,
			EventType:       "LEASE_RETURNED",
			EventTypeLabel:  "Возврат аренды",
			PendingReason:   "late_or_ambiguous_fact",
			ReasonLabel:     "Поздний или неоднозначный факт (конфликт по дате)",
			FactDisplay:     "2026-12-10",
			Source:          "form",
			SourceLabel:     "Форма",
			ExternalID:      "form-lease-return-tok1",
			ExistingEventID: 12,
			RejectOnly:      true,
			RejectOnlyNote:  "Возврат из аренды (LEASE_RETURNED) на сверке можно только отклонить.",
			CanReject:       true,
		}}

		var buf bytes.Buffer
		if err := containerCardTemplate.ExecuteTemplate(&buf, "layout", data); err != nil {
			t.Fatalf("render card template: %v", err)
		}
		body := buf.String()
		for _, want := range []string{
			`data-review-id="77"`,
			`data-review-event-type="LEASE_RETURNED"`,
			`data-review-reject-only="true"`,
			`Запись конфликта №77`,
			`Возврат аренды`,
			`action="/reviews/77/reject"`,
			`name="csrf_token" value="csrf-1"`,
			`name="return_to" value="/containers/CSQU3054383"`,
			`name="reason"`,
			`только отклонить`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("dispatcher pending review card missing %q", want)
			}
		}
		if strings.Contains(body, `/reviews/77/accept`) {
			t.Errorf("LEASE_RETURNED pending review unexpectedly rendered accept form")
		}
	})

	t.Run("terminal worker sees pending review ID and status without reject form or money", func(t *testing.T) {
		data := baseData
		data.RoleLabel = "Сотрудник терминала"
		data.CanReturnLease = true
		data.PendingReviews = []pendingReviewView{{
			ID:             77,
			EventType:      "LEASE_RETURNED",
			EventTypeLabel: "Возврат аренды",
			ReasonLabel:    "Поздний или неоднозначный факт (конфликт по дате)",
			FactDisplay:    "2026-12-10",
			SourceLabel:    "Форма",
			ExternalID:     "form-lease-return-tok1",
			RejectOnly:     true,
			RejectOnlyNote: "Возврат из аренды (LEASE_RETURNED) на сверке можно только отклонить.",
			CanReject:      false,
		}}

		var buf bytes.Buffer
		if err := containerCardTemplate.ExecuteTemplate(&buf, "layout", data); err != nil {
			t.Fatalf("render card template: %v", err)
		}
		body := buf.String()
		for _, want := range []string{
			`data-review-id="77"`,
			`Запись конфликта №77`,
			`только диспетчеру`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("terminal pending review card missing %q", want)
			}
		}
		for _, forbidden := range []string{`action="/reviews/77/reject"`, `action="/reviews/77/accept"`, `Финансы`, `rate_minor`} {
			if strings.Contains(body, forbidden) {
				t.Errorf("terminal pending review card unexpectedly exposed %q", forbidden)
			}
		}
	})
}

func TestLeaseLateReturnCreatesCardPendingReviewRejectedOverHTTP(t *testing.T) {
	pool := startWebTestDB(t)
	ctx := context.Background()

	store := containers.NewStore(pool)
	gw := containers.NewGateway(pool, store)
	dispatcherID := lookupUserID(t, pool, "dispatcher")
	northID := lookupFacilityID(t, pool, "terminal-severny")
	containerID := createFixtureContainer(t, pool, "CSQU3054383", "45G1")

	invPayload, err := json.Marshal(domain.InventoryConfirmedPayload{
		LocationMode:   "at_facility",
		FacilityID:     &northID,
		LastFacilityID: &northID,
		LoadStatus:     "empty",
		TripStatus:     "none",
		TechCondition:  "ok",
	})
	if err != nil {
		t.Fatalf("marshal inventory payload: %v", err)
	}
	if err := gw.WithCommand(ctx, containerID, containers.Actor{ID: dispatcherID, Role: RoleDispatcher}, func(tx *containers.Tx, locked containers.Container) error {
		_, _, appendErr := store.AppendEvent(ctx, tx, locked.ID, dispatcherID, "inventory", "late-ret-inv", "late-ret-inv", domain.Event{
			Type:     domain.EventInventoryConfirmed,
			Planned:  domain.Actual,
			FactDate: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
			Reason:   "Начальная сверка",
			Payload:  invPayload,
		})
		return appendErr
	}); err != nil {
		t.Fatalf("seed inventory event: %v", err)
	}

	baseURL := startContainerTestServer(t, pool)

	leaseMgr := newBrowser()
	loginClient(t, leaseMgr, baseURL, "lease_mgr", testDemoPassword)
	leaseMgrCSRF := sessionCSRFForUser(t, pool, "lease_mgr")

	terminal := newBrowser()
	loginClient(t, terminal, baseURL, "terminal", testDemoPassword)
	terminalCSRF := sessionCSRFForUser(t, pool, "terminal")

	dispatcher := newBrowser()
	loginClient(t, dispatcher, baseURL, "dispatcher", testDemoPassword)
	dispatcherCSRF := sessionCSRFForUser(t, pool, "dispatcher")

	// Issue lease on 2026-12-03.
	_, lmCard := getWithClient(t, leaseMgr, baseURL+"/containers/CSQU3054383")
	v1 := parseOperationVersion(t, lmCard)
	issueToken := hiddenInputValue(t, lmCard, "form_token")
	resp := postForm(t, leaseMgr, baseURL+"/containers/CSQU3054383/lease/issue", url.Values{
		"csrf_token":        {leaseMgrCSRF},
		"lessee":            {"ООО Поздний Возврат"},
		"issued_on":         {"2026-12-03"},
		"free_days":         {"1"},
		"rate_minor":        {"100000"},
		"operation_version": {v1},
		"form_token":        {issueToken},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("issue status = %d, want 303", resp.StatusCode)
	}

	// Record same-day date-only GATE_IN on 2026-12-10 while lease is active.
	_, dispCardBefore := getWithClient(t, dispatcher, baseURL+"/containers/CSQU3054383")
	v2 := parseOperationVersion(t, dispCardBefore)
	gateInToken := hiddenInputValue(t, dispCardBefore, "form_token")
	resp = postForm(t, dispatcher, baseURL+"/containers/CSQU3054383/gate-in", url.Values{
		"csrf_token":        {dispatcherCSRF},
		"facility_id":       {strconv.FormatInt(northID, 10)},
		"load_status":       {"empty"},
		"fact_date":         {"2026-12-10"},
		"reason":            {"Заезд на площадку в день возврата"},
		"operation_version": {v2},
		"form_token":        {gateInToken},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("gate-in status = %d, want 303", resp.StatusCode)
	}

	// Terminal submits LEASE_RETURNED on 2026-12-10 -> 409 Conflict with pending review on card.
	_, termCard := getWithClient(t, terminal, baseURL+"/containers/CSQU3054383")
	returnActionRe := regexp.MustCompile(`action="(/leases/([0-9]+)/return)"`)
	match := returnActionRe.FindStringSubmatch(termCard)
	if match == nil {
		t.Fatalf("terminal card missing return form: %s", termCard)
	}
	returnPath := match[1]
	v3 := parseOperationVersion(t, termCard)
	returnToken := hiddenInputValue(t, termCard, "form_token")

	resp = postForm(t, terminal, baseURL+returnPath, url.Values{
		"csrf_token":        {terminalCSRF},
		"returned_on":       {"2026-12-10"},
		"facility_id":       {strconv.FormatInt(northID, 10)},
		"load_status":       {"empty"},
		"operation_version": {v3},
		"form_token":        {returnToken},
	})
	conflictBodyBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	conflictBody := string(conflictBodyBytes)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("same-day return status = %d, want 409; body=%s", resp.StatusCode, conflictBody)
	}

	var reviewID int64
	if err := pool.QueryRow(ctx, `
		SELECT id FROM event_reviews
		WHERE container_id = $1 AND status = 'pending' AND candidate_payload->>'event_type' = 'LEASE_RETURNED'
		ORDER BY id DESC LIMIT 1`, containerID).Scan(&reviewID); err != nil {
		t.Fatalf("load pending LEASE_RETURNED review: %v", err)
	}
	for _, want := range []string{
		`data-availability-reason="needs_review"`,
		fmt.Sprintf(`data-review-id="%d"`, reviewID),
		`data-review-event-type="LEASE_RETURNED"`,
		`data-review-reject-only="true"`,
		`только диспетчеру`,
	} {
		if !strings.Contains(conflictBody, want) {
			t.Errorf("409 card response missing %q", want)
		}
	}
	if strings.Contains(conflictBody, fmt.Sprintf(`action="/reviews/%d/reject"`, reviewID)) {
		t.Errorf("terminal 409 card must not render dispatcher reject form")
	}

	// Lease stays active and no accrual was created.
	var activeCount, accrualCount int
	if err := pool.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM leases WHERE container_id = $1 AND status = 'active'),
		       (SELECT count(*) FROM accruals a JOIN leases l ON l.id = a.lease_id WHERE l.container_id = $1)`,
		containerID).Scan(&activeCount, &accrualCount); err != nil {
		t.Fatal(err)
	}
	if activeCount != 1 || accrualCount != 0 {
		t.Fatalf("after 409 activeCount=%d accrualCount=%d, want 1/0", activeCount, accrualCount)
	}

	// Non-dispatcher cannot reject via HTTP -> 403.
	rejectPath := fmt.Sprintf("/reviews/%d/reject", reviewID)
	resp = postForm(t, terminal, baseURL+rejectPath, url.Values{
		"csrf_token": {terminalCSRF},
		"reason":     {"Попытка терминала"},
		"return_to":  {"/containers/CSQU3054383"},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("terminal reject status = %d, want 403", resp.StatusCode)
	}

	// Dispatcher sees pending review with reject form and return_to on container card.
	dispResp, dispCard := getWithClient(t, dispatcher, baseURL+"/containers/CSQU3054383")
	if dispResp.StatusCode != http.StatusOK {
		t.Fatalf("dispatcher GET card status = %d, want 200", dispResp.StatusCode)
	}
	for _, want := range []string{
		`data-availability-reason="needs_review"`,
		fmt.Sprintf(`data-review-id="%d"`, reviewID),
		`data-review-reject-only="true"`,
		fmt.Sprintf(`action="%s"`, rejectPath),
		`name="return_to" value="/containers/CSQU3054383"`,
	} {
		if !strings.Contains(dispCard, want) {
			t.Errorf("dispatcher card missing %q", want)
		}
	}
	if strings.Contains(dispCard, fmt.Sprintf(`/reviews/%d/accept`, reviewID)) {
		t.Fatalf("dispatcher card must not render accept form for LEASE_RETURNED")
	}

	// Dispatcher cannot accept LEASE_RETURNED via HTTP -> 403, review remains pending.
	resp = postForm(t, dispatcher, baseURL+fmt.Sprintf("/reviews/%d/accept", reviewID), url.Values{
		"csrf_token":         {dispatcherCSRF},
		"reason":             {"Попытка принять LEASE_RETURNED"},
		"correction_payload": {`{"target_event_id":1}`},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("dispatcher accept LEASE_RETURNED status = %d, want 403", resp.StatusCode)
	}

	// Missing reason on reject -> 400 with link back to card, review remains pending.
	resp = postForm(t, dispatcher, baseURL+rejectPath, url.Values{
		"csrf_token": {dispatcherCSRF},
		"reason":     {"   "},
		"return_to":  {"/containers/CSQU3054383"},
	})
	emptyReasonBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(emptyReasonBytes), `/containers/CSQU3054383`) {
		t.Fatalf("empty reason reject status=%d body=%s, want 400 with card link", resp.StatusCode, string(emptyReasonBytes))
	}

	// Dispatcher rejects review via card form -> 303 back to /containers/CSQU3054383, needs_review cleared.
	resp = postForm(t, dispatcher, baseURL+rejectPath, url.Values{
		"csrf_token": {dispatcherCSRF},
		"reason":     {"Конфликт даты с GATE_IN 2026-12-10; возврат оформим согласованной датой"},
		"return_to":  {"/containers/CSQU3054383"},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/containers/CSQU3054383" {
		t.Fatalf("dispatcher reject = %d Location=%q, want 303 /containers/CSQU3054383", resp.StatusCode, resp.Header.Get("Location"))
	}

	var reviewStatus string
	if err := pool.QueryRow(ctx, `SELECT status FROM event_reviews WHERE id = $1`, reviewID).Scan(&reviewStatus); err != nil {
		t.Fatal(err)
	}
	if reviewStatus != "rejected" {
		t.Fatalf("review status after HTTP reject = %q, want rejected", reviewStatus)
	}

	_, cardAfterReject := getWithClient(t, dispatcher, baseURL+"/containers/CSQU3054383")
	if !strings.Contains(cardAfterReject, `data-availability-reason="lease_active"`) {
		t.Fatalf("card after reject missing lease_active availability: %s", cardAfterReject)
	}
	if strings.Contains(cardAfterReject, fmt.Sprintf(`data-review-id="%d"`, reviewID)) {
		t.Fatalf("card after reject still shows resolved review")
	}

	// Terminal can now complete the return with a non-conflicting date (2026-12-11).
	_, termCardAfterReject := getWithClient(t, terminal, baseURL+"/containers/CSQU3054383")
	v4 := parseOperationVersion(t, termCardAfterReject)
	returnToken2 := hiddenInputValue(t, termCardAfterReject, "form_token")
	resp = postForm(t, terminal, baseURL+returnPath, url.Values{
		"csrf_token":        {terminalCSRF},
		"returned_on":       {"2026-12-11"},
		"facility_id":       {strconv.FormatInt(northID, 10)},
		"load_status":       {"empty"},
		"operation_version": {v4},
		"form_token":        {returnToken2},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("subsequent non-conflicting return status = %d, want 303", resp.StatusCode)
	}

	if err := pool.QueryRow(ctx, `
		SELECT (SELECT count(*) FROM leases WHERE container_id = $1 AND status = 'active'),
		       (SELECT count(*) FROM accruals a JOIN leases l ON l.id = a.lease_id WHERE l.container_id = $1)`,
		containerID).Scan(&activeCount, &accrualCount); err != nil {
		t.Fatal(err)
	}
	if activeCount != 0 || accrualCount != 1 {
		t.Fatalf("after follow-up return activeCount=%d accrualCount=%d, want 0/1", activeCount, accrualCount)
	}
}
