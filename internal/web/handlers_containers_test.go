package web

import (
	"context"
	"encoding/json"
	"fmt"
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
)

type containerFixtureEnv struct {
	pool              *pgxpool.Pool
	store             *containers.Store
	gateway           *containers.Gateway
	dispatcherID      int64
	accountantID      int64
	terminalID        int64
	northID           int64
	southID           int64
	contractorID      int64
	firstContainerID  int64
	secondContainerID int64
	thirdContainerID  int64
	firstEventIDs     []int64
}

func lookupUserID(t *testing.T, pool *pgxpool.Pool, username string) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `SELECT id FROM users WHERE username = $1`, username).Scan(&id); err != nil {
		t.Fatalf("lookup user %s: %v", username, err)
	}
	return id
}

func lookupFacilityID(t *testing.T, pool *pgxpool.Pool, normalized string) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `SELECT id FROM facilities WHERE name_normalized = $1`, normalized).Scan(&id); err != nil {
		t.Fatalf("lookup facility %s: %v", normalized, err)
	}
	return id
}

func mustJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal fixture payload: %v", err)
	}
	return raw
}

func appendFixtureEvent(t *testing.T, env *containerFixtureEnv, containerID int64, authorID int64, source, sourceRef, externalID string, ev domain.Event) (int64, int) {
	t.Helper()
	ctx := context.Background()
	var eventID int64
	var seq int
	err := env.gateway.WithCommand(ctx, containerID, containers.Actor{ID: authorID, Role: RoleDispatcher}, func(tx *containers.Tx, locked containers.Container) error {
		var appendErr error
		eventID, seq, appendErr = env.store.AppendEvent(ctx, tx, locked.ID, authorID, source, sourceRef, externalID, ev)
		return appendErr
	})
	if err != nil {
		t.Fatalf("append fixture event %s for container %d: %v", externalID, containerID, err)
	}
	return eventID, seq
}

func createFixtureContainer(t *testing.T, pool *pgxpool.Pool, number, sizeType string) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `
		INSERT INTO containers (container_number, size_type_code) VALUES ($1, $2) RETURNING id`,
		number, sizeType).Scan(&id); err != nil {
		t.Fatalf("insert fixture container %s: %v", number, err)
	}
	return id
}

func seedContainerFixtures(t *testing.T, pool *pgxpool.Pool) *containerFixtureEnv {
	t.Helper()
	ctx := context.Background()
	env := &containerFixtureEnv{
		pool:         pool,
		store:        containers.NewStore(pool),
		gateway:      containers.NewGateway(pool, containers.NewStore(pool)),
		dispatcherID: lookupUserID(t, pool, "dispatcher"),
		accountantID: lookupUserID(t, pool, "accountant"),
		terminalID:   lookupUserID(t, pool, "terminal"),
		northID:      lookupFacilityID(t, pool, "terminal-severny"),
		southID:      lookupFacilityID(t, pool, "terminal-yuzhny"),
		contractorID: lookupFacilityID(t, pool, "contractor-severny"),
	}

	env.firstContainerID = createFixtureContainer(t, pool, "CSQU3054383", "42G1")
	env.secondContainerID = createFixtureContainer(t, pool, "CSQU3050080", "22G1")
	env.thirdContainerID = createFixtureContainer(t, pool, "TGHU1234567", "22G1")

	inventoryFirst := domain.Event{
		Type:     domain.EventInventoryConfirmed,
		Planned:  domain.Actual,
		FactDate: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
		Reason:   "Инвентаризация склада",
		Payload: mustJSON(t, domain.InventoryConfirmedPayload{
			LocationMode:   "at_facility",
			FacilityID:     &env.northID,
			LastFacilityID: &env.northID,
			LoadStatus:     "full",
			TripStatus:     "none",
			TechCondition:  "ok",
		}),
	}
	id1, _ := appendFixtureEvent(t, env, env.firstContainerID, env.dispatcherID, "inventory", "seed-inv-1", "seed-1-inventory", inventoryFirst)
	gateInFirst := domain.Event{
		Type:     domain.EventGateIn,
		Planned:  domain.Actual,
		FactDate: time.Date(2026, 12, 2, 9, 30, 0, 0, time.UTC),
		Reason:   "Прибытие на терминал",
		Payload: mustJSON(t, domain.GateInPayload{
			FacilityID: env.northID,
			LoadStatus: "full",
		}),
	}
	id2, _ := appendFixtureEvent(t, env, env.firstContainerID, env.dispatcherID, "form", "seed-gate-1", "seed-1-gate-in", gateInFirst)
	env.firstEventIDs = []int64{id1, id2}

	inventorySecond := domain.Event{
		Type:     domain.EventInventoryConfirmed,
		Planned:  domain.Actual,
		FactDate: time.Date(2026, 12, 1, 11, 0, 0, 0, time.UTC),
		Reason:   "Инвентаризация склада",
		Payload: mustJSON(t, domain.InventoryConfirmedPayload{
			LocationMode:   "at_facility",
			FacilityID:     &env.southID,
			LastFacilityID: &env.southID,
			LoadStatus:     "empty",
			TripStatus:     "none",
			TechCondition:  "damaged",
		}),
	}
	appendFixtureEvent(t, env, env.secondContainerID, env.dispatcherID, "inventory", "seed-inv-2", "seed-2-inventory", inventorySecond)

	// Third container stays at an unknown state and receives a pending review
	// through the T5 conflict path; effective availability must come from the
	// container_availability view as needs_review.
	inventoryThird := domain.Event{
		Type:     domain.EventInventoryConfirmed,
		Planned:  domain.Actual,
		FactDate: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC),
		Reason:   "Инвентаризация склада",
		Payload: mustJSON(t, domain.InventoryConfirmedPayload{
			LocationMode:   "at_facility",
			FacilityID:     &env.contractorID,
			LastFacilityID: &env.contractorID,
			LoadStatus:     "empty",
			TripStatus:     "none",
			TechCondition:  "ok",
		}),
	}
	appendFixtureEvent(t, env, env.thirdContainerID, env.dispatcherID, "inventory", "seed-inv-3", "seed-3-inventory", inventoryThird)
	conflictingThird := domain.Event{
		Type:     domain.EventGateIn,
		Planned:  domain.Actual,
		FactDate: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC),
		Reason:   "Конфликтная запись",
		Payload: mustJSON(t, domain.GateInPayload{
			FacilityID: env.southID,
			LoadStatus: "full",
		}),
	}
	err := env.gateway.WithCommand(ctx, env.thirdContainerID, containers.Actor{ID: env.dispatcherID, Role: RoleDispatcher}, func(tx *containers.Tx, locked containers.Container) error {
		_, _, appendErr := env.store.AppendEvent(ctx, tx, locked.ID, env.dispatcherID, "inventory", "seed-conflict-3", "seed-3-inventory", conflictingThird)
		return appendErr
	})
	if err == nil {
		t.Fatal("expected conflict appending fixture event with reused external_id")
	}

	// Finance fixture rows are only visible with view_money. The lease is closed
	// so it does not move the first container out of the idle bucket.
	var leaseID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO leases (
			container_id, lessee, issued_on, returned_on, daily_rate_minor,
			free_days, day_rule, vat_mode, vat_rate_bps, rounding_mode,
			currency, timezone, terms_version, status
		) VALUES ($1, 'ООО Тестовый', DATE '2026-12-03', DATE '2026-12-10', 120000,
			2, 'return_day_free', 'vat_on_top', 2200, 'total',
			'RUB', 'Europe/Kaliningrad', 'v1', 'closed')
		RETURNING id`, env.firstContainerID).Scan(&leaseID); err != nil {
		t.Fatalf("insert fixture lease: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO accruals (
			lease_id, kind, date_from, date_to_exclusive, period_days,
			paid_days, free_days_applied, rate_minor, free_days, day_rule,
			timezone, currency, vat_mode, vat_rate_bps, rounding_mode,
			base_minor, vat_minor, total_minor, issue_event_id, return_event_id,
			terms_version
		) VALUES ($1, 'ORIGINAL', DATE '2026-12-03', DATE '2026-12-10', 7,
			5, 2, 120000, 2, 'return_day_free',
			'Europe/Kaliningrad', 'RUB', 'vat_on_top', 2200, 'total',
			600000, 132000, 732000, $2, $3, 'v1')`,
		leaseID, env.firstEventIDs[0], env.firstEventIDs[1]); err != nil {
		t.Fatalf("insert fixture accrual: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO repair_jobs (
			container_id, contractor_facility_id, dispatched_at, completed_at,
			dispatched_by, completed_by, cost_minor, payer, company_share_minor,
			result_condition, share_confirmed_by, share_confirmed_at
		) VALUES ($1, $2, now() - interval '2 days', now() - interval '1 day',
			$3, $4, 600000, 'company', 480000,
			'ok', $5, now() - interval '1 day')`,
		env.firstContainerID, env.contractorID, env.terminalID, env.terminalID, env.accountantID); err != nil {
		t.Fatalf("insert fixture repair job: %v", err)
	}
	return env
}

func startContainerTestServer(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	deps := Deps{DB: pool, PhotoDir: t.TempDir()}
	ts := startTestServer(t, withMiddleware(deps, routesMux(deps)))
	return ts.URL
}

func sessionCSRFForUser(t *testing.T, pool *pgxpool.Pool, username string) string {
	t.Helper()
	var csrf string
	if err := pool.QueryRow(context.Background(), `
		SELECT s.csrf_token
		FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE u.username = $1
		ORDER BY s.id DESC LIMIT 1`, username).Scan(&csrf); err != nil {
		t.Fatalf("read session csrf for %s: %v", username, err)
	}
	return csrf
}

var (
	rowCountPattern        = regexp.MustCompile(`data-row-count="([0-9]+)"`)
	availabilityCountRe    = regexp.MustCompile(`data-availability-count="[^"]+" data-count="([0-9]+)"`)
	availabilityKeyCountRe = regexp.MustCompile(`data-availability-count="([^"]+)" data-count="([0-9]+)"`)
	operationVersionRe     = regexp.MustCompile(`name="operation_version"\s+value="([0-9]+)"`)
	containerRowPattern    = regexp.MustCompile(`<tr[^>]*data-container-number="([^"]+)"`)
)

