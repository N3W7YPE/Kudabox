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
	insertEventConflictSQL = `
INSERT INTO container_events (
    container_id, append_seq, event_type, planned_or_actual, fact_date,
    date_only, recorded_at, author_id, source, source_ref, external_id,
    reason, payload, payload_hash
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13::jsonb, $14)
ON CONFLICT (source, external_id) WHERE external_id <> '' DO NOTHING
RETURNING id`

	findEventBySourceExternalSQL = `
SELECT id, container_id, payload_hash
FROM container_events
WHERE source = $1 AND external_id = $2`

	insertPendingReviewSQL = `
INSERT INTO event_reviews (container_id, candidate_payload, source, external_id, status)
VALUES ($1, $2::jsonb, $3, $4, 'pending')
ON CONFLICT DO NOTHING
RETURNING id`

	selectReviewByCandidateSQL = `
SELECT id, status,
       COALESCE((candidate_payload->>'existing_event_id')::bigint, 0) AS existing_event_id,
       COALESCE(candidate_payload->>'pending_reason', '') AS pending_reason
FROM event_reviews
WHERE container_id = $1
  AND source = $2
  AND external_id = $3
  AND candidate_payload->>'payload_hash' = $4
ORDER BY id
LIMIT 1`

	confirmingEventFactSQL = `
SELECT fact_date, date_only
FROM container_events
WHERE id = $1`

	activeLeaseSQL = `
SELECT EXISTS (
    SELECT 1 FROM leases WHERE container_id = $1 AND status = 'active'
)`

	activeFlagsSQL = `
SELECT
    EXISTS (SELECT 1 FROM leases WHERE container_id = $1 AND status = 'active'),
    EXISTS (
        SELECT 1 FROM repair_jobs
        WHERE container_id = $1
          AND completed_at IS NULL
          AND id <> $2
    )`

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
LEFT JOIN container_state cs ON cs.container_id = c.id`

	lockReviewSQL = `
SELECT status,
       CASE WHEN (candidate_payload->>'existing_event_id') ~ '^[0-9]+$'
            THEN (candidate_payload->>'existing_event_id')::bigint
            ELSE 0 END AS existing_event_id
FROM event_reviews
WHERE id = $1 AND container_id = $2
FOR UPDATE`

	acceptedCorrectionPayloadSQL = `
