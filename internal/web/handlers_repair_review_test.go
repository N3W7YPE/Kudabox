package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"kudabox/internal/containers"
	"kudabox/internal/domain"
)

func insertPendingRepairReviewFixture(t *testing.T, pool *pgxpool.Pool, containerID int64, eventType, externalID string) int64 {
	t.Helper()
	candidate := fmt.Sprintf(`{"event_type":%q,"payload_hash":%q,"pending_reason":"late_or_ambiguous_fact"}`,
		eventType, strings.Repeat("b", 64))
	var id int64
	if err := pool.QueryRow(context.Background(), `
		INSERT INTO event_reviews (container_id, candidate_payload, source, external_id, status)
		VALUES ($1, $2::jsonb, 'form', $3, 'pending')
		RETURNING id`, containerID, candidate, externalID).Scan(&id); err != nil {
		t.Fatalf("insert pending %s review for container %d: %v", eventType, containerID, err)
	}
	return id
}

func TestRepairPendingReviewsRejectOnlyAndRecovery(t *testing.T) {
	pool := startWebTestDB(t)
	env := newWebFixtureEnv(t, pool)
	baseURL := startContainerTestServer(t, pool)
	ctx := context.Background()

	// Future damaged fact makes an explicit current-time dispatch a late/T5 conflict.
	containerID, _ := createInventoryFixtureContainer(t, env, "CSQU3054383", "at_facility", &env.northID, "empty", "none", "", "damaged", time.Now().UTC().Add(48*time.Hour))
	eventsBeforeDispatch := countContainerEvents(t, pool, containerID)

	terminal := newBrowser()
	loginClient(t, terminal, baseURL, "terminal", testDemoPassword)
	terminalCSRF := sessionCSRFForUser(t, pool, "terminal")
	dispatcher := newBrowser()
	loginClient(t, dispatcher, baseURL, "dispatcher", testDemoPassword)
	dispatcherCSRF := sessionCSRFForUser(t, pool, "dispatcher")

	_, cardBody := getWithClient(t, terminal, baseURL+"/containers/CSQU3054383")
	version := parseOperationVersion(t, cardBody)
	token := hiddenInputValue(t, cardBody, "form_token")
	conflictDispatchAt := time.Now().In(operatorTimeLocation()).Format("2006-01-02T15:04")
	resp, dispatchBody := postFormRead(t, terminal, baseURL+"/containers/CSQU3054383/repair/dispatch", url.Values{
		"csrf_token":             {terminalCSRF},
		"contractor_facility_id": {strconv.FormatInt(env.contractorID, 10)},
		"dispatched_at":          {conflictDispatchAt},
		"operation_version":      {version},
		"form_token":             {token},
	})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("late dispatch status = %d, want 409; body=%s", resp.StatusCode, dispatchBody)
	}
	if !strings.Contains(strings.ToLower(dispatchBody), "сверк") {
		t.Fatalf("late dispatch 409 body missing review hint: %s", dispatchBody)
	}
	var reviewID int64
	var reviewEventType, reviewStatus string
	if err := pool.QueryRow(ctx, `
		SELECT id, COALESCE(candidate_payload->>'event_type', ''), status
		FROM event_reviews
		WHERE container_id = $1 AND status = 'pending'
		ORDER BY id DESC LIMIT 1`, containerID).Scan(&reviewID, &reviewEventType, &reviewStatus); err != nil {
		t.Fatalf("load late dispatch pending review: %v", err)
	}
	if reviewEventType != "REPAIR_DISPATCHED" || reviewStatus != "pending" {
		t.Fatalf("late dispatch review = type %q status %q, want REPAIR_DISPATCHED/pending", reviewEventType, reviewStatus)
	}
	if got := countRepairJobsForContainer(t, pool, containerID); got != 0 {
		t.Fatalf("repair jobs after conflict = %d, want 0", got)
	}
	if got := countContainerEvents(t, pool, containerID); got != eventsBeforeDispatch {
		t.Fatalf("events after conflict = %d, want %d", got, eventsBeforeDispatch)
	}
	var effectiveReason string
	if err := pool.QueryRow(ctx, `SELECT availability_reason FROM container_availability WHERE container_id = $1`, containerID).Scan(&effectiveReason); err != nil {
		t.Fatalf("read effective availability after conflict: %v", err)
	}
	if effectiveReason != "needs_review" {
		t.Fatalf("effective availability after conflict = %q, want needs_review", effectiveReason)
	}

	// Dispatcher card exposes repair pending review as reject-only with no accept form.
	resp, dispatcherCard := getWithClient(t, dispatcher, baseURL+"/containers/CSQU3054383")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dispatcher card status = %d, want 200", resp.StatusCode)
	}
	rejectAction := fmt.Sprintf(`action="/reviews/%d/reject"`, reviewID)
	acceptAction := fmt.Sprintf(`action="/reviews/%d/accept"`, reviewID)
	for _, want := range []string{
		`data-review-event-type="REPAIR_DISPATCHED"`,
		`data-review-reject-only="true"`,
		rejectAction,
		"только отклонить",
	} {
		if !strings.Contains(dispatcherCard, want) {
			t.Errorf("dispatcher card missing repair reject-only marker %q: %s", want, dispatcherCard)
		}
	}
	if strings.Contains(dispatcherCard, acceptAction) {
		t.Errorf("dispatcher card unexpectedly renders accept form for repair review")
	}

	// Accept for a repair candidate is forbidden and leaves review pending.
	resp, acceptBody := postFormRead(t, dispatcher, baseURL+fmt.Sprintf("/reviews/%d/accept", reviewID), url.Values{
		"csrf_token":         {dispatcherCSRF},
		"reason":             {"попытка принять запись ремонта"},
		"correction_payload": {`{"target_event_id":1}`},
	})
	if resp.StatusCode < 400 || resp.StatusCode >= 500 {
		t.Fatalf("repair review accept status = %d, want 4xx; body=%s", resp.StatusCode, acceptBody)
	}
	if err := pool.QueryRow(ctx, `SELECT status FROM event_reviews WHERE id = $1`, reviewID).Scan(&reviewStatus); err != nil {
		t.Fatalf("reload review after forbidden accept: %v", err)
	}
	if reviewStatus != "pending" {
		t.Fatalf("review status after forbidden accept = %q, want pending", reviewStatus)
	}

	// Dispatcher rejects the repair review via the card action with return_to.
	resp = postForm(t, dispatcher, baseURL+fmt.Sprintf("/reviews/%d/reject", reviewID), url.Values{
		"csrf_token": {dispatcherCSRF},
		"reason":     {"Отклоняю позднюю передачу в ремонт"},
		"return_to":  {"/containers/CSQU3054383"},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/containers/CSQU3054383" {
		t.Fatalf("repair review reject = %d Location=%q, want 303 card", resp.StatusCode, resp.Header.Get("Location"))
	}
	var rejectedBy *int64
	var rejectedAt *time.Time
	var acceptedEventID *int64
	if err := pool.QueryRow(ctx, `SELECT status, reviewed_by, reviewed_at, accepted_event_id FROM event_reviews WHERE id = $1`, reviewID).Scan(&reviewStatus, &rejectedBy, &rejectedAt, &acceptedEventID); err != nil {
		t.Fatalf("reload rejected review: %v", err)
	}
	if reviewStatus != "rejected" || rejectedBy == nil || rejectedAt == nil || acceptedEventID != nil {
		t.Fatalf("review after reject = status %q by %v at %v accepted %v", reviewStatus, rejectedBy, rejectedAt, acceptedEventID)
	}
	if got := countRepairJobsForContainer(t, pool, containerID); got != 0 {
		t.Fatalf("repair jobs after review reject = %d, want 0", got)
	}
	if got := countContainerEvents(t, pool, containerID); got != eventsBeforeDispatch {
		t.Fatalf("events after review reject = %d, want %d", got, eventsBeforeDispatch)
	}
	if err := pool.QueryRow(ctx, `SELECT availability_reason FROM container_availability WHERE container_id = $1`, containerID).Scan(&effectiveReason); err != nil {
		t.Fatalf("read effective availability after reject: %v", err)
	}
	if effectiveReason == "needs_review" {
		t.Fatalf("availability still needs_review after repair review reject")
	}
	var techCondition string
	if err := pool.QueryRow(ctx, `SELECT tech_condition FROM container_state WHERE container_id = $1`, containerID).Scan(&techCondition); err != nil {
		t.Fatalf("read tech condition after reject: %v", err)
	}
	if techCondition != "damaged" {
		t.Fatalf("tech condition after review reject = %q, want damaged", techCondition)
	}

	// Repeat reject is idempotent and has no side effects.
	resp = postForm(t, dispatcher, baseURL+fmt.Sprintf("/reviews/%d/reject", reviewID), url.Values{
		"csrf_token": {dispatcherCSRF},
		"reason":     {"Повторное отклонение"},
		"return_to":  {"/containers/CSQU3054383"},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("repeat repair review reject status = %d, want 303", resp.StatusCode)
	}
	var rejectedByIdentity *int64
	var rejectedAtRepeat *time.Time
	if err := pool.QueryRow(ctx, `SELECT reviewed_by, reviewed_at FROM event_reviews WHERE id = $1`, reviewID).Scan(&rejectedByIdentity, &rejectedAtRepeat); err != nil {
		t.Fatalf("reload review after repeat reject: %v", err)
	}
	if rejectedByIdentity == nil || rejectedBy == nil || *rejectedByIdentity != *rejectedBy || rejectedAtRepeat == nil || rejectedAt == nil || !rejectedAtRepeat.Equal(*rejectedAt) {
		t.Fatalf("repeat reject changed decision identity")
	}
	if got := countContainerEvents(t, pool, containerID); got != eventsBeforeDispatch {
		t.Fatalf("events after repeat reject = %d, want %d", got, eventsBeforeDispatch)
	}

	// Retry dispatch with a fresh form token and current operation version succeeds.
	_, retryCard := getWithClient(t, terminal, baseURL+"/containers/CSQU3054383")
	retryVersion := parseOperationVersion(t, retryCard)
	retryDispatchAt := time.Now().UTC().Add(72 * time.Hour).In(operatorTimeLocation()).Format("2006-01-02T15:04")
	resp = postForm(t, terminal, baseURL+"/containers/CSQU3054383/repair/dispatch", url.Values{
		"csrf_token":             {terminalCSRF},
		"contractor_facility_id": {strconv.FormatInt(env.contractorID, 10)},
		"dispatched_at":          {retryDispatchAt},
		"operation_version":      {retryVersion},
		"form_token":             {"repair-retry-after-reject-token"},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/containers/CSQU3054383" {
		t.Fatalf("dispatch retry after reject = %d Location=%q, want 303 card", resp.StatusCode, resp.Header.Get("Location"))
	}
	if got := countRepairJobsForContainer(t, pool, containerID); got != 1 {
		t.Fatalf("repair jobs after retry dispatch = %d, want 1", got)
	}
	if err := pool.QueryRow(ctx, `SELECT tech_condition FROM container_state WHERE container_id = $1`, containerID).Scan(&techCondition); err != nil {
		t.Fatalf("read tech condition after retry: %v", err)
	}
	if techCondition != "in_repair" {
		t.Fatalf("tech condition after retry dispatch = %q, want in_repair", techCondition)
	}

	// A pending REPAIR_COMPLETED review also renders reject-only on the card
	// and can be rejected without creating repair jobs or events.
	completedContainerID, _ := createInventoryFixtureContainer(t, env, "CSQU3050080", "at_facility", &env.northID, "empty", "none", "", "in_repair", time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	completedReviewID := insertPendingRepairReviewFixture(t, pool, completedContainerID, "REPAIR_COMPLETED", "pending-repair-completed-review")
	completedEvents := countContainerEvents(t, pool, completedContainerID)
	resp, completedCard := getWithClient(t, dispatcher, baseURL+"/containers/CSQU3050080")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dispatcher REPAIR_COMPLETED card status = %d, want 200", resp.StatusCode)
	}
	for _, want := range []string{
		`data-review-event-type="REPAIR_COMPLETED"`,
		`data-review-reject-only="true"`,
		fmt.Sprintf(`action="/reviews/%d/reject"`, completedReviewID),
		"только отклонить",
	} {
		if !strings.Contains(completedCard, want) {
			t.Errorf("REPAIR_COMPLETED card missing %q: %s", want, completedCard)
		}
	}
	if strings.Contains(completedCard, fmt.Sprintf(`action="/reviews/%d/accept"`, completedReviewID)) {
		t.Errorf("REPAIR_COMPLETED card unexpectedly renders accept form")
	}
	resp = postForm(t, dispatcher, baseURL+fmt.Sprintf("/reviews/%d/reject", completedReviewID), url.Values{
		"csrf_token": {dispatcherCSRF},
		"reason":     {"Отклоняю запись завершения ремонта"},
		"return_to":  {"/containers/CSQU3050080"},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("REPAIR_COMPLETED reject status = %d, want 303", resp.StatusCode)
	}
	if err := pool.QueryRow(ctx, `SELECT status FROM event_reviews WHERE id = $1`, completedReviewID).Scan(&reviewStatus); err != nil {
		t.Fatalf("reload REPAIR_COMPLETED review: %v", err)
	}
	if reviewStatus != "rejected" {
		t.Fatalf("REPAIR_COMPLETED review status = %q, want rejected", reviewStatus)
	}
	if got := countContainerEvents(t, pool, completedContainerID); got != completedEvents {
		t.Fatalf("events after REPAIR_COMPLETED reject = %d, want %d", got, completedEvents)
	}
	if got := countRepairJobsForContainer(t, pool, completedContainerID); got != 0 {
		t.Fatalf("repair jobs after REPAIR_COMPLETED reject = %d, want 0", got)
	}
}

func createDateOnlyInventoryFixtureContainer(t *testing.T, env *containerFixtureEnv, number string) int64 {
	t.Helper()
	containerID := createFixtureContainer(t, env.pool, number, "42G1")
	loc := time.FixedZone("Europe/Kaliningrad", 2*60*60)
	nowLocal := time.Now().In(loc)
	fact := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, time.UTC)
	appendFixtureEvent(t, env, containerID, env.dispatcherID, "inventory", "seed-date-only-"+number, "seed-date-only-"+number, domain.Event{
		Type:     domain.EventInventoryConfirmed,
		Planned:  domain.Actual,
		FactDate: fact,
		DateOnly: true,
		Reason:   "Сверка на дату",
		Payload: mustJSON(t, domain.InventoryConfirmedPayload{
			LocationMode:   "at_facility",
			FacilityID:     &env.northID,
			LastFacilityID: &env.northID,
			LoadStatus:     "empty",
			TripStatus:     "none",
			TechCondition:  "damaged",
		}),
	})
	return containerID
}

func TestRepairDispatchDateOnlyTodayExplicitConflictThenCurrentRetry(t *testing.T) {
	pool := startWebTestDB(t)
	env := newWebFixtureEnv(t, pool)
	baseURL := startContainerTestServer(t, pool)
	ctx := context.Background()

	containerID := createDateOnlyInventoryFixtureContainer(t, env, "CSQU3054383")
	terminal := newBrowser()
	loginClient(t, terminal, baseURL, "terminal", testDemoPassword)
	terminalCSRF := sessionCSRFForUser(t, pool, "terminal")
	dispatcher := newBrowser()
	loginClient(t, dispatcher, baseURL, "dispatcher", testDemoPassword)
	dispatcherCSRF := sessionCSRFForUser(t, pool, "dispatcher")

	loc := time.FixedZone("Europe/Kaliningrad", 2*60*60)
	nowLocal := time.Now().In(loc)
	explicitSameDay := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 12, 0, 0, 0, loc).Format("2006-01-02T15:04")

	_, cardBody := getWithClient(t, terminal, baseURL+"/containers/CSQU3054383")
	version := parseOperationVersion(t, cardBody)
	token := hiddenInputValue(t, cardBody, "form_token")
	resp, conflictBody := postFormRead(t, terminal, baseURL+"/containers/CSQU3054383/repair/dispatch", url.Values{
		"csrf_token":             {terminalCSRF},
		"contractor_facility_id": {strconv.FormatInt(env.contractorID, 10)},
		"dispatched_at":          {explicitSameDay},
		"operation_version":      {version},
		"form_token":             {token},
	})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("explicit same-day dispatch status = %d, want 409; body=%s", resp.StatusCode, conflictBody)
	}
	var reviewID int64
	var reviewType, reviewStatus string
	if err := pool.QueryRow(ctx, `
		SELECT id, COALESCE(candidate_payload->>'event_type', ''), status
		FROM event_reviews
		WHERE container_id = $1 AND status = 'pending'
		ORDER BY id DESC LIMIT 1`, containerID).Scan(&reviewID, &reviewType, &reviewStatus); err != nil {
		t.Fatalf("load explicit ambiguous pending review: %v", err)
	}
	if reviewType != "REPAIR_DISPATCHED" || reviewStatus != "pending" {
		t.Fatalf("explicit ambiguous review = type %q status %q, want REPAIR_DISPATCHED/pending", reviewType, reviewStatus)
	}
	if got := countRepairJobsForContainer(t, pool, containerID); got != 0 {
		t.Fatalf("repair jobs after explicit ambiguous dispatch = %d, want 0", got)
	}
	var effectiveReason string
	if err := pool.QueryRow(ctx, `SELECT availability_reason FROM container_availability WHERE container_id = $1`, containerID).Scan(&effectiveReason); err != nil {
		t.Fatalf("read effective availability after explicit ambiguous dispatch: %v", err)
	}
	if effectiveReason != "needs_review" {
		t.Fatalf("effective availability after explicit ambiguous dispatch = %q, want needs_review", effectiveReason)
	}

	// Explicit ambiguous dispatch stays reject-only on the card.
	_, dispatcherCard := getWithClient(t, dispatcher, baseURL+"/containers/CSQU3054383")
	for _, want := range []string{
		`data-review-event-type="REPAIR_DISPATCHED"`,
		`data-review-reject-only="true"`,
		fmt.Sprintf(`action="/reviews/%d/reject"`, reviewID),
	} {
		if !strings.Contains(dispatcherCard, want) {
			t.Errorf("explicit ambiguous dispatcher card missing %q", want)
		}
	}
	if strings.Contains(dispatcherCard, fmt.Sprintf(`action="/reviews/%d/accept"`, reviewID)) {
		t.Errorf("explicit ambiguous dispatcher card unexpectedly renders accept form")
	}
	resp = postForm(t, dispatcher, baseURL+fmt.Sprintf("/reviews/%d/reject", reviewID), url.Values{
		"csrf_token": {dispatcherCSRF},
		"reason":     {"Отклоняю явную дату в тот же день"},
		"return_to":  {"/containers/CSQU3054383"},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("explicit ambiguous review reject status = %d, want 303", resp.StatusCode)
	}
	if err := pool.QueryRow(ctx, `SELECT status FROM event_reviews WHERE id = $1`, reviewID).Scan(&reviewStatus); err != nil {
		t.Fatalf("reload rejected explicit ambiguous review: %v", err)
	}
	if reviewStatus != "rejected" {
		t.Fatalf("explicit ambiguous review status = %q, want rejected", reviewStatus)
	}
	if err := pool.QueryRow(ctx, `SELECT availability_reason FROM container_availability WHERE container_id = $1`, containerID).Scan(&effectiveReason); err != nil {
		t.Fatalf("read effective availability after reject: %v", err)
	}
	if effectiveReason == "needs_review" {
		t.Fatalf("availability still needs_review after rejecting explicit ambiguous dispatch")
	}

	// Blank/server-current dispatch on the same date-only damaged container
	// succeeds as a current command without another pending review.
	_, retryCard := getWithClient(t, terminal, baseURL+"/containers/CSQU3054383")
	retryVersion := parseOperationVersion(t, retryCard)
	resp, retryBody := postFormRead(t, terminal, baseURL+"/containers/CSQU3054383/repair/dispatch", url.Values{
		"csrf_token":             {terminalCSRF},
		"contractor_facility_id": {strconv.FormatInt(env.contractorID, 10)},
		"operation_version":      {retryVersion},
		"form_token":             {"date-only-current-retry-token"},
	})
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/containers/CSQU3054383" {
		t.Fatalf("blank current dispatch retry on date-only damaged = %d Location=%q; body=%s", resp.StatusCode, resp.Header.Get("Location"), retryBody)
	}
	if got := countRepairJobsForContainer(t, pool, containerID); got != 1 {
		t.Fatalf("repair jobs after blank current retry = %d, want 1", got)
	}
	var techCondition string
	if err := pool.QueryRow(ctx, `SELECT tech_condition FROM container_state WHERE container_id = $1`, containerID).Scan(&techCondition); err != nil {
		t.Fatalf("read tech condition after blank current retry: %v", err)
	}
	if techCondition != "in_repair" {
		t.Fatalf("tech condition after blank current retry = %q, want in_repair", techCondition)
	}
	var pendingCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM event_reviews WHERE container_id = $1 AND status = 'pending'`, containerID).Scan(&pendingCount); err != nil {
		t.Fatalf("count pending reviews after blank current retry: %v", err)
	}
	if pendingCount != 0 {
		t.Fatalf("pending reviews after blank current retry = %d, want 0", pendingCount)
	}
	var dispatchEvents int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM container_events WHERE container_id = $1 AND event_type = 'REPAIR_DISPATCHED'`, containerID).Scan(&dispatchEvents); err != nil {
		t.Fatalf("count REPAIR_DISPATCHED events after retry: %v", err)
	}
	if dispatchEvents != 1 {
		t.Fatalf("REPAIR_DISPATCHED events after retry = %d, want 1", dispatchEvents)
	}
}

