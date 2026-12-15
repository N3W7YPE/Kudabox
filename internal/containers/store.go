package containers

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"kudabox/internal/domain"
)

// Store реализует журнал событий, event_reviews и проекцию container_state.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore создает хранилище над пулом pgx.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type rowsQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

type execQuerier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

const (
	insertEventSQL = `
INSERT INTO container_events (
    container_id, append_seq, event_type, planned_or_actual, fact_date,
    date_only, recorded_at, author_id, source, source_ref, external_id,
    reason, payload, payload_hash
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13::jsonb, $14)
RETURNING id`

	insertEventConflictSQL = `
INSERT INTO container_events (
    container_id, append_seq, event_type, planned_or_actual, fact_date,
    date_only, recorded_at, author_id, source, source_ref, external_id,
    reason, payload, payload_hash
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13::jsonb, $14)
ON CONFLICT (source, external_id) WHERE external_id <> '' DO NOTHING
RETURNING id`

	findEventBySourceExternalSQL = `
SELECT id, payload_hash
FROM container_events
WHERE source = $1 AND external_id = $2`

	insertPendingReviewSQL = `
INSERT INTO event_reviews (container_id, candidate_payload, source, external_id, status)
VALUES ($1, $2::jsonb, $3, $4, 'pending')
RETURNING id`

	activeFlagsSQL = `
SELECT
    EXISTS (SELECT 1 FROM leases WHERE container_id = $1 AND status = 'active'),
    EXISTS (SELECT 1 FROM repair_jobs WHERE container_id = $1 AND completed_at IS NULL)`

	selectProjectionSQL = `
SELECT
    location_mode, facility_id, last_facility_id, location_event_id, location_at,
    load_status, load_event_id, load_at,
    trip_status, trip_number, trip_event_id, trip_at,
    tech_condition, tech_event_id, tech_at,
    availability_reason, version
FROM container_state
WHERE container_id = $1`

	upsertProjectionSQL = `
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
    updated_at = now()`

	selectReducedStateSQL = `
SELECT location_mode, facility_id, last_facility_id,
       load_status, trip_status, trip_number, tech_condition
FROM container_state
WHERE container_id = $1`

	lockReviewSQL = `
SELECT status
FROM event_reviews
WHERE id = $1 AND container_id = $2
FOR UPDATE`

	acceptReviewSQL = `
UPDATE event_reviews
SET status = 'accepted',
    reviewed_by = $3,
    reviewed_at = now(),
    reason = $4,
    accepted_event_id = $5
WHERE id = $1 AND container_id = $2 AND status = 'pending'`

	rejectReviewSQL = `
UPDATE event_reviews
SET status = 'rejected',
    reviewed_by = $3,
    reviewed_at = now(),
    reason = $4,
    accepted_event_id = NULL
WHERE id = $1 AND container_id = $2 AND status = 'pending'`

	listContainerEventsSQL = `
SELECT id, event_type, planned_or_actual, fact_date, date_only,
       reason, payload, recorded_at
FROM container_events
WHERE container_id = $1
ORDER BY append_seq ASC`
)

type axisRefs struct {
	LocationEventID *int64
	LocationAt      *time.Time
	LoadEventID     *int64
	LoadAt          *time.Time
	TripEventID     *int64
	TripAt          *time.Time
	TechEventID     *int64
	TechAt          *time.Time
}

type projection struct {
	state              domain.AxisState
	refs               axisRefs
	availabilityReason string
	version            int64
}

type journalEvent struct {
	id         int64
	event      domain.Event
	recordedAt time.Time
}

func validSource(source string) bool {
	switch source {
	case "form", "import", "inventory":
		return true
	default:
		return false
	}
}

func validEventType(eventType domain.EventType) bool {
	switch eventType {
	case domain.EventGateIn,
		domain.EventGateOut,
		domain.EventTripAssigned,
		domain.EventTripReleased,
		domain.EventLeaseIssued,
		domain.EventLeaseReturned,
		domain.EventSurveyCompleted,
		domain.EventRepairDispatched,
		domain.EventRepairCompleted,
		domain.EventInventoryConfirmed,
		domain.EventCorrection:
		return true
	default:
		return false
	}
}