func parseRowCount(t *testing.T, body string) (displayed, rows int, countersSum int) {
	t.Helper()
	match := rowCountPattern.FindStringSubmatch(body)
	if len(match) != 2 {
		t.Fatalf("row count marker missing in body: %s", body)
	}
	displayed, err := strconv.Atoi(match[1])
	if err != nil {
		t.Fatalf("parse row count: %v", err)
	}
	rows = len(containerRowPattern.FindAllStringSubmatch(body, -1))
	for _, cm := range availabilityCountRe.FindAllStringSubmatch(body, -1) {
		n, err := strconv.Atoi(cm[1])
		if err != nil {
			t.Fatalf("parse availability count: %v", err)
		}
		countersSum += n
	}
	return displayed, rows, countersSum
}

func hasContainerRow(body, number string) bool {
	return strings.Contains(body, `data-container-number="`+number+`"`)
}

func containerRowHTML(t *testing.T, body, number string) string {
	t.Helper()
	pattern := regexp.MustCompile(`(?s)<tr[^>]*data-container-number="` + regexp.QuoteMeta(number) + `"[^>]*>.*?</tr>`)
	row := pattern.FindString(body)
	if row == "" {
		t.Fatalf("row %s missing in body: %s", number, body)
	}
	return row
}

func containerRowOpenTag(t *testing.T, body, number string) string {
	t.Helper()
	pattern := regexp.MustCompile(`<tr[^>]*data-container-number="` + regexp.QuoteMeta(number) + `"[^>]*>`)
	tag := pattern.FindString(body)
	if tag == "" {
		t.Fatalf("row tag %s missing in body: %s", number, body)
	}
	return tag
}

func containerCellHTML(t *testing.T, row, label string) string {
	t.Helper()
	pattern := regexp.MustCompile(`(?s)<td[^>]*data-label="` + regexp.QuoteMeta(label) + `"[^>]*>.*?</td>`)
	cell := pattern.FindString(row)
	if cell == "" {
		t.Fatalf("cell %q missing in row: %s", label, row)
	}
	return cell
}

func assertCellStamp(t *testing.T, row, label, modifier, text string) {
	t.Helper()
	cell := containerCellHTML(t, row, label)
	want := `<span class="status-badge status-` + modifier + `">` + text + `</span>`
	if !strings.Contains(cell, want) {
		t.Errorf("%s cell missing status stamp %q; cell=%s", label, want, cell)
	}
}

func availabilityCountsByKey(t *testing.T, body string) map[string]int {
	t.Helper()
	counts := make(map[string]int)
	for _, match := range availabilityKeyCountRe.FindAllStringSubmatch(body, -1) {
		n, err := strconv.Atoi(match[2])
		if err != nil {
			t.Fatalf("parse availability count for %s: %v", match[1], err)
		}
		counts[match[1]] = n
	}
	return counts
}

func parseOperationVersion(t *testing.T, body string) string {
	t.Helper()
	match := operationVersionRe.FindStringSubmatch(body)
	if len(match) != 2 {
		t.Fatalf("operation_version field missing in card body: %s", body)
	}
	return match[1]
}

