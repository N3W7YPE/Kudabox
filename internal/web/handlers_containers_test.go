package web

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"kudabox/internal/ai"
	"kudabox/internal/containers"
	"kudabox/internal/domain"
	"kudabox/internal/photos"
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
			for _, forbidden := range []string{"Финансы", "7 320,00", "4 800,00", "1 200,00", "732000", "480000", "120000", "ООО Тестовый", "rate_rub", "rate_minor", "cost_rub", "cost_minor", "company_share_rub", "company_share_minor"} {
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

func cardHeaderHTML(t *testing.T, body string) string {
	t.Helper()
	start := strings.Index(body, `<header class="page-header">`)
	if start < 0 {
		t.Fatalf("card header missing in body: %s", body)
	}
	end := strings.Index(body[start:], `</header>`)
	if end < 0 {
		t.Fatalf("card header closing tag missing in body: %s", body)
	}
	return body[start : start+end+len("</header>")]
}

func cardAvailabilityBadge(t *testing.T, body string) (openTag, inner string) {
	t.Helper()
	pattern := regexp.MustCompile(`(?s)<p class="availability-badge"([^>]*)>(.*?)</p>`)
	match := pattern.FindStringSubmatch(body)
	if len(match) != 3 {
		t.Fatalf("availability badge missing in body: %s", body)
	}
	return match[1], match[2]
}

func cardActionPanelByMarker(t *testing.T, body, marker string) (openAttrs, content string) {
	t.Helper()
	pattern := regexp.MustCompile(`(?s)<details class="action-panel"([^>]*)>(.*?)</details>`)
	for _, match := range pattern.FindAllStringSubmatch(body, -1) {
		if strings.Contains(match[2], marker) {
			return match[1], match[2]
		}
	}
	t.Fatalf("no action-panel containing %q in body: %s", marker, body)
	return "", ""
}

func cardPrimaryActionLink(t *testing.T, header string) (attrs, label string) {
	t.Helper()
	pattern := regexp.MustCompile(`<a class="button-link primary"([^>]*)>([^<]*)</a>`)
	match := pattern.FindStringSubmatch(header)
	if len(match) != 3 {
		t.Fatalf("primary action link missing in header: %s", header)
	}
	return match[1], match[2]
}

func cardAxisHTML(t *testing.T, body, axis string) string {
	t.Helper()
	pattern := regexp.MustCompile(`(?s)<div class="axis" data-axis="` + regexp.QuoteMeta(axis) + `">.*?</div>`)
	block := pattern.FindString(body)
	if block == "" {
		t.Fatalf("axis %q missing in body: %s", axis, body)
	}
	return block
}

func TestContainerCardPlateProvenanceLocalizedReasonAndActionPanels(t *testing.T) {
	pool := startWebTestDB(t)
	env := seedContainerFixtures(t, pool)
	baseURL := startContainerTestServer(t, pool)
	ctx := context.Background()

	dispatcher := newBrowser()
	loginClient(t, dispatcher, baseURL, "dispatcher", testDemoPassword)

	// First container: dispatcher at facility, no active trip -> assignment is primary.
	resp, body := getWithClient(t, dispatcher, baseURL+"/containers/CSQU3054383")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dispatcher GET first card status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(body, `<h1 class="plate plate-lg">CSQU3054383</h1>`) {
		t.Errorf("card number missing plate h1 markup")
	}
	header := cardHeaderHTML(t, body)
	for _, want := range []string{
		`data-availability-reason=""`,
		`href="#trip-assigned-heading"`,
		`class="button-link primary"`,
		"Назначить перевозку",
		"Без ограничений",
	} {
		if !strings.Contains(header, want) {
			t.Errorf("dispatcher card header missing %q: %s", want, header)
		}
	}
	if strings.Contains(header, "<code") {
		t.Errorf("card header must not render raw availability code: %s", header)
	}
	if got := strings.Count(header, `class="button-link primary"`); got != 1 {
		t.Errorf("card header primary action count = %d, want 1: %s", got, header)
	}

	// All dispatcher forms remain in the DOM, wrapped in action panels.
	dispatcherPanels := []struct {
		heading string
		action  string
		fields  []string
	}{
		{"gate-in-heading", `/containers/CSQU3054383/gate-in`, []string{`name="facility_id"`, `name="load_status"`, `name="operation_version"`, `name="form_token"`}},
		{"gate-out-heading", `/containers/CSQU3054383/gate-out`, []string{`name="fact_date"`, `name="reason"`}},
		{"trip-assigned-heading", `/containers/CSQU3054383/trip-assigned`, []string{`name="trip_number"`, `name="fact_date"`}},
		{"trip-released-heading", `/containers/CSQU3054383/trip-released`, []string{`name="planned_or_actual"`, `name="reason"`}},
		{"inventory-heading", `/containers/CSQU3054383/inventory`, []string{`name="location_mode"`, `name="tech_condition"`}},
		{"correction-heading", `/containers/CSQU3054383/correction`, []string{`name="target_event_id"`, `name="reason"`}},
	}
	if got := strings.Count(body, `<details class="action-panel"`); got != len(dispatcherPanels) {
		t.Errorf("dispatcher action panel count = %d, want %d", got, len(dispatcherPanels))
	}
	for _, panel := range dispatcherPanels {
		openAttrs, content := cardActionPanelByMarker(t, body, fmt.Sprintf(`id="%s"`, panel.heading))
		if !strings.Contains(content, fmt.Sprintf(`<h2 id="%s">`, panel.heading)) {
			t.Errorf("panel %s missing heading inside details", panel.heading)
		}
		if !strings.Contains(content, fmt.Sprintf(`action="%s"`, panel.action)) {
			t.Errorf("panel %s missing form action %s in DOM", panel.heading, panel.action)
		}
		for _, field := range panel.fields {
			if !strings.Contains(content, field) {
				t.Errorf("panel %s missing field %s in DOM", panel.heading, field)
			}
		}
		if panel.heading == "trip-assigned-heading" {
			if !strings.Contains(openAttrs, "open") {
				t.Errorf("primary target panel %s must be open, attrs=%q", panel.heading, openAttrs)
			}
		} else if strings.Contains(openAttrs, "open") {
			t.Errorf("non-primary panel %s must be closed, attrs=%q", panel.heading, openAttrs)
		}
	}

	// Each axis with a confirming event links its provenance to the timeline row.
	var locEvent, loadEvent, tripEvent, techEvent *int64
	if err := pool.QueryRow(ctx, `
		SELECT location_event_id, load_event_id, trip_event_id, tech_event_id
		FROM container_state WHERE container_id = $1`, env.firstContainerID).
		Scan(&locEvent, &loadEvent, &tripEvent, &techEvent); err != nil {
		t.Fatalf("load projection event ids: %v", err)
	}
	axes := []struct {
		name string
		id   *int64
	}{
		{"location", locEvent},
		{"load", loadEvent},
		{"trip", tripEvent},
		{"tech", techEvent},
	}
	for _, axis := range axes {
		block := cardAxisHTML(t, body, axis.name)
		if axis.id == nil {
			if !strings.Contains(block, "Нет подтверждающего события") {
				t.Errorf("axis %s without event missing empty provenance: %s", axis.name, block)
			}
			continue
		}
		link := fmt.Sprintf(`<a href="#event-%d">Событие №%d</a>`, *axis.id, *axis.id)
		if !strings.Contains(block, link) {
			t.Errorf("axis %s missing provenance link %q: %s", axis.name, link, block)
		}
		if !strings.Contains(block, "<time datetime=") {
			t.Errorf("axis %s missing provenance time: %s", axis.name, block)
		}
		if !strings.Contains(body, fmt.Sprintf(`id="event-%d"`, *axis.id)) {
			t.Errorf("timeline anchor for event %d missing", *axis.id)
		}
	}
	if strings.Contains(body, "Событие №"+strconv.FormatInt(env.firstEventIDs[0], 10)+" ·") {
		t.Errorf("legacy non-clickable provenance text still rendered")
	}

	// Effective raw reasons remain in data attributes while users see localized labels.
	resp, body = getWithClient(t, dispatcher, baseURL+"/containers/CSQU3050080")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dispatcher GET damaged card status = %d, want 200", resp.StatusCode)
	}
	openAttrs, inner := cardAvailabilityBadge(t, body)
	if !strings.Contains(openAttrs, `data-availability-reason="damaged"`) {
		t.Errorf("damaged card missing data-availability-reason attribute: %s", openAttrs)
	}
	if !strings.Contains(inner, "Повреждён") || strings.Contains(inner, "damaged") || strings.Contains(inner, "<code") {
		t.Errorf("damaged card badge must show localized reason without raw code: %s", inner)
	}
	if strings.Contains(body, `<code>damaged</code>`) {
		t.Errorf("damaged card still renders raw availability reason code")
	}

	resp, body = getWithClient(t, dispatcher, baseURL+"/containers/TGHU1234567")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dispatcher GET review card status = %d, want 200", resp.StatusCode)
	}
	openAttrs, inner = cardAvailabilityBadge(t, body)
	if !strings.Contains(openAttrs, `data-availability-reason="needs_review"`) {
		t.Errorf("review card missing data-availability-reason attribute: %s", openAttrs)
	}
	if !strings.Contains(inner, "На сверке") || strings.Contains(inner, "needs_review") || strings.Contains(inner, "<code") {
		t.Errorf("review card badge must show localized reason without raw code: %s", inner)
	}
	if strings.Contains(body, `<code>needs_review</code>`) {
		t.Errorf("review card still renders raw availability reason code")
	}

	// A container with no events gets initial inventory as the primary dispatcher action.
	emptyID := createFixtureContainer(t, pool, "MSCU9999999", "22G1")
	resp, body = getWithClient(t, dispatcher, baseURL+"/containers/MSCU9999999")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dispatcher GET empty card status = %d, want 200; body=%s", resp.StatusCode, body)
	}
	if !strings.Contains(body, fmt.Sprintf(`data-container-number="MSCU9999999"`)) {
		t.Errorf("empty card missing container marker; id=%d", emptyID)
	}
	header = cardHeaderHTML(t, body)
	for _, want := range []string{`href="#inventory-heading"`, "Провести начальную сверку"} {
		if !strings.Contains(header, want) {
			t.Errorf("empty card header missing %q: %s", want, header)
		}
	}
	openAttrs, content := cardActionPanelByMarker(t, body, `id="inventory-heading"`)
	if !strings.Contains(openAttrs, "open") || !strings.Contains(content, `action="/containers/MSCU9999999/inventory"`) {
		t.Errorf("empty card inventory panel must be open with form; attrs=%q", openAttrs)
	}
	for _, axis := range []string{"location", "load", "trip", "tech"} {
		block := cardAxisHTML(t, body, axis)
		if !strings.Contains(block, "Нет подтверждающего события") {
			t.Errorf("empty container axis %s missing no-event provenance: %s", axis, block)
		}
		if strings.Contains(block, `<a href="#event-`) {
			t.Errorf("empty container axis %s unexpectedly has provenance link: %s", axis, block)
		}
	}
}