func TestRepairCompletionConflictMessageAndState(t *testing.T) {
	pool := startWebTestDB(t)
	env := newWebFixtureEnv(t, pool)
	baseURL := startContainerTestServer(t, pool)
	ctx := context.Background()

	containerID, _ := createInventoryFixtureContainer(t, env, "CSQU3054383", "at_facility", &env.northID, "empty", "none", "", "damaged", time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	terminal := newBrowser()
	loginClient(t, terminal, baseURL, "terminal", testDemoPassword)
	terminalCSRF := sessionCSRFForUser(t, pool, "terminal")

	_, cardBody := getWithClient(t, terminal, baseURL+"/containers/CSQU3054383")
	version := parseOperationVersion(t, cardBody)
	token := hiddenInputValue(t, cardBody, "form_token")
	resp := postForm(t, terminal, baseURL+"/containers/CSQU3054383/repair/dispatch", url.Values{
		"csrf_token":             {terminalCSRF},
		"contractor_facility_id": {strconv.FormatInt(env.contractorID, 10)},
		"dispatched_at":          {"2026-12-11T09:00"},
		"operation_version":      {version},
		"form_token":             {token},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("setup dispatch status = %d, want 303", resp.StatusCode)
	}
	var jobID, dispatchEventID int64
	if err := pool.QueryRow(ctx, `SELECT id FROM repair_jobs WHERE container_id = $1 AND completed_at IS NULL`, containerID).Scan(&jobID); err != nil {
		t.Fatalf("load job for completion conflict: %v", err)
	}
	if err := pool.QueryRow(ctx, `
		SELECT id FROM container_events
		WHERE container_id = $1 AND event_type = 'REPAIR_DISPATCHED'
		ORDER BY id DESC LIMIT 1`, containerID).Scan(&dispatchEventID); err != nil {
		t.Fatalf("load dispatch event for correction fixture: %v", err)
	}

	// Append two confirmed later corrections so the active repair's tech
	// provenance is newer than the attempted completion time; this yields a
	// realistic conservative late fact conflict on REPAIR_COMPLETED.
	appendCorrection := func(fact time.Time, techCondition, externalID string) {
		t.Helper()
		payload, err := json.Marshal(domain.CorrectionPayload{
			TargetEventID:  dispatchEventID,
			LocationMode:   "at_facility",
			FacilityID:     &env.northID,
			LastFacilityID: &env.northID,
			LoadStatus:     "empty",
			TripStatus:     "none",
			TripNumber:     "",
			TechCondition:  techCondition,
		})
		if err != nil {
			t.Fatalf("marshal correction fixture payload: %v", err)
		}
		err = env.gateway.WithCommand(ctx, containerID, containers.Actor{ID: env.dispatcherID, Role: RoleDispatcher}, func(tx *containers.Tx, locked containers.Container) error {
			_, _, appendErr := env.store.AppendEvent(ctx, tx, locked.ID, env.dispatcherID, "form", externalID, externalID, domain.Event{
				Type:     domain.EventCorrection,
				Planned:  domain.Actual,
				FactDate: fact,
				Reason:   "Подтверждённая корректировка перед завершением ремонта",
				Payload:  payload,
			})
			return appendErr
		})
		if err != nil {
			t.Fatalf("append correction fixture %s: %v", externalID, err)
		}
	}
	appendCorrection(time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC), "damaged", "fixture-repair-completion-correction-1")
	appendCorrection(time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC), "in_repair", "fixture-repair-completion-correction-2")

	var techCondition string
	if err := pool.QueryRow(ctx, `SELECT tech_condition FROM container_state WHERE container_id = $1`, containerID).Scan(&techCondition); err != nil {
		t.Fatalf("read tech condition before completion conflict: %v", err)
	}
	if techCondition != "in_repair" {
		t.Fatalf("tech condition before completion conflict = %q, want in_repair", techCondition)
	}
	eventsBeforeConflict := countContainerEvents(t, pool, containerID)

	_, completionCard := getWithClient(t, terminal, baseURL+"/containers/CSQU3054383")
	completionVersion := parseOperationVersion(t, completionCard)
	resp, conflictBody := postFormRead(t, terminal, baseURL+"/repair/"+strconv.FormatInt(jobID, 10)+"/complete", url.Values{
		"csrf_token":          {terminalCSRF},
		"operation_version":   {completionVersion},
		"form_token":          {"completion-late-conflict-token"},
		"result_condition":    {"ok"},
		"completed_at":        {"2026-12-11T12:00"},
		"cost_minor":          {"600000"},
		"payer":               {"ООО Компания"},
		"company_share_minor": {""},
	})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("late completion status = %d, want 409; body=%s", resp.StatusCode, conflictBody)
	}
	for _, want := range []string{
		"Завершение ремонта передано на сверку",
		"не завершена",
		"до решения по сверке",
	} {
		if !strings.Contains(conflictBody, want) {
			t.Errorf("completion conflict body missing %q: %s", want, conflictBody)
		}
	}
	if strings.Contains(conflictBody, "активная заявка в ремонт не создана") {
		t.Errorf("completion conflict body used misleading dispatch message: %s", conflictBody)
	}

	var pendingType, pendingStatus string
	if err := pool.QueryRow(ctx, `
		SELECT COALESCE(candidate_payload->>'event_type', ''), status
		FROM event_reviews
		WHERE container_id = $1 AND status = 'pending'
		ORDER BY id DESC LIMIT 1`, containerID).Scan(&pendingType, &pendingStatus); err != nil {
		t.Fatalf("load completion conflict pending review: %v", err)
	}
	if pendingType != "REPAIR_COMPLETED" || pendingStatus != "pending" {
		t.Fatalf("completion conflict review = type %q status %q, want REPAIR_COMPLETED/pending", pendingType, pendingStatus)
	}
	var completedAt *time.Time
	if err := pool.QueryRow(ctx, `SELECT completed_at FROM repair_jobs WHERE id = $1`, jobID).Scan(&completedAt); err != nil {
		t.Fatalf("load job after completion conflict: %v", err)
	}
	if completedAt != nil {
		t.Fatalf("job completed_at after completion conflict = %v, want NULL (changes rolled back)", completedAt)
	}
	if err := pool.QueryRow(ctx, `SELECT tech_condition FROM container_state WHERE container_id = $1`, containerID).Scan(&techCondition); err != nil {
		t.Fatalf("read tech condition after completion conflict: %v", err)
	}
	if techCondition != "in_repair" {
		t.Fatalf("tech condition after completion conflict = %q, want in_repair", techCondition)
	}
	if got := countContainerEvents(t, pool, containerID); got != eventsBeforeConflict {
		t.Fatalf("events after completion conflict = %d, want %d", got, eventsBeforeConflict)
	}
	var effectiveReason string
	if err := pool.QueryRow(ctx, `SELECT availability_reason FROM container_availability WHERE container_id = $1`, containerID).Scan(&effectiveReason); err != nil {
		t.Fatalf("read effective availability after completion conflict: %v", err)
	}
	if effectiveReason != "needs_review" {
		t.Fatalf("effective availability after completion conflict = %q, want needs_review", effectiveReason)
	}
}

