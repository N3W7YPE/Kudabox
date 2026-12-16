-- Static PostgreSQL queries used by internal/containers. sqlc is configured in
-- sqlc.yaml; when sqlc is unavailable the Go store uses identical SQL directly.

-- name: LockContainer :one
SELECT id, container_number, size_type_code, owner_code
FROM containers
WHERE id = $1
FOR UPDATE;

-- name: ContainerExists :one
SELECT EXISTS (
    SELECT 1 FROM containers WHERE id = $1
) AS exists;

-- name: NextAppendSequence :one
SELECT COALESCE(MAX(append_seq), 0) + 1 AS next_seq
FROM container_events
WHERE container_id = $1;

-- name: InsertEventOnConflictDoNothing :one
INSERT INTO container_events (
    container_id, append_seq, event_type, planned_or_actual, fact_date,
    date_only, recorded_at, author_id, source, source_ref, external_id,
    reason, payload, payload_hash
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13::jsonb, $14
)
ON CONFLICT (source, external_id) WHERE external_id <> '' DO NOTHING
RETURNING id;

-- name: FindEventBySourceExternal :one
SELECT id, container_id, payload_hash
FROM container_events
WHERE source = $1 AND external_id = $2;

-- name: InsertPendingEventReview :one
INSERT INTO event_reviews (
    container_id, candidate_payload, source, external_id, status
) VALUES ($1, $2::jsonb, $3, $4, 'pending')
ON CONFLICT DO NOTHING
RETURNING id;

-- name: FindEventReviewByCandidate :one
SELECT id, status,
       COALESCE((candidate_payload->>'existing_event_id')::bigint, 0) AS existing_event_id,
       COALESCE(candidate_payload->>'pending_reason', '') AS pending_reason
FROM event_reviews
WHERE container_id = $1
  AND source = $2
  AND external_id = $3
  AND candidate_payload->>'payload_hash' = $4
ORDER BY id
LIMIT 1;

-- T9/T12 should join container_availability for list and summary queries;
-- container_state.availability_reason is the base value used by rebuild.
-- name: GetContainerAvailability :one
SELECT availability_reason
FROM container_availability
WHERE container_id = $1;

-- name: GetConfirmingEventFact :one
SELECT fact_date, date_only
FROM container_events
WHERE id = $1;

-- name: ActiveLeaseFlag :one
SELECT EXISTS (
    SELECT 1 FROM leases
    WHERE container_id = $1 AND status = 'active'
) AS has_active_lease;

-- name: ActiveContainerFlags :one
SELECT
    EXISTS (
        SELECT 1 FROM leases
        WHERE container_id = $1 AND status = 'active'
    ) AS has_active_lease,
    EXISTS (
        SELECT 1 FROM repair_jobs
        WHERE container_id = $1
          AND completed_at IS NULL
          AND id <> $2
    ) AS has_active_repair;

-- name: GetContainerProjection :one
SELECT
    location_mode, facility_id, last_facility_id, location_event_id, location_at,
    load_status, load_event_id, load_at,
    trip_status, trip_number, trip_event_id, trip_at,
    tech_condition, tech_event_id, tech_at,
    availability_reason, version
FROM container_state
WHERE container_id = $1;

-- name: UpsertContainerState :exec
INSERT INTO container_state (
    container_id, location_mode, facility_id, last_facility_id,
    location_event_id, location_at,
    load_status, load_event_id, load_at,
    trip_status, trip_number, trip_event_id, trip_at,
    tech_condition, tech_event_id, tech_at,
    availability_reason, version, updated_at
) VALUES (
    $1, $2, $3, $4,
    $5, $6,
    $7, $8, $9,
    $10, $11, $12, $13,
    $14, $15, $16,
    $17, $18, now()
)
ON CONFLICT (container_id) DO UPDATE SET
    location_mode = EXCLUDED.location_mode,
    facility_id = EXCLUDED.facility_id,
    last_facility_id = EXCLUDED.last_facility_id,
    location_event_id = EXCLUDED.location_event_id,
    location_at = EXCLUDED.location_at,
    load_status = EXCLUDED.load_status,
    load_event_id = EXCLUDED.load_event_id,
    load_at = EXCLUDED.load_at,
    trip_status = EXCLUDED.trip_status,
    trip_number = EXCLUDED.trip_number,
    trip_event_id = EXCLUDED.trip_event_id,
    trip_at = EXCLUDED.trip_at,
    tech_condition = EXCLUDED.tech_condition,
    tech_event_id = EXCLUDED.tech_event_id,
    tech_at = EXCLUDED.tech_at,
    availability_reason = EXCLUDED.availability_reason,
    version = EXCLUDED.version,
    updated_at = now();

-- name: GetReducedStateSnapshot :one
SELECT
    c.id IS NOT NULL AS container_exists,
    cs.container_id IS NOT NULL AS has_state,
    COALESCE(cs.location_mode, '') AS location_mode,
    cs.facility_id,
    cs.last_facility_id,
    COALESCE(cs.load_status, '') AS load_status,
    COALESCE(cs.trip_status, '') AS trip_status,
    COALESCE(cs.trip_number, '') AS trip_number,
    COALESCE(cs.tech_condition, '') AS tech_condition,
    EXISTS (
        SELECT 1 FROM leases l
        WHERE l.container_id = c.id AND l.status = 'active'
    ) AS has_active_lease,
    EXISTS (
        SELECT 1 FROM repair_jobs r
        WHERE r.container_id = c.id AND r.completed_at IS NULL
    ) AS has_active_repair
FROM (SELECT $1::bigint AS id) AS q
LEFT JOIN containers c ON c.id = q.id
LEFT JOIN container_state cs ON cs.container_id = c.id;

-- name: LockReviewForUpdate :one
SELECT status,
       CASE WHEN (candidate_payload->>'existing_event_id') ~ '^[0-9]+$'
            THEN (candidate_payload->>'existing_event_id')::bigint
            ELSE 0 END AS existing_event_id
FROM event_reviews
WHERE id = $1 AND container_id = $2
FOR UPDATE;

-- name: AcceptedCorrectionPayload :one
SELECT ce.payload
FROM event_reviews er
JOIN container_events ce ON ce.id = er.accepted_event_id AND ce.container_id = er.container_id
WHERE er.id = $1 AND er.container_id = $2 AND ce.event_type = 'CORRECTION';

-- name: AcceptReview :exec
UPDATE event_reviews
SET status = 'accepted',
    reviewed_by = $3,
    reviewed_at = now(),
    reason = $4,
    accepted_event_id = $5
WHERE id = $1 AND container_id = $2 AND status = 'pending';

-- name: RejectReview :exec
UPDATE event_reviews
SET status = 'rejected',
    reviewed_by = $3,
    reviewed_at = now(),
    reason = $4,
    accepted_event_id = NULL
WHERE id = $1 AND container_id = $2 AND status = 'pending';

-- name: ListContainerEvents :many
SELECT
    id, event_type, planned_or_actual, fact_date, date_only,
    reason, payload, recorded_at
FROM container_events
WHERE container_id = $1
ORDER BY append_seq ASC;
