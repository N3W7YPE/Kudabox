package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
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

	// Future damaged fact makes a normal current-time dispatch a late/T5 conflict.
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
	resp, dispatchBody := postFormRead(t, terminal, baseURL+"/containers/CSQU3054383/repair/dispatch", url.Values{
		"csrf_token":             {terminalCSRF},
		"contractor_facility_id": {strconv.FormatInt(env.contractorID, 10)},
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
