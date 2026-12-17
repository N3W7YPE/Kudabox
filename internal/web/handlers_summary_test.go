package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"kudabox/internal/ai"
	"kudabox/internal/containers"
	"kudabox/internal/domain"
)

var summaryTilePattern = regexp.MustCompile(`<a[^>]*href="([^"]+)"[^>]*data-summary-bucket="([^"]+)"[^>]*data-count="([0-9]+)"`)

func newWebFixtureEnv(t *testing.T, pool *pgxpool.Pool) *containerFixtureEnv {
	t.Helper()
	cStore := containers.NewStore(pool)
	env := &containerFixtureEnv{
		pool:         pool,
		store:        cStore,
		gateway:      containers.NewGateway(pool, cStore),
		dispatcherID: lookupUserID(t, pool, "dispatcher"),
		accountantID: lookupUserID(t, pool, "accountant"),
		terminalID:   lookupUserID(t, pool, "terminal"),
		northID:      lookupFacilityID(t, pool, "terminal-severny"),
		southID:      lookupFacilityID(t, pool, "terminal-yuzhny"),
		contractorID: lookupFacilityID(t, pool, "contractor-severny"),
	}
	return env
}

func createInventoryFixtureContainer(t *testing.T, env *containerFixtureEnv, number, locationMode string, facilityID *int64, load, tripStatus, tripNumber, tech string, fact time.Time) (int64, int64) {
	t.Helper()
	containerID := createFixtureContainer(t, env.pool, number, "42G1")
	eventID, _ := appendFixtureEvent(t, env, containerID, env.dispatcherID, "inventory", "seed-"+number, "seed-inv-"+number, domain.Event{
		Type:     domain.EventInventoryConfirmed,
		Planned:  domain.Actual,
		FactDate: fact,
		Reason:   "Синтетическая сверка",
		Payload: mustJSON(t, domain.InventoryConfirmedPayload{
			LocationMode:   locationMode,
			FacilityID:     facilityID,
			LastFacilityID: facilityID,
			LoadStatus:     load,
			TripStatus:     tripStatus,
			TripNumber:     tripNumber,
			TechCondition:  tech,
		}),
	})
	return containerID, eventID
}

func insertRepairFixture(t *testing.T, pool *pgxpool.Pool, containerID, contractorID, terminalID, accountantID int64, dispatchedAt, completedAt time.Time, result string, costMinor int64, payer string, companyShare *int64, shareConfirmed bool, confirmedAt *time.Time) int64 {
	t.Helper()
	var shareArg any
	if companyShare != nil {
		shareArg = *companyShare
	}
	var confirmedByArg, confirmedAtArg any
	if shareConfirmed {
		confirmedByArg = accountantID
		at := completedAt
		if confirmedAt != nil {
			at = *confirmedAt
		}
		confirmedAtArg = at
	}
	var id int64
	if err := pool.QueryRow(context.Background(), `
		INSERT INTO repair_jobs (
			container_id, contractor_facility_id, dispatched_at, completed_at,
			dispatched_by, completed_by, cost_minor, payer, company_share_minor,
			result_condition, share_confirmed_by, share_confirmed_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)
		RETURNING id`,
		containerID, contractorID, dispatchedAt, completedAt,
		terminalID, terminalID, costMinor, payer, shareArg,
		result, confirmedByArg, confirmedAtArg,
	).Scan(&id); err != nil {
		t.Fatalf("insert repair fixture for container %d: %v", containerID, err)
	}
	return id
}

func insertActiveRepairFixture(t *testing.T, pool *pgxpool.Pool, containerID, contractorID, terminalID int64, dispatchedAt time.Time) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `
		INSERT INTO repair_jobs (container_id, contractor_facility_id, dispatched_by, dispatched_at)
		VALUES ($1, $2, $3, $4) RETURNING id`,
		containerID, contractorID, terminalID, dispatchedAt).Scan(&id); err != nil {
		t.Fatalf("insert active repair fixture for container %d: %v", containerID, err)
	}
	return id
}

func insertReviewFixture(t *testing.T, pool *pgxpool.Pool, containerID, reviewerID int64, status, externalID string, acceptedEventID *int64) {
	t.Helper()
	var reviewedBy, reviewedAt, accepted any
	reason := ""
	if status != "pending" {
		reviewedBy = reviewerID
		reviewedAt = time.Now().UTC()
		reason = "Синтетическое решение ревью"
	}
	if acceptedEventID != nil {
		accepted = *acceptedEventID
	}
	candidate := `{"event_type":"GATE_IN","payload_hash":"` + strings.Repeat("a", 64) + `","pending_reason":"legacy"}`
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO event_reviews (
			container_id, candidate_payload, source, external_id, status,
			reviewed_by, reviewed_at, reason, accepted_event_id
		) VALUES ($1, $2::jsonb, 'form', $3, $4, $5, $6, $7, $8)`,
		containerID, candidate, externalID, status, reviewedBy, reviewedAt, reason, accepted); err != nil {
		t.Fatalf("insert %s review fixture for container %d: %v", status, containerID, err)
	}
}

func parseSummaryTiles(t *testing.T, body string) map[string]struct {
	Href  string
	Count int
} {
	t.Helper()
	out := map[string]struct {
		Href  string
		Count int
	}{}
	for _, m := range summaryTilePattern.FindAllStringSubmatch(body, -1) {
		count, err := strconv.Atoi(m[3])
		if err != nil {
			t.Fatalf("parse summary tile count %q: %v", m[3], err)
		}
		href := strings.ReplaceAll(m[1], "&amp;", "&")
		out[m[2]] = struct {
			Href  string
			Count int
		}{Href: href, Count: count}
	}
	return out
}

var (
	summaryImportantLinkPattern  = regexp.MustCompile(`(?s)<a([^>]*)>(.*?)</a>`)
	summaryImportantHrefPattern  = regexp.MustCompile(`href="([^"]+)"`)
	summaryImportantKeyPattern   = regexp.MustCompile(`data-important-key="([^"]+)"`)
	summaryImportantCountPattern = regexp.MustCompile(`data-important-count="([0-9]+)"`)
	summaryImportantLabelPattern = regexp.MustCompile(`(?s)class="important-now-label"[^>]*>(.*?)</span>`)
	htmlTagPattern               = regexp.MustCompile(`<[^>]+>`)
	summaryAsOfPattern           = regexp.MustCompile(`Рассчитано по снимку парка и сводке на <time datetime="([^"]+)">([^<]+)</time>`)
)

type parsedImportantItem struct {
	Href  string
	Label string
	Count int
}

func parseSummaryImportantItems(t *testing.T, body string) map[string]parsedImportantItem {
	t.Helper()
	out := map[string]parsedImportantItem{}
	for _, match := range summaryImportantLinkPattern.FindAllStringSubmatch(body, -1) {
		attrs, inner := match[1], match[2]
		keyMatch := summaryImportantKeyPattern.FindStringSubmatch(attrs)
		if keyMatch == nil {
			continue
		}
		hrefMatch := summaryImportantHrefPattern.FindStringSubmatch(attrs)
		countMatch := summaryImportantCountPattern.FindStringSubmatch(attrs)
		if hrefMatch == nil || countMatch == nil {
			t.Fatalf("important item %q missing href or count attributes: %s", keyMatch[1], match[0])
		}
		count, err := strconv.Atoi(countMatch[1])
		if err != nil {
			t.Fatalf("parse important item count %q: %v", countMatch[1], err)
		}
		label := ""
		if labelMatch := summaryImportantLabelPattern.FindStringSubmatch(inner); labelMatch != nil {
			label = strings.TrimSpace(htmlTagPattern.ReplaceAllString(labelMatch[1], ""))
		}
		out[keyMatch[1]] = parsedImportantItem{
			Href:  strings.ReplaceAll(hrefMatch[1], "&amp;", "&"),
			Label: label,
			Count: count,
		}
	}
	return out
}

func TestBuildImportantItemsCountsLabelsHrefsAndPeriodLink(t *testing.T) {
	snapshot := []fleetSnapshotRow{
		{TechCondition: "awaiting_survey"},
		{TechCondition: "damaged"},
		{TechCondition: "damaged"},
		{TechCondition: "ok"},
	}
	counts := map[domain.Bucket]int{
		domain.BucketOnReview: 4,
		domain.BucketInRepair: 2,
	}
	expense := summaryExpenseView{
		Visible:      true,
		From:         "2026-12-01",
		To:           "2027-01-01",
		PendingCount: 3,
	}

	items := buildImportantItems(snapshot, counts, expense, true)
	want := []importantItem{
		{Key: "on_review", Label: "контейнеры на сверке/конфликте", Count: 4, Href: "/containers?availability=on_review"},
		{Key: "awaiting_survey", Label: "контейнеры, ждущие осмотра", Count: 1, Href: "/containers?tech=awaiting_survey"},
		{Key: "damaged", Label: "повреждённые контейнеры", Count: 2, Href: "/containers?tech=damaged"},
		{Key: "in_repair", Label: "контейнеры в ремонте", Count: 2, Href: "/containers?availability=in_repair"},
		{Key: "repairs_pending", Label: "ремонты, ожидающие подтверждения доли, за выбранный период", Count: 3, Href: "/summary?from=2026-12-01&to=2027-01-01#summary-expenses-heading"},
	}
	if len(items) != len(want) {
		t.Fatalf("buildImportantItems returned %d items, want %d: %+v", len(items), len(want), items)
	}
	for i := range want {
		if items[i] != want[i] {
			t.Errorf("item[%d] = %+v, want %+v", i, items[i], want[i])
		}
	}

	// Zero buckets and zero pending repairs are omitted.
	empty := buildImportantItems(nil, map[domain.Bucket]int{}, summaryExpenseView{PendingCount: 0}, true)
	if len(empty) != 0 {
		t.Fatalf("buildImportantItems with zero counts = %+v, want none", empty)
	}

	// Non-financial roles never receive repairs_pending.
	hidden := buildImportantItems(nil, map[domain.Bucket]int{}, summaryExpenseView{PendingCount: 2}, false)
	if len(hidden) != 0 {
		t.Fatalf("buildImportantItems for non-finance role = %+v, want none", hidden)
	}

	// Empty period keeps the anchor without query parameters.
	anchorOnly := buildImportantItems(nil, map[domain.Bucket]int{}, summaryExpenseView{PendingCount: 1}, true)
	if len(anchorOnly) != 1 {
		t.Fatalf("buildImportantItems pending only = %+v, want 1 item", anchorOnly)
	}
	if anchorOnly[0].Key != "repairs_pending" || anchorOnly[0].Href != "/summary#summary-expenses-heading" {
		t.Errorf("empty-period pending item = %+v, want repairs_pending anchor /summary#summary-expenses-heading", anchorOnly[0])
	}
	if !strings.Contains(anchorOnly[0].Label, "за выбранный период") {
		t.Errorf("pending repair label = %q, want explicit «за выбранный период»", anchorOnly[0].Label)
	}
}

