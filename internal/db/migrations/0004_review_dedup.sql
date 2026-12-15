-- +goose Up
-- Deduplicate pending conflict/late reviews by candidate identity.

CREATE UNIQUE INDEX event_reviews_pending_candidate_key
    ON event_reviews (container_id, source, external_id, (candidate_payload->>'payload_hash'))
    WHERE status = 'pending';

-- +goose Down

DROP INDEX IF EXISTS event_reviews_pending_candidate_key;