func decodeJSONObject(raw []byte, allowNullAsEmpty bool) (map[string]any, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		if allowNullAsEmpty {
			return map[string]any{}, nil
		}
		return nil, fmt.Errorf("%w: payload must be a JSON object", ErrInvalid)
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, fmt.Errorf("%w: malformed JSON payload: %v", ErrInvalid, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: trailing data in JSON payload", ErrInvalid)
	}
	obj, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%w: payload must be a JSON object", ErrInvalid)
	}
	return obj, nil
}

func canonicalPayloadObject(raw json.RawMessage, allowNullAsEmpty bool) ([]byte, error) {
	obj, err := decodeJSONObject(raw, allowNullAsEmpty)
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(obj)
	if err != nil {
		return nil, fmt.Errorf("%w: encode canonical payload: %v", ErrInvalid, err)
	}
	return encoded, nil
}

func canonicalCorrectionPayload(raw json.RawMessage) ([]byte, error) {
	obj, err := decodeJSONObject(raw, false)
	if err != nil {
		return nil, err
	}
	if len(obj) == 0 {
		return nil, fmt.Errorf("%w: correction payload must be a non-empty JSON object", ErrInvalid)
	}
	encoded, err := json.Marshal(obj)
	if err != nil {
		return nil, fmt.Errorf("%w: encode canonical correction payload: %v", ErrInvalid, err)
	}
	return encoded, nil
}