func TestContainersListFiltersCountersResetAndCard(t *testing.T) {
	pool := startWebTestDB(t)
	env := seedContainerFixtures(t, pool)
	baseURL := startContainerTestServer(t, pool)

	dispatcher := newBrowser()
	loginClient(t, dispatcher, baseURL, "dispatcher", testDemoPassword)

	t.Run("anonymous and root redirect behavior", func(t *testing.T) {
		anonymous := newBrowser()
		resp, _ := getWithClient(t, anonymous, baseURL+"/containers")
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("anonymous GET /containers status = %d, want 401", resp.StatusCode)
		}
		resp, _ = getWithClient(t, anonymous, baseURL+"/containers/CSQU3054383")
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("anonymous GET card status = %d, want 401", resp.StatusCode)
		}
		resp, _ = getWithClient(t, anonymous, baseURL+"/")
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" {
			t.Fatalf("anonymous GET / = %d Location=%q, want 303 /login", resp.StatusCode, resp.Header.Get("Location"))
		}
		resp, _ = getWithClient(t, dispatcher, baseURL+"/")
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/containers" {
			t.Fatalf("dispatcher GET / = %d Location=%q, want 303 /containers", resp.StatusCode, resp.Header.Get("Location"))
		}
	})

	t.Run("normalized search and counters parity", func(t *testing.T) {
		query := url.Values{"q": {"csqu 3054383"}}
		resp, body := getWithClient(t, dispatcher, baseURL+"/containers?"+query.Encode())
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /containers?q status = %d, want 200; body=%s", resp.StatusCode, body)
		}
		if !hasContainerRow(body, "CSQU3054383") {
			t.Fatalf("normalized search did not find CSQU3054383: %s", body)
		}
		if hasContainerRow(body, "CSQU3050080") || hasContainerRow(body, "TGHU1234567") {
			t.Fatalf("normalized search returned another container: %s", body)
		}
		displayed, rows, countersSum := parseRowCount(t, body)
		if displayed != 1 || rows != 1 || countersSum != 1 {
			t.Fatalf("row/counter parity = displayed %d rows %d counters %d, want all 1", displayed, rows, countersSum)
		}
		if !strings.Contains(body, `data-filter-chip="q"`) {
			t.Fatalf("active q filter chip missing: %s", body)
		}
		if !strings.Contains(body, `href="/containers"`) || !strings.Contains(body, "Сбросить фильтры") {
			t.Fatalf("reset link missing with active filter: %s", body)
		}
	})

	t.Run("conjunctive facility and tech filters", func(t *testing.T) {
		query := url.Values{
			"facility": {strconv.FormatInt(env.northID, 10)},
			"tech":     {"ok"},
		}
		resp, body := getWithClient(t, dispatcher, baseURL+"/containers?"+query.Encode())
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET filtered status = %d, want 200", resp.StatusCode)
		}
		if !hasContainerRow(body, "CSQU3054383") || hasContainerRow(body, "CSQU3050080") || hasContainerRow(body, "TGHU1234567") {
			t.Fatalf("facility+tech filter rows wrong: %s", body)
		}
		displayed, rows, countersSum := parseRowCount(t, body)
		if displayed != 1 || rows != 1 || countersSum != 1 {
			t.Fatalf("filtered parity = displayed %d rows %d counters %d, want all 1", displayed, rows, countersSum)
		}
		if !strings.Contains(body, `data-filter-chip="facility"`) || !strings.Contains(body, `data-filter-chip="tech"`) {
			t.Fatalf("active facility/tech chips missing: %s", body)
		}

		query.Set("tech", "damaged")
		resp, body = getWithClient(t, dispatcher, baseURL+"/containers?"+query.Encode())
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET empty filtered status = %d, want 200", resp.StatusCode)
		}
		if strings.Contains(body, `data-container-number=`) {
			t.Fatalf("conjunctive filter should return no rows: %s", body)
		}
		if !strings.Contains(body, "Ничего не найдено") || !strings.Contains(body, "Сбросить фильтры") {
			t.Fatalf("empty state or reset missing: %s", body)
		}
		displayed, rows, countersSum = parseRowCount(t, body)
		if displayed != 0 || rows != 0 || countersSum != 0 {
			t.Fatalf("empty parity = displayed %d rows %d counters %d, want all 0", displayed, rows, countersSum)
		}
	})

	t.Run("facility name, availability filter and view effective reason", func(t *testing.T) {
		query := url.Values{"facility": {"terminal-yuzhny"}, "availability": {"unavailable"}}
		resp, body := getWithClient(t, dispatcher, baseURL+"/containers?"+query.Encode())
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET facility name + availability status = %d, want 200", resp.StatusCode)
		}
		if !hasContainerRow(body, "CSQU3050080") || hasContainerRow(body, "CSQU3054383") || hasContainerRow(body, "TGHU1234567") {
			t.Fatalf("facility+availability filter rows wrong: %s", body)
		}
		if !strings.Contains(body, `data-reason="damaged"`) {
			t.Fatalf("effective damaged reason missing: %s", body)
		}

		query = url.Values{"availability": {"on_review"}}
		resp, body = getWithClient(t, dispatcher, baseURL+"/containers?"+query.Encode())
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET on_review status = %d, want 200", resp.StatusCode)
		}
		if !hasContainerRow(body, "TGHU1234567") || hasContainerRow(body, "CSQU3054383") {
			t.Fatalf("on_review filter rows wrong: %s", body)
		}
		if !strings.Contains(body, `data-reason="needs_review"`) {
			t.Fatalf("effective needs_review reason from container_availability missing: %s", body)
		}

		query = url.Values{"availability": {"idle"}}
		resp, body = getWithClient(t, dispatcher, baseURL+"/containers?"+query.Encode())
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET idle status = %d, want 200", resp.StatusCode)
		}
		if !hasContainerRow(body, "CSQU3054383") || hasContainerRow(body, "CSQU3050080") || hasContainerRow(body, "TGHU1234567") {
			t.Fatalf("idle filter rows wrong: %s", body)
		}
	})

	t.Run("reset returns full fleet", func(t *testing.T) {
		query := url.Values{"q": {"no-such-container"}}
		resp, body := getWithClient(t, dispatcher, baseURL+"/containers?"+query.Encode())
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET no-result status = %d, want 200", resp.StatusCode)
		}
		if !strings.Contains(body, "Сбросить фильтры") {
			t.Fatalf("reset control missing: %s", body)
		}
		resp, body = getWithClient(t, dispatcher, baseURL+"/containers")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /containers status = %d, want 200", resp.StatusCode)
		}
		displayed, rows, countersSum := parseRowCount(t, body)
		if displayed != 3 || rows != 3 || countersSum != 3 {
			t.Fatalf("full fleet parity = displayed %d rows %d counters %d, want all 3", displayed, rows, countersSum)
		}
		for _, number := range []string{"CSQU3054383", "CSQU3050080", "TGHU1234567"} {
			if !hasContainerRow(body, number) {
				t.Fatalf("full fleet missing %s: %s", number, body)
			}
		}
	})

	t.Run("card axes confirming events timeline and effective availability", func(t *testing.T) {
		resp, body := getWithClient(t, dispatcher, baseURL+"/containers/CSQU3054383")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET card status = %d, want 200; body=%s", resp.StatusCode, body)
		}
		for _, want := range []string{
			"CSQU3054383",
			"Местонахождение", "Гружёность", "Перевозка", "Техническое состояние",
			"Терминал Северный", "Гружёный", "Нет", "Исправен",
			"GATE_IN", "INVENTORY_CONFIRMED", "dispatcher",
			"Инвентаризация склада", "Прибытие на терминал",
			`data-append-seq="1"`, `data-append-seq="2"`,
			fmt.Sprintf("data-event-id=%q", strconv.FormatInt(env.firstEventIDs[0], 10)),
			fmt.Sprintf("data-event-id=%q", strconv.FormatInt(env.firstEventIDs[1], 10)),
			"Событие №",
			"operation_version",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("card missing %q", want)
			}
		}
		if !strings.Contains(body, `data-availability-reason=""`) {
			t.Errorf("card missing effective available reason marker")
		}

		resp, body = getWithClient(t, dispatcher, baseURL+"/containers/CSQU3050080")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET second card status = %d, want 200", resp.StatusCode)
		}
		for _, want := range []string{"CSQU3050080", "Терминал Южный", "Порожний", "Повреждён", `data-availability-reason="damaged"`} {
			if !strings.Contains(body, want) {
				t.Errorf("second card missing %q", want)
			}
		}

		resp, body = getWithClient(t, dispatcher, baseURL+"/containers/TGHU1234567")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET third card status = %d, want 200", resp.StatusCode)
		}
		if !strings.Contains(body, `data-availability-reason="needs_review"`) {
			t.Errorf("third card missing effective needs_review reason: %s", body)
		}

		resp, _ = getWithClient(t, dispatcher, baseURL+"/containers/CSQU3054384")
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("GET unknown card status = %d, want 404", resp.StatusCode)
		}
	})

	t.Run("financial fields hidden from roles without view_money and shown to authorized roles", func(t *testing.T) {
		dispatcherResp, dispatcherBody := getWithClient(t, dispatcher, baseURL+"/containers/CSQU3054383")
		if dispatcherResp.StatusCode != http.StatusOK {
			t.Fatalf("dispatcher card status = %d, want 200", dispatcherResp.StatusCode)
		}
		terminal := newBrowser()
		loginClient(t, terminal, baseURL, "terminal", testDemoPassword)
		terminalResp, terminalBody := getWithClient(t, terminal, baseURL+"/containers/CSQU3054383")
		if terminalResp.StatusCode != http.StatusOK {
			t.Fatalf("terminal card status = %d, want 200", terminalResp.StatusCode)
		}
		for label, body := range map[string]string{"dispatcher": dispatcherBody, "terminal": terminalBody} {
			for _, forbidden := range []string{"Финансы", "7 320,00", "4 800,00", "1 200,00", "732000", "480000", "120000", "ООО Тестовый"} {
				if strings.Contains(body, forbidden) {
					t.Errorf("%s card exposed finance %q", label, forbidden)
				}
			}
		}

		for _, username := range []string{"accountant", "lease_mgr"} {
			client := newBrowser()
			loginClient(t, client, baseURL, username, testDemoPassword)
			resp, body := getWithClient(t, client, baseURL+"/containers/CSQU3054383")
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("%s card status = %d, want 200", username, resp.StatusCode)
			}
			for _, want := range []string{"Финансы", "7 320,00", "4 800,00", "1 200,00", "ООО Тестовый"} {
				if !strings.Contains(body, want) {
					t.Errorf("%s card missing finance %q: %s", username, want, body)
				}
			}
		}
	})
}