func TestContainerCardTemplateOpensErrorPanelsAndKeepsFormsInDOM(t *testing.T) {
	base := containerCardPage{
		Title:                 "CSQU3054383 - Kudabox",
		Number:                "CSQU3054383",
		RoleLabel:             "Диспетчер",
		CSRFToken:             "csrf-1",
		FormToken:             "form-1",
		Version:               7,
		Facilities:            []facilityOption{{ID: 1, NameDisplay: "Терминал Северный", TypeLabel: "терминал"}},
		FormErrors:            map[string]string{},
		LocationAxis:          cardAxis{ValueCode: "at_facility", ValueLabel: "На площадке"},
		LoadAxis:              cardAxis{ValueCode: "empty", ValueLabel: "Порожний"},
		TripAxis:              cardAxis{ValueCode: "none", ValueLabel: "Нет"},
		TechAxis:              cardAxis{ValueCode: "damaged", ValueLabel: "Повреждён"},
		CanRecordMovement:     true,
		CanAssignTrip:         true,
		CanReleaseTrip:        true,
		CanInventory:          true,
		CanCorrectOperational: true,
		CanIssueLease:         true,
		CanReturnLease:        true,
		CanDispatchRepair:     true,
		CanCompleteRepair:     true,
		CanConfirmShare:       true,
		ActiveLease:           &activeLeaseView{ID: 9, IssuedOn: "2026-12-01"},
		ActiveRepair:          &repairJobView{ID: 12, ContractorName: "Подрядчик", DispatchedDisplay: "01.12.2026 10:00", DispatchedISO: "2026-12-01T10:00:00+02:00"},
		RepairJobs:            []repairJobView{{ID: 12, ContractorName: "Подрядчик", Completed: true, ShareConfirmed: false, Payer: "company"}},
	}
	formKeys := []string{
		"gate-out", "trip-assigned", "trip-released", "inventory", "correction",
		"lease-issue", "lease-return", "repair-dispatch", "repair-complete", "repair-confirm-share",
	}
	withErrors := base
	withErrors.GateInError = "Ошибка прибытия"
	withErrors.FormErrors = map[string]string{}
	for _, key := range formKeys {
		withErrors.FormErrors[key] = "Ошибка формы " + key
	}
	var buf bytes.Buffer
	if err := containerCardTemplate.ExecuteTemplate(&buf, "layout", withErrors); err != nil {
		t.Fatalf("render error card template: %v", err)
	}
	body := buf.String()

	expectedForms := map[string]string{
		"gate-in-heading":             `action="/containers/CSQU3054383/gate-in"`,
		"gate-out-heading":            `action="/containers/CSQU3054383/gate-out"`,
		"trip-assigned-heading":       `action="/containers/CSQU3054383/trip-assigned"`,
		"trip-released-heading":       `action="/containers/CSQU3054383/trip-released"`,
		"inventory-heading":           `action="/containers/CSQU3054383/inventory"`,
		"correction-heading":          `action="/containers/CSQU3054383/correction"`,
		"lease-issue-heading":         `action="/containers/CSQU3054383/lease/issue"`,
		"lease-return-heading":        `action="/leases/9/return"`,
		"repair-dispatch-heading":     `action="/containers/CSQU3054383/repair/dispatch"`,
		"repair-complete-heading":     `action="/repair/12/complete"`,
		"repair-confirm-share-marker": `action="/repair/12/confirm-share"`,
	}
	for marker, action := range expectedForms {
		searchMarker := marker
		if marker == "repair-confirm-share-marker" {
			searchMarker = action
		} else {
			searchMarker = fmt.Sprintf(`id="%s"`, marker)
		}
		openAttrs, content := cardActionPanelByMarker(t, body, searchMarker)
		if !strings.Contains(openAttrs, "open") {
			t.Errorf("error panel %s must have open attribute, attrs=%q", marker, openAttrs)
		}
		if !strings.Contains(content, action) || !strings.Contains(content, "<form") {
			t.Errorf("error panel %s must keep form %s in DOM", marker, action)
		}
	}
	for _, errText := range []string{
		"Ошибка прибытия",
		"Ошибка формы gate-out",
		"Ошибка формы trip-assigned",
		"Ошибка формы trip-released",
		"Ошибка формы inventory",
		"Ошибка формы correction",
		"Ошибка формы lease-issue",
		"Ошибка формы lease-return",
		"Ошибка формы repair-dispatch",
		"Ошибка формы repair-complete",
		"Ошибка формы repair-confirm-share",
	} {
		if !strings.Contains(body, errText) {
			t.Errorf("rendered error card missing %q", errText)
		}
	}

	// Without errors, non-primary panels stay collapsed while keeping forms in DOM.
	noErrors := base
	noErrors.FormErrors = map[string]string{}
	buf.Reset()
	if err := containerCardTemplate.ExecuteTemplate(&buf, "layout", noErrors); err != nil {
		t.Fatalf("render no-error card template: %v", err)
	}
	body = buf.String()
	for marker := range expectedForms {
		searchMarker := fmt.Sprintf(`id="%s"`, marker)
		if marker == "repair-confirm-share-marker" {
			searchMarker = `action="/repair/12/confirm-share"`
		}
		openAttrs, content := cardActionPanelByMarker(t, body, searchMarker)
		if strings.Contains(openAttrs, "open") {
			t.Errorf("no-error panel %s must be closed, attrs=%q", marker, openAttrs)
		}
		if !strings.Contains(content, "<form") {
			t.Errorf("no-error panel %s must keep form in DOM", marker)
		}
	}
}

func TestContainerCardActionPanelStyles(t *testing.T) {
	ts := startTestServer(t, staticFileServer())
	resp, css := getWithClient(t, newBrowser(), ts.URL+"/static/styles.css")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /static/styles.css status = %d, want 200", resp.StatusCode)
	}
	for _, selector := range []string{
		".container-card .page-header h1.plate",
		".action-panel",
		".action-panel > summary",
		".action-panel[open] > summary",
		".action-panel > summary:focus-visible",
		".action-panel > .event-form-section",
		".action-panel > .action-panel-content",
	} {
		if !hasCSSSelector(css, selector) {
			t.Errorf("styles.css missing action panel selector %s", selector)
		}
	}
	if block := cssDeclarationBlock(t, css, ".action-panel > summary"); !strings.Contains(block, "min-height: 44px") {
		t.Errorf(".action-panel > summary must keep a 44px target; got %q", strings.TrimSpace(block))
	}
	if block := cssDeclarationBlock(t, css, ".action-panel > summary:focus-visible"); !strings.Contains(block, "var(--focus-ring)") {
		t.Errorf(".action-panel > summary:focus-visible must show focus ring; got %q", strings.TrimSpace(block))
	}
	if block := cssDeclarationBlock(t, css, ".action-panel > .event-form-section"); !strings.Contains(block, "margin-top: 0") {
		t.Errorf(".action-panel > .event-form-section must reset section margin; got %q", strings.TrimSpace(block))
	}
	mobileBlock := cssDeclarationBlock(t, css, "@media (max-width: 640px)")
	if !strings.Contains(mobileBlock, ".action-panel > summary") || !strings.Contains(mobileBlock, ".action-panel > .event-form-section") {
		t.Errorf("@media (max-width: 640px) missing scoped action-panel spacing rules")
	}
}