// canonicalEventHash возвращает SHA-256 (hex) канонического JSON:
// {"event_type","planned_or_actual","fact_date" (UTC RFC3339Nano),
//
//	"date_only","reason","payload"} с отсортированными ключами payload.
func canonicalEventHash(ev domain.Event, factDate time.Time, canonicalPayload []byte) (string, error) {
	content := struct {
		EventType       string          `json:"event_type"`
		PlannedOrActual string          `json:"planned_or_actual"`
		FactDate        string          `json:"fact_date"`
		DateOnly        bool            `json:"date_only"`
		Reason          string          `json:"reason"`
		Payload         json.RawMessage `json:"payload"`
	}{
		EventType:       string(ev.Type),
		PlannedOrActual: string(ev.Planned),
		FactDate:        factDate.UTC().Format(time.RFC3339Nano),
		DateOnly:        ev.DateOnly,
		Reason:          ev.Reason,
		Payload:         json.RawMessage(canonicalPayload),
	}
	encoded, err := json.Marshal(content)
	if err != nil {
		return "", fmt.Errorf("%w: encode canonical event content: %v", ErrInvalid, err)
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

func int64PtrArg(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func timePtrArg(p *time.Time) any {
	if p == nil {
		return nil
	}
	return *p
}

func nullableText(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func pointerInt64(v int64) *int64 {
	return &v
}

func pointerTime(v time.Time) *time.Time {
	return &v
}

// AppendEvent добавляет принятое событие в журнал и обновляет проекцию в той же
// транзакции. Вызывается внутри Gateway.WithCommand под блокировкой containers.
func (s *Store) AppendEvent(ctx context.Context, tx *Tx, containerID, authorID int64, source, sourceRef, externalID string, ev domain.Event) (int64, int, error) {
	if tx == nil || tx.tx == nil {
		return 0, 0, fmt.Errorf("%w: transaction is nil", ErrInvalid)
	}
	if tx.conflictReviewInserted {
		tx.postConflictCall = true
		return 0, 0, fmt.Errorf("%w: event append after conflict review", ErrInvalid)
	}
	if tx.containerID != 0 && tx.containerID != containerID {
		return 0, 0, fmt.Errorf("%w: container %d does not match locked container %d", ErrInvalid, containerID, tx.containerID)
	}
	if containerID <= 0 {
		return 0, 0, fmt.Errorf("%w: container_id must be positive", ErrInvalid)
	}
	if authorID <= 0 {
		return 0, 0, fmt.Errorf("%w: author_id must be positive", ErrInvalid)
	}
	if !validSource(source) {
		return 0, 0, fmt.Errorf("%w: invalid source %q", ErrInvalid, source)
	}
	if !validEventType(ev.Type) {
		return 0, 0, fmt.Errorf("%w: unknown event type %q", ErrInvalid, ev.Type)
	}
	if ev.Planned != domain.Planned && ev.Planned != domain.Actual {
		return 0, 0, fmt.Errorf("%w: planned_or_actual must be planned or actual", ErrInvalid)
	}
	if externalID != "" && strings.TrimSpace(externalID) == "" {
		return 0, 0, fmt.Errorf("%w: external_id must not be whitespace-only", ErrInvalid)
	}

	canonicalPayload, err := canonicalPayloadObject(ev.Payload, ev.Type == domain.EventGateOut)
	if err != nil {
		return 0, 0, err
	}
	recordedAt := time.Now().UTC()
	factDate := ev.FactDate
	if factDate.IsZero() {
		factDate = recordedAt
	} else {
		factDate = factDate.UTC()
	}
	payloadHash, err := canonicalEventHash(ev, factDate, canonicalPayload)
	if err != nil {
		return 0, 0, err
	}

	var nextSeq int
	if err := tx.tx.QueryRow(ctx, `SELECT COALESCE(MAX(append_seq), 0) + 1 FROM container_events WHERE container_id = $1`, containerID).Scan(&nextSeq); err != nil {
		return 0, 0, fmt.Errorf("allocate append_seq: %w", err)
	}
	args := []any{
		containerID, nextSeq, string(ev.Type), string(ev.Planned), factDate,
		ev.DateOnly, recordedAt, authorID, source, nullableText(sourceRef), externalID,
		ev.Reason, string(canonicalPayload), payloadHash,
	}
	insertSQL := insertEventSQL
	if externalID != "" {
		insertSQL = insertEventConflictSQL
	}
	var eventID int64
	err = tx.tx.QueryRow(ctx, insertSQL, args...).Scan(&eventID)
	if errors.Is(err, pgx.ErrNoRows) && externalID != "" {
		return 0, 0, s.handleEventConflict(ctx, tx, containerID, authorID, source, sourceRef, externalID, ev, canonicalPayload, payloadHash, factDate)
	}
	if err != nil {
		return 0, 0, fmt.Errorf("insert container event: %w", err)
	}
	tx.otherMutation = true

	proj, found, err := loadProjection(ctx, tx.tx, containerID)
	if err != nil {
		return 0, 0, fmt.Errorf("load container projection: %w", err)
	}
	var hasActiveLease, hasActiveRepair bool
	if err := tx.tx.QueryRow(ctx, activeFlagsSQL, containerID).Scan(&hasActiveLease, &hasActiveRepair); err != nil {
		return 0, 0, fmt.Errorf("load active flags: %w", err)
	}
	flags := domain.Flags{
		HasActiveLease:  hasActiveLease,
		HasActiveRepair: hasActiveRepair,
		AwaitingSurvey:  proj.state.TechCondition == "awaiting_survey",
	}
	reduceEvent := domain.Event{
		Type:     ev.Type,
		Planned:  ev.Planned,
		FactDate: factDate,
		DateOnly: ev.DateOnly,
		Reason:   ev.Reason,
		Payload:  json.RawMessage(canonicalPayload),
	}
	nextState, err := domain.Reduce(proj.state, reduceEvent, flags)
	if err != nil {
		return 0, 0, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	nextState = canonicalAxisState(nextState)
	refs := applyAxisRefs(proj.refs, ev.Type, flags.HasActiveLease, eventID, factDate)
	version := proj.version + 1
	if version <= 0 {
		version = 1
	}
	if !found && version < 1 {
		version = 1
	}
	if err := writeProjection(ctx, tx.tx, containerID, nextState, refs, "", version); err != nil {
		return 0, 0, fmt.Errorf("update container projection: %w", err)
	}
	return eventID, nextSeq, nil
}

func (s *Store) handleEventConflict(ctx context.Context, tx *Tx, containerID, authorID int64, source, sourceRef, externalID string, ev domain.Event, canonicalPayload []byte, payloadHash string, factDate time.Time) error {
	var existingID int64
	var existingHash string
	if err := tx.tx.QueryRow(ctx, findEventBySourceExternalSQL, source, externalID).Scan(&existingID, &existingHash); err != nil {
		return fmt.Errorf("lookup conflicting event: %w", err)
	}
	if existingHash == payloadHash {
		return ErrDuplicate
	}
	candidateBytes, err := buildCandidatePayload(containerID, authorID, source, sourceRef, externalID, ev, canonicalPayload, payloadHash, factDate, existingID)
	if err != nil {
		return err
	}
	var reviewID int64
	if err := tx.tx.QueryRow(ctx, insertPendingReviewSQL, containerID, string(candidateBytes), source, externalID).Scan(&reviewID); err != nil {
		return fmt.Errorf("insert pending event review: %w", err)
	}
	tx.conflictReviewInserted = true
	return ErrConflict
}

func buildCandidatePayload(containerID, authorID int64, source, sourceRef, externalID string, ev domain.Event, canonicalPayload []byte, payloadHash string, factDate time.Time, existingEventID int64) ([]byte, error) {
	candidate := map[string]any{
		"container_id":      containerID,
		"event_type":        string(ev.Type),
		"planned_or_actual": string(ev.Planned),
		"fact_date":         factDate.UTC().Format(time.RFC3339Nano),
		"date_only":         ev.DateOnly,
		"author_id":         authorID,
		"source":            source,
		"source_ref":        sourceRef,
		"external_id":       externalID,
		"reason":            ev.Reason,
		"payload":           json.RawMessage(canonicalPayload),
		"payload_hash":      payloadHash,
		"existing_event_id": existingEventID,
	}
	encoded, err := json.Marshal(candidate)
	if err != nil {
		return nil, fmt.Errorf("%w: encode conflict review payload: %v", ErrInvalid, err)
	}
	return encoded, nil
}

func canonicalAxisState(state domain.AxisState) domain.AxisState {
	if state.LocationMode == "" {
		state.LocationMode = "unknown"
	}
	if state.LoadStatus == "" {
		state.LoadStatus = "unknown"
	}
	if state.TripStatus == "" {
		state.TripStatus = "none"
	}
	if state.TechCondition == "" {
		state.TechCondition = "unknown"
	}
	return state
}

func applyAxisRefs(refs axisRefs, eventType domain.EventType, hasActiveLease bool, eventID int64, at time.Time) axisRefs {
	setLocation := func() {
		refs.LocationEventID = pointerInt64(eventID)
		refs.LocationAt = pointerTime(at)
	}
	setLoad := func() {
		refs.LoadEventID = pointerInt64(eventID)
		refs.LoadAt = pointerTime(at)
	}
	setTrip := func() {
		refs.TripEventID = pointerInt64(eventID)
		refs.TripAt = pointerTime(at)
	}
	setTech := func() {
		refs.TechEventID = pointerInt64(eventID)
		refs.TechAt = pointerTime(at)
	}
	switch eventType {
	case domain.EventGateIn:
		setLocation()
		if !hasActiveLease {
			setLoad()
		}
	case domain.EventGateOut:
		setLocation()
	case domain.EventTripAssigned, domain.EventTripReleased:
		setTrip()
	case domain.EventLeaseIssued:
	case domain.EventLeaseReturned:
		setLocation()
		setLoad()
		setTech()
	case domain.EventSurveyCompleted, domain.EventRepairDispatched, domain.EventRepairCompleted:
		setTech()
	case domain.EventInventoryConfirmed, domain.EventCorrection:
		setLocation()
		setLoad()
		setTrip()
		setTech()
	}
	return refs
}

func loadProjection(ctx context.Context, q rowQuerier, containerID int64) (projection, bool, error) {
	var (
		p                                                               projection
		locationMode, loadStatus, tripStatus, tripNumber, techCondition string
		availabilityReason                                              string
		facilityID, lastFacilityID                                      *int64
		locationEventID, loadEventID, tripEventID, techEventID          *int64
		locationAt, loadAt, tripAt, techAt                              *time.Time
	)
	err := q.QueryRow(ctx, selectProjectionSQL, containerID).Scan(
		&locationMode, &facilityID, &lastFacilityID, &locationEventID, &locationAt,
		&loadStatus, &loadEventID, &loadAt,
		&tripStatus, &tripNumber, &tripEventID, &tripAt,
		&techCondition, &techEventID, &techAt,
		&availabilityReason, &p.version,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return projection{}, false, nil
	}
	if err != nil {
		return projection{}, false, err
	}
	p.state = domain.AxisState{
		LocationMode:   locationMode,
		FacilityID:     facilityID,
		LastFacilityID: lastFacilityID,
		LoadStatus:     loadStatus,
		TripStatus:     tripStatus,
		TripNumber:     tripNumber,
		TechCondition:  techCondition,
	}
	p.refs = axisRefs{
		LocationEventID: locationEventID,
		LocationAt:      locationAt,
		LoadEventID:     loadEventID,
		LoadAt:          loadAt,
		TripEventID:     tripEventID,
		TripAt:          tripAt,
		TechEventID:     techEventID,
		TechAt:          techAt,
	}
	p.availabilityReason = availabilityReason
	return p, true, nil
}

func writeProjection(ctx context.Context, q execQuerier, containerID int64, state domain.AxisState, refs axisRefs, availabilityReason string, version int64) error {
	_, err := q.Exec(ctx, upsertProjectionSQL,
		containerID,
		state.LocationMode, int64PtrArg(state.FacilityID), int64PtrArg(state.LastFacilityID),
		int64PtrArg(refs.LocationEventID), timePtrArg(refs.LocationAt),
		state.LoadStatus, int64PtrArg(refs.LoadEventID), timePtrArg(refs.LoadAt),
		state.TripStatus, state.TripNumber, int64PtrArg(refs.TripEventID), timePtrArg(refs.TripAt),
		state.TechCondition, int64PtrArg(refs.TechEventID), timePtrArg(refs.TechAt),
		availabilityReason, version,
	)
	return err
}

// ReducedState читает проекцию и флаги без воспроизведения журнала.
func (s *Store) ReducedState(ctx context.Context, containerID int64) (domain.AxisState, domain.Flags, error) {
	if s == nil || s.pool == nil {
		return domain.AxisState{}, domain.Flags{}, fmt.Errorf("%w: store is not initialized", ErrInvalid)
	}
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM containers WHERE id = $1)`, containerID).Scan(&exists); err != nil {
		return domain.AxisState{}, domain.Flags{}, fmt.Errorf("check container %d: %w", containerID, err)
	}
	if !exists {
		return domain.AxisState{}, domain.Flags{}, fmt.Errorf("%w: container %d", ErrNotFound, containerID)
	}
	var state domain.AxisState
	var (
		locationMode, loadStatus, tripStatus, tripNumber, techCondition string
		facilityID, lastFacilityID                                      *int64
	)
	err := s.pool.QueryRow(ctx, selectReducedStateSQL, containerID).Scan(
		&locationMode, &facilityID, &lastFacilityID,
		&loadStatus, &tripStatus, &tripNumber, &techCondition,
	)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return domain.AxisState{}, domain.Flags{}, fmt.Errorf("load reduced state: %w", err)
	}
	if err == nil {
		state = domain.AxisState{
			LocationMode:   locationMode,
			FacilityID:     facilityID,
			LastFacilityID: lastFacilityID,
			LoadStatus:     loadStatus,
			TripStatus:     tripStatus,
			TripNumber:     tripNumber,
			TechCondition:  techCondition,
		}
	}
	var flags domain.Flags
	if err := s.pool.QueryRow(ctx, activeFlagsSQL, containerID).Scan(&flags.HasActiveLease, &flags.HasActiveRepair); err != nil {
		return domain.AxisState{}, domain.Flags{}, fmt.Errorf("load active flags: %w", err)
	}
	flags.AwaitingSurvey = state.TechCondition == "awaiting_survey"
	return state, flags, nil
}

// ApplyAcceptedReview применяет решение по pending-записи event_reviews внутри
// Gateway.WithCommand под блокировкой строки containers.
func (s *Store) ApplyAcceptedReview(ctx context.Context, tx *Tx, reviewID, reviewerID int64, accept bool, reason string, correctionPayload json.RawMessage) error {
	if tx == nil || tx.tx == nil {
		return fmt.Errorf("%w: transaction is nil", ErrInvalid)
	}
	if tx.containerID <= 0 {
		return fmt.Errorf("%w: transaction has no locked container", ErrInvalid)
	}
	if reviewID <= 0 || reviewerID <= 0 {
		return fmt.Errorf("%w: review_id and reviewer_id must be positive", ErrInvalid)
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return fmt.Errorf("%w: review reason is required", ErrInvalid)
	}
	if tx.conflictReviewInserted {
		tx.postConflictCall = true
		return fmt.Errorf("%w: review decision after conflict review", ErrInvalid)
	}
	var status string
	err := tx.tx.QueryRow(ctx, lockReviewSQL, reviewID, tx.containerID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: review %d for container %d", ErrNotFound, reviewID, tx.containerID)
	}
	if err != nil {
		return fmt.Errorf("lock review %d: %w", reviewID, err)
	}
	switch status {
	case "accepted":
		if accept {
			return nil
		}
		return fmt.Errorf("%w: review %d is already accepted", ErrReviewDecided, reviewID)
	case "rejected":
		if !accept {
			return nil
		}
		return fmt.Errorf("%w: review %d is already rejected", ErrReviewDecided, reviewID)
	case "pending":
	default:
		return fmt.Errorf("%w: review %d has invalid status %q", ErrInvalid, reviewID, status)
	}
	if !accept {
		tag, err := tx.tx.Exec(ctx, rejectReviewSQL, reviewID, tx.containerID, reviewerID, reason)
		if err != nil {
			return fmt.Errorf("reject review %d: %w", reviewID, err)
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("reject review %d affected %d rows", reviewID, tag.RowsAffected())
		}
		tx.otherMutation = true
		return nil
	}
	canonicalCorrection, err := canonicalCorrectionPayload(correctionPayload)
	if err != nil {
		return err
	}
	correctionEvent := domain.Event{
		Type:     domain.EventCorrection,
		Planned:  domain.Actual,
		FactDate: time.Now().UTC(),
		DateOnly: false,
		Reason:   reason,
		Payload:  json.RawMessage(canonicalCorrection),
	}
	sourceRef := fmt.Sprintf("review:%d", reviewID)
	eventID, _, err := s.AppendEvent(ctx, tx, tx.containerID, reviewerID, "form", sourceRef, "", correctionEvent)
	if err != nil {
		return err
	}
	tag, err := tx.tx.Exec(ctx, acceptReviewSQL, reviewID, tx.containerID, reviewerID, reason, eventID)
	if err != nil {
		return fmt.Errorf("accept review %d: %w", reviewID, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("accept review %d affected %d rows", reviewID, tag.RowsAffected())
	}
	tx.otherMutation = true
	return nil
}

// RebuildAndCompare воспроизводит проекцию из журнала под блокировкой containers
// и сверяет оси, ссылки и timestamps. Расхождение чинит и возвращает true;
// отсутствующая проекция при непустом журнале восстанавливается с возвратом false.
func (s *Store) RebuildAndCompare(ctx context.Context, containerID int64) (bool, error) {
	if s == nil || s.pool == nil {
		return false, fmt.Errorf("%w: store is not initialized", ErrInvalid)
	}
	pgxTx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("begin rebuild: %w", err)
	}
	finished := false
	rollback := func() {
		_ = pgxTx.Rollback(context.Background())
		finished = true
	}
	defer func() {
		if !finished {
			_ = pgxTx.Rollback(context.Background())
		}
	}()

	var lockedID int64
	err = pgxTx.QueryRow(ctx, `SELECT id FROM containers WHERE id = $1 FOR UPDATE`, containerID).Scan(&lockedID)
	if errors.Is(err, pgx.ErrNoRows) {
		rollback()
		return false, fmt.Errorf("%w: container %d", ErrNotFound, containerID)
	}
	if err != nil {
		rollback()
		return false, fmt.Errorf("lock container %d: %w", containerID, err)
	}
	events, err := loadJournal(ctx, pgxTx, containerID)
	if err != nil {
		rollback()
		return false, fmt.Errorf("load journal: %w", err)
	}
	proj, found, err := loadProjection(ctx, pgxTx, containerID)
	if err != nil {
		rollback()
		return false, fmt.Errorf("load projection: %w", err)
	}
	if !found && len(events) == 0 {
		if err := pgxTx.Commit(ctx); err != nil {
			rollback()
			return false, fmt.Errorf("commit rebuild compare: %w", err)
		}
		finished = true
		return false, nil
	}
	expectedState, expectedRefs, err := replayJournal(containerID, events)
	if err != nil {
		rollback()
		return false, err
	}
	if !found {
		if err := writeProjection(ctx, pgxTx, containerID, expectedState, expectedRefs, "", 1); err != nil {
			rollback()
			return false, fmt.Errorf("rebuild projection: %w", err)
		}
		if err := pgxTx.Commit(ctx); err != nil {
			rollback()
			return false, fmt.Errorf("commit rebuilt projection: %w", err)
		}
		finished = true
		return false, nil
	}
	if projectionMatches(proj, expectedState, expectedRefs) {
		if err := pgxTx.Commit(ctx); err != nil {
			rollback()
			return false, fmt.Errorf("commit rebuild compare: %w", err)
		}
		finished = true
		return false, nil
	}
	version := proj.version + 1
	if version <= 0 {
		version = 1
	}
	if err := writeProjection(ctx, pgxTx, containerID, expectedState, expectedRefs, "", version); err != nil {
		rollback()
		return false, fmt.Errorf("repair projection: %w", err)
	}
	if err := pgxTx.Commit(ctx); err != nil {
		rollback()
		return false, fmt.Errorf("commit projection repair: %w", err)
	}
	finished = true
	return true, nil
}

func loadJournal(ctx context.Context, q rowsQuerier, containerID int64) ([]journalEvent, error) {
	rows, err := q.Query(ctx, listContainerEventsSQL, containerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []journalEvent
	for rows.Next() {
		var (
			id                   int64
			eventType, planned   string
			reason               string
			factDate, recordedAt time.Time
			dateOnly             bool
			payload              []byte
		)
		if err := rows.Scan(&id, &eventType, &planned, &factDate, &dateOnly, &reason, &payload, &recordedAt); err != nil {
			return nil, err
		}
		events = append(events, journalEvent{
			id: id,
			event: domain.Event{
				Type:     domain.EventType(eventType),
				Planned:  domain.PlannedActual(planned),
				FactDate: factDate,
				DateOnly: dateOnly,
				Reason:   reason,
				Payload:  append(json.RawMessage(nil), payload...),
			},
			recordedAt: recordedAt,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return events, nil
}

func replayJournal(containerID int64, events []journalEvent) (domain.AxisState, axisRefs, error) {
	var cur domain.AxisState
	var refs axisRefs
	var activeLease, activeRepair bool
	for _, je := range events {
		flags := domain.Flags{
			HasActiveLease:  activeLease,
			HasActiveRepair: activeRepair,
			AwaitingSurvey:  cur.TechCondition == "awaiting_survey",
		}
		next, err := domain.Reduce(cur, je.event, flags)
		if err != nil {
			return domain.AxisState{}, axisRefs{}, fmt.Errorf("replay container %d event %d: %w", containerID, je.id, err)
		}
		cur = next
		at := je.event.FactDate
		if at.IsZero() {
			at = je.recordedAt
		}
		refs = applyAxisRefs(refs, je.event.Type, flags.HasActiveLease, je.id, at)
		switch je.event.Type {
		case domain.EventLeaseIssued:
			activeLease = true
		case domain.EventLeaseReturned:
			activeLease = false
		case domain.EventRepairDispatched:
			activeRepair = true
		case domain.EventRepairCompleted:
			activeRepair = false
		}
	}
	return canonicalAxisState(cur), refs, nil
}

func projectionMatches(p projection, state domain.AxisState, refs axisRefs) bool {
	if p.state.LocationMode != state.LocationMode ||
		p.state.LoadStatus != state.LoadStatus ||
		p.state.TripStatus != state.TripStatus ||
		p.state.TripNumber != state.TripNumber ||
		p.state.TechCondition != state.TechCondition {
		return false
	}
	if !equalInt64Ptr(p.state.FacilityID, state.FacilityID) ||
		!equalInt64Ptr(p.state.LastFacilityID, state.LastFacilityID) {
		return false
	}
	if !equalInt64Ptr(p.refs.LocationEventID, refs.LocationEventID) ||
		!equalInt64Ptr(p.refs.LoadEventID, refs.LoadEventID) ||
		!equalInt64Ptr(p.refs.TripEventID, refs.TripEventID) ||
		!equalInt64Ptr(p.refs.TechEventID, refs.TechEventID) {
		return false
	}
	if !equalTimePtr(p.refs.LocationAt, refs.LocationAt) ||
		!equalTimePtr(p.refs.LoadAt, refs.LoadAt) ||
		!equalTimePtr(p.refs.TripAt, refs.TripAt) ||
		!equalTimePtr(p.refs.TechAt, refs.TechAt) {
		return false
	}
	return true
}

func equalInt64Ptr(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func equalTimePtr(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}