func TestContainerListLedgerMarkupStatusStampsAndControls(t *testing.T) {
	pool := startWebTestDB(t)
	_ = seedContainerFixtures(t, pool)
	baseURL := startContainerTestServer(t, pool)
	dispatcher := newBrowser()
	loginClient(t, dispatcher, baseURL, "dispatcher", testDemoPassword)

	resp, body := getWithClient(t, dispatcher, baseURL+"/containers")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /containers status = %d, want 200; body=%s", resp.StatusCode, body)
	}

	for _, want := range []string{
		`action="/containers" role="search" aria-label="Поиск и фильтры парка"`,
		`id="q" name="q"`,
		`id="facility" name="facility"`,
		`id="load" name="load"`,
		`id="trip" name="trip"`,
		`id="tech" name="tech"`,
		`id="availability" name="availability"`,
		`<option value="full">`,
		`<option value="empty">`,
		`<option value="unknown">`,
		`<option value="active">`,
		`<option value="none">`,
		`<option value="ok">`,
		`<option value="damaged">`,
		`<option value="awaiting_survey">`,
		`<option value="in_repair">`,
		`<option value="on_review">`,
		`<option value="in_use">`,
		`<option value="idle">`,
		`<option value="unavailable">`,
		`<button type="submit" class="primary">Применить</button>`,
		`data-row-count="3"`,
		`data-availability-count="idle" data-count="1"`,
		`data-availability-count="on_review" data-count="1"`,
		`data-availability-count="unavailable" data-count="1"`,
		`data-availability-count="in_repair" data-count="0"`,
		`data-availability-count="in_use" data-count="0"`,
		`<div class="table-wrap fleet-table-wrap" tabindex="0" role="region" aria-label="Таблица контейнеров">`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("GET /containers missing %q: %s", want, body)
		}
	}

	tableWrapStart := strings.Index(body, `<div class="table-wrap fleet-table-wrap"`)
	tableWrapEnd := strings.Index(body[tableWrapStart:], `</div>`)
	tableStart := strings.Index(body, `<table class="fleet-table">`)
	if tableWrapStart == -1 || tableWrapEnd == -1 || tableStart < tableWrapStart || tableStart > tableWrapStart+tableWrapEnd {
		t.Fatalf("fleet table must live inside .table-wrap; body=%s", body)
	}
	if got := strings.Count(body, `<table`); got != 1 {
		t.Errorf("containers page table count = %d, want 1", got)
	}

	for _, label := range []string{"Местонахождение", "Гружёность", "Перевозка", "Техсостояние", "Доступность"} {
		if got := strings.Count(body, `data-label="`+label+`"`); got != 3 {
			t.Errorf("data-label=%q count = %d, want 3", label, got)
		}
	}

	rows := []struct {
		number string
		stamps [][3]string
	}{
		{
			number: "CSQU3054383",
			stamps: [][3]string{
				{"Местонахождение", "info", "На площадке"},
				{"Гружёность", "info", "Гружёный"},
				{"Перевозка", "neutral", "Нет"},
				{"Техсостояние", "ok", "Исправен"},
				{"Доступность", "ok", "Простой"},
			},
		},
		{
			number: "CSQU3050080",
			stamps: [][3]string{
				{"Местонахождение", "info", "На площадке"},
				{"Гружёность", "ok", "Порожний"},
				{"Перевозка", "neutral", "Нет"},
				{"Техсостояние", "danger", "Повреждён"},
				{"Доступность", "neutral", "Недоступен"},
			},
		},
		{
			number: "TGHU1234567",
			stamps: [][3]string{
				{"Местонахождение", "info", "На площадке"},
				{"Гружёность", "ok", "Порожний"},
				{"Перевозка", "neutral", "Нет"},
				{"Техсостояние", "ok", "Исправен"},
				{"Доступность", "warn", "На сверке"},
			},
		},
	}
	for _, rowCase := range rows {
		row := containerRowHTML(t, body, rowCase.number)
		plate := `<a class="plate" href="/containers/` + rowCase.number + `">` + rowCase.number + `</a>`
		if !strings.Contains(row, plate) {
			t.Errorf("row %s missing plate link %q: %s", rowCase.number, plate, row)
		}
		for _, stamp := range rowCase.stamps {
			assertCellStamp(t, row, stamp[0], stamp[1], stamp[2])
		}
	}

	second := containerRowHTML(t, body, "CSQU3050080")
	if !strings.Contains(second, `data-axis="availability"`) || !strings.Contains(second, `data-availability="unavailable"`) || !strings.Contains(second, `data-reason="damaged"`) {
		t.Errorf("second row missing availability data attributes: %s", second)
	}
	if !strings.Contains(second, `· Повреждён`) {
		t.Errorf("second row missing muted reason detail: %s", second)
	}
	third := containerRowHTML(t, body, "TGHU1234567")
	if !strings.Contains(third, `data-axis="availability"`) || !strings.Contains(third, `data-availability="on_review"`) || !strings.Contains(third, `data-reason="needs_review"`) {
		t.Errorf("third row missing availability data attributes: %s", third)
	}
	if !strings.Contains(third, `· На сверке`) {
		t.Errorf("third row missing muted availability reason detail: %s", third)
	}

	for _, forbidden := range []string{`type="checkbox"`, `Пустой парк`, `Демо 404`, `style=`} {
		if strings.Contains(body, forbidden) {
			t.Errorf("GET /containers must not contain %q", forbidden)
		}
	}
}