func TestContainerCardPrimaryActionPerRoleMarkup(t *testing.T) {
	pool := startWebTestDB(t)
	env := seedContainerFixtures(t, pool)
	baseURL := startContainerTestServer(t, pool)
	ctx := context.Background()

	t.Run("lease manager primary is issue and never return", func(t *testing.T) {
		leaseManager := newBrowser()
		loginClient(t, leaseManager, baseURL, "lease_mgr", testDemoPassword)
		resp, body := getWithClient(t, leaseManager, baseURL+"/containers/CSQU3054383")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("lease manager GET card status = %d, want 200", resp.StatusCode)
		}
		header := cardHeaderHTML(t, body)
		for _, want := range []string{`href="#lease-issue-heading"`, "Выдать в аренду"} {
			if !strings.Contains(header, want) {
				t.Errorf("lease manager header missing %q: %s", want, header)
			}
		}
		if strings.Contains(header, "lease-return-heading") || strings.Contains(body, `id="lease-return-heading"`) {
			t.Errorf("lease manager card must not expose lease return action")
		}
		if got := strings.Count(header, `class="button-link primary"`); got != 1 {
			t.Errorf("lease manager header primary action count = %d, want 1", got)
		}
		openAttrs, content := cardActionPanelByMarker(t, body, `id="lease-issue-heading"`)
		if !strings.Contains(openAttrs, "open") {
			t.Errorf("lease issue panel must be open as primary target, attrs=%q", openAttrs)
		}
		if !strings.Contains(content, `action="/containers/CSQU3054383/lease/issue"`) ||
			!strings.Contains(content, `id="lease_issue_lessee"`) {
			t.Errorf("lease issue panel missing form or fields in DOM")
		}
	})

	t.Run("accountant primary links accruals when no share is pending", func(t *testing.T) {
		accountant := newBrowser()
		loginClient(t, accountant, baseURL, "accountant", testDemoPassword)
		resp, body := getWithClient(t, accountant, baseURL+"/containers/CSQU3054383")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("accountant GET card status = %d, want 200", resp.StatusCode)
		}
		header := cardHeaderHTML(t, body)
		for _, want := range []string{`href="/accruals?container=CSQU3054383"`, "Открыть начисления"} {
			if !strings.Contains(header, want) {
				t.Errorf("accountant header missing %q: %s", want, header)
			}
		}
		if strings.Contains(header, `#repair-`) {
			t.Errorf("accountant header unexpectedly links a repair share when none is pending: %s", header)
		}
	})

	var pendingRepairID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO repair_jobs (
			container_id, contractor_facility_id, dispatched_at, completed_at,
			dispatched_by, completed_by, cost_minor, payer, company_share_minor,
			result_condition, share_confirmed_by, share_confirmed_at
		) VALUES ($1, $2, now() - interval '2 days', now() - interval '1 day',
			$3, $4, 600000, 'company', NULL, 'ok', NULL, NULL)
		RETURNING id`,
		env.secondContainerID, env.contractorID, env.terminalID, env.terminalID).Scan(&pendingRepairID); err != nil {
		t.Fatalf("insert pending repair share fixture: %v", err)
	}

	t.Run("accountant primary confirms pending repair share", func(t *testing.T) {
		accountant := newBrowser()
		loginClient(t, accountant, baseURL, "accountant", testDemoPassword)
		resp, body := getWithClient(t, accountant, baseURL+"/containers/CSQU3050080")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("accountant GET second card status = %d, want 200", resp.StatusCode)
		}
		header := cardHeaderHTML(t, body)
		wantHref := fmt.Sprintf(`href="#repair-%d"`, pendingRepairID)
		for _, want := range []string{wantHref, "Подтвердить долю компании"} {
			if !strings.Contains(header, want) {
				t.Errorf("accountant share header missing %q: %s", want, header)
			}
		}
		primaryAttrs, primaryLabel := cardPrimaryActionLink(t, header)
		if strings.Contains(primaryAttrs, "/accruals?container=") || primaryLabel != "Подтвердить долю компании" {
			t.Errorf("accountant primary must prioritize pending share over accruals: attrs=%q label=%q", primaryAttrs, primaryLabel)
		}
		openAttrs, content := cardActionPanelByMarker(t, body, fmt.Sprintf(`action="/repair/%d/confirm-share"`, pendingRepairID))
		if !strings.Contains(openAttrs, "open") {
			t.Errorf("pending share confirm panel must be open, attrs=%q", openAttrs)
		}
		for _, want := range []string{
			fmt.Sprintf(`action="/repair/%d/confirm-share"`, pendingRepairID),
			fmt.Sprintf(`id="repair_confirm_payer_%d"`, pendingRepairID),
			fmt.Sprintf(`id="repair_confirm_share_%d"`, pendingRepairID),
		} {
			if !strings.Contains(content, want) {
				t.Errorf("pending share confirm panel missing %q", want)
			}
		}
	})

	terminal := newBrowser()
	loginClient(t, terminal, baseURL, "terminal", testDemoPassword)

	t.Run("terminal worker primary dispatches damaged container repair", func(t *testing.T) {
		resp, body := getWithClient(t, terminal, baseURL+"/containers/CSQU3050080")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("terminal GET damaged card status = %d, want 200", resp.StatusCode)
		}
		header := cardHeaderHTML(t, body)
		for _, want := range []string{`href="#repair-dispatch-heading"`, "Передать в ремонт"} {
			if !strings.Contains(header, want) {
				t.Errorf("terminal dispatch header missing %q: %s", want, header)
			}
		}
		if strings.Contains(header, "lease-issue-heading") {
			t.Errorf("terminal_worker must never get lease issue primary: %s", header)
		}
		openAttrs, content := cardActionPanelByMarker(t, body, `id="repair-dispatch-heading"`)
		if !strings.Contains(openAttrs, "open") {
			t.Errorf("repair dispatch panel must be open as primary target, attrs=%q", openAttrs)
		}
		if !strings.Contains(content, `action="/containers/CSQU3050080/repair/dispatch"`) {
			t.Errorf("repair dispatch panel missing form in DOM")
		}
	})

	var activeRepairID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO repair_jobs (container_id, contractor_facility_id, dispatched_at, dispatched_by)
		VALUES ($1, $2, now() - interval '1 hour', $3)
		RETURNING id`, env.secondContainerID, env.contractorID, env.terminalID).Scan(&activeRepairID); err != nil {
		t.Fatalf("insert active repair fixture: %v", err)
	}

	t.Run("terminal worker primary completes active repair", func(t *testing.T) {
		resp, body := getWithClient(t, terminal, baseURL+"/containers/CSQU3050080")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("terminal GET active repair card status = %d, want 200", resp.StatusCode)
		}
		header := cardHeaderHTML(t, body)
		for _, want := range []string{`href="#repair-complete-heading"`, "Завершить ремонт"} {
			if !strings.Contains(header, want) {
				t.Errorf("terminal complete header missing %q: %s", want, header)
			}
		}
		openAttrs, content := cardActionPanelByMarker(t, body, `id="repair-complete-heading"`)
		if !strings.Contains(openAttrs, "open") {
			t.Errorf("repair complete panel must be open as primary target, attrs=%q", openAttrs)
		}
		if !strings.Contains(content, fmt.Sprintf(`action="/repair/%d/complete"`, activeRepairID)) {
			t.Errorf("repair complete panel missing form in DOM")
		}
	})

	t.Run("terminal worker primary returns active lease", func(t *testing.T) {
		leaseContainerID := createFixtureContainer(t, pool, "TCLU1234567", "22G1")
		var leaseID int64
		if err := pool.QueryRow(ctx, `
			INSERT INTO leases (
				container_id, lessee, issued_on, daily_rate_minor, free_days,
				day_rule, vat_mode, vat_rate_bps, rounding_mode, currency,
				timezone, terms_version, status
			) VALUES ($1, 'ООО Синтетика', DATE '2026-12-15', 120000, 2,
				'return_day_free', 'vat_on_top', 2200, 'total', 'RUB',
				'Europe/Kaliningrad', 'v1', 'active')
			RETURNING id`, leaseContainerID).Scan(&leaseID); err != nil {
			t.Fatalf("insert active lease fixture: %v", err)
		}
		resp, body := getWithClient(t, terminal, baseURL+"/containers/TCLU1234567")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("terminal GET active lease card status = %d, want 200", resp.StatusCode)
		}
		header := cardHeaderHTML(t, body)
		for _, want := range []string{`href="#lease-return-heading"`, "Оформить возврат из аренды"} {
			if !strings.Contains(header, want) {
				t.Errorf("terminal return header missing %q: %s", want, header)
			}
		}
		if strings.Contains(header, "lease-issue-heading") || strings.Contains(body, `id="lease-issue-heading"`) {
			t.Errorf("terminal_worker card must not expose lease issue form or action")
		}
		openAttrs, content := cardActionPanelByMarker(t, body, `id="lease-return-heading"`)
		if !strings.Contains(openAttrs, "open") {
			t.Errorf("lease return panel must be open as primary target, attrs=%q", openAttrs)
		}
		for _, want := range []string{
			fmt.Sprintf(`action="/leases/%d/return"`, leaseID),
			`id="lease_return_returned_on"`,
			`id="lease_return_facility_id"`,
			`id="lease_return_load_status"`,
		} {
			if !strings.Contains(content, want) {
				t.Errorf("lease return panel missing %q", want)
			}
		}
	})
}

