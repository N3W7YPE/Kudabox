-- +goose Up
-- Deduplicate conflict/late reviews by candidate identity across all statuses.
-- A changed payload hash remains a new candidate and may create a new review.

DROP INDEX IF EXISTS event_reviews_pending_candidate_key;

CREATE UNIQUE INDEX event_reviews_candidate_key
    ON event_reviews (container_id, source, external_id, (candidate_payload->>'payload_hash'));

-- +goose Down

DROP INDEX IF EXISTS event_reviews_candidate_key;