func TestBuildListRowCopiesHasPendingReviewAndFields(t *testing.T) {
	facilityID := int64(7)
	lastFacilityID := int64(8)
	state := domain.AxisState{
		LocationMode:   "at_facility",
		FacilityID:     &facilityID,
		LastFacilityID: &lastFacilityID,
		LoadStatus:     "full",
		TripStatus:     "active",
		TripNumber:     "TRIP-2048",
		TechCondition:  "damaged",
	}
	for _, tc := range []struct {
		name    string
		pending bool
		bucket  domain.Bucket
	}{
		{name: "pending review row", pending: true, bucket: domain.BucketOnReview},
		{name: "axis conflict on_review without pending review", pending: false, bucket: domain.BucketOnReview},
		{name: "non-review row", pending: false, bucket: domain.BucketIdle},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := fleetSnapshotRow{
				ID:                 11,
				Number:             "CSQU3054383",
				LocationMode:       "at_facility",
				FacilityID:         &facilityID,
				FacilityName:       "Терминал Северный",
				LastFacilityID:     &lastFacilityID,
				LastFacilityName:   "Терминал Южный",
				LoadStatus:         "full",
				TripStatus:         "active",
				TripNumber:         "TRIP-2048",
				TechCondition:      "damaged",
				HasPendingReview:   tc.pending,
				AvailabilityReason: "needs_review",
				Version:            5,
			}
			row := buildListRow(snapshot, state, tc.bucket)
			if row.HasPendingReview != tc.pending {
				t.Errorf("HasPendingReview = %v, want %v", row.HasPendingReview, tc.pending)
			}
			if row.ID != snapshot.ID || row.Number != snapshot.Number ||
				row.LocationMode != state.LocationMode || row.LocationLabel != "На площадке" ||
				row.FacilityName != snapshot.FacilityName || row.LastFacilityName != snapshot.LastFacilityName ||
				row.LoadStatus != state.LoadStatus || row.LoadLabel != "Гружёный" ||
				row.TripStatus != state.TripStatus || row.TripLabel != "Активна" || row.TripNumber != state.TripNumber ||
				row.TechCondition != state.TechCondition || row.TechLabel != "Повреждён" ||
				row.AvailabilityBucket != string(tc.bucket) || row.AvailabilityLabel != ruAvailabilityBucket(tc.bucket) ||
				row.AvailabilityReason != snapshot.AvailabilityReason || row.AvailabilityReasonLabel != "На сверке" {
				t.Errorf("buildListRow fields changed unexpectedly: %+v", row)
			}
		})
	}
}

func TestContainerListReviewHighlightAndNoteOnlyForPendingReview(t *testing.T) {
	pool := startWebTestDB(t)
	env := seedContainerFixtures(t, pool)
	ctx := context.Background()
	conflictID := createFixtureContainer(t, pool, "TGHU7654321", "22G1")
	if _, err := pool.Exec(ctx, `
		INSERT INTO container_state (
			container_id, location_mode, load_status, trip_status, trip_number,
			tech_condition, availability_reason, version
		) VALUES ($1, 'unknown', 'unknown', 'none', 'CONFLICT-TRIP', 'unknown', '', 0)`,
		conflictID); err != nil {
		t.Fatalf("insert axis-conflict state without pending review: %v", err)
	}
	if env.thirdContainerID == 0 {
		t.Fatal("fixture third container id missing")
	}
	baseURL := startContainerTestServer(t, pool)
	dispatcher := newBrowser()
	loginClient(t, dispatcher, baseURL, "dispatcher", testDemoPassword)

	resp, body := getWithClient(t, dispatcher, baseURL+"/containers")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /containers status = %d, want 200; body=%s", resp.StatusCode, body)
	}

	pendingTag := containerRowOpenTag(t, body, "TGHU1234567")
	if !strings.Contains(pendingTag, `class="row-review"`) {
		t.Errorf("pending review row missing row-review class; tag=%s", pendingTag)
	}
	pendingRow := containerRowHTML(t, body, "TGHU1234567")
	if !strings.Contains(pendingRow, `data-availability="on_review"`) {
		t.Errorf("pending review row missing data-availability on_review: %s", pendingRow)
	}

	conflictTag := containerRowOpenTag(t, body, "TGHU7654321")
	if strings.Contains(conflictTag, `class="row-review"`) {
		t.Errorf("axis-conflict on_review row without pending review must not get row-review; tag=%s", conflictTag)
	}
	conflictRow := containerRowHTML(t, body, "TGHU7654321")
	if !strings.Contains(conflictRow, `data-availability="on_review"`) {
		t.Errorf("axis-conflict row should still be on_review bucket: %s", conflictRow)
	}
	assertCellStamp(t, conflictRow, "Доступность", "warn", "На сверке")

	for _, want := range []string{
		"Жёлтая подсветка",
		"контейнеры с событиями на сверке",
		`href="/containers?availability=on_review"`,
		"Показать все на сверке",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("GET /containers missing review explanation %q: %s", want, body)
		}
	}
}