func TestContainerCardSurveyPrimaryAction(t *testing.T) {
	env := setupSurveyEnv(t)
	terminal := newBrowser()
	loginClient(t, terminal, env.baseURL, "terminal", testDemoPassword)
	resp, body := getWithClient(t, terminal, env.baseURL+"/containers/CSQU3054383")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("terminal GET survey card status = %d, want 200", resp.StatusCode)
	}
	header := cardHeaderHTML(t, body)
	for _, want := range []string{
		`href="/containers/CSQU3054383/survey"`,
		`data-action="survey"`,
		"Оформить осмотр",
	} {
		if !strings.Contains(header, want) {
			t.Errorf("survey primary header missing %q: %s", want, header)
		}
	}
	if got := strings.Count(header, "Оформить осмотр"); got != 1 {
		t.Errorf("survey primary header renders %d survey links, want 1: %s", got, header)
	}
	if got := strings.Count(header, `data-action="survey"`); got != 1 {
		t.Errorf("survey primary header renders %d data-action survey links, want 1", got)
	}
}

func TestCardPrimaryActionMatrix(t *testing.T) {
	const number = "CSQU3054383"
	base := func() containerCardPage {
		return containerCardPage{
			Number:       number,
			LocationAxis: cardAxis{ValueCode: "at_facility", HasEvent: true},
			LoadAxis:     cardAxis{ValueCode: "empty"},
			TripAxis:     cardAxis{ValueCode: "none"},
			TechAxis:     cardAxis{ValueCode: "ok"},
		}
	}
	dispatcherPerms := func(page containerCardPage) containerCardPage {
		page.CanRecordMovement = true
		page.CanAssignTrip = true
		page.CanReleaseTrip = true
		page.CanInventory = true
		return page
	}
	assertPrimary := func(t *testing.T, got cardPrimaryAction, wantHref, wantLabel string) {
		t.Helper()
		if !got.Visible || got.Href != wantHref || got.Label != wantLabel {
			t.Fatalf("primary action = %+v, want visible label=%q href=%q", got, wantLabel, wantHref)
		}
		if !strings.HasPrefix(got.Href, "#") &&
			got.Href != "/containers/"+number+"/survey" &&
			!strings.HasPrefix(got.Href, "/accruals?container=") {
			t.Errorf("primary action href %q is not a navigation link/anchor", got.Href)
		}
		for _, forbidden := range []string{
			"/gate-in", "/gate-out", "/inventory", "/correction",
			"/trip-assigned", "/trip-released", "/lease/issue",
			"/leases/", "/return\"", "/repair/", "/complete", "/dispatch", "/confirm-share",
		} {
			if strings.Contains(got.Href, forbidden) {
				t.Errorf("primary action href %q must not be a command endpoint containing %q", got.Href, forbidden)
			}
		}
	}
	assertHidden := func(t *testing.T, got cardPrimaryAction) {
		t.Helper()
		if got.Visible || got.Href != "" || got.Label != "" {
			t.Fatalf("primary action = %+v, want hidden zero action", got)
		}
	}

	t.Run("dispatcher selects state-dependent operational action", func(t *testing.T) {
		page := dispatcherPerms(base())
		page.LocationAxis = cardAxis{ValueCode: "unknown"}
		assertPrimary(t, primaryCardAction(RoleDispatcher, page), "#inventory-heading", "Провести начальную сверку")

		page = dispatcherPerms(base())
		page.LocationAxis = cardAxis{ValueCode: "in_transit", HasEvent: true}
		assertPrimary(t, primaryCardAction(RoleDispatcher, page), "#gate-in-heading", "Отметить прибытие")

		page = dispatcherPerms(base())
		assertPrimary(t, primaryCardAction(RoleDispatcher, page), "#trip-assigned-heading", "Назначить перевозку")

		page = dispatcherPerms(base())
		page.TripAxis = cardAxis{ValueCode: "active"}
		assertPrimary(t, primaryCardAction(RoleDispatcher, page), "#trip-released-heading", "Снять назначение перевозки")

		assertHidden(t, primaryCardAction(RoleDispatcher, base()))
	})

	t.Run("lease manager only issues and never returns", func(t *testing.T) {
		page := base()
		page.CanIssueLease = true
		page.CanReturnLease = true // hostile/inconsistent page must still not grant return
		page.ActiveLease = &activeLeaseView{ID: 9, IssuedOn: "2026-12-01"}
		got := primaryCardAction(RoleLeaseManager, page)
		assertPrimary(t, got, "#lease-issue-heading", "Выдать в аренду")
		if strings.Contains(got.Href, "lease-return") {
			t.Fatalf("lease_manager primary must never be lease return: %+v", got)
		}
		page.CanIssueLease = false
		assertHidden(t, primaryCardAction(RoleLeaseManager, page))
	})

	t.Run("terminal worker gets return survey and repair actions without lease issue", func(t *testing.T) {
		page := base()
		page.CanReturnLease = true
		page.CanIssueLease = true // foreign permission must not leak
		page.ActiveLease = &activeLeaseView{ID: 5, IssuedOn: "2026-12-01"}
		got := primaryCardAction(RoleTerminalWorker, page)
		assertPrimary(t, got, "#lease-return-heading", "Оформить возврат из аренды")
		if strings.Contains(got.Href, "lease-issue") {
			t.Fatalf("terminal_worker primary must never be lease issue: %+v", got)
		}

		page = base()
		page.CanStartSurvey = true
		assertPrimary(t, primaryCardAction(RoleTerminalWorker, page), "/containers/"+number+"/survey", "Оформить осмотр")

		page = base()
		page.CanCompleteRepair = true
		page.ActiveRepair = &repairJobView{ID: 12}
		assertPrimary(t, primaryCardAction(RoleTerminalWorker, page), "#repair-complete-heading", "Завершить ремонт")

		page = base()
		page.TechAxis = cardAxis{ValueCode: "damaged"}
		page.CanDispatchRepair = true
		assertPrimary(t, primaryCardAction(RoleTerminalWorker, page), "#repair-dispatch-heading", "Передать в ремонт")

		page = base()
		page.TechAxis = cardAxis{ValueCode: "ok"}
		page.CanDispatchRepair = true
		assertHidden(t, primaryCardAction(RoleTerminalWorker, page))
	})

	t.Run("accountant prioritizes pending share then accruals", func(t *testing.T) {
		page := base()
		page.CanConfirmShare = true
		page.CanReadAccrual = true
		page.RepairJobs = []repairJobView{
			{ID: 41, Completed: false},
			{ID: 42, Completed: true, ShareConfirmed: false},
		}
		assertPrimary(t, primaryCardAction(RoleAccountant, page), "#repair-42", "Подтвердить долю компании")

		page.RepairJobs = []repairJobView{{ID: 42, Completed: true, ShareConfirmed: true}}
		assertPrimary(t, primaryCardAction(RoleAccountant, page), "/accruals?container="+number, "Открыть начисления")

		page = base()
		page.CanReadAccrual = true
		assertPrimary(t, primaryCardAction(RoleAccountant, page), "/accruals?container="+number, "Открыть начисления")

		assertHidden(t, primaryCardAction(RoleAccountant, base()))
	})

	t.Run("unknown role has no primary action", func(t *testing.T) {
		page := dispatcherPerms(base())
		page.CanIssueLease = true
		page.CanReturnLease = true
		page.CanStartSurvey = true
		page.CanDispatchRepair = true
		page.CanCompleteRepair = true
		page.CanConfirmShare = true
		page.CanReadAccrual = true
		assertHidden(t, primaryCardAction("ghost", page))
	})
}

type scanFakeReader struct {
	candidates []ai.NumberCandidate
	err        error
	calls      int
}

func (r *scanFakeReader) Read(_ context.Context, _ []byte) ([]ai.NumberCandidate, error) {
	r.calls++
	if r.err != nil {
		return nil, r.err
	}
	return r.candidates, nil
}

func newLocalScanOCRService(reader ai.NumberReader, pool *pgxpool.Pool) *ai.OCRService {
	return &ai.OCRService{
		Reader:   reader,
		Store:    ai.NewStore(pool),
		Mode:     "local",
		Provider: "fake-ocr",
		Model:    "fake-model",
	}
}

func startScanTestServer(t *testing.T, pool *pgxpool.Pool, photoDir string, svc *ai.OCRService) string {
	t.Helper()
	deps := Deps{DB: pool, PhotoDir: photoDir, OCR: svc}
	ts := startTestServer(t, withMiddleware(deps, routesMux(deps)))
	return ts.URL
}

func scanPhotoDirEntryCount(t *testing.T, dir string) int {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatalf("read scan photo dir: %v", err)
	}
	return len(entries)
}

type scanReadOnlySnapshot struct {
	Events       int
	State        string
	Availability string
	Reviews      int
	Surveys      int
	Photos       int
	Leases       int
	Accruals     int
}

