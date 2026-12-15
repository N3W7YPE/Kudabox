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

-- name: InsertEvent :one
INSERT INTO container_events (
    container_id, append_seq, event_type, planned_or_actual, fact_date,
    date_only, recorded_at, author_id, source, source_ref, external_id,
    reason, payload, payload_hash
) VALUES (
    $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13::jsonb, $14
)
RETURNING id;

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
RETURNING id;

-- name: ActiveContainerFlags :one
SELECT
    EXISTS (
        SELECT 1 FROM leases
        WHERE container_id = $1 AND status = 'active'
    ) AS has_active_lease,
    EXISTS (
        SELECT 1 FROM repair_jobs
        WHERE container_id = $1 AND completed_at IS NULL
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

-- name: GetReducedState :one
SELECT
    location_mode, facility_id, last_facility_id,
    load_status, trip_status, trip_number, tech_condition
FROM container_state
WHERE container_id = $1;

-- name: LockReviewForUpdate :one
SELECT status
FROM event_reviews
WHERE id = $1 AND container_id = $2
FOR UPDATE;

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