func TestSummaryImportantNowDeterministicItemsParityOverlapAndRoles(t *testing.T) {
	pool := startWebTestDB(t)
	env := newWebFixtureEnv(t, pool)
	baseURL := startContainerTestServer(t, pool)
	fact := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	kl := time.FixedZone("Europe/Kaliningrad", 2*60*60)

	// Overlap A: pending review forces on_review while tech_condition is still awaiting_survey.
	overlapReviewID, _ := createInventoryFixtureContainer(t, env, "CSQU3054383", "at_facility", &env.northID, "empty", "none", "", "awaiting_survey", fact)
	insertReviewFixture(t, pool, overlapReviewID, env.dispatcherID, "pending", "important-overlap-review", nil)
	// Damaged only.
	createInventoryFixtureContainer(t, env, "CSQU3050080", "at_facility", &env.northID, "empty", "none", "", "damaged", fact.Add(time.Minute))
	// Overlap C: damaged tech_condition plus active repair job -> damaged and in_repair.
	overlapRepairID, _ := createInventoryFixtureContainer(t, env, "TGHU1234567", "at_facility", &env.northID, "empty", "none", "", "damaged", fact.Add(2*time.Minute))
	insertActiveRepairFixture(t, pool, overlapRepairID, env.contractorID, env.terminalID, fact.Add(time.Hour))
	// Awaiting survey only.
	createInventoryFixtureContainer(t, env, "TESU0000001", "at_facility", &env.northID, "empty", "none", "", "awaiting_survey", fact.Add(3*time.Minute))
	// Idle container also carrying one pending repair share for the selected period.
	idleID, _ := createInventoryFixtureContainer(t, env, "TESU0000002", "at_facility", &env.northID, "full", "none", "", "ok", fact.Add(4*time.Minute))
	completedAt := time.Date(2026, 12, 15, 12, 0, 0, 0, kl)
	insertRepairFixture(t, pool, idleID, env.contractorID, env.terminalID, env.accountantID,
		completedAt.Add(-24*time.Hour), completedAt, "ok", 300000, "ООО Компания",
		repairInt64Ptr(200000), false, nil)

	accountant := newBrowser()
	loginClient(t, accountant, baseURL, "accountant", testDemoPassword)
	dispatcher := newBrowser()
	loginClient(t, dispatcher, baseURL, "dispatcher", testDemoPassword)
	terminal := newBrowser()
	loginClient(t, terminal, baseURL, "terminal", testDemoPassword)
	leaseMgr := newBrowser()
	loginClient(t, leaseMgr, baseURL, "lease_mgr", testDemoPassword)

	period := "from=2026-12-01&to=2027-01-01"
	resp, body := getWithClient(t, accountant, baseURL+"/summary?"+period)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("accountant GET /summary status = %d, want 200; body=%s", resp.StatusCode, body)
	}
	for _, want := range []string{
		`<section class="important-now"`,
		`data-important-now`,
		`aria-labelledby="important-now-heading"`,
		`aria-describedby="important-now-hint"`,
		`id="important-now-hint"`,
		`id="important-now-heading"`,
		"Что важно сейчас",
		"пересекаться",
		"не сумма уникальных контейнеров",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("summary important block missing %q", want)
		}
	}
	asOf := summaryAsOfPattern.FindStringSubmatch(body)
	if asOf == nil {
		t.Errorf("summary important block missing neutral as-of caption with <time>: %s", body)
	} else if strings.TrimSpace(asOf[1]) == "" || strings.TrimSpace(asOf[2]) == "" {
		t.Errorf("summary important as-of time attributes empty: %+v", asOf)
	}
	for _, forbidden := range []string{"задаче 16", "задаче 13", "ИИ-объяснение появится", "TODO"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("summary contains forbidden placeholder/task text %q", forbidden)
		}
	}

	items := parseSummaryImportantItems(t, body)
	if len(items) != 5 {
		t.Fatalf("important items count = %d, want 5: %+v; body=%s", len(items), items, body)
	}
	wantItems := map[string]parsedImportantItem{
		"on_review":       {Href: "/containers?availability=on_review", Label: "контейнеры на сверке/конфликте", Count: 1},
		"awaiting_survey": {Href: "/containers?tech=awaiting_survey", Label: "контейнеры, ждущие осмотра", Count: 2},
		"damaged":         {Href: "/containers?tech=damaged", Label: "повреждённые контейнеры", Count: 2},
		"in_repair":       {Href: "/containers?availability=in_repair", Label: "контейнеры в ремонте", Count: 1},
		"repairs_pending": {Href: "/summary?from=2026-12-01&to=2027-01-01#summary-expenses-heading", Label: "ремонты, ожидающие подтверждения доли, за выбранный период", Count: 1},
	}
	for key, want := range wantItems {
		got, ok := items[key]
		if !ok {
			t.Errorf("important block missing item %q", key)
			continue
		}
		if got != want {
			t.Errorf("important item %s = %+v, want %+v", key, got, want)
		}
	}

	// Parity with summary buckets, pending repairs and drilldown filters.
	tiles := parseSummaryTiles(t, body)
	for _, key := range []string{"on_review", "in_repair"} {
		if items[key].Count != tiles[key].Count {
			t.Errorf("important %s count = %d, summary bucket = %d", key, items[key].Count, tiles[key].Count)
		}
	}
	if !strings.Contains(body, `data-pending-repair-count="1"`) {
		t.Errorf("summary pending repair count marker missing")
	}
	for _, key := range []string{"on_review", "awaiting_survey", "damaged", "in_repair"} {
		drillResp, drillBody := getWithClient(t, dispatcher, baseURL+items[key].Href)
		if drillResp.StatusCode != http.StatusOK {
			t.Fatalf("important drilldown %s (%s) status = %d, want 200", key, items[key].Href, drillResp.StatusCode)
		}
		displayed, rows, _ := parseRowCount(t, drillBody)
		if displayed != items[key].Count || rows != items[key].Count {
			t.Errorf("important drilldown %s displayed=%d rows=%d, want %d", key, displayed, rows, items[key].Count)
		}
	}
	resp, repairPage := getWithClient(t, accountant, baseURL+strings.SplitN(items["repairs_pending"].Href, "#", 2)[0])
	if resp.StatusCode != http.StatusOK || !strings.Contains(repairPage, `id="summary-expenses-heading"`) {
		t.Errorf("repairs_pending target missing summary-expenses-heading anchor: status=%d", resp.StatusCode)
	}

	// Per-axis counts are not unique containers: A and C overlap across axes.
	if !strings.Contains(body, `data-fleet-total="5"`) {
		t.Errorf("summary fleet total marker mismatch, want 5")
	}
	containerItemsSum := items["on_review"].Count + items["awaiting_survey"].Count + items["damaged"].Count + items["in_repair"].Count
	if containerItemsSum != 6 {
		t.Errorf("per-axis container item sum = %d, want 6 (greater than 5 unique containers)", containerItemsSum)
	}

	// Non-financial roles see operational items but never repairs_pending.
	for name, client := range map[string]*http.Client{"dispatcher": dispatcher, "terminal": terminal} {
		_, roleBody := getWithClient(t, client, baseURL+"/summary?"+period)
		roleItems := parseSummaryImportantItems(t, roleBody)
		if _, ok := roleItems["repairs_pending"]; ok {
			t.Errorf("%s summary must not show repairs_pending: %+v", name, roleItems)
		}
		for _, key := range []string{"on_review", "awaiting_survey", "damaged", "in_repair"} {
			if roleItems[key].Count != items[key].Count {
				t.Errorf("%s important %s count = %d, want %d", name, key, roleItems[key].Count, items[key].Count)
			}
		}
	}
	_, leaseBody := getWithClient(t, leaseMgr, baseURL+"/summary?"+period)
	if _, ok := parseSummaryImportantItems(t, leaseBody)["repairs_pending"]; !ok {
		t.Errorf("lease_manager summary missing repairs_pending")
	}
}

func TestSummaryImportantNowEmptyFleet(t *testing.T) {
	pool := startWebTestDB(t)
	baseURL := startContainerTestServer(t, pool)

	for _, username := range []string{"dispatcher", "accountant"} {
		client := newBrowser()
		loginClient(t, client, baseURL, username, testDemoPassword)
		resp, body := getWithClient(t, client, baseURL+"/summary")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s GET /summary status = %d, want 200; body=%s", username, resp.StatusCode, body)
		}
		if !strings.Contains(body, `data-important-now`) || !strings.Contains(body, "Срочных пунктов нет") {
			t.Errorf("%s empty-fleet summary missing important-now empty state: %s", username, body)
		}
		if strings.Contains(body, `data-important-key=`) || strings.Contains(body, `data-important-count=`) {
			t.Errorf("%s empty-fleet summary rendered zero-count important items: %s", username, body)
		}
		if !strings.Contains(body, "Что важно сейчас") || summaryAsOfPattern.FindStringSubmatch(body) == nil {
			t.Errorf("%s empty-fleet summary missing important heading or as-of caption", username)
		}
	}
}