func snapshotScanReadOnly(t *testing.T, pool *pgxpool.Pool) scanReadOnlySnapshot {
	t.Helper()
	ctx := context.Background()
	count := func(table string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM "+table).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		return n
	}
	snapshot := scanReadOnlySnapshot{
		Events:   count("container_events"),
		Reviews:  count("event_reviews"),
		Surveys:  count("surveys"),
		Photos:   count("photos"),
		Leases:   count("leases"),
		Accruals: count("accruals"),
	}
	if err := pool.QueryRow(ctx, `
		SELECT COALESCE(string_agg(t::text, '|' ORDER BY container_id), '')
		FROM container_state t`).Scan(&snapshot.State); err != nil {
		t.Fatalf("snapshot container_state: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		SELECT COALESCE(string_agg(t::text, '|' ORDER BY container_id), '')
		FROM container_availability t`).Scan(&snapshot.Availability); err != nil {
		t.Fatalf("snapshot container_availability: %v", err)
	}
	return snapshot
}

func scanTableCount(t *testing.T, pool *pgxpool.Pool, table string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

type scanAuditRow struct {
	ActorID       int64
	Role          string
	Kind          string
	InputHash     string
	Source        string
	Provider      string
	Model         string
	PromptVersion string
	ResultCount   int
	ErrorCode     string
}

func latestScanAudit(t *testing.T, pool *pgxpool.Pool) scanAuditRow {
	t.Helper()
	var row scanAuditRow
	err := pool.QueryRow(context.Background(), `
		SELECT actor_id, role, kind, input_hash, source, provider, model,
		       prompt_version, result_count, error_code
		FROM ai_audit_log
		ORDER BY id DESC
		LIMIT 1`).Scan(
		&row.ActorID, &row.Role, &row.Kind, &row.InputHash, &row.Source,
		&row.Provider, &row.Model, &row.PromptVersion, &row.ResultCount, &row.ErrorCode,
	)
	if err != nil {
		t.Fatalf("read latest ai_audit_log row: %v", err)
	}
	return row
}

func latestScanAuditRaw(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var raw string
	err := pool.QueryRow(context.Background(), `
		SELECT row_to_json(t)::text
		FROM (SELECT * FROM ai_audit_log ORDER BY id DESC LIMIT 1) t`).Scan(&raw)
	if err != nil {
		t.Fatalf("read latest ai_audit_log raw row: %v", err)
	}
	return raw
}

func scanLogin(t *testing.T, pool *pgxpool.Pool, baseURL, username string) (*http.Client, string) {
	t.Helper()
	client := newBrowser()
	loginClient(t, client, baseURL, username, testDemoPassword)
	return client, sessionCSRFForUser(t, pool, username)
}

func scanFormBlock(t *testing.T, body string) string {
	t.Helper()
	marker := `class="scan-form"`
	index := strings.Index(body, marker)
	if index == -1 {
		t.Fatalf("body missing scan form: %s", body)
	}
	start := strings.LastIndex(body[:index], "<form")
	if start == -1 {
		t.Fatalf("body missing <form before scan-form: %s", body)
	}
	endRel := strings.Index(body[start:], "</form>")
	if endRel == -1 {
		t.Fatalf("scan form missing closing tag: %s", body)
	}
	return body[start : start+endRel+len("</form>")]
}

func assertScanFormAbsent(t *testing.T, body string) {
	t.Helper()
	for _, absent := range []string{
		`class="scan-form"`,
		`action="/containers/scan"`,
		`hx-post="/containers/scan"`,
		`id="scan_photo"`,
		`id="scan_photo_camera"`,
		`id="scan-result"`,
		`<script src="/static/scan.js" defer></script>`,
	} {
		if strings.Contains(body, absent) {
			t.Errorf("inactive OCR page must not contain %q", absent)
		}
	}
}

func assertNoInlineScanMarkup(t *testing.T, block string) {
	t.Helper()
	if regexp.MustCompile(`(?i)\sstyle\s*=`).MatchString(block) {
		t.Errorf("scan form markup must not contain inline styles: %s", block)
	}
	if regexp.MustCompile(`(?i)\son[a-z]+\s*=`).MatchString(block) {
		t.Errorf("scan form markup must not contain inline handlers: %s", block)
	}
}

func TestContainerScanInactiveHidesFormScriptAndRoute(t *testing.T) {
	pool := startWebTestDB(t)
	seedContainerFixtures(t, pool)

	offReader := &scanFakeReader{candidates: []ai.NumberCandidate{{RawText: "CSQU3054383"}}}
	cases := []struct {
		name   string
		svc    *ai.OCRService
		reader *scanFakeReader
	}{
		{
			name: "nil_ocr",
			svc:  nil,
		},
		{
			name:   "mode_off",
			svc:    &ai.OCRService{Reader: offReader, Store: ai.NewStore(pool), Mode: "off"},
			reader: offReader,
		},
		{
			name: "local_without_reader",
			svc:  &ai.OCRService{Store: ai.NewStore(pool), Mode: "local"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			photoDir := t.TempDir()
			baseURL := startScanTestServer(t, pool, photoDir, tc.svc)
			client, csrf := scanLogin(t, pool, baseURL, "dispatcher")

			resp, body := getWithClient(t, client, baseURL+"/containers")
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("GET /containers status = %d, want 200; body=%s", resp.StatusCode, body)
			}
			assertScanFormAbsent(t, body)
			for _, preserved := range []string{
				`class="filters"`,
				`id="q" name="q"`,
				`data-row-count=`,
				`Поиск по номеру`,
			} {
				if !strings.Contains(body, preserved) {
					t.Errorf("inactive OCR page lost existing list markup %q", preserved)
				}
			}

			resp, _ = getWithClient(t, newBrowser(), baseURL+"/static/scan.js")
			if resp.StatusCode != http.StatusNotFound {
				t.Errorf("off GET /static/scan.js status = %d, want 404", resp.StatusCode)
			}

			beforeState := snapshotScanReadOnly(t, pool)
			auditBefore := scanTableCount(t, pool, "ai_audit_log")
			jpeg := surveyJPEGFixture(t)

			// Multipart without X-CSRF-Token is still rejected by middleware even
			// when the hidden csrf_token field is present.
			resp, respBody := postFileMultipart(t, client, baseURL+"/containers/scan", "photo", "scan.jpg", jpeg,
				map[string]string{"csrf_token": csrf},
				map[string]string{"HX-Request": "true"})
			if resp.StatusCode != http.StatusForbidden {
				t.Errorf("off scan without CSRF header status = %d, want 403; body=%s", resp.StatusCode, respBody)
			}

			resp, respBody = postFileMultipart(t, client, baseURL+"/containers/scan", "photo", "scan.jpg", jpeg,
				map[string]string{"csrf_token": csrf},
				map[string]string{"X-CSRF-Token": csrf, "HX-Request": "true"})
			if resp.StatusCode != http.StatusNotFound {
				t.Errorf("off scan with valid CSRF header status = %d, want 404; body=%s", resp.StatusCode, respBody)
			}
			if tc.reader != nil && tc.reader.calls != 0 {
				t.Errorf("off OCR reader calls = %d, want 0", tc.reader.calls)
			}
			if got := scanTableCount(t, pool, "ai_audit_log"); got != auditBefore {
				t.Errorf("off scan wrote audit rows: got %d, want %d", got, auditBefore)
			}
			if after := snapshotScanReadOnly(t, pool); after != beforeState {
				t.Errorf("off scan mutated read-only state: before=%+v after=%+v", beforeState, after)
			}
			if got := scanPhotoDirEntryCount(t, photoDir); got != 0 {
				t.Errorf("off scan wrote photo files: got %d entries", got)
			}
			if got := surveyStagingFileCount(t, photoDir); got != 0 {
				t.Errorf("off scan wrote staging files: got %d", got)
			}
		})
	}
}

func TestContainerScanFormMarkupScriptAndConditionalInclude(t *testing.T) {
	pool := startWebTestDB(t)
	seedContainerFixtures(t, pool)
	reader := &scanFakeReader{candidates: []ai.NumberCandidate{{RawText: "CSQU3054383"}}}
	photoDir := t.TempDir()
	baseURL := startScanTestServer(t, pool, photoDir, newLocalScanOCRService(reader, pool))
	client, csrf := scanLogin(t, pool, baseURL, "dispatcher")

	resp, body := getWithClient(t, client, baseURL+"/containers")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /containers status = %d, want 200; body=%s", resp.StatusCode, body)
	}
	wantFormOpen := `<form class="scan-form" method="post" action="/containers/scan" enctype="multipart/form-data" hx-post="/containers/scan" hx-encoding="multipart/form-data" hx-headers='{"X-CSRF-Token":"` + csrf + `"}' hx-target="#scan-result" hx-swap="innerHTML">`
	if !strings.Contains(body, wantFormOpen) {
		t.Errorf("GET /containers missing exact scan form open tag %q", wantFormOpen)
	}
	form := scanFormBlock(t, body)
	for _, want := range []string{
		`<input type="hidden" name="csrf_token" value="` + csrf + `">`,
		`<input id="scan_photo" name="photo" type="file" accept="image/jpeg,image/png" required>`,
		`id="scan_photo_camera"`,
		`type="file"`,
		`capture="environment"`,
		`<button type="submit" class="primary">Сканировать номер</button>`,
		`<div id="scan-result" aria-live="polite">`,
		`<noscript>`,
		`X-CSRF-Token`,
		`камер`,
		`scan.js`,
	} {
		if !strings.Contains(form, want) {
			t.Errorf("scan form missing %q; form=%s", want, form)
		}
	}
	cameraTag := regexp.MustCompile(`<input[^>]*id="scan_photo_camera"[^>]*>`).FindString(form)
	if cameraTag == "" {
		t.Fatalf("scan form missing camera input tag: %s", form)
	}
	if strings.Contains(cameraTag, " name=") {
		t.Errorf("camera input must not have a name attribute so it is not submitted by default: %s", cameraTag)
	}
	assertNoInlineScanMarkup(t, form)
	if !strings.Contains(body, `<script src="/static/scan.js" defer></script>`) {
		t.Errorf("active OCR /containers page missing external scan.js script tag")
	}
	for _, preserved := range []string{
		`class="filters"`,
		`id="q" name="q"`,
		`data-row-count=`,
		`Поиск по номеру`,
	} {
		if !strings.Contains(body, preserved) {
			t.Errorf("active OCR /containers page lost existing list markup %q", preserved)
		}
	}

	// scan.js is included only on the fleet list page, not on the card or summary.
	for _, path := range []string{"/containers/CSQU3054383", "/summary"} {
		otherResp, otherBody := getWithClient(t, client, baseURL+path)
		if otherResp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200; body=%s", path, otherResp.StatusCode, otherBody)
		}
		if strings.Contains(otherBody, `/static/scan.js`) {
			t.Errorf("GET %s must not include scan.js script tag", path)
		}
		assertScanFormAbsent(t, otherBody)
	}

	resp, script := getWithClient(t, newBrowser(), baseURL+"/static/scan.js")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /static/scan.js status = %d, want 200; body=%s", resp.StatusCode, script)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Errorf("GET /static/scan.js Content-Type = %q, want javascript", ct)
	}
	for _, want := range []string{
		"DataTransfer",
		"#scan_photo",
		"#scan_photo_camera",
		"#scan-result",
		"DOMContentLoaded",
		"Не удалось перенести фото с камеры. Выберите файл JPEG или PNG вручную.",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("GET /static/scan.js missing %q", want)
		}
	}
	for _, banned := range []string{"<script", "innerHTML", "style=", "onclick="} {
		if strings.Contains(strings.ToLower(script), strings.ToLower(banned)) {
			t.Errorf("GET /static/scan.js must not contain %q", banned)
		}
	}
}

func TestContainerScanHTMXFragmentFullPageAndReadOnlyAudit(t *testing.T) {
	pool := startWebTestDB(t)
	env := seedContainerFixtures(t, pool)
	reader := &scanFakeReader{candidates: []ai.NumberCandidate{{RawText: "csqu 3054383", Confidence: 0.98}}}
	photoDir := t.TempDir()
	baseURL := startScanTestServer(t, pool, photoDir, newLocalScanOCRService(reader, pool))
	client, csrf := scanLogin(t, pool, baseURL, "dispatcher")

	jpeg := surveyJPEGFixture(t)
	hash := sha256.Sum256(jpeg)
	wantHash := hex.EncodeToString(hash[:])
	beforeState := snapshotScanReadOnly(t, pool)
	auditBefore := scanTableCount(t, pool, "ai_audit_log")

	// Multipart with hidden csrf_token but without X-CSRF-Token header fails closed in middleware.
	resp, body := postFileMultipart(t, client, baseURL+"/containers/scan", "photo", "scan.jpg", jpeg,
		map[string]string{"csrf_token": csrf},
		map[string]string{"HX-Request": "true"})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("multipart scan without X-CSRF-Token status = %d, want 403; body=%s", resp.StatusCode, body)
	}
	if reader.calls != 0 {
		t.Fatalf("reader calls after CSRF rejection = %d, want 0", reader.calls)
	}
	if got := scanTableCount(t, pool, "ai_audit_log"); got != auditBefore {
		t.Fatalf("CSRF rejection changed audit rows: got %d, want %d", got, auditBefore)
	}

	// HTMX request receives only the scan result fragment with data-scan-result.
	resp, body = postFileMultipart(t, client, baseURL+"/containers/scan", "photo", "scan.jpg", jpeg,
		map[string]string{"csrf_token": csrf},
		map[string]string{"X-CSRF-Token": csrf, "HX-Request": "true"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("HTMX scan status = %d, want 200; body=%s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Errorf("HTMX scan Content-Type = %q, want text/html", ct)
	}
	for _, want := range []string{
		`data-scan-result`,
		`Номер: CSQU3054383`,
		`формат ISO 6346`,
		`контрольная цифра пройдена`,
		`href="/containers?q=CSQU3054383"`,
		`Подставить в поиск`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("HTMX scan fragment missing %q; body=%s", want, body)
		}
	}
	for _, absent := range []string{
		`<!doctype html>`,
		`<html`,
		`<main`,
		`<form`,
		`app-shell`,
	} {
		if strings.Contains(strings.ToLower(body), strings.ToLower(absent)) {
			t.Errorf("HTMX scan fragment must not contain full layout marker %q; body=%s", absent, body)
		}
	}
	for _, finance := range []string{"₽", "стоимость", "начислен", "cost_minor", "ставка"} {
		if strings.Contains(strings.ToLower(body), strings.ToLower(finance)) {
			t.Errorf("scan result fragment must not contain financial field/marker %q; body=%s", finance, body)
		}
	}
	if reader.calls != 1 {
		t.Errorf("reader calls after successful scan = %d, want 1", reader.calls)
	}

	if got := scanTableCount(t, pool, "ai_audit_log"); got != auditBefore+1 {
		t.Errorf("audit row count after scan = %d, want %d", got, auditBefore+1)
	}
	audit := latestScanAudit(t, pool)
	if audit.Kind != "container_scan" || audit.Source != "ocr" {
		t.Errorf("audit kind/source = %q/%q, want container_scan/ocr", audit.Kind, audit.Source)
	}
	if audit.ActorID != env.dispatcherID || audit.Role != "dispatcher" {
		t.Errorf("audit actor/role = %d/%q, want %d/dispatcher", audit.ActorID, audit.Role, env.dispatcherID)
	}
	if audit.Provider != "fake-ocr" || audit.Model != "fake-model" {
		t.Errorf("audit provider/model = %q/%q, want fake-ocr/fake-model", audit.Provider, audit.Model)
	}
	if audit.InputHash != wantHash || len(audit.InputHash) != 64 {
		t.Errorf("audit input_hash = %q, want sha256 %q", audit.InputHash, wantHash)
	}
	if audit.ResultCount != 1 || audit.ErrorCode != "" {
		t.Errorf("audit result_count/error_code = %d/%q, want 1/empty", audit.ResultCount, audit.ErrorCode)
	}
	rawAudit := latestScanAuditRaw(t, pool)
	for _, forbidden := range []string{"scan.jpg", "photo", "base64", "raw"} {
		if strings.Contains(strings.ToLower(rawAudit), forbidden) {
			t.Errorf("audit row must not store raw photo metadata %q: %s", forbidden, rawAudit)
		}
	}
	if after := snapshotScanReadOnly(t, pool); after != beforeState {
		t.Errorf("scan mutated events/projection/reviews/photos: before=%+v after=%+v", beforeState, after)
	}
	if got := scanPhotoDirEntryCount(t, photoDir); got != 0 {
		t.Errorf("scan wrote files into PhotoDir: got %d entries", got)
	}
	if got := surveyStagingFileCount(t, photoDir); got != 0 {
		t.Errorf("scan wrote staging files: got %d", got)
	}

	// Non-HTMX POST returns the full /containers page with the result in #scan-result.
	resp, body = postFileMultipart(t, client, baseURL+"/containers/scan", "photo", "scan.jpg", jpeg,
		map[string]string{"csrf_token": csrf},
		map[string]string{"X-CSRF-Token": csrf})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("full-page scan status = %d, want 200; body=%s", resp.StatusCode, body)
	}
	for _, want := range []string{
		`<!doctype html>`,
		`<main id="main"`,
		`class="app-shell"`,
		`class="scan-form"`,
		`id="scan-result"`,
		`data-scan-result`,
		`Номер: CSQU3054383`,
		`href="/containers?q=CSQU3054383"`,
		`Подставить в поиск`,
		`data-row-count=`,
		`data-container-number="CSQU3054383"`,
		`<script src="/static/scan.js" defer></script>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("full-page scan response missing %q; body=%s", want, body)
		}
	}
	if got := strings.Count(body, "<main"); got != 1 {
		t.Errorf("full-page scan response has %d <main> elements, want 1", got)
	}
	if got := scanTableCount(t, pool, "ai_audit_log"); got != auditBefore+2 {
		t.Errorf("audit row count after full-page scan = %d, want %d", got, auditBefore+2)
	}
	if after := snapshotScanReadOnly(t, pool); after != beforeState {
		t.Errorf("full-page scan mutated events/projection/reviews/photos: before=%+v after=%+v", beforeState, after)
	}
	if got := scanPhotoDirEntryCount(t, photoDir); got != 0 {
		t.Errorf("full-page scan wrote files into PhotoDir: got %d entries", got)
	}
	if got := surveyStagingFileCount(t, photoDir); got != 0 {
		t.Errorf("full-page scan wrote staging files: got %d", got)
	}
}