func TestRepairMoneyInputsRublesLegacyAndOptionalShare(t *testing.T) {
	pool := startWebTestDB(t)
	env := newWebFixtureEnv(t, pool)
	baseURL := startContainerTestServer(t, pool)
	ctx := context.Background()
	contact := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	createInventoryFixtureContainer(t, env, "CSQU3054383", "at_facility", &env.northID, "empty", "none", "", "damaged", contact)
	createInventoryFixtureContainer(t, env, "CSQU3050080", "at_facility", &env.northID, "empty", "none", "", "damaged", contact)
	createInventoryFixtureContainer(t, env, "TGHU1234567", "at_facility", &env.northID, "empty", "none", "", "damaged", contact)

	terminal := newBrowser()
	loginClient(t, terminal, baseURL, "terminal", testDemoPassword)
	accountant := newBrowser()
	loginClient(t, accountant, baseURL, "accountant", testDemoPassword)
	terminalCSRF := sessionCSRFForUser(t, pool, "terminal")
	accountantCSRF := sessionCSRFForUser(t, pool, "accountant")

	dispatchJob := func(number string) int64 {
		t.Helper()
		_, card := getWithClient(t, terminal, baseURL+"/containers/"+number)
		version := parseOperationVersion(t, card)
		formToken := hiddenInputValue(t, card, "form_token")
		resp := postForm(t, terminal, baseURL+"/containers/"+number+"/repair/dispatch", url.Values{
			"csrf_token":             {terminalCSRF},
			"contractor_facility_id": {strconv.FormatInt(env.contractorID, 10)},
			"dispatched_at":          {"2026-12-11T09:00"},
			"operation_version":      {version},
			"form_token":             {formToken},
		})
		resp.Body.Close()
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("dispatch %s status = %d, want 303", number, resp.StatusCode)
		}
		var jobID int64
		if err := pool.QueryRow(ctx, `SELECT id FROM repair_jobs WHERE container_id = $1 AND completed_at IS NULL`, createContainerLookupID(t, pool, number)).Scan(&jobID); err != nil {
			t.Fatalf("load active repair job for %s: %v", number, err)
		}
		return jobID
	}
	completeForm := func(number string, jobID int64, fields url.Values) (*http.Response, string) {
		t.Helper()
		_, card := getWithClient(t, terminal, baseURL+"/containers/"+number)
		fields.Set("csrf_token", terminalCSRF)
		fields.Set("operation_version", parseOperationVersion(t, card))
		fields.Set("form_token", hiddenInputValue(t, card, "form_token"))
		return postFormRead(t, terminal, baseURL+"/repair/"+strconv.FormatInt(jobID, 10)+"/complete", fields)
	}

	// A: invalid visible cost wins over valid legacy and preserves raw visible strings.
	jobA := dispatchJob("CSQU3054383")
	resp, errorBody := completeForm("CSQU3054383", jobA, url.Values{
		"result_condition":    {"ok"},
		"completed_at":        {"2026-12-11T12:00"},
		"cost_rub":            {"abc"},
		"cost_minor":          {"600000"},
		"payer":               {"ООО Компания"},
		"company_share_rub":   {"1 000,50"},
		"company_share_minor": {"999999"},
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid ruble completion status = %d, want 400; body=%s", resp.StatusCode, errorBody)
	}
	for _, want := range []string{
		`value="abc"`,
		`value="1 000,50"`,
		`name="cost_minor" value=""`,
		`name="company_share_minor" value=""`,
		"в рублях",
	} {
		if !strings.Contains(errorBody, want) {
			t.Errorf("invalid completion error body missing %q: %s", want, errorBody)
		}
	}
	for _, forbidden := range []string{`value="600000"`, `value="999999"`} {
		if strings.Contains(errorBody, forbidden) {
			t.Errorf("invalid completion error body leaked legacy value %q: %s", forbidden, errorBody)
		}
	}
	var completedAt *time.Time
	if err := pool.QueryRow(ctx, `SELECT completed_at FROM repair_jobs WHERE id = $1`, jobA).Scan(&completedAt); err != nil {
		t.Fatalf("load job after invalid completion: %v", err)
	}
	if completedAt != nil {
		t.Fatalf("invalid completion set completed_at = %v, want NULL", completedAt)
	}

	// A: visible rub cost with empty visible optional share ignores legacy share -> NULL pending.
	resp, completeBody := completeForm("CSQU3054383", jobA, url.Values{
		"result_condition":    {"ok"},
		"completed_at":        {"2026-12-11T12:00"},
		"cost_rub":            {"6 000,00"},
		"company_share_rub":   {""},
		"company_share_minor": {"480000"},
		"payer":               {"ООО Компания"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("valid ruble completion status = %d, want 303; body=%s", resp.StatusCode, completeBody)
	}
	var (
		costMinor     *int64
		shareMinor    *int64
		confirmedAt   *time.Time
		confirmedBy   *int64
		completedTime *time.Time
	)
	if err := pool.QueryRow(ctx, `
		SELECT completed_at, cost_minor, company_share_minor, share_confirmed_by, share_confirmed_at
		FROM repair_jobs WHERE id = $1`, jobA).Scan(&completedTime, &costMinor, &shareMinor, &confirmedBy, &confirmedAt); err != nil {
		t.Fatalf("load completed job A: %v", err)
	}
	if completedTime == nil || costMinor == nil || *costMinor != 600000 {
		t.Fatalf("completed job A = completed_at %v cost %v, want completed and 600000", completedTime, costMinor)
	}
	if shareMinor != nil || confirmedAt != nil || confirmedBy != nil {
		t.Fatalf("cleared optional share became %v confirmed by %v at %v, want NULL pending", shareMinor, confirmedBy, confirmedAt)
	}

	// A: accountant sees visible ruble share input with empty hidden legacy.
	_, accountantCard := getWithClient(t, accountant, baseURL+"/containers/CSQU3054383")
	for _, want := range []string{
		`action="/repair/` + strconv.FormatInt(jobA, 10) + `/confirm-share"`,
		`name="company_share_rub" type="text" inputmode="decimal"`,
		`name="company_share_minor" value=""`,
		"Доля компании, ₽",
	} {
		if !strings.Contains(accountantCard, want) {
			t.Errorf("accountant card missing %q", want)
		}
	}

	// A: confirm-share required rejects empty visible even with legacy value.
	confirmEmpty := url.Values{
		"csrf_token":          {accountantCSRF},
		"operation_version":   {parseOperationVersion(t, accountantCard)},
		"form_token":          {hiddenInputValue(t, accountantCard, "form_token")},
		"payer":               {"ООО Компания"},
		"company_share_rub":   {""},
		"company_share_minor": {"480000"},
	}
	resp, confirmErrorBody := postFormRead(t, accountant, baseURL+"/repair/"+strconv.FormatInt(jobA, 10)+"/confirm-share", confirmEmpty)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("empty required confirm-share status = %d, want 400; body=%s", resp.StatusCode, confirmErrorBody)
	}
	for _, want := range []string{`name="company_share_minor" value=""`, "в рублях"} {
		if !strings.Contains(confirmErrorBody, want) {
			t.Errorf("empty confirm-share error body missing %q: %s", want, confirmErrorBody)
		}
	}
	if strings.Contains(confirmErrorBody, `value="480000"`) {
		t.Errorf("empty confirm-share error body leaked legacy value: %s", confirmErrorBody)
	}
	if err := pool.QueryRow(ctx, `SELECT company_share_minor, share_confirmed_at FROM repair_jobs WHERE id = $1`, jobA).Scan(&shareMinor, &confirmedAt); err != nil {
		t.Fatalf("reload job A after rejected confirm: %v", err)
	}
	if shareMinor != nil || confirmedAt != nil {
		t.Fatalf("rejected confirm changed share to %v confirmed_at %v", shareMinor, confirmedAt)
	}

	// A: accountant confirms rubles (4 800 -> 480000); card shows grouped amount.
	_, accountantCard = getWithClient(t, accountant, baseURL+"/containers/CSQU3054383")
	resp = postForm(t, accountant, baseURL+"/repair/"+strconv.FormatInt(jobA, 10)+"/confirm-share", url.Values{
		"csrf_token":        {accountantCSRF},
		"operation_version": {parseOperationVersion(t, accountantCard)},
		"form_token":        {hiddenInputValue(t, accountantCard, "form_token")},
		"payer":             {"ООО Компания"},
		"company_share_rub": {"4 800"},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/containers/CSQU3054383" {
		t.Fatalf("valid ruble confirm-share = %d Location=%q, want 303 /containers/CSQU3054383", resp.StatusCode, resp.Header.Get("Location"))
	}
	if err := pool.QueryRow(ctx, `SELECT company_share_minor, share_confirmed_by, share_confirmed_at FROM repair_jobs WHERE id = $1`, jobA).Scan(&shareMinor, &confirmedBy, &confirmedAt); err != nil {
		t.Fatalf("reload job A after confirm: %v", err)
	}
	if shareMinor == nil || *shareMinor != 480000 || confirmedBy == nil || confirmedAt == nil {
		t.Fatalf("confirmed job A share = %v by %v at %v, want 480000 confirmed", shareMinor, confirmedBy, confirmedAt)
	}
	_, accountantCard = getWithClient(t, accountant, baseURL+"/containers/CSQU3054383")
	if !strings.Contains(accountantCard, "4 800,00 ₽") {
		t.Errorf("accountant card after confirm missing grouped 4 800,00 ₽")
	}

	// B: decimal rub cost and explicit 0 proposal -> proposed share pointer 0, pending confirmation.
	jobB := dispatchJob("CSQU3050080")
	resp, completeBody = completeForm("CSQU3050080", jobB, url.Values{
		"result_condition":  {"ok"},
		"completed_at":      {"2026-12-11T12:00"},
		"cost_rub":          {"1 000,50"},
		"company_share_rub": {"0"},
		"payer":             {"ООО Компания"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("valid zero-share ruble completion status = %d, want 303; body=%s", resp.StatusCode, completeBody)
	}
	if err := pool.QueryRow(ctx, `SELECT cost_minor, company_share_minor, share_confirmed_at FROM repair_jobs WHERE id = $1`, jobB).Scan(&costMinor, &shareMinor, &confirmedAt); err != nil {
		t.Fatalf("load completed job B: %v", err)
	}
	if costMinor == nil || *costMinor != 100050 {
		t.Fatalf("job B cost_minor = %v, want pointer 100050", costMinor)
	}
	if shareMinor == nil || *shareMinor != 0 || confirmedAt != nil {
		t.Fatalf("job B proposed share = %v confirmed_at %v, want pointer 0 pending", shareMinor, confirmedAt)
	}

	// B: fresh confirm form prefills visible rubles from proposed share 0, hidden legacy empty.
	_, accountantCardB := getWithClient(t, accountant, baseURL+"/containers/CSQU3050080")
	if !strings.Contains(accountantCardB, `value="0,00"`) {
		t.Errorf("accountant card B confirm-share missing visible proposed prefill value=0,00")
	}
	if !strings.Contains(accountantCardB, `name="company_share_minor" value=""`) {
		t.Errorf("accountant card B confirm-share hidden legacy not empty")
	}
	if !strings.Contains(accountantCardB, "1 000,50 ₽") {
		t.Errorf("accountant card B missing grouped repair cost 1 000,50 ₽")
	}
	resp = postForm(t, accountant, baseURL+"/repair/"+strconv.FormatInt(jobB, 10)+"/confirm-share", url.Values{
		"csrf_token":        {accountantCSRF},
		"operation_version": {parseOperationVersion(t, accountantCardB)},
		"form_token":        {hiddenInputValue(t, accountantCardB, "form_token")},
		"payer":             {"ООО Компания"},
		"company_share_rub": {"0"},
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("valid zero confirm-share status = %d, want 303", resp.StatusCode)
	}
	if err := pool.QueryRow(ctx, `SELECT company_share_minor, share_confirmed_by, share_confirmed_at FROM repair_jobs WHERE id = $1`, jobB).Scan(&shareMinor, &confirmedBy, &confirmedAt); err != nil {
		t.Fatalf("reload job B after zero confirm: %v", err)
	}
	if shareMinor == nil || *shareMinor != 0 || confirmedBy == nil || confirmedAt == nil {
		t.Fatalf("job B confirmed share = %v by %v at %v, want 0 confirmed", shareMinor, confirmedBy, confirmedAt)
	}

	// C: rub share above cost rejected and raw strings preserved; legacy cost_minor/share_minor still works.
	jobC := dispatchJob("TGHU1234567")
	resp, aboveCostBody := completeForm("TGHU1234567", jobC, url.Values{
		"result_condition":  {"ok"},
		"completed_at":      {"2026-12-11T12:00"},
		"cost_rub":          {"1000"},
		"company_share_rub": {"1000,01"},
		"payer":             {"ООО Компания"},
	})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("rub share above cost status = %d, want 400; body=%s", resp.StatusCode, aboveCostBody)
	}
	for _, want := range []string{`value="1000"`, `value="1000,01"`, `name="cost_minor" value=""`, `name="company_share_minor" value=""`} {
		if !strings.Contains(aboveCostBody, want) {
			t.Errorf("above-cost error body missing %q: %s", want, aboveCostBody)
		}
	}
	var jobCCompleted *time.Time
	if err := pool.QueryRow(ctx, `SELECT completed_at FROM repair_jobs WHERE id = $1`, jobC).Scan(&jobCCompleted); err != nil {
		t.Fatalf("reload job C after above-cost: %v", err)
	}
	if jobCCompleted != nil {
		t.Fatalf("above-cost completion changed completed_at to %v, want NULL", jobCCompleted)
	}

	resp, legacyCompleteBody := completeForm("TGHU1234567", jobC, url.Values{
		"result_condition":    {"ok"},
		"completed_at":        {"2026-12-11T12:00"},
		"cost_minor":          {"600000"},
		"company_share_minor": {"480000"},
		"payer":               {"ООО Компания"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("legacy completion status = %d, want 303; body=%s", resp.StatusCode, legacyCompleteBody)
	}
	if err := pool.QueryRow(ctx, `SELECT cost_minor, company_share_minor, share_confirmed_at FROM repair_jobs WHERE id = $1`, jobC).Scan(&costMinor, &shareMinor, &confirmedAt); err != nil {
		t.Fatalf("load legacy completed job C: %v", err)
	}
	if costMinor == nil || *costMinor != 600000 || shareMinor == nil || *shareMinor != 480000 || confirmedAt != nil {
		t.Fatalf("legacy job C = cost %v share %v confirmed_at %v, want 600000/480000 pending", costMinor, shareMinor, confirmedAt)
	}
	_, accountantCardC := getWithClient(t, accountant, baseURL+"/containers/TGHU1234567")
	if !strings.Contains(accountantCardC, `value="4 800,00"`) {
		t.Errorf("accountant card C confirm-share missing visible proposed prefill value=4 800,00")
	}
	if !strings.Contains(accountantCardC, `name="company_share_minor" value=""`) {
		t.Errorf("accountant card C confirm-share hidden legacy not empty")
	}
	if !strings.Contains(accountantCardC, "6 000,00 ₽") {
		t.Errorf("accountant card C missing grouped repair cost 6 000,00 ₽")
	}
}

func createContainerLookupID(t *testing.T, pool *pgxpool.Pool, number string) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `SELECT id FROM containers WHERE container_number = $1`, number).Scan(&id); err != nil {
		t.Fatalf("lookup container %s id: %v", number, err)
	}
	return id
}