func TestSummaryBucketsDrilldownParityAndAsOfSnapshot(t *testing.T) {
	pool := startWebTestDB(t)
	env := newWebFixtureEnv(t, pool)
	baseURL := startContainerTestServer(t, pool)
	ctx := context.Background()

	fact := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	// idle: operator site, known load, ok, no active ops.
	createInventoryFixtureContainer(t, env, "CSQU3054383", "at_facility", &env.northID, "full", "none", "", "ok", fact)
	// in_use: active trip.
	createInventoryFixtureContainer(t, env, "CSQU3050080", "at_facility", &env.northID, "empty", "active", "TRIP-2048", "ok", fact.Add(time.Minute))
	// unavailable: awaiting survey.
	createInventoryFixtureContainer(t, env, "TGHU1234567", "at_facility", &env.northID, "empty", "none", "", "awaiting_survey", fact.Add(2*time.Minute))
	// unavailable: consistent unknown state stays residual, not on_review.
	createFixtureContainer(t, pool, "TESU0000001", "22G1")
	// on_review: unresolved pending review.
	pendingContainerID, _ := createInventoryFixtureContainer(t, env, "TESU0000002", "at_facility", &env.northID, "empty", "none", "", "ok", fact.Add(3*time.Minute))
	insertReviewFixture(t, pool, pendingContainerID, env.dispatcherID, "pending", "summary-pending-review", nil)
	// in_repair: active repair job on a damaged container.
	repairContainerID, _ := createInventoryFixtureContainer(t, env, "TESU0000003", "at_facility", &env.northID, "empty", "none", "", "damaged", fact.Add(4*time.Minute))
	insertActiveRepairFixture(t, pool, repairContainerID, env.contractorID, env.terminalID, fact.Add(time.Hour))
	// idle with rejected review: resolved review does not hold on_review.
	rejectedContainerID, rejectedEventID := createInventoryFixtureContainer(t, env, "TESU0000004", "at_facility", &env.northID, "full", "none", "", "ok", fact.Add(5*time.Minute))
	insertReviewFixture(t, pool, rejectedContainerID, env.dispatcherID, "rejected", "summary-rejected-review", nil)
	// idle with accepted review: resolved review does not hold on_review.
	acceptedContainerID, acceptedEventID := createInventoryFixtureContainer(t, env, "TESU0000005", "at_facility", &env.northID, "empty", "none", "", "ok", fact.Add(6*time.Minute))
	insertReviewFixture(t, pool, acceptedContainerID, env.dispatcherID, "accepted", "summary-accepted-review", &acceptedEventID)
	_ = rejectedEventID

	dispatcher := newBrowser()
	loginClient(t, dispatcher, baseURL, "dispatcher", testDemoPassword)

	resp, body := getWithClient(t, dispatcher, baseURL+"/summary")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /summary status = %d, want 200; body=%s", resp.StatusCode, body)
	}
	if !strings.Contains(body, `data-fleet-total="8"`) {
		t.Errorf("summary missing fleet total 8: %s", body)
	}
	if !strings.Contains(body, "Состояние парка на") || !strings.Contains(body, `<time datetime="`) {
		t.Errorf("summary missing as-of snapshot time: %s", body)
	}

	tiles := parseSummaryTiles(t, body)
	wantCounts := map[string]int{
		"on_review":   1,
		"in_repair":   1,
		"in_use":      1,
		"idle":        3,
		"unavailable": 2,
	}
	sum := 0
	for bucket, want := range wantCounts {
		tile, ok := tiles[bucket]
		if !ok {
			t.Fatalf("summary missing bucket tile %q; body=%s", bucket, body)
		}
		if tile.Count != want {
			t.Errorf("summary bucket %s count = %d, want %d", bucket, tile.Count, want)
		}
		sum += tile.Count
	}
	if sum != 8 {
		t.Errorf("summary bucket sum = %d, want 8", sum)
	}

	// Each tile's href drill-down uses the same predicate and yields exactly
	// the tile count within the same snapshot, preserved across filters.
	for bucket, want := range wantCounts {
		tile := tiles[bucket]
		if tile.Href != "/containers?availability="+bucket {
			t.Errorf("bucket %s href = %q, want /containers?availability=%s", bucket, tile.Href, bucket)
		}
		drillResp, drillBody := getWithClient(t, dispatcher, baseURL+tile.Href)
		if drillResp.StatusCode != http.StatusOK {
			t.Fatalf("drilldown %s status = %d, want 200", tile.Href, drillResp.StatusCode)
		}
		displayed, rows, _ := parseRowCount(t, drillBody)
		if displayed != want || rows != want {
			t.Errorf("drilldown %s displayed=%d rows=%d, want %d", tile.Href, displayed, rows, want)
		}
	}

	_, reviewBody := getWithClient(t, dispatcher, baseURL+"/containers?availability=on_review")
	if !hasContainerRow(reviewBody, "TESU0000002") || hasContainerRow(reviewBody, "TESU0000004") || hasContainerRow(reviewBody, "TESU0000005") {
		t.Errorf("on_review drilldown wrong rows: %s", reviewBody)
	}
	_, idleBody := getWithClient(t, dispatcher, baseURL+"/containers?availability=idle")
	for _, number := range []string{"CSQU3054383", "TESU0000004", "TESU0000005"} {
		if !hasContainerRow(idleBody, number) {
			t.Errorf("idle drilldown missing resolved-review container %s", number)
		}
	}
	if hasContainerRow(idleBody, "TESU0000001") {
		t.Errorf("unknown residual container should not be idle")
	}

	// Full fleet table also exposes its snapshot as-of time and counters sum.
	_, listBody := getWithClient(t, dispatcher, baseURL+"/containers")
	if !strings.Contains(listBody, "Данные парка на") || !strings.Contains(listBody, `<time datetime="`) {
		t.Errorf("container list missing snapshot as-of time: %s", listBody)
	}
	displayed, rows, countersSum := parseRowCount(t, listBody)
	if displayed != 8 || rows != 8 || countersSum != 8 {
		t.Errorf("fleet list displayed=%d rows=%d counters=%d, want 8/8/8", displayed, rows, countersSum)
	}
	_ = ctx
}