type scanTempInspectReader struct {
	candidates []ai.NumberCandidate
	calls      int
	tmpDir     string
	duringCall []string
	readErr    error
}

func (r *scanTempInspectReader) Read(_ context.Context, _ []byte) ([]ai.NumberCandidate, error) {
	r.calls++
	entries, err := os.ReadDir(r.tmpDir)
	if err != nil {
		r.readErr = err
	} else {
		for _, entry := range entries {
			r.duringCall = append(r.duringCall, entry.Name())
		}
	}
	return r.candidates, nil
}

func largeScanPNGFixture(t *testing.T) []byte {
	t.Helper()
	const width, height = 720, 720
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	state := uint32(0x9e3779b9)
	for i := 0; i < len(img.Pix); i += 4 {
		state ^= state << 13
		state ^= state >> 17
		state ^= state << 5
		img.Pix[i] = byte(state)
		img.Pix[i+1] = byte(state >> 8)
		img.Pix[i+2] = byte(state >> 16)
		img.Pix[i+3] = 0xff
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode large scan png fixture: %v", err)
	}
	if buf.Len() <= 1<<20 {
		t.Fatalf("large scan PNG fixture = %d bytes, want > 1 MiB", buf.Len())
	}
	if int64(buf.Len()) > photos.MaxBytes {
		t.Fatalf("large scan PNG fixture = %d bytes, want <= %d", buf.Len(), photos.MaxBytes)
	}
	return buf.Bytes()
}