SELECT ce.payload
FROM event_reviews er
JOIN container_events ce ON ce.id = er.accepted_event_id AND ce.container_id = er.container_id
WHERE er.id = $1 AND er.container_id = $2 AND ce.event_type = 'CORRECTION'`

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

func isBlankCorrectionPayload(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null"))
}

// acceptedCorrectionPayloadMatches сравнивает повторный payload с сохранённой
// коррекцией семантически: порядок ключей не важен, а серверное поле
// tech_condition, которое T8 добавляет к операционному payload диспетчера,
// игнорируется при сравнении, если повторный payload его не содержит.
func acceptedCorrectionPayloadMatches(storedRaw, incomingRaw []byte) (bool, error) {
	storedObj, err := decodeJSONObject(storedRaw, false)
	if err != nil {
		return false, fmt.Errorf("decode stored correction payload: %w", err)
	}
	incomingObj, err := decodeJSONObject(incomingRaw, false)
	if err != nil || len(incomingObj) == 0 {
		return false, nil
	}
	storedCanon, err := json.Marshal(storedObj)
	if err != nil {
		return false, fmt.Errorf("encode stored correction payload: %w", err)
	}
	incomingCanon, err := json.Marshal(incomingObj)
	if err != nil {
		return false, fmt.Errorf("encode incoming correction payload: %w", err)
	}
	if bytes.Equal(storedCanon, incomingCanon) {
		return true, nil
	}
	if _, incomingHasTech := incomingObj["tech_condition"]; !incomingHasTech {
		if _, storedHasTech := storedObj["tech_condition"]; storedHasTech {
			delete(storedObj, "tech_condition")
			storedCanon, err = json.Marshal(storedObj)
			if err != nil {
				return false, fmt.Errorf("encode stored correction payload: %w", err)
			}
			return bytes.Equal(storedCanon, incomingCanon), nil
		}
	}
	return false, nil
}

// canonicalEventHash возвращает SHA-256 (hex) канонического JSON:
// {"container_id","event_type","planned_or_actual","fact_date","date_only",
// "reason","payload"} с отсортированными ключами payload; для date_only
// fact_date форматируется как YYYY-MM-DD.
func canonicalEventHash(containerID int64, ev domain.Event, factDate time.Time, canonicalPayload []byte) (string, error) {
	content := struct {
		ContainerID     int64           `json:"container_id"`
		EventType       string          `json:"event_type"`
		PlannedOrActual string          `json:"planned_or_actual"`
		FactDate        string          `json:"fact_date"`
		DateOnly        bool            `json:"date_only"`
		Reason          string          `json:"reason"`
		Payload         json.RawMessage `json:"payload"`
	}{
		ContainerID:     containerID,
		EventType:       string(ev.Type),
		PlannedOrActual: string(ev.Planned),
		FactDate:        formatFactDate(factDate, ev.DateOnly),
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

func formatFactDate(factDate time.Time, dateOnly bool) string {
	utc := factDate.UTC()
	if dateOnly {
		return utc.Format("2006-01-02")
	}
	return utc.Format(time.RFC3339Nano)
}

func normalizeFactDate(factDate time.Time, dateOnly bool, fallback time.Time) time.Time {
	base := factDate
	if base.IsZero() {
		base = fallback
	}
	if dateOnly {
		if factDate.IsZero() {
			base = fallback.In(operatorLocation())
		}
		year, month, day := base.Date()
		return time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
	}
	return base.UTC()
}

func operatorLocation() *time.Location {
	loc, err := time.LoadLocation("Europe/Kaliningrad")
	if err != nil {
		return time.FixedZone("Europe/Kaliningrad", 2*60*60)
	}
	return loc
}

// dateOnlyDayStart возвращает начало календарного дня оператора для
// date-only факта. В хранилище date-only значение лежит как полночь UTC
// календарной даты; границы интервала сравнения считаются в Europe/Kaliningrad.
func dateOnlyDayStart(t time.Time) time.Time {
	utc := t.UTC()
	return time.Date(utc.Year(), utc.Month(), utc.Day(), 0, 0, 0, 0, operatorLocation())
}

func dateOnlyDayEnd(t time.Time) time.Time {
	return dateOnlyDayStart(t).AddDate(0, 0, 1)
}

// isLateOrAmbiguousFact реализует conservative append evaluation: datetime
// сравнивается как точка, date-only как локальный календарный интервал
// [00:00 Europe/Kaliningrad, следующие сутки).
func isLateOrAmbiguousFact(incoming time.Time, incomingDateOnly bool, existing time.Time, existingDateOnly bool) bool {
	inUTC := incoming.UTC()
	exUTC := existing.UTC()
	switch {
	case !incomingDateOnly && !existingDateOnly:
		return inUTC.Before(exUTC)
	case incomingDateOnly && !existingDateOnly:
		inStart := dateOnlyDayStart(inUTC)
		return !exUTC.Before(inStart)
	case !incomingDateOnly && existingDateOnly:
		exEnd := dateOnlyDayEnd(exUTC)
		return inUTC.Before(exEnd)
	default:
		inStart := dateOnlyDayStart(inUTC)
		exEnd := dateOnlyDayEnd(exUTC)
		return exEnd.After(inStart)
	}
}

const (
	conflictReasonIdentity     = "external_id_conflict"
	conflictReasonLate         = "late_or_ambiguous_fact"
	availabilityNeedsReview    = "needs_review"
	availabilityInRepair       = "in_repair"
	availabilityAwaitingSurvey = "awaiting_survey"
	availabilityDamaged        = "damaged"
	availabilityLeaseActive    = "lease_active"
	availabilityTripActive     = "trip_active"
)

// availabilityReasonForState вычисляет детерминированный код по осям
// состояния и флагам активных операций. Pending учитывается только на чтении.
func availabilityReasonForState(state domain.AxisState, flags domain.Flags) string {
	loc := state.LocationMode
	if loc == "" {
		loc = "unknown"
	}
	load := state.LoadStatus
	if load == "" {
		load = "unknown"
	}
	trip := state.TripStatus
	if trip == "" {
		trip = "none"
	}
	tech := state.TechCondition
	if tech == "" {
		tech = "unknown"
	}
	validLoc := loc == "unknown" || loc == "at_facility" || loc == "in_transit"
	validLoad := load == "full" || load == "empty" || load == "unknown"
	validTrip := trip == "none" || trip == "active"
	validTech := tech == "unknown" || tech == "ok" || tech == "damaged" || tech == "awaiting_survey" || tech == "in_repair"
	conflict := !validLoc || !validLoad || !validTrip || !validTech ||
		loc == "unknown" || load == "unknown" || tech == "unknown" ||
		(loc == "at_facility" && (state.FacilityID == nil || *state.FacilityID <= 0)) ||
		(loc != "at_facility" && state.FacilityID != nil) ||
		(state.LastFacilityID != nil && *state.LastFacilityID <= 0) ||
		(trip == "active" && strings.TrimSpace(state.TripNumber) == "") ||
		(trip == "none" && strings.TrimSpace(state.TripNumber) != "")
	if conflict {
		return availabilityNeedsReview
	}
	switch {
	case flags.HasActiveRepair || tech == "in_repair":
		return availabilityInRepair
	case tech == "awaiting_survey" || flags.AwaitingSurvey:
		return availabilityAwaitingSurvey
	case tech == "damaged":
		return availabilityDamaged
	case flags.HasActiveLease:
		return availabilityLeaseActive
	case trip == "active":
		return availabilityTripActive
	default:
		return ""
	}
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
// транзакции. Late/date-ambiguous проверка выполняется всегда для публичного пути.
//
// Для DateOnly используются календарные компоненты FactDate в переданной зоне,
// без перевода в UTC: T8 передаёт полночь UTC как метку даты, T9 может
// передать местную дату. Метка в БД — полночь UTC, не время факта; сравнение
// с мгновениями использует границы суток Europe/Kaliningrad. При отсутствии
// FactDate берётся текущая дата оператора (либо текущее мгновение для datetime).
//
// Для новой отправки в ремонт T12 вызывает Tx.CreateRepairJob в той же команде
// и помещает возвращённый ID в payload. T5 отклоняет отсутствующий, старый
// или чужой ID (а также несовпадение подрядчика) с ErrInvalid до записи.
func (s *Store) AppendEvent(ctx context.Context, tx *Tx, containerID, authorID int64, source, sourceRef, externalID string, ev domain.Event) (int64, int, error) {
	return s.appendEvent(ctx, tx, containerID, authorID, source, sourceRef, externalID, ev, false)
}

// AppendCurrentEvent добавляет событие текущей серверной команды, которая
// выполняется сейчас под блокировкой контейнера. В отличие от AppendEvent он не
// применяет conservative late check исторического backfill: порядок append и
// проверка перехода reducer'ом под блокировкой являются основанием для
// сгенерированного сервером события (например, SURVEY_COMPLETED после
// подтверждённого возврата, в том числе в день date-only возврата).
func (s *Store) AppendCurrentEvent(ctx context.Context, tx *Tx, containerID, authorID int64, source, sourceRef, externalID string, ev domain.Event) (int64, int, error) {
	return s.appendEvent(ctx, tx, containerID, authorID, source, sourceRef, externalID, ev, true)
}

func (s *Store) appendEvent(ctx context.Context, tx *Tx, containerID, authorID int64, source, sourceRef, externalID string, ev domain.Event, skipLateCheck bool) (int64, int, error) {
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
	if strings.TrimSpace(externalID) == "" {
		return 0, 0, fmt.Errorf("%w: %s events require non-empty external_id", ErrInvalid, source)
	}

	canonicalPayload, err := canonicalPayloadObject(ev.Payload, ev.Type == domain.EventGateOut)
	if err != nil {
		return 0, 0, err
	}
	recordedAt := time.Now().UTC()
	factDate := normalizeFactDate(ev.FactDate, ev.DateOnly, recordedAt)
	payloadHash, err := canonicalEventHash(containerID, ev, factDate, canonicalPayload)
	if err != nil {
		return 0, 0, err
	}

	var ownRepairJobID int64
	var (
		validated bool
		proj      projection
		flags     domain.Flags
		nextState domain.AxisState
	)
	ensureValidated := func() error {
		if validated {
			return nil
		}
		loadedProj, _, err := loadProjection(ctx, tx.tx, containerID)
		if err != nil {
			return fmt.Errorf("load container projection: %w", err)
		}
		var hasActiveLease, hasActiveRepair bool
		if err := tx.tx.QueryRow(ctx, activeFlagsSQL, containerID, ownRepairJobID).Scan(&hasActiveLease, &hasActiveRepair); err != nil {
			return fmt.Errorf("load active flags: %w", err)
		}
		loadedFlags := domain.Flags{
			HasActiveLease:  hasActiveLease,
			HasActiveRepair: hasActiveRepair,
			AwaitingSurvey:  loadedProj.state.TechCondition == "awaiting_survey",
		}
		reduceEvent := domain.Event{
			Type:     ev.Type,
			Planned:  ev.Planned,
			FactDate: factDate,
			DateOnly: ev.DateOnly,
			Reason:   ev.Reason,
			Payload:  json.RawMessage(canonicalPayload),
		}
		reduced, err := domain.Reduce(loadedProj.state, reduceEvent, loadedFlags)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrInvalid, err)
		}
		proj = loadedProj
		flags = loadedFlags
		nextState = canonicalAxisState(reduced)
		validated = true
		return nil
	}

	var (
		identityConflict        bool
		identityExistingEventID int64
	)
	existingID, existingContainerID, existingHash, found, err := findExistingEvent(ctx, tx.tx, source, externalID)
	if err != nil {
		return 0, 0, fmt.Errorf("lookup existing event identity: %w", err)
	}
	if found {
		if existingHash == payloadHash && existingContainerID == containerID {
			return 0, 0, ErrDuplicate
		}
		identityConflict = true
		identityExistingEventID = existingID
	}

	if ev.Type == domain.EventRepairDispatched {
		var payload domain.RepairDispatchedPayload
		if err := json.Unmarshal(canonicalPayload, &payload); err != nil {
			return 0, 0, fmt.Errorf("%w: invalid repair dispatch payload: %v", ErrInvalid, err)
		}
		if err := tx.validateNewRepairJob(ctx, containerID, payload.RepairJobID, payload.ContractorFacilityID); err != nil {
			return 0, 0, err
		}
		ownRepairJobID = payload.RepairJobID
	}

	reviewExternalID := externalID
	candidateReason := conflictReasonLate
	candidateExistingEventID := int64(0)
	if identityConflict {
		candidateReason = conflictReasonIdentity
		candidateExistingEventID = identityExistingEventID
	}
	if err := s.existingCandidateReviewError(ctx, tx, containerID, source, reviewExternalID, payloadHash, candidateExistingEventID, candidateReason); err != nil {
		return 0, 0, err
	}

	if identityConflict {
		if err := ensureValidated(); err != nil {
			return 0, 0, err
		}
		return 0, 0, s.insertOrGetConflictReview(ctx, tx, containerID, authorID, source, sourceRef, reviewExternalID, externalID, ev, canonicalPayload, payloadHash, factDate, identityExistingEventID, conflictReasonIdentity)
	}

	if err := ensureValidated(); err != nil {
		return 0, 0, err
	}

	if !skipLateCheck {
		blockingEventID, late, err := checkLateEvent(ctx, tx.tx, containerID, ev.Type, factDate, ev.DateOnly)
		if err != nil {
			return 0, 0, fmt.Errorf("check late event: %w", err)
		}
		if late {
			return 0, 0, s.insertOrGetConflictReview(ctx, tx, containerID, authorID, source, sourceRef, reviewExternalID, externalID, ev, canonicalPayload, payloadHash, factDate, blockingEventID, conflictReasonLate)
		}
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
	var eventID int64
	err = tx.tx.QueryRow(ctx, insertEventConflictSQL, args...).Scan(&eventID)
	if errors.Is(err, pgx.ErrNoRows) {
		existingID, existingContainerID, existingHash, found, findErr := findExistingEvent(ctx, tx.tx, source, externalID)
		if findErr != nil {
			return 0, 0, fmt.Errorf("lookup raced event identity: %w", findErr)
		}
		if !found {
			return 0, 0, fmt.Errorf("insert container event: conflict without existing row")
		}
		if existingHash == payloadHash && existingContainerID == containerID {
			return 0, 0, ErrDuplicate
		}
		return 0, 0, s.insertOrGetConflictReview(ctx, tx, containerID, authorID, source, sourceRef, externalID, externalID, ev, canonicalPayload, payloadHash, factDate, existingID, conflictReasonIdentity)
	}
	if err != nil {
		return 0, 0, fmt.Errorf("insert container event: %w", err)
	}
	tx.otherMutation = true

	refs := applyAxisRefs(proj.refs, ev.Type, flags.HasActiveLease, eventID, factDate, canonicalAxisState(proj.state), nextState)
	version := proj.version + 1
	if version <= 0 {
		version = 1
	}
	availabilityReason := availabilityReasonForState(nextState, flagsAfterEvent(flags, nextState, ev.Type))
	if err := writeProjection(ctx, tx.tx, containerID, nextState, refs, availabilityReason, version); err != nil {
		return 0, 0, fmt.Errorf("update container projection: %w", err)
	}
	return eventID, nextSeq, nil
}

func findExistingEvent(ctx context.Context, q rowQuerier, source, externalID string) (int64, int64, string, bool, error) {
	var id, containerID int64
	var payloadHash string
	err := q.QueryRow(ctx, findEventBySourceExternalSQL, source, externalID).Scan(&id, &containerID, &payloadHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, 0, "", false, nil
	}
	if err != nil {
		return 0, 0, "", false, err
	}
	return id, containerID, payloadHash, true, nil
}

func (s *Store) insertOrGetConflictReview(ctx context.Context, tx *Tx, containerID, authorID int64, source, sourceRef, reviewExternalID, candidateExternalID string, ev domain.Event, canonicalPayload []byte, payloadHash string, factDate time.Time, existingEventID int64, pendingReason string) error {
	if err := tx.rollbackCommandMutations(ctx); err != nil {
		return fmt.Errorf("rollback mutations before conflict review: %w", err)
	}
	candidateBytes, err := buildCandidatePayload(containerID, authorID, source, sourceRef, candidateExternalID, ev, canonicalPayload, payloadHash, factDate, existingEventID, pendingReason)
	if err != nil {
		return err
	}
	var reviewID int64
	reviewStatus := "pending"
	err = tx.tx.QueryRow(ctx, insertPendingReviewSQL, containerID, string(candidateBytes), source, reviewExternalID).Scan(&reviewID)
	if errors.Is(err, pgx.ErrNoRows) {
		var storedExistingEventID int64
		var storedReason string
		err = tx.tx.QueryRow(ctx, selectReviewByCandidateSQL, containerID, source, reviewExternalID, payloadHash).Scan(&reviewID, &reviewStatus, &storedExistingEventID, &storedReason)
		if storedExistingEventID > 0 {
			existingEventID = storedExistingEventID
		}
		if storedReason != "" {
			pendingReason = storedReason
		}
	}
	if err != nil {
		return fmt.Errorf("insert pending event review: %w", err)
	}
	return finalizeConflictReview(tx, reviewID, reviewStatus, existingEventID, pendingReason)
}

func (s *Store) existingCandidateReviewError(ctx context.Context, tx *Tx, containerID int64, source, reviewExternalID, payloadHash string, existingEventID int64, pendingReason string) error {
	var reviewID, storedExistingEventID int64
	var reviewStatus, storedReason string
	err := tx.tx.QueryRow(ctx, selectReviewByCandidateSQL, containerID, source, reviewExternalID, payloadHash).Scan(&reviewID, &reviewStatus, &storedExistingEventID, &storedReason)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("lookup existing event review: %w", err)
	}
	if storedExistingEventID > 0 {
		existingEventID = storedExistingEventID
	}
	if storedReason != "" {
		pendingReason = storedReason
	}
	if err := tx.rollbackCommandMutations(ctx); err != nil {
		return fmt.Errorf("rollback mutations before existing conflict review: %w", err)
	}
	return finalizeConflictReview(tx, reviewID, reviewStatus, existingEventID, pendingReason)
}

func finalizeConflictReview(tx *Tx, reviewID int64, reviewStatus string, existingEventID int64, reason string) error {
	switch reviewStatus {
	case "pending", "accepted", "rejected":
		// Pending и повтор кандидата меняют не более чем очередь reviews.
	default:
		return fmt.Errorf("%w: review %d has invalid status %q", ErrInvalid, reviewID, reviewStatus)
	}
	tx.conflictReviewInserted = true
	return ConflictError{ReviewID: reviewID, ExistingEventID: existingEventID, Reason: reason, ReviewStatus: reviewStatus}
}

func buildCandidatePayload(containerID, authorID int64, source, sourceRef, candidateExternalID string, ev domain.Event, canonicalPayload []byte, payloadHash string, factDate time.Time, existingEventID int64, pendingReason string) ([]byte, error) {
	candidate := map[string]any{
		"container_id":      containerID,
		"event_type":        string(ev.Type),
		"planned_or_actual": string(ev.Planned),
		"fact_date":         formatFactDate(factDate, ev.DateOnly),
		"date_only":         ev.DateOnly,
		"author_id":         authorID,
		"source":            source,
		"source_ref":        sourceRef,
		"external_id":       candidateExternalID,
		"reason":            ev.Reason,
		"payload":           json.RawMessage(canonicalPayload),
		"payload_hash":      payloadHash,
		"existing_event_id": existingEventID,
		"pending_reason":    pendingReason,
	}
	encoded, err := json.Marshal(candidate)
	if err != nil {
		return nil, fmt.Errorf("%w: encode conflict review payload: %v", ErrInvalid, err)
	}
	return encoded, nil
}

type eventFact struct {
	factDate time.Time
	dateOnly bool
}

func affectedAxes(eventType domain.EventType, hasActiveLease bool) []string {
	switch eventType {
	case domain.EventGateIn:
		if hasActiveLease {
			return []string{"location"}
		}
		return []string{"location", "load"}
	case domain.EventGateOut:
		return []string{"location"}
	case domain.EventTripAssigned, domain.EventTripReleased:
		return []string{"trip"}
	case domain.EventLeaseReturned:
		return []string{"location", "load", "tech"}
	case domain.EventSurveyCompleted, domain.EventRepairDispatched, domain.EventRepairCompleted:
		return []string{"tech"}
	case domain.EventInventoryConfirmed, domain.EventCorrection:
		return []string{"location", "load", "trip", "tech"}
	default:
		return nil
	}
}

func axisRefID(refs axisRefs, axis string) *int64 {
	switch axis {
	case "location":
		return refs.LocationEventID
	case "load":
		return refs.LoadEventID
	case "trip":
		return refs.TripEventID
	case "tech":
		return refs.TechEventID
	default:
		return nil
	}
}

func checkLateEvent(ctx context.Context, q rowQuerier, containerID int64, eventType domain.EventType, factDate time.Time, dateOnly bool) (int64, bool, error) {
	if eventType == domain.EventLeaseIssued {
		return 0, false, nil
	}
	proj, found, err := loadProjection(ctx, q, containerID)
	if err != nil {
		return 0, false, err
	}
	if !found {
		return 0, false, nil
	}
	var hasActiveLease bool
	if eventType == domain.EventGateIn {
		if err := q.QueryRow(ctx, activeLeaseSQL, containerID).Scan(&hasActiveLease); err != nil {
			return 0, false, err
		}
	}
	axes := affectedAxes(eventType, hasActiveLease)
	facts := make(map[int64]eventFact)
	for _, axis := range axes {
		idPtr := axisRefID(proj.refs, axis)
		if idPtr == nil {
			continue
		}
		id := *idPtr
		fact, ok := facts[id]
		if !ok {
			if err := q.QueryRow(ctx, confirmingEventFactSQL, id).Scan(&fact.factDate, &fact.dateOnly); err != nil {
				return 0, false, err
			}
			facts[id] = fact
		}
		if isLateOrAmbiguousFact(factDate, dateOnly, fact.factDate, fact.dateOnly) {
			return id, true, nil
		}
	}
	return 0, false, nil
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

func applyAxisRefs(refs axisRefs, eventType domain.EventType, hasActiveLease bool, eventID int64, at time.Time, prevState, nextState domain.AxisState) axisRefs {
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
	case domain.EventInventoryConfirmed:
		setLocation()
		setLoad()
		setTrip()
		setTech()
	case domain.EventCorrection:
		// CORRECTION is a full typed state, but provenance belongs only to
		// axes whose values actually changed under the container lock.
		// Untouched axes keep their previous source event and timestamp so
		// movement-only corrections preserve technical provenance.
		locationChanged, loadChanged, tripChanged, techChanged := changedCorrectionAxes(prevState, nextState)
		if locationChanged {
			setLocation()
		}
		if loadChanged {
			setLoad()
		}
		if tripChanged {
			setTrip()
		}
		if techChanged {
			setTech()
		}
	}
	return refs
}

func changedCorrectionAxes(prevState, nextState domain.AxisState) (location, load, trip, tech bool) {
	prev := canonicalAxisState(prevState)
	next := canonicalAxisState(nextState)
	location = prev.LocationMode != next.LocationMode ||
		!equalInt64Ptr(prev.FacilityID, next.FacilityID) ||
		!equalInt64Ptr(prev.LastFacilityID, next.LastFacilityID)
	load = prev.LoadStatus != next.LoadStatus
	trip = prev.TripStatus != next.TripStatus || prev.TripNumber != next.TripNumber
	tech = prev.TechCondition != next.TechCondition
	return location, load, trip, tech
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

// ReducedState читает проекцию и флаги одним запросом (без replay журнала).
func (s *Store) ReducedState(ctx context.Context, containerID int64) (domain.AxisState, domain.Flags, error) {
	if s == nil || s.pool == nil {
		return domain.AxisState{}, domain.Flags{}, fmt.Errorf("%w: store is not initialized", ErrInvalid)
	}
	var (
		exists, hasState                                                bool
		locationMode, loadStatus, tripStatus, tripNumber, techCondition string
		facilityID, lastFacilityID                                      *int64
		flags                                                           domain.Flags
	)
	err := s.pool.QueryRow(ctx, selectReducedStateSQL, containerID).Scan(
		&exists, &hasState,
		&locationMode, &facilityID, &lastFacilityID,
		&loadStatus, &tripStatus, &tripNumber, &techCondition,
		&flags.HasActiveLease, &flags.HasActiveRepair,
	)
	if err != nil {
		return domain.AxisState{}, domain.Flags{}, fmt.Errorf("load reduced state snapshot: %w", err)
	}
	if !exists {
		return domain.AxisState{}, domain.Flags{}, fmt.Errorf("%w: container %d", ErrNotFound, containerID)
	}
	var state domain.AxisState
	if hasState {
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
	flags.AwaitingSurvey = state.TechCondition == "awaiting_survey"
	return state, flags, nil
}

// ApplyAcceptedReview применяет решение по pending-записи event_reviews внутри
// Gateway.WithCommand под блокировкой строки containers. Статус и действие
// проверяются до валидации причины и payload: повтор accept без payload или с
// тем же семантическим payload возвращает nil и не меняет исходное решение;
// повтор reject с любой причиной возвращает nil; другой payload и
// противоположное действие возвращают ErrReviewDecided.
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
	if tx.conflictReviewInserted {
		tx.postConflictCall = true
		return fmt.Errorf("%w: review decision after conflict review", ErrInvalid)
	}
	var status string
	var candidateExistingEventID int64
	err := tx.tx.QueryRow(ctx, lockReviewSQL, reviewID, tx.containerID).Scan(&status, &candidateExistingEventID)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: review %d for container %d", ErrNotFound, reviewID, tx.containerID)
	}
	if err != nil {
		return fmt.Errorf("lock review %d: %w", reviewID, err)
	}
	switch status {
	case "accepted":
		if !accept {
			return fmt.Errorf("%w: review %d is already accepted", ErrReviewDecided, reviewID)
		}
		if isBlankCorrectionPayload(correctionPayload) {
			return nil
		}
		if _, err := canonicalCorrectionPayload(correctionPayload); err != nil {
			return fmt.Errorf("%w: review %d accepted with a malformed or empty correction payload", ErrReviewDecided, reviewID)
		}
		var storedPayload []byte
		err := tx.tx.QueryRow(ctx, acceptedCorrectionPayloadSQL, reviewID, tx.containerID).Scan(&storedPayload)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: review %d has no accepted correction event", ErrReviewDecided, reviewID)
		}
		if err != nil {
			return fmt.Errorf("read accepted correction for review %d: %w", reviewID, err)
		}
		matches, err := acceptedCorrectionPayloadMatches(storedPayload, correctionPayload)
		if err != nil {
			return fmt.Errorf("compare accepted correction for review %d: %w", reviewID, err)
		}
		if !matches {
			return fmt.Errorf("%w: review %d accepted with a different correction payload", ErrReviewDecided, reviewID)
		}
		return nil
	case "rejected":
		if !accept {
			return nil
		}
		return fmt.Errorf("%w: review %d is already rejected", ErrReviewDecided, reviewID)
	case "pending":
	default:
		return fmt.Errorf("%w: review %d has invalid status %q", ErrInvalid, reviewID, status)
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return fmt.Errorf("%w: review reason is required", ErrInvalid)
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
	var parsedCorrection domain.CorrectionPayload
	if err := json.Unmarshal(canonicalCorrection, &parsedCorrection); err != nil {
		return fmt.Errorf("%w: invalid correction payload: %v", ErrInvalid, err)
	}
	if parsedCorrection.TargetEventID <= 0 {
		return fmt.Errorf("%w: correction target_event_id must be positive", ErrInvalid)
	}
	if candidateExistingEventID > 0 && parsedCorrection.TargetEventID != candidateExistingEventID {
		return fmt.Errorf("%w: correction target_event_id %d must match conflict source event %d", ErrInvalid, parsedCorrection.TargetEventID, candidateExistingEventID)
	}
	var targetExists int
	err = tx.tx.QueryRow(ctx, `SELECT 1 FROM container_events WHERE id = $1 AND container_id = $2`, parsedCorrection.TargetEventID, tx.containerID).Scan(&targetExists)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: correction target event %d not found for container %d", ErrInvalid, parsedCorrection.TargetEventID, tx.containerID)
	}
	if err != nil {
		return fmt.Errorf("check correction target event %d: %w", parsedCorrection.TargetEventID, err)
	}
	correctionEvent := domain.Event{
		Type:     domain.EventCorrection,
		Planned:  domain.Actual,
		FactDate: time.Now().UTC(),
		DateOnly: false,
		Reason:   reason,
		Payload:  json.RawMessage(canonicalCorrection),
	}
	reviewRef := fmt.Sprintf("review:%d", reviewID)
	eventID, _, err := s.appendEvent(ctx, tx, tx.containerID, reviewerID, "form", reviewRef, reviewRef, correctionEvent, true)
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
	expectedState, expectedRefs, expectedFlags, err := replayJournal(containerID, events)
	if err != nil {
		rollback()
		return false, err
	}
	expectedAvailabilityReason := availabilityReasonForState(expectedState, expectedFlags)
	if !found {
		restoredVersion := int64(len(events))
		if restoredVersion < 1 {
			restoredVersion = 1
		}
		if err := writeProjection(ctx, pgxTx, containerID, expectedState, expectedRefs, expectedAvailabilityReason, restoredVersion); err != nil {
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
	if projectionMatches(proj, expectedState, expectedRefs, expectedAvailabilityReason) {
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
	if err := writeProjection(ctx, pgxTx, containerID, expectedState, expectedRefs, expectedAvailabilityReason, version); err != nil {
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

// flagsAfterEvent обновляет флаги, которые reducer получил до перехода,
// для вычисления базовой доступности нового состояния и при replay.
func flagsAfterEvent(flags domain.Flags, state domain.AxisState, eventType domain.EventType) domain.Flags {
	flags.AwaitingSurvey = state.TechCondition == "awaiting_survey"
	switch eventType {
	case domain.EventLeaseIssued:
		flags.HasActiveLease = true
	case domain.EventLeaseReturned:
		flags.HasActiveLease = false
	case domain.EventRepairDispatched:
		flags.HasActiveRepair = true
	case domain.EventRepairCompleted:
		flags.HasActiveRepair = false
	}
	return flags
}

func replayJournal(containerID int64, events []journalEvent) (domain.AxisState, axisRefs, domain.Flags, error) {
	var cur domain.AxisState
	var refs axisRefs
	var flags domain.Flags
	for _, je := range events {
		prev := canonicalAxisState(cur)
		next, err := domain.Reduce(cur, je.event, flags)
		if err != nil {
			return domain.AxisState{}, axisRefs{}, domain.Flags{}, fmt.Errorf("replay container %d event %d: %w", containerID, je.id, err)
		}
		nextCanonical := canonicalAxisState(next)
		cur = next
		at := je.event.FactDate
		if at.IsZero() {
			at = je.recordedAt
		}
		refs = applyAxisRefs(refs, je.event.Type, flags.HasActiveLease, je.id, at, prev, nextCanonical)
		flags = flagsAfterEvent(flags, nextCanonical, je.event.Type)
	}
	return canonicalAxisState(cur), refs, flags, nil
}

func projectionMatches(p projection, state domain.AxisState, refs axisRefs, availabilityReason string) bool {
	if p.availabilityReason != availabilityReason {
		return false
	}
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
