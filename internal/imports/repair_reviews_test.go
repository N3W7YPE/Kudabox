package imports

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestEventsRepairReviewCandidatesAreRejectOnly(t *testing.T) {
	env := newEventsTestEnv(t)
	ctx := context.Background()

	cases := []struct {
		name      string
		eventType string
		number    string
	}{
		{name: "REPAIR_DISPATCHED", eventType: "REPAIR_DISPATCHED", number: "CSQU3054383"},
		{name: "REPAIR_COMPLETED", eventType: "REPAIR_COMPLETED", number: "CSQU3050080"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			containerID := env.createContainer(tc.number)
			candidateBytes, err := json.Marshal(map[string]any{
				"event_type":        tc.eventType,
				"payload_hash":      strings.Repeat("a", 64),
				"pending_reason":    "late_or_ambiguous_fact",
				"existing_event_id": 0,
			})
			if err != nil {
				t.Fatalf("marshal candidate payload: %v", err)
			}
			var reviewID int64
			if err := env.pool.QueryRow(ctx, `
				INSERT INTO event_reviews (container_id, candidate_payload, source, external_id, status)
				VALUES ($1, $2::jsonb, 'form', $3, 'pending')
				RETURNING id`, containerID, string(candidateBytes), "repair-review-"+tc.eventType).Scan(&reviewID); err != nil {
				t.Fatalf("insert %s pending review: %v", tc.eventType, err)
			}
			correction := json.RawMessage(`{"target_event_id":1,"location_mode":"at_facility","facility_id":1,"last_facility_id":1,"load_status":"empty","trip_status":"none","trip_number":""}`)
			if err := env.events.AcceptReview(ctx, reviewID, env.dispatcherID, "dispatcher", "try accept repair review", correction); !errors.Is(err, ErrForbidden) {
				t.Fatalf("AcceptReview(%s) error = %v, want ErrForbidden", tc.eventType, err)
			}
			if n := env.countRows(`SELECT count(*) FROM event_reviews WHERE id = $1 AND status = 'pending' AND reviewed_by IS NULL AND accepted_event_id IS NULL`, reviewID); n != 1 {
				t.Fatalf("%s review changed after forbidden accept", tc.eventType)
			}
			if n := env.countRows(`SELECT count(*) FROM container_events WHERE container_id = $1`, containerID); n != 0 {
				t.Fatalf("%s events after forbidden accept = %d, want 0", tc.eventType, n)
			}
			if n := env.countRows(`SELECT count(*) FROM repair_jobs WHERE container_id = $1`, containerID); n != 0 {
				t.Fatalf("%s repair jobs after forbidden accept = %d, want 0", tc.eventType, n)
			}

			if err := env.events.RejectReview(ctx, reviewID, env.dispatcherID, "dispatcher", "reject repair review"); err != nil {
				t.Fatalf("RejectReview(%s) error = %v", tc.eventType, err)
			}
			var status string
			var reviewedBy, acceptedEventID *int64
			if err := env.pool.QueryRow(ctx, `SELECT status, reviewed_by, accepted_event_id FROM event_reviews WHERE id = $1`, reviewID).Scan(&status, &reviewedBy, &acceptedEventID); err != nil {
				t.Fatalf("load rejected %s review: %v", tc.eventType, err)
			}
			if status != "rejected" || reviewedBy == nil || *reviewedBy != env.dispatcherID || acceptedEventID != nil {
				t.Fatalf("%s review after reject = status %q by %v accepted %v", tc.eventType, status, reviewedBy, acceptedEventID)
			}
			if n := env.countRows(`SELECT count(*) FROM container_events WHERE container_id = $1`, containerID); n != 0 {
				t.Fatalf("%s events after reject = %d, want 0", tc.eventType, n)
			}
			if n := env.countRows(`SELECT count(*) FROM repair_jobs WHERE container_id = $1`, containerID); n != 0 {
				t.Fatalf("%s repair jobs after reject = %d, want 0", tc.eventType, n)
			}

			// Repeat reject is idempotent and has no side effects.
			if err := env.events.RejectReview(ctx, reviewID, env.dispatcherID, "dispatcher", "repeat reject"); err != nil {
				t.Fatalf("repeat RejectReview(%s) error = %v", tc.eventType, err)
			}
			if n := env.countRows(`SELECT count(*) FROM event_reviews WHERE id = $1 AND status = 'rejected'`, reviewID); n != 1 {
				t.Fatalf("repeat reject changed %s review", tc.eventType)
			}
			if n := env.countRows(`SELECT count(*) FROM container_events WHERE container_id = $1`, containerID); n != 0 {
				t.Fatalf("%s events after repeat reject = %d, want 0", tc.eventType, n)
			}
		})
	}
}