func TestContainerScanLargePhotoStaysInMemory(t *testing.T) {
	pool := startWebTestDB(t)
	seedContainerFixtures(t, pool)
	scanTmpDir := t.TempDir()
	reader := &scanTempInspectReader{
		candidates: []ai.NumberCandidate{{RawText: "CSQU3054383"}},
		tmpDir:     scanTmpDir,
	}
	photoDir := t.TempDir()
	baseURL := startScanTestServer(t, pool, photoDir, newLocalScanOCRService(reader, pool))
	client, csrf := scanLogin(t, pool, baseURL, "dispatcher")
	t.Setenv("TMPDIR", scanTmpDir)

	pngData := largeScanPNGFixture(t)
	resp, body := postFileMultipart(t, client, baseURL+"/containers/scan", "photo", "scan-large.png", pngData,
		map[string]string{"csrf_token": csrf},
		map[string]string{"X-CSRF-Token": csrf, "HX-Request": "true"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("large scan status = %d, want 200; body=%s", resp.StatusCode, body)
	}
	if reader.calls != 1 {
		t.Fatalf("large scan reader calls = %d, want 1", reader.calls)
	}
	if reader.readErr != nil {
		t.Fatalf("inspect temp dir during scan: %v", reader.readErr)
	}
	if len(reader.duringCall) != 0 {
		t.Errorf("large scan created temporary files during OCR: %v", reader.duringCall)
	}
	if !strings.Contains(body, `data-scan-result`) || !strings.Contains(body, `Номер: CSQU3054383`) {
		t.Errorf("large scan response missing OCR result: %s", body)
	}
	entries, err := os.ReadDir(scanTmpDir)
	if err != nil {
		t.Fatalf("read scan temp dir after request: %v", err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Errorf("large scan left temp files after request: %v", names)
	}
	if got := scanPhotoDirEntryCount(t, photoDir); got != 0 {
		t.Errorf("large scan wrote PhotoDir files: got %d", got)
	}
	if got := surveyStagingFileCount(t, photoDir); got != 0 {
		t.Errorf("large scan wrote staging files: got %d", got)
	}
}

func TestContainerScanCandidateValidationAndSafeErrors(t *testing.T) {
	pool := startWebTestDB(t)
	dispatcherID := lookupUserID(t, pool, "dispatcher")

	postScan := func(t *testing.T, reader *scanFakeReader, data []byte, headers map[string]string) (*http.Response, string, string) {
		t.Helper()
		photoDir := t.TempDir()
		baseURL := startScanTestServer(t, pool, photoDir, newLocalScanOCRService(reader, pool))
		client, csrf := scanLogin(t, pool, baseURL, "dispatcher")
		if headers == nil {
			headers = map[string]string{"HX-Request": "true"}
		}
		headers["X-CSRF-Token"] = csrf
		resp, body := postFileMultipart(t, client, baseURL+"/containers/scan", "photo", "scan.jpg", data,
			map[string]string{"csrf_token": csrf}, headers)
		return resp, body, photoDir
	}

	t.Run("wrong check digit has no substitution link", func(t *testing.T) {
		reader := &scanFakeReader{candidates: []ai.NumberCandidate{{RawText: "CSQU3054384"}}}
		resp, body, _ := postScan(t, reader, surveyJPEGFixture(t), nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("wrong check digit status = %d, want 200; body=%s", resp.StatusCode, body)
		}
		for _, want := range []string{
			`data-scan-result`,
			`Номер: CSQU3054384`,
			`формат ISO 6346`,
			`контрольная цифра не пройдена`,
			`Введите номер вручную`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("wrong check digit response missing %q; body=%s", want, body)
			}
		}
		for _, absent := range []string{`Подставить в поиск`, `/containers?q=CSQU3054384`} {
			if strings.Contains(body, absent) {
				t.Errorf("wrong check digit response must not contain %q; body=%s", absent, body)
			}
		}
	})

	t.Run("cyrillic homoglyph warns and has no substitution link", func(t *testing.T) {
		reader := &scanFakeReader{candidates: []ai.NumberCandidate{{RawText: "\u0421SQU3054383"}}}
		resp, body, _ := postScan(t, reader, surveyJPEGFixture(t), nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("homoglyph status = %d, want 200; body=%s", resp.StatusCode, body)
		}
		for _, want := range []string{
			`data-scan-result`,
			`кириллические омоглифы`,
			`формат ISO 6346`,
			`Введите номер вручную`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("homoglyph response missing %q; body=%s", want, body)
			}
		}
		for _, absent := range []string{`Подставить в поиск`, `href="/containers?q=`} {
			if strings.Contains(body, absent) {
				t.Errorf("homoglyph response must not contain %q; body=%s", absent, body)
			}
		}
	})

	t.Run("no candidates shows manual entry message", func(t *testing.T) {
		reader := &scanFakeReader{candidates: nil}
		resp, body, _ := postScan(t, reader, surveyJPEGFixture(t), nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("no candidates status = %d, want 200; body=%s", resp.StatusCode, body)
		}
		for _, want := range []string{
			`data-scan-result`,
			`Номер не распознан. Введите номер вручную.`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("no candidates response missing %q; body=%s", want, body)
			}
		}
		if strings.Contains(body, `Подставить в поиск`) {
			t.Errorf("no candidates response must not show substitution link; body=%s", body)
		}
	})

	t.Run("broken image is rejected with friendly error", func(t *testing.T) {
		reader := &scanFakeReader{candidates: []ai.NumberCandidate{{RawText: "CSQU3054383"}}}
		resp, body, photoDir := postScan(t, reader, []byte("not an image"), nil)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("broken image status = %d, want 400; body=%s", resp.StatusCode, body)
		}
		if !strings.Contains(body, `data-scan-result`) || !strings.Contains(body, "JPEG или PNG") {
			t.Errorf("broken image response missing result block or friendly text: %s", body)
		}
		for _, leak := range []string{"ocr:", "invalid image:", "panic", "goroutine"} {
			if strings.Contains(body, leak) {
				t.Errorf("broken image response leaked internal detail %q: %s", leak, body)
			}
		}
		if reader.calls != 0 {
			t.Errorf("broken image reader calls = %d, want 0", reader.calls)
		}
		if scanPhotoDirEntryCount(t, photoDir) != 0 || surveyStagingFileCount(t, photoDir) != 0 {
			t.Errorf("broken image wrote files to PhotoDir/staging")
		}
	})

	t.Run("heic is rejected with friendly error", func(t *testing.T) {
		reader := &scanFakeReader{candidates: []ai.NumberCandidate{{RawText: "CSQU3054383"}}}
		resp, body, _ := postScan(t, reader, surveyHEICBytes(), nil)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("HEIC status = %d, want 400; body=%s", resp.StatusCode, body)
		}
		if !strings.Contains(body, `data-scan-result`) || !strings.Contains(body, "HEIC") {
			t.Errorf("HEIC response missing result block or friendly HEIC text: %s", body)
		}
		if reader.calls != 0 {
			t.Errorf("HEIC reader calls = %d, want 0", reader.calls)
		}
	})

	t.Run("empty photo is rejected", func(t *testing.T) {
		reader := &scanFakeReader{candidates: []ai.NumberCandidate{{RawText: "CSQU3054383"}}}
		resp, body, _ := postScan(t, reader, []byte{}, nil)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("empty photo status = %d, want 400; body=%s", resp.StatusCode, body)
		}
		if !strings.Contains(body, `data-scan-result`) || !strings.Contains(body, "JPEG или PNG") {
			t.Errorf("empty photo response missing result block or friendly text: %s", body)
		}
		if reader.calls != 0 {
			t.Errorf("empty photo reader calls = %d, want 0", reader.calls)
		}
	})

	t.Run("missing photo part is rejected", func(t *testing.T) {
		reader := &scanFakeReader{candidates: []ai.NumberCandidate{{RawText: "CSQU3054383"}}}
		photoDir := t.TempDir()
		baseURL := startScanTestServer(t, pool, photoDir, newLocalScanOCRService(reader, pool))
		client, csrf := scanLogin(t, pool, baseURL, "dispatcher")
		resp := postMultipart(t, client, baseURL+"/containers/scan", map[string]string{"csrf_token": csrf}, map[string]string{
			"X-CSRF-Token": csrf,
			"HX-Request":   "true",
		})
		defer resp.Body.Close()
		bodyBytes, _ := io.ReadAll(resp.Body)
		body := string(bodyBytes)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("missing photo status = %d, want 400; body=%s", resp.StatusCode, body)
		}
		if !strings.Contains(body, `data-scan-result`) || !strings.Contains(body, "Выберите фото") {
			t.Errorf("missing photo response missing result block or friendly text: %s", body)
		}
		if reader.calls != 0 {
			t.Errorf("missing photo reader calls = %d, want 0", reader.calls)
		}
	})

	t.Run("broken multipart body is rejected without panic", func(t *testing.T) {
		reader := &scanFakeReader{candidates: []ai.NumberCandidate{{RawText: "CSQU3054383"}}}
		photoDir := t.TempDir()
		baseURL := startScanTestServer(t, pool, photoDir, newLocalScanOCRService(reader, pool))
		client, csrf := scanLogin(t, pool, baseURL, "dispatcher")
		req, err := http.NewRequest(http.MethodPost, baseURL+"/containers/scan", strings.NewReader("not-multipart"))
		if err != nil {
			t.Fatalf("build broken multipart request: %v", err)
		}
		req.Header.Set("Content-Type", "multipart/form-data; boundary=broken")
		req.Header.Set("X-CSRF-Token", csrf)
		req.Header.Set("HX-Request", "true")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("POST broken multipart: %v", err)
		}
		defer resp.Body.Close()
		bodyBytes, _ := io.ReadAll(resp.Body)
		body := string(bodyBytes)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("broken multipart status = %d, want 400; body=%s", resp.StatusCode, body)
		}
		if !strings.Contains(body, `data-scan-result`) || !strings.Contains(body, "Форма загрузки повреждена") {
			t.Errorf("broken multipart response missing result block or friendly text: %s", body)
		}
		if reader.calls != 0 {
			t.Errorf("broken multipart reader calls = %d, want 0", reader.calls)
		}
	})

	t.Run("oversized photo file is rejected", func(t *testing.T) {
		reader := &scanFakeReader{candidates: []ai.NumberCandidate{{RawText: "CSQU3054383"}}}
		resp, body, _ := postScan(t, reader, make([]byte, photos.MaxBytes+1), nil)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("oversized file status = %d, want 400; body=%s", resp.StatusCode, body)
		}
		if !strings.Contains(body, `data-scan-result`) || !strings.Contains(body, "Фото больше допустимого размера 10 МБ") {
			t.Errorf("oversized file response missing result block or friendly text: %s", body)
		}
		if reader.calls != 0 {
			t.Errorf("oversized file reader calls = %d, want 0", reader.calls)
		}
	})

	t.Run("oversized request body is rejected", func(t *testing.T) {
		reader := &scanFakeReader{candidates: []ai.NumberCandidate{{RawText: "CSQU3054383"}}}
		resp, body, _ := postScan(t, reader, make([]byte, photos.MaxBytes+(1<<20)+4096), nil)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("oversized body status = %d, want 400; body=%s", resp.StatusCode, body)
		}
		if !strings.Contains(body, `data-scan-result`) || !strings.Contains(body, "Фото больше допустимого размера 10 МБ") {
			t.Errorf("oversized body response missing result block or friendly text: %s", body)
		}
		if reader.calls != 0 {
			t.Errorf("oversized body reader calls = %d, want 0", reader.calls)
		}
	})

	t.Run("provider error is generic and audited without secrets", func(t *testing.T) {
		secret := "tesseract failed: /usr/bin/tesseract API_KEY=leaky-secret stderr-detail"
		reader := &scanFakeReader{err: errors.New(secret)}
		resp, body, _ := postScan(t, reader, surveyJPEGFixture(t), nil)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("provider error status = %d, want 400; body=%s", resp.StatusCode, body)
		}
		if !strings.Contains(body, `data-scan-result`) || !strings.Contains(body, "Не удалось распознать номер") {
			t.Errorf("provider error response missing result block or friendly text: %s", body)
		}
		for _, leak := range []string{"leaky-secret", "API_KEY", "/usr/bin/tesseract", "stderr-detail", "reader failed", "ocr provider"} {
			if strings.Contains(body, leak) {
				t.Errorf("provider error response leaked %q: %s", leak, body)
			}
		}
		if reader.calls != 1 {
			t.Errorf("provider error reader calls = %d, want 1", reader.calls)
		}
		audit := latestScanAudit(t, pool)
		if audit.Kind != "container_scan" || audit.Source != "ocr" || audit.ErrorCode != "ocr_reader_error" {
			t.Errorf("provider error audit = kind %q source %q error_code %q, want container_scan/ocr/ocr_reader_error",
				audit.Kind, audit.Source, audit.ErrorCode)
		}
		if audit.ActorID != dispatcherID || audit.Role != "dispatcher" {
			t.Errorf("provider error audit actor/role = %d/%q, want %d/dispatcher", audit.ActorID, audit.Role, dispatcherID)
		}
		rawAudit := latestScanAuditRaw(t, pool)
		for _, leak := range []string{"leaky-secret", "API_KEY", "/usr/bin/tesseract", "stderr-detail"} {
			if strings.Contains(rawAudit, leak) {
				t.Errorf("provider error audit row leaked %q: %s", leak, rawAudit)
			}
		}
	})
}