func TestRepairWorkflowHTTPAndSummaryExpenseConfirmation(t *testing.T) {
	pool := startWebTestDB(t)
	env := newWebFixtureEnv(t, pool)
	baseURL := startContainerTestServer(t, pool)
	ctx := context.Background()
	contact := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	containerID, _ := createInventoryFixtureContainer(t, env, "CSQU3054383", "at_facility", &env.northID, "empty", "none", "", "damaged", contact)
	zeroContainerID, _ := createInventoryFixtureContainer(t, env, "CSQU3050080", "at_facility", &env.northID, "empty", "none", "", "ok", contact)
	// Future tech event makes a dispatch with current time a late fact for the
	// T5 conflict-review path.
	conflictContainerID, _ := createInventoryFixtureContainer(t, env, "TGHU1234567", "at_facility", &env.northID, "empty", "none", "", "damaged", time.Now().UTC().Add(48*time.Hour))

	terminal := newBrowser()
	loginClient(t, terminal, baseURL, "terminal", testDemoPassword)
	accountant := newBrowser()
	loginClient(t, accountant, baseURL, "accountant", testDemoPassword)
	dispatcher := newBrowser()
	loginClient(t, dispatcher, baseURL, "dispatcher", testDemoPassword)
	leaseMgr := newBrowser()
	loginClient(t, leaseMgr, baseURL, "lease_mgr", testDemoPassword)

	terminalCSRF := sessionCSRFForUser(t, pool, "terminal")
	accountantCSRF := sessionCSRFForUser(t, pool, "accountant")
	dispatcherCSRF := sessionCSRFForUser(t, pool, "dispatcher")
	leaseMgrCSRF := sessionCSRFForUser(t, pool, "lease_mgr")

	// Terminal sees dispatch form on damaged container, with CSRF, version and form token.
	resp, cardBody := getWithClient(t, terminal, baseURL+"/containers/CSQU3054383")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("terminal card status = %d, want 200", resp.StatusCode)
	}
	for _, want := range []string{
		`action="/containers/CSQU3054383/repair/dispatch"`,
		`name="contractor_facility_id"`,
		`name="dispatched_at"`,
		`name="csrf_token"`,
		`name="operation_version"`,
		`name="form_token"`,
		"Передача в ремонт",
		"текущее серверное время",
		"поздний или неоднозначный факт",
	} {
		if !strings.Contains(cardBody, want) {
			t.Errorf("terminal damaged card missing %q", want)
		}
	}
	dispatchVersion := parseOperationVersion(t, cardBody)
	dispatchToken := hiddenInputValue(t, cardBody, "form_token")

	// Dispatch authorization, CSRF, stale version, contractor validation.
	for name, client := range map[string]*http.Client{
		"dispatcher": dispatcher,
		"accountant": accountant,
		"lease_mgr":  leaseMgr,
	} {
		resp = postForm(t, client, baseURL+"/containers/CSQU3054383/repair/dispatch", url.Values{
			"contractor_facility_id": {strconv.FormatInt(env.contractorID, 10)},
			"operation_version":      {dispatchVersion},
			"form_token":             {dispatchToken},
		})
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("%s dispatch status = %d, want 403", name, resp.StatusCode)
		}
	}
	resp = postForm(t, terminal, baseURL+"/containers/CSQU3054383/repair/dispatch", url.Values{
		"contractor_facility_id": {strconv.FormatInt(env.contractorID, 10)},
		"operation_version":      {dispatchVersion},
		"form_token":             {dispatchToken},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("dispatch without CSRF status = %d, want 403", resp.StatusCode)
	}
	resp = postForm(t, terminal, baseURL+"/containers/CSQU3054383/repair/dispatch", url.Values{
		"csrf_token":             {terminalCSRF},
		"contractor_facility_id": {strconv.FormatInt(env.contractorID, 10)},
		"operation_version":      {"0"},
		"form_token":             {dispatchToken},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("dispatch stale version status = %d, want 409", resp.StatusCode)
	}
	resp = postForm(t, terminal, baseURL+"/containers/CSQU3054383/repair/dispatch", url.Values{
		"csrf_token":             {terminalCSRF},
		"contractor_facility_id": {strconv.FormatInt(env.northID, 10)},
		"operation_version":      {dispatchVersion},
		"form_token":             {dispatchToken},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("dispatch non-contractor facility status = %d, want 400", resp.StatusCode)
	}
	if got := countRepairJobsForContainer(t, pool, containerID); got != 0 {
		t.Fatalf("repair jobs after rejected dispatch = %d, want 0", got)
	}

	// Valid dispatch -> 303, in_repair and location unchanged.
	var locationBefore, loadBefore string
	var facilityBefore int64
	if err := pool.QueryRow(ctx, `SELECT location_mode, load_status, facility_id FROM container_state WHERE container_id = $1`, containerID).Scan(&locationBefore, &loadBefore, &facilityBefore); err != nil {
		t.Fatalf("read pre-dispatch location: %v", err)
	}
	dispatchForm := url.Values{
		"csrf_token":             {terminalCSRF},
		"contractor_facility_id": {strconv.FormatInt(env.contractorID, 10)},
		"dispatched_at":          {"2026-12-11T09:00"},
		"operation_version":      {dispatchVersion},
		"form_token":             {dispatchToken},
	}
	resp = postForm(t, terminal, baseURL+"/containers/CSQU3054383/repair/dispatch", dispatchForm)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/containers/CSQU3054383" {
		t.Fatalf("valid dispatch = %d Location=%q, want 303 card", resp.StatusCode, resp.Header.Get("Location"))
	}
	var jobID int64
	var jobCount int
	if err := pool.QueryRow(ctx, `SELECT id FROM repair_jobs WHERE container_id = $1 AND completed_at IS NULL`, containerID).Scan(&jobID); err != nil {
		t.Fatalf("load dispatched job: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM repair_jobs WHERE container_id = $1`, containerID).Scan(&jobCount); err != nil || jobCount != 1 {
		t.Fatalf("repair jobs after dispatch = %d err=%v, want 1", jobCount, err)
	}
	var techAfter, locationAfter, loadAfter string
	var facilityAfter int64
	if err := pool.QueryRow(ctx, `SELECT tech_condition, location_mode, load_status, facility_id FROM container_state WHERE container_id = $1`, containerID).Scan(&techAfter, &locationAfter, &loadAfter, &facilityAfter); err != nil {
		t.Fatalf("read post-dispatch projection: %v", err)
	}
	if techAfter != "in_repair" || locationAfter != locationBefore || loadAfter != loadBefore || facilityAfter != facilityBefore {
		t.Fatalf("post-dispatch projection = tech %s loc %s load %s facility %d; want in_repair and unchanged location %s/%s/%d", techAfter, locationAfter, loadAfter, facilityAfter, locationBefore, loadBefore, facilityBefore)
	}

	// Exact replay with old version/form token succeeds without a second job/event.
	eventsAfterDispatch := countContainerEvents(t, pool, containerID)
	replayResp := postForm(t, terminal, baseURL+"/containers/CSQU3054383/repair/dispatch", dispatchForm)
	replayResp.Body.Close()
	if replayResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("exact dispatch replay status = %d, want 303", replayResp.StatusCode)
	}
	if got := countRepairJobsForContainer(t, pool, containerID); got != 1 {
		t.Fatalf("repair jobs after replay = %d, want 1", got)
	}
	if got := countContainerEvents(t, pool, containerID); got != eventsAfterDispatch {
		t.Fatalf("events after replay = %d, want %d", got, eventsAfterDispatch)
	}

	// Changed replay with same form token conflicts; second active job conflicts.
	changedReplay := url.Values{}
	for k, v := range dispatchForm {
		changedReplay[k] = append([]string(nil), v...)
	}
	changedReplay.Set("dispatched_at", "2026-12-11T10:00")
	resp = postForm(t, terminal, baseURL+"/containers/CSQU3054383/repair/dispatch", changedReplay)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("changed dispatch replay status = %d, want 409", resp.StatusCode)
	}
	_, cardBody = getWithClient(t, terminal, baseURL+"/containers/CSQU3054383")
	completeVersion := parseOperationVersion(t, cardBody)
	completeToken := hiddenInputValue(t, cardBody, "form_token")
	for _, want := range []string{
		`action="/repair/` + strconv.FormatInt(jobID, 10) + `/complete"`,
		`name="result_condition"`,
		`name="completed_at"`,
		`name="cost_rub" type="text" inputmode="decimal"`,
		`name="cost_minor" value=""`,
		`name="payer"`,
		`name="company_share_rub" type="text" inputmode="decimal"`,
		`name="company_share_minor" value=""`,
		"Завершить ремонт",
	} {
		if !strings.Contains(cardBody, want) {
			t.Errorf("terminal active-repair card missing %q", want)
		}
	}
	resp = postForm(t, terminal, baseURL+"/containers/CSQU3054383/repair/dispatch", url.Values{
		"csrf_token":             {terminalCSRF},
		"contractor_facility_id": {strconv.FormatInt(env.contractorID, 10)},
		"operation_version":      {completeVersion},
		"form_token":             {"second-dispatch-token"},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("second active dispatch status = %d, want 409", resp.StatusCode)
	}

	// Completion authorization, CSRF, stale version, validation and unknown job.
	completePath := "/repair/" + strconv.FormatInt(jobID, 10) + "/complete"
	validComplete := url.Values{
		"csrf_token":          {terminalCSRF},
		"operation_version":   {completeVersion},
		"form_token":          {completeToken},
		"result_condition":    {"ok"},
		"completed_at":        {"2026-12-11T12:00"},
		"cost_minor":          {"600000"},
		"payer":               {"ООО Компания"},
		"company_share_minor": {""},
	}
	for name, client := range map[string]*http.Client{
		"dispatcher": dispatcher,
		"accountant": accountant,
		"lease_mgr":  leaseMgr,
	} {
		resp = postForm(t, client, baseURL+completePath, validComplete)
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("%s complete status = %d, want 403", name, resp.StatusCode)
		}
	}
	noCSRF := url.Values{}
	for k, v := range validComplete {
		if k != "csrf_token" {
			noCSRF[k] = v
		}
	}
	resp = postForm(t, terminal, baseURL+completePath, noCSRF)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("complete without CSRF status = %d, want 403", resp.StatusCode)
	}
	staleComplete := url.Values{}
	for k, v := range validComplete {
		staleComplete[k] = append([]string(nil), v...)
	}
	staleComplete.Set("operation_version", dispatchVersion)
	resp = postForm(t, terminal, baseURL+completePath, staleComplete)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("complete stale version status = %d, want 409", resp.StatusCode)
	}
	badChronology := url.Values{}
	for k, v := range validComplete {
		badChronology[k] = append([]string(nil), v...)
	}
	badChronology.Set("completed_at", "2026-12-10T12:00")
	resp = postForm(t, terminal, baseURL+completePath, badChronology)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("complete invalid chronology status = %d, want 400", resp.StatusCode)
	}
	badShare := url.Values{}
	for k, v := range validComplete {
		badShare[k] = append([]string(nil), v...)
	}
	badShare.Set("company_share_minor", "600001")
	resp = postForm(t, terminal, baseURL+completePath, badShare)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("complete share>cost status = %d, want 400", resp.StatusCode)
	}
	resp = postForm(t, terminal, baseURL+"/repair/999999/complete", validComplete)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("complete unknown job status = %d, want 404", resp.StatusCode)
	}

	// Valid completion with unknown (omitted) share -> 303; terminal card stays free of finance.
	resp = postForm(t, terminal, baseURL+completePath, validComplete)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/containers/CSQU3054383" {
		t.Fatalf("valid complete = %d Location=%q, want 303 card", resp.StatusCode, resp.Header.Get("Location"))
	}
	eventsAfterComplete := countContainerEvents(t, pool, containerID)
	var completedShare *int64
	var shareConfirmedAt *time.Time
	if err := pool.QueryRow(ctx, `SELECT company_share_minor, share_confirmed_at FROM repair_jobs WHERE id = $1`, jobID).Scan(&completedShare, &shareConfirmedAt); err != nil {
		t.Fatalf("read completed job share: %v", err)
	}
	if completedShare != nil || shareConfirmedAt != nil {
		t.Fatalf("omitted share became %v confirmed_at %v, want NULL pending", completedShare, shareConfirmedAt)
	}
	if err := pool.QueryRow(ctx, `SELECT tech_condition, location_mode, facility_id FROM container_state WHERE container_id = $1`, containerID).Scan(&techAfter, &locationAfter, &facilityAfter); err != nil {
		t.Fatalf("read post-complete projection: %v", err)
	}
	if techAfter != "ok" || locationAfter != locationBefore || facilityAfter != facilityBefore {
		t.Fatalf("post-complete projection = tech %s loc %s facility %d, want ok unchanged location", techAfter, locationAfter, facilityAfter)
	}
	_, terminalAfterComplete := getWithClient(t, terminal, baseURL+"/containers/CSQU3054383")
	for _, forbidden := range []string{"Финансы", "600000", "6 000,00", "ООО Компания", "Доля компании подтверждена"} {
		if strings.Contains(terminalAfterComplete, forbidden) {
			t.Errorf("terminal card after completion exposed finance %q", forbidden)
		}
	}
	if !strings.Contains(terminalAfterComplete, "Ремонт №"+strconv.FormatInt(jobID, 10)) {
		t.Errorf("terminal card after completion missing repair entry")
	}

	// Second completion with a new token conflicts.
	secondComplete := url.Values{}
	for k, v := range validComplete {
		secondComplete[k] = append([]string(nil), v...)
	}
	secondComplete.Set("form_token", "second-complete-token")
	secondComplete.Set("operation_version", strconv.FormatInt(currentStateVersion(t, pool, containerID), 10))
	resp, secondCompleteBody := postFormRead(t, terminal, baseURL+completePath, secondComplete)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("second completion status = %d, want 409; body=%s", resp.StatusCode, secondCompleteBody)
	}
	if !strings.Contains(secondCompleteBody, "Действие с ремонтом недоступно в текущем состоянии контейнера") {
		t.Errorf("second completion 409 body missing visible repair error message: %s", secondCompleteBody)
	}
	if got := countContainerEvents(t, pool, containerID); got != eventsAfterComplete {
		t.Fatalf("events after rejected second completion = %d, want %d", got, eventsAfterComplete)
	}
	if got := countRepairJobsForContainer(t, pool, containerID); got != 1 {
		t.Fatalf("repair jobs after rejected second completion = %d, want 1", got)
	}

	// Accountant sees repair entry + confirm-share form and finance.
	resp, accountantCard := getWithClient(t, accountant, baseURL+"/containers/CSQU3054383")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("accountant card status = %d, want 200", resp.StatusCode)
	}
	confirmPath := "/repair/" + strconv.FormatInt(jobID, 10) + "/confirm-share"
	for _, want := range []string{
		`action="` + confirmPath + `"`,
		`name="company_share_rub" type="text" inputmode="decimal"`,
		`name="company_share_minor" value=""`,
		"Подтвердить долю компании",
		`id="repair-` + strconv.FormatInt(jobID, 10) + `"`,
	} {
		if !strings.Contains(accountantCard, want) {
			t.Errorf("accountant card missing %q", want)
		}
	}
	if strings.Contains(accountantCard, `data-finance="repair"`) {
		t.Errorf("accountant card still renders duplicate old repair finance block: %s", accountantCard)
	}
	if got := strings.Count(accountantCard, "6 000,00 ₽"); got != 1 {
		t.Errorf("repair cost rendered %d times on accountant card, want 1", got)
	}
	if got := strings.Count(accountantCard, "Стоимость:"); got != 1 {
		t.Errorf("repair cost label rendered %d times on accountant card, want 1", got)
	}
	confirmVersion := parseOperationVersion(t, accountantCard)
	confirmToken := hiddenInputValue(t, accountantCard, "form_token")

	// Confirm-share RBAC, CSRF, stale version, unknown job and invalid share.
	confirmForm := url.Values{
		"csrf_token":          {accountantCSRF},
		"operation_version":   {confirmVersion},
		"form_token":          {confirmToken},
		"payer":               {"ООО Компания"},
		"company_share_minor": {"480000"},
	}
	for name, client := range map[string]*http.Client{
		"terminal":   terminal,
		"dispatcher": dispatcher,
		"lease_mgr":  leaseMgr,
	} {
		resp = postForm(t, client, baseURL+confirmPath, confirmForm)
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("%s confirm-share status = %d, want 403", name, resp.StatusCode)
		}
	}
	noCSRFConfirm := url.Values{}
	for k, v := range confirmForm {
		if k != "csrf_token" {
			noCSRFConfirm[k] = v
		}
	}
	resp = postForm(t, accountant, baseURL+confirmPath, noCSRFConfirm)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("confirm-share without CSRF status = %d, want 403", resp.StatusCode)
	}
	staleConfirm := url.Values{}
	for k, v := range confirmForm {
		staleConfirm[k] = append([]string(nil), v...)
	}
	staleConfirm.Set("operation_version", dispatchVersion)
	resp = postForm(t, accountant, baseURL+confirmPath, staleConfirm)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("confirm-share stale version status = %d, want 409", resp.StatusCode)
	}
	resp = postForm(t, accountant, baseURL+"/repair/999999/confirm-share", confirmForm)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("confirm-share unknown job status = %d, want 404", resp.StatusCode)
	}
	badConfirm := url.Values{}
	for k, v := range confirmForm {
		badConfirm[k] = append([]string(nil), v...)
	}
	badConfirm.Set("company_share_minor", "600001")
	resp = postForm(t, accountant, baseURL+confirmPath, badConfirm)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("confirm-share above cost status = %d, want 400", resp.StatusCode)
	}

	// Before confirmation the summary lists the repair as pending, not zero.
	resp, preSummary := getWithClient(t, accountant, baseURL+"/summary?from=2026-12-01&to=2027-01-01")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("accountant pre-confirm summary status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(preSummary, `data-repair-expense-total="0"`) ||
		!strings.Contains(preSummary, `data-pending-repair-count="1"`) ||
		!strings.Contains(preSummary, `data-repair-pending="true"`) ||
		!strings.Contains(preSummary, "Ожидает подтверждения") {
		t.Errorf("pre-confirm summary did not show pending unknown share: %s", preSummary)
	}

	// Duplicate active job and terminal finance hidden on summary.
	resp, terminalSummary := getWithClient(t, terminal, baseURL+"/summary?from=2026-12-01&to=2027-01-01")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("terminal summary status = %d, want 200", resp.StatusCode)
	}
	if strings.Contains(terminalSummary, "Расходы на ремонт") || strings.Contains(terminalSummary, "480000") ||
		strings.Contains(terminalSummary, "4 800,00") || strings.Contains(terminalSummary, "ООО Компания") ||
		strings.Contains(terminalSummary, "data-repair-expense-total") {
		t.Errorf("terminal summary exposed repair expense finance: %s", terminalSummary)
	}
	if !strings.Contains(terminalSummary, `data-summary-bucket="idle"`) {
		t.Errorf("terminal summary missing operational bucket counts")
	}

	// Accountant confirms 480000 -> redirect; no duplicate event; metric counts once.
	resp = postForm(t, accountant, baseURL+confirmPath, confirmForm)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/containers/CSQU3054383" {
		t.Fatalf("valid confirm-share = %d Location=%q, want 303 card", resp.StatusCode, resp.Header.Get("Location"))
	}
	var confirmedShare *int64
	var confirmedBy *int64
	var confirmedAt *time.Time
	if err := pool.QueryRow(ctx, `SELECT company_share_minor, share_confirmed_by, share_confirmed_at FROM repair_jobs WHERE id = $1`, jobID).Scan(&confirmedShare, &confirmedBy, &confirmedAt); err != nil {
		t.Fatalf("read confirmed share: %v", err)
	}
	if confirmedShare == nil || *confirmedShare != 480000 || confirmedBy == nil || confirmedAt == nil {
		t.Fatalf("confirmed share = %v by %v at %v, want 480000 accountant timestamp", confirmedShare, confirmedBy, confirmedAt)
	}
	if got := countContainerEvents(t, pool, containerID); got != eventsAfterComplete {
		t.Fatalf("events after confirm-share = %d, want %d (no duplicate)", got, eventsAfterComplete)
	}
	// Idempotent same confirm succeeds, changed values conflict.
	resp = postForm(t, accountant, baseURL+confirmPath, confirmForm)
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("idempotent confirm-share status = %d, want 303", resp.StatusCode)
	}
	changedConfirm := url.Values{}
	for k, v := range confirmForm {
		changedConfirm[k] = append([]string(nil), v...)
	}
	changedConfirm.Set("company_share_minor", "480001")
	resp = postForm(t, accountant, baseURL+confirmPath, changedConfirm)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("changed confirm-share status = %d, want 409", resp.StatusCode)
	}

	// 0 share job appears as confirmed 0, contributes 0.
	insertRepairFixture(t, pool, zeroContainerID, env.contractorID, env.terminalID, env.accountantID,
		time.Date(2026, 12, 11, 8, 0, 0, 0, time.UTC), time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC),
		"ok", 100000, "Клиент", repairInt64Ptr(0), true, nil)
	_ = leaseMgrCSRF
	_ = dispatcherCSRF

	resp, summaryAfterConfirm := getWithClient(t, accountant, baseURL+"/summary?from=2026-12-01&to=2027-01-01")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("accountant summary after confirm status = %d, want 200", resp.StatusCode)
	}
	for _, want := range []string{
		`data-repair-expense-total="480000"`,
		`data-confirmed-repair-count="2"`,
		`data-pending-repair-count="0"`,
		`data-repair-id="` + strconv.FormatInt(jobID, 10) + `"`,
		`href="/containers/CSQU3054383#repair-` + strconv.FormatInt(jobID, 10) + `"`,
		"6 000,00 ₽",
		"1 000,00 ₽",
		"4 800,00 ₽",
		"0,00 ₽",
	} {
		if !strings.Contains(summaryAfterConfirm, want) {
			t.Errorf("summary after confirm missing %q: %s", want, summaryAfterConfirm)
		}
	}
	if strings.Count(summaryAfterConfirm, `data-repair-id="`+strconv.FormatInt(jobID, 10)+`"`) != 1 {
		t.Errorf("confirmed repair row rendered more than once")
	}
	if strings.Contains(summaryAfterConfirm, `data-repair-pending="true"`) {
		t.Errorf("summary after confirm still shows pending row: %s", summaryAfterConfirm)
	}

	// Lease manager may read the repair expense metric but cannot confirm share.
	resp, leaseMgrSummary := getWithClient(t, leaseMgr, baseURL+"/summary?from=2026-12-01&to=2027-01-01")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("lease_manager summary status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(leaseMgrSummary, `data-repair-expense-total="480000"`) {
		t.Errorf("lease_manager summary missing repair expense metric")
	}

	// T5 conflict on dispatch maps to HTTP 409, leaves no active job and marks needs_review.
	terminalConflictCSRF := terminalCSRF
	_, conflictCard := getWithClient(t, terminal, baseURL+"/containers/TGHU1234567")
	conflictVersion := parseOperationVersion(t, conflictCard)
	conflictEvents := countContainerEvents(t, pool, conflictContainerID)
	resp = postForm(t, terminal, baseURL+"/containers/TGHU1234567/repair/dispatch", url.Values{
		"csrf_token":             {terminalConflictCSRF},
		"contractor_facility_id": {strconv.FormatInt(env.contractorID, 10)},
		"dispatched_at":          {time.Now().In(operatorTimeLocation()).Format("2006-01-02T15:04")},
		"operation_version":      {conflictVersion},
		"form_token":             {"conflict-dispatch-token"},
	})
	conflictBodyBytes := readResponseBody(t, resp)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("late dispatch HTTP status = %d, want 409; body=%s", resp.StatusCode, conflictBodyBytes)
	}
	if !strings.Contains(strings.ToLower(string(conflictBodyBytes)), "сверк") {
		t.Errorf("late dispatch 409 body missing review explanation: %s", conflictBodyBytes)
	}
	if got := countRepairJobsForContainer(t, pool, conflictContainerID); got != 0 {
		t.Fatalf("repair jobs after HTTP conflict = %d, want 0", got)
	}
	if got := countContainerEvents(t, pool, conflictContainerID); got != conflictEvents {
		t.Fatalf("events after HTTP conflict = %d, want %d", got, conflictEvents)
	}
	var effectiveReason string
	if err := pool.QueryRow(ctx, `SELECT availability_reason FROM container_availability WHERE container_id = $1`, conflictContainerID).Scan(&effectiveReason); err != nil {
		t.Fatalf("read effective reason after HTTP conflict: %v", err)
	}
	if effectiveReason != "needs_review" {
		t.Fatalf("effective availability after HTTP conflict = %q, want needs_review", effectiveReason)
	}
}