func TestContainerListFacetCountsIgnoreSelectedAvailability(t *testing.T) {
	pool := startWebTestDB(t)
	env := seedContainerFixtures(t, pool)
	baseURL := startContainerTestServer(t, pool)

	dispatcher := newBrowser()
	loginClient(t, dispatcher, baseURL, "dispatcher", testDemoPassword)

	t.Run("selected availability filters rows while other facet counters stay meaningful", func(t *testing.T) {
		resp, body := getWithClient(t, dispatcher, baseURL+"/containers?availability=idle")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET idle filter status = %d, want 200", resp.StatusCode)
		}
		if !hasContainerRow(body, "CSQU3054383") || hasContainerRow(body, "CSQU3050080") || hasContainerRow(body, "TGHU1234567") {
			t.Fatalf("idle filter rows wrong: %s", body)
		}
		displayed, rows, _ := parseRowCount(t, body)
		if displayed != 1 || rows != 1 {
			t.Fatalf("idle filter displayed=%d rows=%d, want 1/1", displayed, rows)
		}
		counts := availabilityCountsByKey(t, body)
		want := map[string]int{
			"idle": 1, "on_review": 1, "unavailable": 1, "in_repair": 0, "in_use": 0,
		}
		if len(counts) != len(want) {
			t.Errorf("availability counters = %v, want keys %v", counts, want)
		}
		for key, wantCount := range want {
			if counts[key] != wantCount {
				t.Errorf("availability counter %s = %d, want %d", key, counts[key], wantCount)
			}
		}
	})

	t.Run("counters without availability selection match rows", func(t *testing.T) {
		resp, body := getWithClient(t, dispatcher, baseURL+"/containers")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /containers status = %d, want 200", resp.StatusCode)
		}
		displayed, rows, countersSum := parseRowCount(t, body)
		if displayed != 3 || rows != 3 || countersSum != 3 {
			t.Fatalf("full fleet displayed=%d rows=%d counters=%d, want all 3", displayed, rows, countersSum)
		}
	})

	t.Run("other active filters still constrain facet counters", func(t *testing.T) {
		query := url.Values{
			"facility":     {strconv.FormatInt(env.southID, 10)},
			"availability": {"idle"},
		}
		resp, body := getWithClient(t, dispatcher, baseURL+"/containers?"+query.Encode())
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET facility+availability status = %d, want 200", resp.StatusCode)
		}
		if hasContainerRow(body, "CSQU3050080") {
			t.Fatalf("south+idle should not return an unavailable container row: %s", body)
		}
		if !strings.Contains(body, "Ничего не найдено") || !strings.Contains(body, "Сбросить фильтры") {
			t.Fatalf("filtered empty state missing while availability counter remains: %s", body)
		}
		counts := availabilityCountsByKey(t, body)
		if counts["unavailable"] != 1 {
			t.Errorf("unavailable counter with south facility = %d, want 1; all=%v", counts["unavailable"], counts)
		}
		for _, key := range []string{"idle", "on_review", "in_repair", "in_use"} {
			if counts[key] != 0 {
				t.Errorf("%s counter with south facility = %d, want 0; all=%v", key, counts[key], counts)
			}
		}
	})
}

func TestContainerListEmptyFleetState(t *testing.T) {
	pool := startWebTestDB(t)
	baseURL := startContainerTestServer(t, pool)
	dispatcher := newBrowser()
	loginClient(t, dispatcher, baseURL, "dispatcher", testDemoPassword)

	t.Run("dispatcher empty fleet shows registry import guidance", func(t *testing.T) {
		resp, body := getWithClient(t, dispatcher, baseURL+"/containers")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /containers empty fleet status = %d, want 200", resp.StatusCode)
		}
		if !strings.Contains(body, "В реестре пока нет контейнеров") {
			t.Fatalf("empty fleet state message missing: %s", body)
		}
		if !strings.Contains(body, `href="/imports/registry"`) {
			t.Fatalf("dispatcher empty fleet import link missing: %s", body)
		}
		for _, forbidden := range []string{"Ничего не найдено", "Сбросить фильтры"} {
			if strings.Contains(body, forbidden) {
				t.Errorf("empty fleet state should not show %q: %s", forbidden, body)
			}
		}
	})

	t.Run("filtered empty state on empty fleet stays filtered empty", func(t *testing.T) {
		resp, body := getWithClient(t, dispatcher, baseURL+"/containers?q=none")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /containers?q=none status = %d, want 200", resp.StatusCode)
		}
		if strings.Contains(body, "В реестре пока нет контейнеров") {
			t.Errorf("filtered empty state should not claim an empty fleet: %s", body)
		}
		if !strings.Contains(body, "Ничего не найдено") || !strings.Contains(body, "Сбросить фильтры") {
			t.Fatalf("filtered empty state missing: %s", body)
		}
	})

	t.Run("non-dispatcher empty fleet omits import link", func(t *testing.T) {
		terminal := newBrowser()
		loginClient(t, terminal, baseURL, "terminal", testDemoPassword)
		resp, body := getWithClient(t, terminal, baseURL+"/containers")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("terminal GET /containers status = %d, want 200", resp.StatusCode)
		}
		if !strings.Contains(body, "В реестре пока нет контейнеров") {
			t.Fatalf("terminal empty fleet state message missing: %s", body)
		}
		if strings.Contains(body, `href="/imports/registry"`) {
			t.Errorf("terminal should not receive registry import link: %s", body)
		}
		for _, forbidden := range []string{"Ничего не найдено", "Сбросить фильтры"} {
			if strings.Contains(body, forbidden) {
				t.Errorf("terminal empty fleet state should not show %q: %s", forbidden, body)
			}
		}
	})
}