func TestContainerScanAllRolesAllowedWithoutFinanceFields(t *testing.T) {
	pool := startWebTestDB(t)
	reader := &scanFakeReader{candidates: []ai.NumberCandidate{{RawText: "CSQU3054383"}}}
	photoDir := t.TempDir()
	// Use a distinct photo dir per role assertion only via server; scan never writes files.
	baseURL := startScanTestServer(t, pool, photoDir, newLocalScanOCRService(reader, pool))
	jpeg := surveyJPEGFixture(t)

	roles := []struct {
		username string
		role     string
	}{
		{"dispatcher", "dispatcher"},
		{"lease_mgr", "lease_manager"},
		{"terminal", "terminal_worker"},
		{"accountant", "accountant"},
	}
	beforeAudit := scanTableCount(t, pool, "ai_audit_log")
	beforeState := snapshotScanReadOnly(t, pool)
	for i, tc := range roles {
		t.Run(tc.username, func(t *testing.T) {
			client, csrf := scanLogin(t, pool, baseURL, tc.username)
			resp, body := getWithClient(t, client, baseURL+"/containers")
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("GET /containers as %s status = %d, want 200; body=%s", tc.username, resp.StatusCode, body)
			}
			if !strings.Contains(body, `class="scan-form"`) {
				t.Errorf("GET /containers as %s missing scan form", tc.username)
			}
			resp, body = postFileMultipart(t, client, baseURL+"/containers/scan", "photo", "scan.jpg", jpeg,
				map[string]string{"csrf_token": csrf},
				map[string]string{"X-CSRF-Token": csrf, "HX-Request": "true"})
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("scan as %s status = %d, want 200; body=%s", tc.username, resp.StatusCode, body)
			}
			for _, want := range []string{
				`data-scan-result`,
				`Номер: CSQU3054383`,
				`контрольная цифра пройдена`,
				`Подставить в поиск`,
				`href="/containers?q=CSQU3054383"`,
			} {
				if !strings.Contains(body, want) {
					t.Errorf("scan as %s missing %q; body=%s", tc.username, want, body)
				}
			}
			for _, finance := range []string{"₽", "начислен", "стоимость", "ставка", "cost_minor"} {
				if strings.Contains(strings.ToLower(body), strings.ToLower(finance)) {
					t.Errorf("scan result as %s contains financial detail %q: %s", tc.username, finance, body)
				}
			}
			audit := latestScanAudit(t, pool)
			if audit.ActorID != lookupUserID(t, pool, tc.username) || audit.Role != tc.role {
				t.Errorf("audit actor/role as %s = %d/%q, want %d/%q", tc.username, audit.ActorID, audit.Role, lookupUserID(t, pool, tc.username), tc.role)
			}
			if got := scanTableCount(t, pool, "ai_audit_log"); got != beforeAudit+i+1 {
				t.Errorf("audit count after %s scan = %d, want %d", tc.username, got, beforeAudit+i+1)
			}
		})
	}
	if after := snapshotScanReadOnly(t, pool); after != beforeState {
		t.Errorf("role scans mutated events/projection/reviews/photos: before=%+v after=%+v", beforeState, after)
	}
	if got := scanPhotoDirEntryCount(t, photoDir); got != 0 {
		t.Errorf("role scans wrote PhotoDir files: got %d", got)
	}
	if got := surveyStagingFileCount(t, photoDir); got != 0 {
		t.Errorf("role scans wrote staging files: got %d", got)
	}
}