func TestSummaryRepairExpensePeriodBoundariesAndRoles(t *testing.T) {
	pool := startWebTestDB(t)
	env := newWebFixtureEnv(t, pool)
	baseURL := startContainerTestServer(t, pool)
	ctx := context.Background()
	contact := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)

	containerA, _ := createInventoryFixtureContainer(t, env, "CSQU3054383", "at_facility", &env.northID, "empty", "none", "", "ok", contact)
	containerB, _ := createInventoryFixtureContainer(t, env, "CSQU3050080", "at_facility", &env.northID, "empty", "none", "", "ok", contact)
	containerC, _ := createInventoryFixtureContainer(t, env, "TGHU1234567", "at_facility", &env.northID, "empty", "none", "", "ok", contact)
	containerD, _ := createInventoryFixtureContainer(t, env, "TESU0000001", "at_facility", &env.northID, "empty", "none", "", "ok", contact)
	containerE, _ := createInventoryFixtureContainer(t, env, "TESU0000002", "at_facility", &env.northID, "empty", "none", "", "ok", contact)

	// Operator timezone is Europe/Kaliningrad (UTC+2, no DST).
	kl := time.FixedZone("Europe/Kaliningrad", 2*60*60)
	// A: exactly 2026-12-01 00:00 local (2026-11-30 22:00 UTC) -> included in Dec.
	completedA := time.Date(2026, 12, 1, 0, 0, 0, 0, kl)
	dispatchedA := completedA.Add(-24 * time.Hour)
	jobA := insertRepairFixture(t, pool, containerA, env.contractorID, env.terminalID, env.accountantID, dispatchedA, completedA, "ok", 600000, "ООО Компания", repairInt64Ptr(480000), true, nil)
	// B: 2026-11-30 23:59:59 local -> excluded from Dec, included in Nov segment.
	completedB := time.Date(2026, 11, 30, 23, 59, 59, 0, kl)
	dispatchedB := completedB.Add(-24 * time.Hour)
	jobB := insertRepairFixture(t, pool, containerB, env.contractorID, env.terminalID, env.accountantID, dispatchedB, completedB, "ok", 200000, "Клиент", repairInt64Ptr(100000), true, nil)
	// C: unconfirmed proposed share -> pending, excluded from money even though 200000 proposed.
	completedC := time.Date(2026, 12, 15, 12, 0, 0, 0, kl)
	dispatchedC := completedC.Add(-24 * time.Hour)
	jobC := insertRepairFixture(t, pool, containerC, env.contractorID, env.terminalID, env.accountantID, dispatchedC, completedC, "ok", 300000, "ООО Компания", repairInt64Ptr(200000), false, nil)
	// D: confirmed 0 share -> contributes 0 and is not pending.
	completedD := time.Date(2026, 12, 10, 12, 0, 0, 0, kl)
	dispatchedD := completedD.Add(-24 * time.Hour)
	jobD := insertRepairFixture(t, pool, containerD, env.contractorID, env.terminalID, env.accountantID, dispatchedD, completedD, "ok", 100000, "Клиент", repairInt64Ptr(0), true, nil)
	// E: exactly 2027-01-01 00:00 local -> excluded from Dec (half-open), included in Jan.
	completedE := time.Date(2027, 1, 1, 0, 0, 0, 0, kl)
	dispatchedE := completedE.Add(-24 * time.Hour)
	jobE := insertRepairFixture(t, pool, containerE, env.contractorID, env.terminalID, env.accountantID, dispatchedE, completedE, "ok", 900000, "ООО Компания", repairInt64Ptr(700000), true, nil)

	accountant := newBrowser()
	loginClient(t, accountant, baseURL, "accountant", testDemoPassword)
	leaseMgr := newBrowser()
	loginClient(t, leaseMgr, baseURL, "lease_mgr", testDemoPassword)
	terminal := newBrowser()
	loginClient(t, terminal, baseURL, "terminal", testDemoPassword)
	dispatcher := newBrowser()
	loginClient(t, dispatcher, baseURL, "dispatcher", testDemoPassword)

	// December: A included (480000), B/E excluded, C pending excluded, D zero shown.
	resp, decBody := getWithClient(t, accountant, baseURL+"/summary?from=2026-12-01&to=2027-01-01")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("December summary status = %d, want 200", resp.StatusCode)
	}
	for _, want := range []string{
		`data-repair-expense-total="480000"`,
		`data-confirmed-repair-count="2"`,
		`data-pending-repair-count="1"`,
		`data-repair-id="` + strconv.FormatInt(jobA, 10) + `"`,
		`data-repair-id="` + strconv.FormatInt(jobC, 10) + `"`,
		`data-repair-id="` + strconv.FormatInt(jobD, 10) + `"`,
		`name="from"`, `name="to"`, "Период с", "по (не включая)",
	} {
		if !strings.Contains(decBody, want) {
			t.Errorf("December summary missing %q", want)
		}
	}
	for _, excluded := range []string{
		`data-repair-id="` + strconv.FormatInt(jobB, 10) + `"`,
		`data-repair-id="` + strconv.FormatInt(jobE, 10) + `"`,
	} {
		if strings.Contains(decBody, excluded) {
			t.Errorf("December summary included out-of-period repair %s", excluded)
		}
	}
	if strings.Contains(decBody, "200000") {
		t.Errorf("unconfirmed proposed share 200000 leaked into summary money")
	}

	// November 30 only: B at 23:59:59 local included; A at Dec 1 00:00 local excluded.
	resp, nov30Body := getWithClient(t, accountant, baseURL+"/summary?from=2026-11-30&to=2026-12-01")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Nov 30 summary status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(nov30Body, `data-repair-expense-total="100000"`) ||
		!strings.Contains(nov30Body, `data-repair-id="`+strconv.FormatInt(jobB, 10)+`"`) ||
		strings.Contains(nov30Body, `data-repair-id="`+strconv.FormatInt(jobA, 10)+`"`) {
		t.Errorf("Nov 30 half-open boundary wrong: %s", nov30Body)
	}

	// January: E at Jan 1 00:00 local included.
	resp, janBody := getWithClient(t, accountant, baseURL+"/summary?from=2027-01-01&to=2027-01-02")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("January summary status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(janBody, `data-repair-expense-total="700000"`) ||
		!strings.Contains(janBody, `data-repair-id="`+strconv.FormatInt(jobE, 10)+`"`) {
		t.Errorf("January boundary wrong: %s", janBody)
	}

	// Invalid periods are 400.
	for _, query := range []string{"from=bad&to=2027-01-01", "from=2027-01-01&to=2026-12-01", "from=2026-12-01&to=2026-12-01"} {
		resp, _ = getWithClient(t, accountant, baseURL+"/summary?"+query)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("GET /summary?%s status = %d, want 400", query, resp.StatusCode)
		}
	}

	// Finance visibility: lease_manager and accountant see expense; terminal and
	// dispatcher see operational buckets but no expense totals/agent fields.
	for name, client := range map[string]*http.Client{
		"accountant": accountant,
		"lease_mgr":  leaseMgr,
	} {
		resp, body := getWithClient(t, client, baseURL+"/summary?from=2026-12-01&to=2027-01-01")
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Расходы на ремонт") ||
			!strings.Contains(body, `data-repair-expense-total="480000"`) || !strings.Contains(body, "ООО Компания") {
			t.Errorf("%s summary missing financial repair expense: status %d body=%s", name, resp.StatusCode, body)
		}
	}
	for name, client := range map[string]*http.Client{
		"terminal":   terminal,
		"dispatcher": dispatcher,
	} {
		resp, body := getWithClient(t, client, baseURL+"/summary?from=2026-12-01&to=2027-01-01")
		if resp.StatusCode != http.StatusOK {
			t.Errorf("%s summary status = %d, want 200", name, resp.StatusCode)
		}
		for _, forbidden := range []string{"Расходы на ремонт", "480000", "4 800,00", "ООО Компания", "data-repair-expense-total"} {
			if strings.Contains(body, forbidden) {
				t.Errorf("%s summary exposed finance %q", name, forbidden)
			}
		}
		if !strings.Contains(body, `data-summary-bucket="idle"`) {
			t.Errorf("%s summary missing operational bucket tiles", name)
		}
	}
	_ = ctx
}