func TestContainerGateInMutationPermissionsAndTokens(t *testing.T) {
	pool := startWebTestDB(t)
	env := seedContainerFixtures(t, pool)
	baseURL := startContainerTestServer(t, pool)

	dispatcher := newBrowser()
	loginClient(t, dispatcher, baseURL, "dispatcher", testDemoPassword)

	// First container has two seeded events, so the card form starts at version 2.
	_, initialBody := getWithClient(t, dispatcher, baseURL+"/containers/CSQU3054383")
	initialVersion := parseOperationVersion(t, initialBody)
	if initialVersion != "2" {
		t.Fatalf("initial operation_version = %s, want 2", initialVersion)
	}
	csrf := sessionCSRFForUser(t, pool, "dispatcher")

	t.Run("missing csrf returns 403 without event", func(t *testing.T) {
		resp := postForm(t, dispatcher, baseURL+"/containers/CSQU3054383/gate-in", url.Values{
			"facility_id":       {strconv.FormatInt(env.southID, 10)},
			"load_status":       {"empty"},
			"operation_version": {initialVersion},
			"reason":            {"Без CSRF"},
		})
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("POST without csrf status = %d, want 403", resp.StatusCode)
		}
		if got := countContainerEvents(t, pool, env.firstContainerID); got != 2 {
			t.Fatalf("events after missing csrf = %d, want 2", got)
		}
	})

	t.Run("stale version token returns 409 without event", func(t *testing.T) {
		resp := postForm(t, dispatcher, baseURL+"/containers/CSQU3054383/gate-in", url.Values{
			"facility_id":       {strconv.FormatInt(env.southID, 10)},
			"load_status":       {"empty"},
			"operation_version": {"1"},
			"reason":            {"Устаревшая форма"},
			"csrf_token":        {csrf},
		})
		resp.Body.Close()
		if resp.StatusCode != http.StatusConflict {
			t.Fatalf("stale version status = %d, want 409", resp.StatusCode)
		}
		if got := countContainerEvents(t, pool, env.firstContainerID); got != 2 {
			t.Fatalf("events after stale version = %d, want 2", got)
		}
	})

	t.Run("accountant POST returns 403 without event", func(t *testing.T) {
		accountant := newBrowser()
		loginClient(t, accountant, baseURL, "accountant", testDemoPassword)
		accountantCSRF := sessionCSRFForUser(t, pool, "accountant")
		currentVersion := currentStateVersion(t, pool, env.firstContainerID)
		resp := postForm(t, accountant, baseURL+"/containers/CSQU3054383/gate-in", url.Values{
			"facility_id":       {strconv.FormatInt(env.northID, 10)},
			"load_status":       {"full"},
			"operation_version": {strconv.FormatInt(currentVersion, 10)},
			"reason":            {"Чужая роль"},
			"csrf_token":        {accountantCSRF},
		})
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("accountant POST status = %d, want 403", resp.StatusCode)
		}
		if got := countContainerEvents(t, pool, env.firstContainerID); got != 2 {
			t.Fatalf("events after accountant POST = %d, want 2", got)
		}
	})

	t.Run("validation and record errors are mapped", func(t *testing.T) {
		resp := postForm(t, dispatcher, baseURL+"/containers/CSQU3054383/gate-in", url.Values{
			"facility_id":       {"999999"},
			"load_status":       {"full"},
			"operation_version": {initialVersion},
			"csrf_token":        {csrf},
		})
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("invalid facility status = %d, want 400", resp.StatusCode)
		}
		if got := countContainerEvents(t, pool, env.firstContainerID); got != 2 {
			t.Fatalf("events after invalid facility = %d, want 2", got)
		}

		resp = postForm(t, dispatcher, baseURL+"/containers/CSQU3054384/gate-in", url.Values{
			"facility_id":       {strconv.FormatInt(env.northID, 10)},
			"load_status":       {"full"},
			"operation_version": {"0"},
			"csrf_token":        {csrf},
		})
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("unknown container POST status = %d, want 404", resp.StatusCode)
		}
	})

	t.Run("dispatcher GATE_IN redirects 303 and updates card and projection", func(t *testing.T) {
		resp := postForm(t, dispatcher, baseURL+"/containers/CSQU3054383/gate-in", url.Values{
			"facility_id":       {strconv.FormatInt(env.southID, 10)},
			"load_status":       {"empty"},
			"fact_date":         {"2026-12-03"},
			"reason":            {"Прибытие на южный терминал"},
			"operation_version": {initialVersion},
			"csrf_token":        {csrf},
		})
		defer resp.Body.Close()
		bodyBytes, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("GATE_IN status = %d, want 303; body=%s", resp.StatusCode, string(bodyBytes))
		}
		if loc := resp.Header.Get("Location"); loc != "/containers/CSQU3054383" {
			t.Fatalf("GATE_IN Location = %q, want /containers/CSQU3054383", loc)
		}

		cardResp, cardBody := getWithClient(t, dispatcher, baseURL+"/containers/CSQU3054383")
		if cardResp.StatusCode != http.StatusOK {
			t.Fatalf("card after GATE_IN status = %d, want 200", cardResp.StatusCode)
		}
		for _, want := range []string{
			"Терминал Южный", "Порожний", "Прибытие на южный терминал",
			`data-append-seq="3"`, "GATE_IN",
		} {
			if !strings.Contains(cardBody, want) {
				t.Errorf("card after GATE_IN missing %q: %s", want, cardBody)
			}
		}
		if got := parseOperationVersion(t, cardBody); got != "3" {
			t.Fatalf("operation_version after GATE_IN = %s, want 3", got)
		}
		if got := countContainerEvents(t, pool, env.firstContainerID); got != 3 {
			t.Fatalf("events after GATE_IN = %d, want 3", got)
		}
		var locationMode, loadStatus string
		var facilityID int64
		if err := pool.QueryRow(context.Background(), `
			SELECT location_mode, facility_id, load_status
			FROM container_state WHERE container_id = $1`, env.firstContainerID).
			Scan(&locationMode, &facilityID, &loadStatus); err != nil {
			t.Fatalf("read projection after GATE_IN: %v", err)
		}
		if locationMode != "at_facility" || facilityID != env.southID || loadStatus != "empty" {
			t.Fatalf("projection after GATE_IN = %s/%d/%s, want at_facility/%d/empty", locationMode, facilityID, loadStatus, env.southID)
		}

		// The old version token is now stale and must not create another event.
		staleResp := postForm(t, dispatcher, baseURL+"/containers/CSQU3054383/gate-in", url.Values{
			"facility_id":       {strconv.FormatInt(env.northID, 10)},
			"load_status":       {"full"},
			"operation_version": {initialVersion},
			"csrf_token":        {csrf},
		})
		staleResp.Body.Close()
		if staleResp.StatusCode != http.StatusConflict {
			t.Fatalf("replayed old version status = %d, want 409", staleResp.StatusCode)
		}
		if got := countContainerEvents(t, pool, env.firstContainerID); got != 3 {
			t.Fatalf("events after stale replay = %d, want 3", got)
		}
	})
}

