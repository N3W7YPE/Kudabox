package web

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"kudabox/internal/containers"
	"kudabox/internal/domain"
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

func TestFormatMinorRUB(t *testing.T) {
	if got := formatMinorRUB(732000); got != "7320,00 ₽" {
		t.Fatalf("formatMinorRUB(732000) = %q, want 7320,00 ₽", got)
	}
	if got := formatMinorRUB(108197); got != "1081,97 ₽" {
		t.Fatalf("formatMinorRUB(108197) = %q, want 1081,97 ₽", got)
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
			`value="120000"`,
			`Ошибка проверки`,
			`/accruals?container=CSQU3054383`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("rendered issue card missing %q", want)
			}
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
		for _, forbidden := range []string{`lease/issue`, `/accruals`, `rate_minor`, `Финансы`} {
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
			RateText:        "1200,00 ₽",
			BaseText:        "6000,00 ₽",
			VatText:         "1320,00 ₽",
			TotalText:       "7320,00 ₽",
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
		`7320,00 ₽`,
		`#event-11`,
		`#event-12`,
		`Сбросить`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("accruals page missing %q", want)
		}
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
	for _, forbidden := range []string{"Финансы", "ООО Демо Арендатор", "120000", "1 200,00"} {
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
	for _, want := range []string{"CSQU3054383", "ООО Демо Арендатор", "6000,00 ₽", "1320,00 ₽", "7320,00 ₽", "#event-"} {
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