func newSummaryFakeAIProvider(t *testing.T, respond func(call int) (int, string)) (*httptest.Server, func() (int, []string)) {
	t.Helper()
	var mu sync.Mutex
	var calls int
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls++
		call := calls
		bodies = append(bodies, string(body))
		mu.Unlock()

		status, content := respond(call)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if status >= 200 && status < 300 {
			raw, _ := json.Marshal(map[string]any{
				"choices": []any{
					map[string]any{"message": map[string]any{"role": "assistant", "content": content}},
				},
			})
			_, _ = w.Write(raw)
			return
		}
		_, _ = w.Write([]byte(`{"error":"provider failed"}`))
	}))
	t.Cleanup(srv.Close)
	return srv, func() (int, []string) {
		mu.Lock()
		defer mu.Unlock()
		return calls, append([]string(nil), bodies...)
	}
}

func startSummaryAIServer(t *testing.T, pool *pgxpool.Pool, svc *ai.Service) string {
	t.Helper()
	deps := Deps{DB: pool, PhotoDir: t.TempDir(), AI: svc}
	ts := startTestServer(t, withMiddleware(deps, routesMux(deps)))
	return ts.URL
}

func summaryReadOnlySnapshot(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	ctx := context.Background()
	var containersCount, eventsCount, reviewsCount, repairsCount int
	var stateDigest string
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM containers`).Scan(&containersCount); err != nil {
		t.Fatalf("snapshot containers count: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM container_events`).Scan(&eventsCount); err != nil {
		t.Fatalf("snapshot events count: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM event_reviews`).Scan(&reviewsCount); err != nil {
		t.Fatalf("snapshot reviews count: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM repair_jobs`).Scan(&repairsCount); err != nil {
		t.Fatalf("snapshot repairs count: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		SELECT COALESCE(md5(string_agg(
			container_id::text || ':' || location_mode || ':' || load_status || ':' ||
			trip_status || ':' || tech_condition || ':' || availability_reason || ':' || version::text,
			',' ORDER BY container_id)), '')
		FROM container_state`).Scan(&stateDigest); err != nil {
		t.Fatalf("snapshot state digest: %v", err)
	}
	return fmt.Sprintf("containers=%d events=%d reviews=%d repairs=%d state=%s",
		containersCount, eventsCount, reviewsCount, repairsCount, stateDigest)
}

type summaryAuditRow struct {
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

func latestSummaryAudit(t *testing.T, pool *pgxpool.Pool) summaryAuditRow {
	t.Helper()
	var row summaryAuditRow
	if err := pool.QueryRow(context.Background(), `
		SELECT actor_id, role, kind, input_hash, source, provider, model, prompt_version, result_count, error_code
		FROM ai_audit_log
		ORDER BY id DESC LIMIT 1`).
		Scan(&row.ActorID, &row.Role, &row.Kind, &row.InputHash, &row.Source,
			&row.Provider, &row.Model, &row.PromptVersion, &row.ResultCount, &row.ErrorCode); err != nil {
		t.Fatalf("read latest ai audit row: %v", err)
	}
	return row
}

func TestBuildBriefFactsUsesOnlyKeyLabelCountAndHidesFinanceForNonFinanceRoles(t *testing.T) {
	items := []importantItem{
		{Key: "on_review", Label: "контейнеры на сверке/конфликте", Count: 4, Href: "/containers?availability=on_review"},
		{Key: "repairs_pending", Label: "ремонты, ожидающие подтверждения доли, за выбранный период", Count: 3, Href: "/summary?from=2026-12-01&to=2027-01-01#summary-expenses-heading"},
	}
	wantFinance := []ai.BriefFact{
		{Key: "on_review", Label: "контейнеры на сверке/конфликте", Count: 4},
		{Key: "repairs_pending", Label: "ремонты, ожидающие подтверждения доли, за выбранный период", Count: 3},
	}
	gotFinance := buildBriefFacts(items, true)
	if len(gotFinance) != len(wantFinance) {
		t.Fatalf("buildBriefFacts(finance) = %+v, want %+v", gotFinance, wantFinance)
	}
	for i := range wantFinance {
		if gotFinance[i] != wantFinance[i] {
			t.Errorf("buildBriefFacts(finance)[%d] = %+v, want %+v", i, gotFinance[i], wantFinance[i])
		}
	}

	gotNonFinance := buildBriefFacts(items, false)
	wantNonFinance := []ai.BriefFact{{Key: "on_review", Label: "контейнеры на сверке/конфликте", Count: 4}}
	if len(gotNonFinance) != len(wantNonFinance) || gotNonFinance[0] != wantNonFinance[0] {
		t.Fatalf("buildBriefFacts(non-finance) = %+v, want %+v", gotNonFinance, wantNonFinance)
	}
}

func TestSummaryAIOffAndNilBaselineNoExternalCall(t *testing.T) {
	pool := startWebTestDB(t)
	env := newWebFixtureEnv(t, pool)
	fact := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	createInventoryFixtureContainer(t, env, "CSQU3054383", "at_facility", &env.northID, "empty", "none", "", "damaged", fact)

	provider, providerStats := newSummaryFakeAIProvider(t, func(int) (int, string) {
		return http.StatusOK, "На сверке есть спорные записи."
	})

	checkBaseline := func(t *testing.T, body string) {
		t.Helper()
		for _, want := range []string{
			`data-brief-source="rules"`,
			`role="status"`,
			"шаблон",
			"Требуют внимания:",
			"повреждённые контейнеры",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("summary baseline missing %q: %s", want, body)
			}
		}
		for _, forbidden := range []string{"Объяснить (ИИ)", "data-ai-explain"} {
			if strings.Contains(body, forbidden) {
				t.Errorf("summary off/nil must not contain %q: %s", forbidden, body)
			}
		}
	}

	nilBase := startContainerTestServer(t, pool)
	nilClient := newBrowser()
	loginClient(t, nilClient, nilBase, "dispatcher", testDemoPassword)
	for _, path := range []string{"/summary", "/summary?explain=1"} {
		resp, body := getWithClient(t, nilClient, nilBase+path)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("nil AI GET %s status = %d, want 200", path, resp.StatusCode)
		}
		checkBaseline(t, body)
	}

	offSvc := ai.NewService(ai.AIConfig{
		Mode:           "off",
		BaseURL:        provider.URL,
		APIKey:         "secret-off-key",
		Model:          "demo-model",
		TimeoutSeconds: 2,
	}, nil)
	offBase := startSummaryAIServer(t, pool, offSvc)
	offClient := newBrowser()
	loginClient(t, offClient, offBase, "dispatcher", testDemoPassword)
	for _, path := range []string{"/summary", "/summary?explain=1"} {
		resp, body := getWithClient(t, offClient, offBase+path)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("off AI GET %s status = %d, want 200", path, resp.StatusCode)
		}
		checkBaseline(t, body)
	}

	calls, _ := providerStats()
	if calls != 0 {
		t.Errorf("off/nil provider calls = %d, want 0", calls)
	}
}

func TestSummaryAILiveExplainSuccessFallbackRolesAndReadOnly(t *testing.T) {
	pool := startWebTestDB(t)
	env := newWebFixtureEnv(t, pool)
	fact := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	createInventoryFixtureContainer(t, env, "CSQU3054383", "at_facility", &env.northID, "empty", "none", "", "awaiting_survey", fact)
	createInventoryFixtureContainer(t, env, "CSQU3050080", "at_facility", &env.northID, "empty", "none", "", "damaged", fact.Add(time.Minute))
	idleID, _ := createInventoryFixtureContainer(t, env, "TGHU1234567", "at_facility", &env.northID, "full", "none", "", "ok", fact.Add(2*time.Minute))
	kl := time.FixedZone("Europe/Kaliningrad", 2*60*60)
	completedAt := time.Date(2026, 12, 15, 12, 0, 0, 0, kl)
	insertRepairFixture(t, pool, idleID, env.contractorID, env.terminalID, env.accountantID,
		completedAt.Add(-24*time.Hour), completedAt, "ok", 300000, "ООО Компания",
		repairInt64Ptr(200000), false, nil)

	const liveText = "На сверке есть спорные записи, часть контейнеров ждёт осмотра, а повреждённым нужен ремонт. <script>alert('x')</script>"
	provider, providerStats := newSummaryFakeAIProvider(t, func(int) (int, string) {
		return http.StatusOK, liveText
	})
	svc := ai.NewService(ai.AIConfig{
		Mode:           "live",
		BaseURL:        provider.URL,
		APIKey:         "secret-web-key",
		Model:          "demo-model",
		TimeoutSeconds: 2,
	}, ai.NewStore(pool))
	baseURL := startSummaryAIServer(t, pool, svc)

	accountant := newBrowser()
	loginClient(t, accountant, baseURL, "accountant", testDemoPassword)
	dispatcher := newBrowser()
	loginClient(t, dispatcher, baseURL, "dispatcher", testDemoPassword)
	terminal := newBrowser()
	loginClient(t, terminal, baseURL, "terminal", testDemoPassword)

	before := summaryReadOnlySnapshot(t, pool)

	// Live mode without explain: baseline template only, button preserves from/to, zero provider calls.
	resp, body := getWithClient(t, accountant, baseURL+"/summary?from=2026-12-01&to=2027-01-01")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("accountant baseline summary status = %d, want 200; body=%s", resp.StatusCode, body)
	}
	for _, want := range []string{
		`data-brief-source="rules"`,
		`role="status"`,
		"шаблон",
		"Требуют внимания:",
		"Объяснить (ИИ)",
		`data-ai-explain`,
		`href="/summary?explain=1&amp;from=2026-12-01&amp;to=2027-01-01"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("live baseline summary missing %q: %s", want, body)
		}
	}
	calls, bodies := providerStats()
	if calls != 0 || len(bodies) != 0 {
		t.Fatalf("live summary without explain made %d provider calls, want 0", calls)
	}
	var auditBefore int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM ai_audit_log`).Scan(&auditBefore); err != nil {
		t.Fatalf("count audit rows before explain: %v", err)
	}
	if auditBefore != 0 {
		t.Errorf("audit rows before explain = %d, want 0", auditBefore)
	}

	// Accountant explain=1: live result, escaped provider HTML, audit row, provider got aggregated facts only.
	resp, body = getWithClient(t, accountant, baseURL+"/summary?explain=1&from=2026-12-01&to=2027-01-01")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("accountant live explain status = %d, want 200; body=%s", resp.StatusCode, body)
	}
	for _, want := range []string{
		`data-brief-source="live"`,
		`role="status"`,
		"На сверке есть спорные записи, часть контейнеров ждёт осмотра, а повреждённым нужен ремонт.",
		"&lt;script&gt;",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("accountant live explanation missing %q: %s", want, body)
		}
	}
	if strings.Contains(body, "<script>alert('x')</script>") {
		t.Errorf("provider HTML injection was not escaped: %s", body)
	}
	if strings.Contains(body, "Объяснить (ИИ)") == false {
		t.Errorf("live explanation page missing explain action: %s", body)
	}
	for _, forbidden := range []string{"secret-web-key", provider.URL} {
		if strings.Contains(body, forbidden) {
			t.Errorf("summary page leaked provider detail %q", forbidden)
		}
	}
	calls, bodies = providerStats()
	if calls != 1 || len(bodies) != 1 {
		t.Fatalf("provider calls after accountant explain = %d, want 1", calls)
	}
	if !strings.Contains(bodies[0], "repairs_pending") || !strings.Contains(bodies[0], "ремонты, ожидающие подтверждения доли, за выбранный период") {
		t.Errorf("accountant provider facts missing repairs_pending: %s", bodies[0])
	}
	for _, forbidden := range []string{"ООО Компания", "200000", "3 000,00"} {
		if strings.Contains(bodies[0], forbidden) {
			t.Errorf("accountant provider facts leaked sensitive data %q: %s", forbidden, bodies[0])
		}
	}
	audit := latestSummaryAudit(t, pool)
	if audit.ActorID != env.accountantID || audit.Role != "accountant" || audit.Kind != "summary_brief" {
		t.Errorf("accountant audit actor/role/kind = %d/%q/%q", audit.ActorID, audit.Role, audit.Kind)
	}
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(audit.InputHash) {
		t.Errorf("accountant audit input_hash = %q, want 64 lowercase hex", audit.InputHash)
	}
	if audit.Source != "live" || audit.ErrorCode != "" || audit.ResultCount != 3 || audit.Model != "demo-model" || audit.PromptVersion != "brief-v1" {
		t.Errorf("accountant audit = %+v, want live/empty error/3 facts/demo-model/brief-v1", audit)
	}
	if wantProvider := strings.TrimPrefix(provider.URL, "http://"); audit.Provider != wantProvider {
		t.Errorf("accountant audit provider = %q, want %q", audit.Provider, wantProvider)
	}
	if after := summaryReadOnlySnapshot(t, pool); after != before {
		t.Errorf("summary explain changed read-only state:\nbefore=%s\nafter=%s", before, after)
	}

	// Dispatcher and terminal: no financial repairs_pending in facts or rendered text, baseline period link works.
	for _, tc := range []struct {
		name   string
		client *http.Client
	}{
		{name: "dispatcher", client: dispatcher},
		{name: "terminal", client: terminal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			beforeCalls, _ := providerStats()
			resp, body := getWithClient(t, tc.client, baseURL+"/summary?explain=1")
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("%s explain status = %d, want 200; body=%s", tc.name, resp.StatusCode, body)
			}
			if !strings.Contains(body, `data-brief-source="live"`) || !strings.Contains(body, `role="status"`) {
				t.Errorf("%s live page missing live source/status: %s", tc.name, body)
			}
			if !strings.Contains(body, `href="/summary?explain=1"`) {
				t.Errorf("%s live page missing period-free explain link: %s", tc.name, body)
			}
			for _, forbidden := range []string{"ремонты, ожидающие подтверждения", "repairs_pending", "ООО Компания", "3 000,00"} {
				if strings.Contains(body, forbidden) {
					t.Errorf("%s summary exposed financial %q: %s", tc.name, forbidden, body)
				}
			}
			afterCalls, bodies := providerStats()
			if afterCalls != beforeCalls+1 {
				t.Fatalf("%s provider calls = %d, want %d", tc.name, afterCalls, beforeCalls+1)
			}
			lastBody := bodies[len(bodies)-1]
			for _, forbidden := range []string{"repairs_pending", "ремонты, ожидающие подтверждения", "ООО Компания", "200000"} {
				if strings.Contains(lastBody, forbidden) {
					t.Errorf("%s provider facts exposed financial %q: %s", tc.name, forbidden, lastBody)
				}
			}
			if !strings.Contains(lastBody, "awaiting_survey") || !strings.Contains(lastBody, "damaged") {
				t.Errorf("%s provider facts missing operational facts: %s", tc.name, lastBody)
			}
		})
	}
	if after := summaryReadOnlySnapshot(t, pool); after != before {
		t.Errorf("summary explain for roles changed read-only state:\nbefore=%s\nafter=%s", before, after)
	}

	// Claimed fail-closed: invalid fact-check output falls back to template, generic notice, audit rules/error code.
	fallbackProvider, fallbackStats := newSummaryFakeAIProvider(t, func(int) (int, string) {
		return http.StatusOK, "Проверка на 05.06.2024 требует 2 ₽ и контейнер #42."
	})
	fallbackSvc := ai.NewService(ai.AIConfig{
		Mode:           "live",
		BaseURL:        fallbackProvider.URL,
		APIKey:         "secret-fallback-key",
		Model:          "demo-model",
		TimeoutSeconds: 2,
	}, ai.NewStore(pool))
	fallbackBase := startSummaryAIServer(t, pool, fallbackSvc)
	fallbackClient := newBrowser()
	loginClient(t, fallbackClient, fallbackBase, "dispatcher", testDemoPassword)
	resp, body = getWithClient(t, fallbackClient, fallbackBase+"/summary?explain=1")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("fallback explain status = %d, want 200; body=%s", resp.StatusCode, body)
	}
	for _, want := range []string{
		`data-brief-source="rules"`,
		`role="status"`,
		"шаблон",
		"Требуют внимания:",
		"ИИ-объяснение недоступно",
		`data-brief-error`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("fallback summary missing %q: %s", want, body)
		}
	}
	for _, forbidden := range []string{"05.06.2024", "2 ₽", "#42", "secret-fallback-key", fallbackProvider.URL, "provider failed"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("fallback summary leaked %q: %s", forbidden, body)
		}
	}
	fbCalls, _ := fallbackStats()
	if fbCalls != 1 {
		t.Errorf("fallback provider calls = %d, want 1", fbCalls)
	}
	audit = latestSummaryAudit(t, pool)
	if audit.Source != "rules" || audit.ErrorCode != "live_fact_check_failed" || audit.Role != "dispatcher" {
		t.Errorf("fallback audit = %+v, want rules/live_fact_check_failed/dispatcher", audit)
	}
	if after := summaryReadOnlySnapshot(t, pool); after != before {
		t.Errorf("fallback explain changed read-only state:\nbefore=%s\nafter=%s", before, after)
	}

	// Provider error (500) also falls back without leaking provider details.
	errorProvider, errorStats := newSummaryFakeAIProvider(t, func(int) (int, string) {
		return http.StatusInternalServerError, ""
	})
	errorSvc := ai.NewService(ai.AIConfig{
		Mode:           "live",
		BaseURL:        errorProvider.URL,
		APIKey:         "secret-error-key",
		Model:          "demo-model",
		TimeoutSeconds: 2,
	}, ai.NewStore(pool))
	errorBase := startSummaryAIServer(t, pool, errorSvc)
	errorClient := newBrowser()
	loginClient(t, errorClient, errorBase, "dispatcher", testDemoPassword)
	resp, body = getWithClient(t, errorClient, errorBase+"/summary?explain=1")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("provider-error explain status = %d, want 200; body=%s", resp.StatusCode, body)
	}
	if !strings.Contains(body, `data-brief-source="rules"`) || !strings.Contains(body, "ИИ-объяснение недоступно") {
		t.Errorf("provider-error summary did not fall back generically: %s", body)
	}
	for _, forbidden := range []string{"secret-error-key", errorProvider.URL, "provider failed"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("provider-error summary leaked %q: %s", forbidden, body)
		}
	}
	errCalls, _ := errorStats()
	if errCalls != 1 {
		t.Errorf("provider-error calls = %d, want 1", errCalls)
	}
	audit = latestSummaryAudit(t, pool)
	if audit.Source != "rules" || audit.ErrorCode != "live_provider_error" {
		t.Errorf("provider-error audit = %+v, want rules/live_provider_error", audit)
	}
	if after := summaryReadOnlySnapshot(t, pool); after != before {
		t.Errorf("provider-error explain changed read-only state:\nbefore=%s\nafter=%s", before, after)
	}
}

func repairInt64Ptr(v int64) *int64 {
	return &v
}

func countRepairJobsForContainer(t *testing.T, pool *pgxpool.Pool, containerID int64) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM repair_jobs WHERE container_id = $1`, containerID).Scan(&n); err != nil {
		t.Fatalf("count repair jobs for container %d: %v", containerID, err)
	}
	return n
}

func readResponseBody(t *testing.T, resp *http.Response) []byte {
	t.Helper()
	defer resp.Body.Close()
	buf := make([]byte, 0, 4096)
	tmp := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(tmp)
		if n > 0 {
			buf = append(buf, tmp[:n]...)
		}
		if err != nil {
			break
		}
	}
	return buf
}