func TestCardTimelinePayloadRedactionByViewMoney(t *testing.T) {
	pool := startWebTestDB(t)
	env := seedContainerFixtures(t, pool)
	baseURL := startContainerTestServer(t, pool)
	ctx := context.Background()

	repairPayload := `{"repair_job_id":424242,"result_condition":"ok","cost_minor":777700,"payer":"ООО Синтетический подрядчик","company_share_minor":555500}`
	leasePayload := `{"lease_id":313131,"terms":{"daily_rate_minor":999900,"free_days":3,"vat_mode":"vat_on_top","currency":"RUB"}}`
	var repairEventID, leaseEventID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO container_events (
			container_id, append_seq, event_type, planned_or_actual, fact_date,
			author_id, source, source_ref, external_id, reason, payload, payload_hash
		) VALUES ($1, 3, 'REPAIR_COMPLETED', 'actual', '2026-12-04T10:00:00Z',
			$2, 'form', 'test-repair', 'payload-regression-repair', 'Синтетический ремонт', $3::jsonb, $4)
		RETURNING id`,
		env.firstContainerID, env.dispatcherID, repairPayload, strings.Repeat("c", 64)).Scan(&repairEventID); err != nil {
		t.Fatalf("insert REPAIR_COMPLETED payload fixture: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		INSERT INTO container_events (
			container_id, append_seq, event_type, planned_or_actual, fact_date,
			author_id, source, source_ref, external_id, reason, payload, payload_hash
		) VALUES ($1, 4, 'LEASE_ISSUED', 'actual', '2026-12-05T10:00:00Z',
			$2, 'form', 'test-lease', 'payload-regression-lease', 'Синтетическая аренда', $3::jsonb, $4)
		RETURNING id`,
		env.firstContainerID, env.dispatcherID, leasePayload, strings.Repeat("d", 64)).Scan(&leaseEventID); err != nil {
		t.Fatalf("insert LEASE_ISSUED payload fixture: %v", err)
	}

	financialKeysAndValues := []string{
		"cost_minor", "company_share_minor", "daily_rate_minor", "payer", "terms",
		"777700", "555500", "999900", "ООО Синтетический подрядчик",
	}

	for _, username := range []string{"dispatcher", "terminal"} {
		client := newBrowser()
		loginClient(t, client, baseURL, username, testDemoPassword)
		resp, body := getWithClient(t, client, baseURL+"/containers/CSQU3054383")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s card status = %d, want 200", username, resp.StatusCode)
		}
		if !strings.Contains(body, "Данные события скрыты для вашей роли") {
			t.Errorf("%s card missing safe hidden-payload notice", username)
		}
		for _, forbidden := range financialKeysAndValues {
			if strings.Contains(body, forbidden) {
				t.Errorf("%s card exposed protected timeline payload %q", username, forbidden)
			}
		}
		if strings.Contains(body, "Финансы") {
			t.Errorf("%s card exposed finance section", username)
		}
	}

	for _, username := range []string{"accountant", "lease_mgr"} {
		client := newBrowser()
		loginClient(t, client, baseURL, username, testDemoPassword)
		resp, body := getWithClient(t, client, baseURL+"/containers/CSQU3054383")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s card status = %d, want 200", username, resp.StatusCode)
		}
		for _, want := range []string{
			"cost_minor", "777700", "company_share_minor", "555500",
			"ООО Синтетический подрядчик", "terms", "daily_rate_minor", "999900",
			fmt.Sprintf("data-event-id=%q", strconv.FormatInt(repairEventID, 10)),
			fmt.Sprintf("data-event-id=%q", strconv.FormatInt(leaseEventID, 10)),
		} {
			if !strings.Contains(body, want) {
				t.Errorf("%s card missing allowed timeline payload %q", username, want)
			}
		}
		if !strings.Contains(body, "Финансы") {
			t.Errorf("%s card missing finance section", username)
		}
	}
}

func dropRepairCompletedCostRequiredCheck(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	var conname string
	if err := pool.QueryRow(ctx, `
		SELECT conname
		FROM pg_constraint
		WHERE conrelid = 'repair_jobs'::regclass
		  AND contype = 'c'
		  AND pg_get_constraintdef(oid) LIKE '%cost_minor IS NOT NULL%'
		  AND pg_get_constraintdef(oid) LIKE '%completed_at IS NOT NULL%'
		LIMIT 1`).Scan(&conname); err != nil {
		t.Fatalf("find repair completion cost constraint: %v", err)
	}
	quoted := `"` + strings.ReplaceAll(conname, `"`, `""`) + `"`
	if _, err := pool.Exec(ctx, `ALTER TABLE repair_jobs DROP CONSTRAINT `+quoted); err != nil {
		t.Fatalf("drop repair completion cost constraint in disposable test DB: %v", err)
	}
}

func TestCardCompletedRepairWithNullCostMinorReturns200(t *testing.T) {
	pool := startWebTestDB(t)
	env := seedContainerFixtures(t, pool)
	baseURL := startContainerTestServer(t, pool)

	dropRepairCompletedCostRequiredCheck(t, pool)
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO repair_jobs (
			container_id, contractor_facility_id, dispatched_at, completed_at,
			dispatched_by, completed_by, cost_minor, payer, company_share_minor,
			result_condition, share_confirmed_by, share_confirmed_at
		) VALUES ($1, $2, now() - interval '2 days', now() - interval '1 day',
			$3, $4, NULL, 'company', NULL, 'ok', NULL, NULL)`,
		env.secondContainerID, env.contractorID, env.terminalID, env.terminalID); err != nil {
		t.Fatalf("insert completed repair with NULL cost fixture: %v", err)
	}

	accountant := newBrowser()
	loginClient(t, accountant, baseURL, "accountant", testDemoPassword)
	resp, body := getWithClient(t, accountant, baseURL+"/containers/CSQU3050080")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("accountant card with NULL repair cost status = %d, want 200; body=%s", resp.StatusCode, body)
	}
	if !strings.Contains(body, "Ожидает подтверждения") {
		t.Errorf("card missing pending repair share label: %s", body)
	}
	if !strings.Contains(body, "Стоимость не указана") {
		t.Errorf("card missing explicit unknown repair cost label: %s", body)
	}
	if strings.Contains(body, `data-finance="repair"`) {
		t.Errorf("card still renders duplicate old repair finance block: %s", body)
	}
	if got := strings.Count(body, "Ожидает подтверждения"); got != 1 {
		t.Errorf("pending repair label rendered %d times, want 1: %s", got, body)
	}
	if strings.Contains(body, `data value="0"`) || strings.Contains(body, "0,00 ₽") {
		t.Errorf("unknown repair cost was rendered as zero: %s", body)
	}

	dispatcher := newBrowser()
	loginClient(t, dispatcher, baseURL, "dispatcher", testDemoPassword)
	resp, body = getWithClient(t, dispatcher, baseURL+"/containers/CSQU3050080")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dispatcher card with NULL repair cost status = %d, want 200", resp.StatusCode)
	}
	if strings.Contains(body, "Ожидает подтверждения") || strings.Contains(body, "Стоимость не указана") {
		t.Errorf("dispatcher card exposed repair finance row: %s", body)
	}
}

func countContainerEvents(t *testing.T, pool *pgxpool.Pool, containerID int64) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM container_events WHERE container_id = $1`, containerID).Scan(&n); err != nil {
		t.Fatalf("count container events: %v", err)
	}
	return n
}

func currentStateVersion(t *testing.T, pool *pgxpool.Pool, containerID int64) int64 {
	t.Helper()
	var version int64
	if err := pool.QueryRow(context.Background(), `SELECT COALESCE((SELECT version FROM container_state WHERE container_id = $1), 0)`, containerID).Scan(&version); err != nil {
		t.Fatalf("read state version: %v", err)
	}
	return version
}
