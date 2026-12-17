package containers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go/modules/postgres"

	"kudabox/internal/domain"
)

var (
	testPool *pgxpool.Pool
	testPG   *postgres.PostgresContainer
)

func TestMain(m *testing.M) {
	ctx := context.Background()
	dsn := os.Getenv("KUDABOX_TEST_DSN")
	if dsn == "" {
		ctr, err := postgres.Run(ctx, "postgres:16-alpine",
			postgres.WithDatabase("kudabox_test"),
			postgres.WithUsername("kudabox"),
			postgres.WithPassword("kudabox"),
			postgres.BasicWaitStrategies(),
		)
		if err != nil {
			fmt.Fprintf(os.Stderr, "start postgres container: %v\n", err)
			os.Exit(1)
		}
		testPG = ctr
		dsn, err = ctr.ConnectionString(ctx, "sslmode=disable")
		if err != nil {
			fmt.Fprintf(os.Stderr, "postgres connection string: %v\n", err)
			_ = ctr.Terminate(ctx)
			os.Exit(1)
		}
	}
	pool, err := openTestPool(ctx, dsn)
	if err != nil {
		fmt.Fprintf(os.Stderr, "connect postgres: %v\n", err)
		if testPG != nil {
			_ = testPG.Terminate(context.Background())
		}
		os.Exit(1)
	}
	if err := prepareTestDatabase(ctx, pool); err != nil {
		fmt.Fprintf(os.Stderr, "prepare test database: %v\n", err)
		pool.Close()
		if testPG != nil {
			_ = testPG.Terminate(context.Background())
		}
		os.Exit(1)
	}
	testPool = pool
	code := m.Run()
	pool.Close()
	if testPG != nil {
		_ = testPG.Terminate(context.Background())
	}
	os.Exit(code)
}

func openTestPool(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	deadline := time.Now().Add(30 * time.Second)
	var lastErr error
	for {
		pool, err := pgxpool.New(ctx, dsn)
		if err != nil {
			return nil, err
		}
		pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err = pool.Ping(pingCtx)
		cancel()
		if err == nil {
			return pool, nil
		}
		pool.Close()
		lastErr = err
		if time.Now().After(deadline) {
			return nil, lastErr
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func prepareTestDatabase(ctx context.Context, pool *pgxpool.Pool) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "DROP SCHEMA IF EXISTS public CASCADE"); err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, "CREATE SCHEMA public"); err != nil {
		return err
	}
	paths := []string{
		filepath.Join("..", "db", "migrations", "0001_schema.sql"),
		filepath.Join("..", "db", "migrations", "0002_seed_users_facilities.sql"),
		filepath.Join("..", "db", "migrations", "0003_gateway_schema.sql"),
		filepath.Join("..", "db", "migrations", "0004_review_dedup.sql"),
		filepath.Join("..", "db", "migrations", "0005_ai_audit.sql"),
	}
	for _, path := range paths {
		sql, err := readMigrationUp(path)
		if err != nil {
			return err
		}
		if _, err := conn.Conn().PgConn().Exec(ctx, sql).ReadAll(); err != nil {
			return fmt.Errorf("apply %s: %w", path, err)
		}
	}
	return nil
}

func readMigrationUp(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	text := string(data)
	if i := strings.Index(text, "-- +goose Down"); i >= 0 {
		text = text[:i]
	}
	var b strings.Builder
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "-- +goose ") {
			continue
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String(), nil
}

type testEnv struct {
	t                *testing.T
	pool             *pgxpool.Pool
	store            *Store
	gateway          *Gateway
	dispatcherID     int64
	leaseManagerID   int64
	terminalWorkerID int64
	accountantID     int64
	facilityNorthID  int64
	facilitySouthID  int64
	depoID           int64
	contractorID     int64
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	ctx := context.Background()
	_, err := testPool.Exec(ctx, `TRUNCATE TABLE import_rows, import_batches, photos, surveys, exchange_record_history, exchange_records, accruals, leases, repair_jobs, event_reviews, container_state, container_events, containers RESTART IDENTITY CASCADE`)
	if err != nil {
		t.Fatalf("truncate mutable tables: %v", err)
	}
	store := NewStore(testPool)
	env := &testEnv{
		t:       t,
		pool:    testPool,
		store:   store,
		gateway: NewGateway(testPool, store),
	}
	env.dispatcherID = env.lookupUser("dispatcher")
	env.leaseManagerID = env.lookupUser("lease_mgr")
	env.terminalWorkerID = env.lookupUser("terminal")
	env.accountantID = env.lookupUser("accountant")
	env.facilityNorthID = env.lookupFacility("terminal-severny")
	env.facilitySouthID = env.lookupFacility("terminal-yuzhny")
	env.depoID = env.lookupFacility("depo-vostochnoe")
	env.contractorID = env.lookupFacility("contractor-severny")
	return env
}

func (e *testEnv) lookupUser(username string) int64 {
	e.t.Helper()
	var id int64
	if err := e.pool.QueryRow(context.Background(), `SELECT id FROM users WHERE username = $1`, username).Scan(&id); err != nil {
		e.t.Fatalf("lookup user %s: %v", username, err)
	}
	return id
}

func (e *testEnv) lookupFacility(name string) int64 {
	e.t.Helper()
	var id int64
	if err := e.pool.QueryRow(context.Background(), `SELECT id FROM facilities WHERE name_normalized = $1`, name).Scan(&id); err != nil {
		e.t.Fatalf("lookup facility %s: %v", name, err)
	}
	return id
}

func (e *testEnv) createContainer(number string) int64 {
	e.t.Helper()
	var id int64
	err := e.pool.QueryRow(context.Background(), `INSERT INTO containers (container_number, size_type_code) VALUES ($1, '22G1') RETURNING id`, number).Scan(&id)
	if err != nil {
		e.t.Fatalf("create container %s: %v", number, err)
	}
	return id
}

func (e *testEnv) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), sql, args...); err != nil {
		e.t.Fatalf("exec %q: %v", sql, err)
	}
}

func (e *testEnv) count(query string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		e.t.Fatalf("count query %q: %v", query, err)
	}
	return n
}

func (e *testEnv) appendEvent(containerID int64, actor Actor, authorID int64, source, sourceRef, externalID string, ev domain.Event) (int64, int, error) {
	ctx := context.Background()
	var eventID int64
	var seq int
	err := e.gateway.WithCommand(ctx, containerID, actor, func(tx *Tx, locked Container) error {
		var appendErr error
		eventID, seq, appendErr = e.store.AppendEvent(ctx, tx, locked.ID, authorID, source, sourceRef, externalID, ev)
		return appendErr
	})
	return eventID, seq, err
}

type projectionSnapshot struct {
	LocationMode       string
	FacilityID         *int64
	LastFacilityID     *int64
	LocationEventID    *int64
	LocationAt         *time.Time
	LoadStatus         string
	LoadEventID        *int64
	LoadAt             *time.Time
	TripStatus         string
	TripNumber         string
	TripEventID        *int64
	TripAt             *time.Time
	TechCondition      string
	TechEventID        *int64
	TechAt             *time.Time
	AvailabilityReason string
	Version            int64
}

func (e *testEnv) projection(containerID int64) (projectionSnapshot, bool) {
	e.t.Helper()
	var s projectionSnapshot
	err := e.pool.QueryRow(context.Background(), `
		SELECT location_mode, facility_id, last_facility_id, location_event_id, location_at,
		       load_status, load_event_id, load_at,
		       trip_status, trip_number, trip_event_id, trip_at,
		       tech_condition, tech_event_id, tech_at,
		       availability_reason, version
		FROM container_state WHERE container_id = $1`, containerID).Scan(
		&s.LocationMode, &s.FacilityID, &s.LastFacilityID, &s.LocationEventID, &s.LocationAt,
		&s.LoadStatus, &s.LoadEventID, &s.LoadAt,
		&s.TripStatus, &s.TripNumber, &s.TripEventID, &s.TripAt,
		&s.TechCondition, &s.TechEventID, &s.TechAt,
		&s.AvailabilityReason, &s.Version,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, false
	}
	if err != nil {
		e.t.Fatalf("load projection: %v", err)
	}
	return s, true
}

func (e *testEnv) assertAvailability(containerID int64, want string) {
	e.t.Helper()
	var got string
	if err := e.pool.QueryRow(context.Background(), `SELECT availability_reason FROM container_availability WHERE container_id=$1`, containerID).Scan(&got); err != nil || got != want {
		e.t.Fatalf("effective availability = %q, %v; want %q", got, err, want)
	}
}

type reviewSnapshot struct {
	Status          string
	ReviewedBy      *int64
	ReviewedAt      *time.Time
	Reason          string
	AcceptedEventID *int64
}

func (e *testEnv) review(reviewID int64) reviewSnapshot {
	e.t.Helper()
	var s reviewSnapshot
	err := e.pool.QueryRow(context.Background(), `SELECT status, reviewed_by, reviewed_at, reason, accepted_event_id FROM event_reviews WHERE id = $1`, reviewID).Scan(&s.Status, &s.ReviewedBy, &s.ReviewedAt, &s.Reason, &s.AcceptedEventID)
	if err != nil {
		e.t.Fatalf("load review %d: %v", reviewID, err)
	}
	return s
}

func testInt64PtrEqual(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func testTimePtrEqual(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

func assertProjectionEqual(t *testing.T, got, want projectionSnapshot, compareVersion bool) {
	t.Helper()
	if got.LocationMode != want.LocationMode || got.LoadStatus != want.LoadStatus ||
		got.TripStatus != want.TripStatus || got.TripNumber != want.TripNumber ||
		got.TechCondition != want.TechCondition {
		t.Fatalf("projection axes mismatch:\n got=%+v\nwant=%+v", got, want)
	}
	if !testInt64PtrEqual(got.FacilityID, want.FacilityID) ||
		!testInt64PtrEqual(got.LastFacilityID, want.LastFacilityID) ||
		!testInt64PtrEqual(got.LocationEventID, want.LocationEventID) ||
		!testInt64PtrEqual(got.LoadEventID, want.LoadEventID) ||
		!testInt64PtrEqual(got.TripEventID, want.TripEventID) ||
		!testInt64PtrEqual(got.TechEventID, want.TechEventID) {
		t.Fatalf("projection ids mismatch:\n got=%+v\nwant=%+v", got, want)
	}
	if !testTimePtrEqual(got.LocationAt, want.LocationAt) ||
		!testTimePtrEqual(got.LoadAt, want.LoadAt) ||
		!testTimePtrEqual(got.TripAt, want.TripAt) ||
		!testTimePtrEqual(got.TechAt, want.TechAt) {
		t.Fatalf("projection timestamps mismatch:\n got=%+v\nwant=%+v", got, want)
	}
	if got.AvailabilityReason != want.AvailabilityReason {
		t.Fatalf("availability_reason = %q, want %q", got.AvailabilityReason, want.AvailabilityReason)
	}
	if compareVersion && got.Version != want.Version {
		t.Fatalf("projection version = %d, want %d", got.Version, want.Version)
	}
}

func assertAxisStateEqual(t *testing.T, got, want domain.AxisState) {
	t.Helper()
	if got.LocationMode != want.LocationMode || got.LoadStatus != want.LoadStatus ||
		got.TripStatus != want.TripStatus || got.TripNumber != want.TripNumber ||
		got.TechCondition != want.TechCondition ||
		!testInt64PtrEqual(got.FacilityID, want.FacilityID) ||
		!testInt64PtrEqual(got.LastFacilityID, want.LastFacilityID) {
		t.Fatalf("axis state = %+v, want %+v", got, want)
	}
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func gateInEvent(facilityID int64, load string, fact time.Time) domain.Event {
	return domain.Event{
		Type:     domain.EventGateIn,
		Planned:  domain.Actual,
		FactDate: fact,
		Reason:   "gate in",
		Payload:  mustJSON(domain.GateInPayload{FacilityID: facilityID, LoadStatus: load}),
	}
}

func TestAppendGateInUpdatesProjection(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	cid := env.createContainer("CSQU3054383")
	actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
	fact := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	ev := gateInEvent(env.facilityNorthID, "full", fact)
	eventID, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "form", "form:gate-in:1", "form:gate-in:1", ev)
	if err != nil {
		t.Fatalf("append gate in: %v", err)
	}
	if eventID <= 0 || seq != 1 {
		t.Fatalf("eventID=%d seq=%d, want >0 and 1", eventID, seq)
	}
	snap, ok := env.projection(cid)
	if !ok {
		t.Fatal("projection row missing after gate in")
	}
	want := projectionSnapshot{
		LocationMode:       "at_facility",
		FacilityID:         &env.facilityNorthID,
		LastFacilityID:     &env.facilityNorthID,
		LocationEventID:    &eventID,
		LocationAt:         &fact,
		LoadStatus:         "full",
		LoadEventID:        &eventID,
		LoadAt:             &fact,
		TripStatus:         "none",
		TripNumber:         "",
		TechCondition:      "unknown",
		AvailabilityReason: "needs_review",
		Version:            1,
	}
	assertProjectionEqual(t, snap, want, true)

	var storedSeq int
	var storedSource, storedRef, storedExternal, storedPlanned, storedReason, storedHash string
	var storedFact time.Time
	var payload []byte
	err = env.pool.QueryRow(ctx, `SELECT append_seq, source, COALESCE(source_ref, ''), external_id, planned_or_actual, fact_date, reason, payload, payload_hash FROM container_events WHERE id = $1`, eventID).Scan(&storedSeq, &storedSource, &storedRef, &storedExternal, &storedPlanned, &storedFact, &storedReason, &payload, &storedHash)
	if err != nil {
		t.Fatalf("load event: %v", err)
	}
	if storedSeq != 1 || storedSource != "form" || storedRef != "form:gate-in:1" || storedExternal != "form:gate-in:1" || storedPlanned != "actual" || !storedFact.Equal(fact) || storedReason != "gate in" || len(storedHash) != 64 {
		t.Fatalf("stored event mismatch: seq=%d source=%q ref=%q external=%q planned=%q fact=%v reason=%q hash=%q", storedSeq, storedSource, storedRef, storedExternal, storedPlanned, storedFact, storedReason, storedHash)
	}
	var payloadObj map[string]any
	if err := json.Unmarshal(payload, &payloadObj); err != nil {
		t.Fatalf("stored payload is not JSON object: %v", err)
	}
	if payloadObj["facility_id"] != float64(env.facilityNorthID) || payloadObj["load_status"] != "full" {
		t.Fatalf("stored payload = %v", payloadObj)
	}
}

func TestAppendDuplicateAndConflictCreateReviewWithoutProjectionChange(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	cid := env.createContainer("CSQU3054383")
	actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
	fact := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	ev := gateInEvent(env.facilityNorthID, "full", fact)
	eventID, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:1", "row-1", ev)
	if err != nil || eventID <= 0 || seq != 1 {
		t.Fatalf("first append: id=%d seq=%d err=%v", eventID, seq, err)
	}
	before, ok := env.projection(cid)
	if !ok {
		t.Fatal("projection missing")
	}

	dupID, dupSeq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:1", "row-1", ev)
	if !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate append error = %v, want ErrDuplicate", err)
	}
	if dupID != 0 || dupSeq != 0 {
		t.Fatalf("duplicate append returned id=%d seq=%d, want 0,0", dupID, dupSeq)
	}
	if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 1 {
		t.Fatalf("events after duplicate = %d, want 1", n)
	}
	if n := env.count(`SELECT COALESCE(MAX(append_seq), 0) FROM container_events WHERE container_id = $1`, cid); n != 1 {
		t.Fatalf("max append_seq after duplicate = %d, want 1", n)
	}
	if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 0 {
		t.Fatalf("reviews after duplicate = %d, want 0", n)
	}

	conflictEv := gateInEvent(env.facilitySouthID, "empty", fact.Add(time.Hour))
	conflictID, conflictSeq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:1", "row-1", conflictEv)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("conflict append error = %v, want ErrConflict", err)
	}
	var conflictErr ConflictError
	if !errors.As(err, &conflictErr) || conflictErr.ReviewID <= 0 || conflictErr.ExistingEventID != eventID || conflictErr.Reason != "external_id_conflict" {
		t.Fatalf("conflict error details = %+v (err=%v)", conflictErr, err)
	}
	if conflictID != 0 || conflictSeq != 0 {
		t.Fatalf("conflict append returned id=%d seq=%d, want 0,0", conflictID, conflictSeq)
	}
	if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 1 {
		t.Fatalf("events after conflict = %d, want 1", n)
	}
	if n := env.count(`SELECT COALESCE(MAX(append_seq), 0) FROM container_events WHERE container_id = $1`, cid); n != 1 {
		t.Fatalf("max append_seq after conflict = %d, want 1", n)
	}
	if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1 AND source = 'import' AND external_id = ''`, cid); n != 0 {
		t.Fatalf("blank-key import events = %d, want 0", n)
	}
	if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1 AND status = 'pending'`, cid); n != 1 {
		t.Fatalf("pending reviews = %d, want 1", n)
	}

	var reviewID int64
	var reviewContainer int64
	var candidateBytes []byte
	var reviewSource, reviewExternal, reviewStatus string
	var reviewedBy *int64
	var reviewedAt *time.Time
	var acceptedEventID *int64
	err = env.pool.QueryRow(ctx, `SELECT id, container_id, candidate_payload, source, external_id, status, reviewed_by, reviewed_at, accepted_event_id FROM event_reviews WHERE container_id = $1 ORDER BY id LIMIT 1`, cid).Scan(&reviewID, &reviewContainer, &candidateBytes, &reviewSource, &reviewExternal, &reviewStatus, &reviewedBy, &reviewedAt, &acceptedEventID)
	if err != nil {
		t.Fatalf("load review: %v", err)
	}
	if reviewID != conflictErr.ReviewID {
		t.Fatalf("conflict review id = %d, want %d", conflictErr.ReviewID, reviewID)
	}
	if reviewContainer != cid || reviewSource != "import" || reviewExternal != "row-1" || reviewStatus != "pending" || reviewedBy != nil || reviewedAt != nil || acceptedEventID != nil {
		t.Fatalf("review fields mismatch: container=%d source=%q external=%q status=%q reviewedBy=%v reviewedAt=%v acceptedEventID=%v", reviewContainer, reviewSource, reviewExternal, reviewStatus, reviewedBy, reviewedAt, acceptedEventID)
	}
	var candidate map[string]any
	if err := json.Unmarshal(candidateBytes, &candidate); err != nil {
		t.Fatalf("candidate_payload is not JSON object: %v", err)
	}
	if candidate["event_type"] != "GATE_IN" || candidate["planned_or_actual"] != "actual" || candidate["source"] != "import" || candidate["external_id"] != "row-1" || candidate["reason"] != conflictEv.Reason {
		t.Fatalf("candidate_payload fields mismatch: %v", candidate)
	}
	if candidate["fact_date"] == nil || candidate["fact_date"] == "" || candidate["payload_hash"] == "" || candidate["author_id"] == nil {
		t.Fatalf("candidate_payload missing event fields: %v", candidate)
	}
	payloadObj, ok := candidate["payload"].(map[string]any)
	if !ok || payloadObj["facility_id"] != float64(env.facilitySouthID) || payloadObj["load_status"] != "empty" {
		t.Fatalf("candidate_payload.payload = %v", candidate["payload"])
	}
	if candidate["pending_reason"] != "external_id_conflict" {
		t.Fatalf("candidate_payload pending_reason = %v, want external_id_conflict", candidate["pending_reason"])
	}

	repeatID, repeatSeq, repeatErr := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:1", "row-1", conflictEv)
	if !errors.Is(repeatErr, ErrConflict) {
		t.Fatalf("repeated conflict error = %v, want ErrConflict", repeatErr)
	}
	if repeatID != 0 || repeatSeq != 0 {
		t.Fatalf("repeated conflict returned id=%d seq=%d, want 0,0", repeatID, repeatSeq)
	}
	var repeatConflictErr ConflictError
	if !errors.As(repeatErr, &repeatConflictErr) || repeatConflictErr.ReviewID != reviewID || repeatConflictErr.ExistingEventID != eventID || repeatConflictErr.Reason != "external_id_conflict" {
		t.Fatalf("repeated conflict details = %+v (err=%v), want same review %d", repeatConflictErr, repeatErr, reviewID)
	}
	if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1 AND status = 'pending'`, cid); n != 1 {
		t.Fatalf("pending reviews after repeated conflict = %d, want 1", n)
	}
	if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 1 {
		t.Fatalf("events after repeated conflict = %d, want 1", n)
	}
	after, ok := env.projection(cid)
	if !ok {
		t.Fatal("projection missing after conflict")
	}
	assertProjectionEqual(t, after, before, true)
}

func TestConflictReviewRequiresCleanConflictPath(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	cid := env.createContainer("CSQU3054383")
	actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
	fact := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	if _, _, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:1", "row-clean", inventoryConfirmedEvent(env.facilityNorthID, "full", "ok", fact)); err != nil {
		t.Fatalf("seed event: %v", err)
	}
	before, ok := env.projection(cid)
	if !ok || before.AvailabilityReason != "" {
		t.Fatalf("seed projection = %+v (ok=%v), want clean availability", before, ok)
	}
	conflictEv := gateInEvent(env.facilitySouthID, "empty", fact.Add(time.Hour))

	err := env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
		_, _, appendErr := env.store.AppendEvent(ctx, tx, locked.ID, env.dispatcherID, "import", "sheet:2", "row-clean", conflictEv)
		if !errors.Is(appendErr, ErrConflict) {
			return fmt.Errorf("AppendEvent error = %v, want ErrConflict", appendErr)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO import_batches (kind, file_sha256, uploaded_by) VALUES ('registry', repeat('b', 64), $1)`, env.dispatcherID); err != nil {
			return err
		}
		return appendErr
	})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("WithCommand error = %v, want ErrInvalid (rolled-back conflict)", err)
	}
	var rolledBackConflict ConflictError
	if errors.As(err, &rolledBackConflict) {
		t.Fatalf("WithCommand returned ConflictError with rolled-back review: %+v", rolledBackConflict)
	}
	if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 0 {
		t.Fatalf("reviews after conflict+other write = %d, want 0 (rolled back)", n)
	}
	if n := env.count(`SELECT count(*) FROM import_batches`); n != 0 {
		t.Fatalf("import_batches after rollback = %d, want 0", n)
	}
	if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 1 {
		t.Fatalf("events after conflict+other write = %d, want 1", n)
	}
	after, _ := env.projection(cid)
	assertProjectionEqual(t, after, before, true)
	if after.AvailabilityReason != "" {
		t.Fatalf("availability after rollback = %q, want empty", after.AvailabilityReason)
	}

	otherErr := errors.New("callback failed after conflict")
	err = env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
		_, _, appendErr := env.store.AppendEvent(ctx, tx, locked.ID, env.dispatcherID, "import", "sheet:3", "row-clean", conflictEv)
		if !errors.Is(appendErr, ErrConflict) {
			return fmt.Errorf("AppendEvent error = %v, want ErrConflict", appendErr)
		}
		return otherErr
	})
	if !errors.Is(err, otherErr) {
		t.Fatalf("WithCommand error = %v, want %v", err, otherErr)
	}
	if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 0 {
		t.Fatalf("reviews after conflict+callback error = %d, want 0 (rolled back)", n)
	}
	afterCallbackErr, _ := env.projection(cid)
	assertProjectionEqual(t, afterCallbackErr, before, true)
	if afterCallbackErr.AvailabilityReason != "" {
		t.Fatalf("availability after callback error = %q, want empty", afterCallbackErr.AvailabilityReason)
	}
}

func assertReviewSnapshotEqual(t *testing.T, got, want reviewSnapshot) {
	t.Helper()
	if !testReviewEqual(got, want) {
		t.Fatalf("review snapshot = %+v, want %+v", got, want)
	}
}

func testReviewEqual(a, b reviewSnapshot) bool {
	return a.Status == b.Status && a.Reason == b.Reason &&
		testInt64PtrEqual(a.ReviewedBy, b.ReviewedBy) &&
		testTimePtrEqual(a.ReviewedAt, b.ReviewedAt) &&
		testInt64PtrEqual(a.AcceptedEventID, b.AcceptedEventID)
}

func TestApplyAcceptedReviewAcceptIdempotencyAndOppositeDecision(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	cid := env.createContainer("CSQU3054383")
	actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
	fact := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	origID, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:1", "row-accept", gateInEvent(env.facilityNorthID, "full", fact))
	if err != nil || origID <= 0 || seq != 1 {
		t.Fatalf("seed event: id=%d seq=%d err=%v", origID, seq, err)
	}
	conflictEv := gateInEvent(env.facilitySouthID, "empty", fact.Add(time.Hour))
	_, _, err = env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:1", "row-accept", conflictEv)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("conflict append error = %v, want ErrConflict", err)
	}
	var reviewID int64
	if err := env.pool.QueryRow(ctx, `SELECT id FROM event_reviews WHERE container_id = $1 AND status = 'pending'`, cid).Scan(&reviewID); err != nil {
		t.Fatalf("load pending review id: %v", err)
	}
	beforeAccept, _ := env.projection(cid)
	if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 1 {
		t.Fatalf("events after pending review = %d, want 1", n)
	}
	if n := env.count(`SELECT count(*) FROM leases WHERE container_id = $1`, cid); n != 0 {
		t.Fatalf("leases after pending review = %d, want 0", n)
	}
	if n := env.count(`SELECT count(*) FROM accruals`); n != 0 {
		t.Fatalf("accruals after pending review = %d, want 0", n)
	}

	correction := domain.CorrectionPayload{
		TargetEventID:  origID,
		LocationMode:   "at_facility",
		FacilityID:     &env.facilitySouthID,
		LastFacilityID: &env.facilitySouthID,
		LoadStatus:     "empty",
		TripStatus:     "none",
		TripNumber:     "",
		TechCondition:  "ok",
	}
	payload := mustJSON(correction)
	reason := "confirmed operational correction"
	accept := func() error {
		return env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
			return env.store.ApplyAcceptedReview(ctx, tx, reviewID, env.dispatcherID, true, reason, payload)
		})
	}
	if err := accept(); err != nil {
		t.Fatalf("accept review: %v", err)
	}

	var corrID int64
	var corrSeq int
	var corrType, corrPlanned, corrSource, corrRef, corrExternal, corrReason string
	var corrFact time.Time
	var corrPayload []byte
	err = env.pool.QueryRow(ctx, `SELECT id, append_seq, event_type, planned_or_actual, source, COALESCE(source_ref, ''), external_id, reason, fact_date, payload FROM container_events WHERE container_id = $1 AND event_type = 'CORRECTION'`, cid).Scan(&corrID, &corrSeq, &corrType, &corrPlanned, &corrSource, &corrRef, &corrExternal, &corrReason, &corrFact, &corrPayload)
	if err != nil {
		t.Fatalf("load correction event: %v", err)
	}
	wantRef := fmt.Sprintf("review:%d", reviewID)
	wantExternal := fmt.Sprintf("review:%d", reviewID)
	if corrID <= 0 || corrSeq != 2 || corrType != "CORRECTION" || corrPlanned != "actual" || corrSource != "form" || corrRef != wantRef || corrExternal != wantExternal || corrReason != reason || corrFact.IsZero() {
		t.Fatalf("correction event mismatch: id=%d seq=%d type=%q planned=%q source=%q ref=%q external=%q reason=%q fact=%v", corrID, corrSeq, corrType, corrPlanned, corrSource, corrRef, corrExternal, corrReason, corrFact)
	}
	var corrPayloadObj map[string]any
	if err := json.Unmarshal(corrPayload, &corrPayloadObj); err != nil {
		t.Fatalf("correction payload not JSON object: %v", err)
	}
	if corrPayloadObj["target_event_id"] != float64(origID) || corrPayloadObj["load_status"] != "empty" || corrPayloadObj["tech_condition"] != "ok" {
		t.Fatalf("correction payload = %v", corrPayloadObj)
	}

	gotReview := env.review(reviewID)
	if gotReview.Status != "accepted" || gotReview.Reason != reason ||
		!testInt64PtrEqual(gotReview.ReviewedBy, &env.dispatcherID) ||
		!testInt64PtrEqual(gotReview.AcceptedEventID, &corrID) ||
		gotReview.ReviewedAt == nil {
		t.Fatalf("accepted review = %+v", gotReview)
	}
	accepted := gotReview

	afterAccept, _ := env.projection(cid)
	wantProjection := projectionSnapshot{
		LocationMode:    "at_facility",
		FacilityID:      &env.facilitySouthID,
		LastFacilityID:  &env.facilitySouthID,
		LocationEventID: &corrID,
		LocationAt:      &corrFact,
		LoadStatus:      "empty",
		LoadEventID:     &corrID,
		LoadAt:          &corrFact,
		TripStatus:      "none",
		TripNumber:      "",
		TripEventID:     nil,
		TripAt:          nil,
		TechCondition:   "ok",
		TechEventID:     &corrID,
		TechAt:          &corrFact,
		Version:         2,
	}
	assertProjectionEqual(t, afterAccept, wantProjection, true)
	if afterAccept.Version != beforeAccept.Version+1 {
		t.Fatalf("projection version after accept = %d, want %d", afterAccept.Version, beforeAccept.Version+1)
	}
	if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 2 {
		t.Fatalf("events after accept = %d, want 2", n)
	}

	if err := accept(); err != nil {
		t.Fatalf("replay accept: %v", err)
	}
	if rev := env.review(reviewID); !testReviewEqual(rev, accepted) {
		t.Fatalf("review changed on replay accept: got=%+v want=%+v", rev, accepted)
	}
	afterReplay, _ := env.projection(cid)
	assertProjectionEqual(t, afterReplay, afterAccept, true)
	if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 2 {
		t.Fatalf("events after replay accept = %d, want 2", n)
	}
	if n := env.count(`SELECT COALESCE(MAX(append_seq), 0) FROM container_events WHERE container_id = $1`, cid); n != 2 {
		t.Fatalf("max append_seq after replay accept = %d, want 2", n)
	}

	changed := correctionPayloadFor(origID, env.facilityNorthID, "full", "ok")
	if err := env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
		return env.store.ApplyAcceptedReview(ctx, tx, reviewID, env.dispatcherID, true, reason, changed)
	}); !errors.Is(err, ErrReviewDecided) {
		t.Fatalf("accept replay with different correction = %v, want ErrReviewDecided", err)
	}

	if err := env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
		return env.store.ApplyAcceptedReview(ctx, tx, reviewID, env.dispatcherID, true, "   ", nil)
	}); err != nil {
		t.Fatalf("replay accept with blank reason: %v", err)
	}
	if rev := env.review(reviewID); !testReviewEqual(rev, accepted) {
		t.Fatalf("review changed on blank replay accept: got=%+v want=%+v", rev, accepted)
	}
	if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 2 {
		t.Fatalf("events after blank replay accept = %d, want 2", n)
	}

	err = env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
		return env.store.ApplyAcceptedReview(ctx, tx, reviewID, env.dispatcherID, false, "   ", nil)
	})
	if !errors.Is(err, ErrReviewDecided) {
		t.Fatalf("reject after accept error = %v, want ErrReviewDecided", err)
	}
	if rev := env.review(reviewID); !testReviewEqual(rev, accepted) {
		t.Fatalf("review changed on opposite action: got=%+v want=%+v", rev, accepted)
	}
	if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 2 {
		t.Fatalf("events after opposite action = %d, want 2", n)
	}
	afterOpposite, _ := env.projection(cid)
	assertProjectionEqual(t, afterOpposite, afterAccept, true)
}

func TestApplyReviewRejectIdempotencyAndOppositeDecision(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	cid := env.createContainer("CSQU3054383")
	actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
	fact := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	origID, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:1", "row-reject", gateInEvent(env.facilityNorthID, "full", fact))
	if err != nil || origID <= 0 || seq != 1 {
		t.Fatalf("seed event: id=%d seq=%d err=%v", origID, seq, err)
	}
	conflictEv := gateInEvent(env.facilitySouthID, "empty", fact.Add(time.Hour))
	_, _, err = env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:1", "row-reject", conflictEv)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("conflict append error = %v, want ErrConflict", err)
	}
	var reviewID int64
	if err := env.pool.QueryRow(ctx, `SELECT id FROM event_reviews WHERE container_id = $1 AND status = 'pending'`, cid).Scan(&reviewID); err != nil {
		t.Fatalf("load pending review id: %v", err)
	}
	before, _ := env.projection(cid)

	err = env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
		return env.store.ApplyAcceptedReview(ctx, tx, reviewID, env.dispatcherID, false, "   ", nil)
	})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("reject with blank reason error = %v, want ErrInvalid", err)
	}
	if rev := env.review(reviewID); rev.Status != "pending" {
		t.Fatalf("review status after blank reason = %q, want pending", rev.Status)
	}
	afterBlank, _ := env.projection(cid)
	assertProjectionEqual(t, afterBlank, before, true)

	reject := func(reason string) error {
		return env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
			return env.store.ApplyAcceptedReview(ctx, tx, reviewID, env.dispatcherID, false, reason, nil)
		})
	}
	reason := "duplicate row rejected"
	if err := reject(reason); err != nil {
		t.Fatalf("reject review: %v", err)
	}
	rejected := env.review(reviewID)
	if rejected.Status != "rejected" || rejected.Reason != reason ||
		!testInt64PtrEqual(rejected.ReviewedBy, &env.dispatcherID) ||
		rejected.ReviewedAt == nil || rejected.AcceptedEventID != nil {
		t.Fatalf("rejected review = %+v", rejected)
	}
	afterReject, _ := env.projection(cid)
	assertProjectionEqual(t, afterReject, before, true)
	if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 1 {
		t.Fatalf("events after reject = %d, want 1", n)
	}
	if n := env.count(`SELECT COALESCE(MAX(append_seq), 0) FROM container_events WHERE container_id = $1`, cid); n != 1 {
		t.Fatalf("max append_seq after reject = %d, want 1", n)
	}

	if err := reject(reason); err != nil {
		t.Fatalf("replay reject: %v", err)
	}
	if rev := env.review(reviewID); !testReviewEqual(rev, rejected) {
		t.Fatalf("review changed on replay reject: got=%+v want=%+v", rev, rejected)
	}
	if err := reject("   "); err != nil {
		t.Fatalf("replay reject with blank reason: %v", err)
	}
	if rev := env.review(reviewID); !testReviewEqual(rev, rejected) {
		t.Fatalf("review changed on blank replay reject: got=%+v want=%+v", rev, rejected)
	}

	err = env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
		return env.store.ApplyAcceptedReview(ctx, tx, reviewID, env.dispatcherID, true, "   ", nil)
	})
	if !errors.Is(err, ErrReviewDecided) {
		t.Fatalf("accept after reject error = %v, want ErrReviewDecided", err)
	}
	if rev := env.review(reviewID); !testReviewEqual(rev, rejected) {
		t.Fatalf("review changed on opposite action: got=%+v want=%+v", rev, rejected)
	}
	if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 1 {
		t.Fatalf("events after accept-after-reject = %d, want 1", n)
	}
	afterOpposite, _ := env.projection(cid)
	assertProjectionEqual(t, afterOpposite, before, true)
}

func TestCommandFailureRollsBackAllWrites(t *testing.T) {
	t.Run("related write failure", func(t *testing.T) {
		env := newTestEnv(t)
		ctx := context.Background()
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		fact := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
		err := env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
			if _, _, err := env.store.AppendEvent(ctx, tx, locked.ID, env.dispatcherID, "form", "form:fail", "form:fail", gateInEvent(env.facilityNorthID, "full", fact)); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO container_state (container_id) VALUES ($1)`, locked.ID); err != nil {
				return err
			}
			return errors.New("expected duplicate projection insert to fail")
		})
		if err == nil {
			t.Fatal("WithCommand error = nil, want failure")
		}
		if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 0 {
			t.Fatalf("events after rollback = %d, want 0", n)
		}
		if _, ok := env.projection(cid); ok {
			t.Fatal("projection row exists after rollback")
		}
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 0 {
			t.Fatalf("reviews after rollback = %d, want 0", n)
		}
	})

	t.Run("callback error after append", func(t *testing.T) {
		env := newTestEnv(t)
		ctx := context.Background()
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		fact := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
		callbackErr := errors.New("callback failed after append")
		err := env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
			if _, _, err := env.store.AppendEvent(ctx, tx, locked.ID, env.dispatcherID, "form", "form:fail", "form:fail", gateInEvent(env.facilityNorthID, "full", fact)); err != nil {
				return err
			}
			return callbackErr
		})
		if !errors.Is(err, callbackErr) {
			t.Fatalf("WithCommand error = %v, want %v", err, callbackErr)
		}
		if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 0 {
			t.Fatalf("events after callback rollback = %d, want 0", n)
		}
		if _, ok := env.projection(cid); ok {
			t.Fatal("projection row exists after callback rollback")
		}
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 0 {
			t.Fatalf("reviews after callback rollback = %d, want 0", n)
		}
	})

	t.Run("invalid related lease row failure", func(t *testing.T) {
		env := newTestEnv(t)
		ctx := context.Background()
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		fact := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
		err := env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
			if _, _, err := env.store.AppendEvent(ctx, tx, locked.ID, env.dispatcherID, "form", "form:fail", "form:fail", gateInEvent(env.facilityNorthID, "full", fact)); err != nil {
				return err
			}
			_, execErr := tx.Exec(ctx, `INSERT INTO leases (container_id, lessee, issued_on, returned_on, daily_rate_minor, free_days, day_rule, vat_mode, vat_rate_bps, rounding_mode, timezone, terms_version, status) VALUES ($1, 'x', '2026-12-10', '2026-12-09', 100, 0, 'return_day_free', 'vat_on_top', 2200, 'total', 'UTC', 'v1', 'closed')`, locked.ID)
			if execErr != nil {
				return execErr
			}
			return errors.New("expected invalid lease insert to fail")
		})
		if err == nil {
			t.Fatal("WithCommand error = nil, want failure")
		}
		if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 0 {
			t.Fatalf("events after lease-failure rollback = %d, want 0", n)
		}
		if _, ok := env.projection(cid); ok {
			t.Fatal("projection row exists after lease-failure rollback")
		}
		if n := env.count(`SELECT count(*) FROM leases WHERE container_id = $1`, cid); n != 0 {
			t.Fatalf("leases after rollback = %d, want 0", n)
		}
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 0 {
			t.Fatalf("reviews after lease-failure rollback = %d, want 0", n)
		}
	})
}

func TestConcurrentSameEventOneSuccess(t *testing.T) {
	env := newTestEnv(t)
	cid := env.createContainer("CSQU3054383")
	actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
	fact := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	ev := gateInEvent(env.facilityNorthID, "full", fact)

	type result struct {
		eventID int64
		seq     int
		err     error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			eventID, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:concurrent", "row-concurrent", ev)
			results <- result{eventID: eventID, seq: seq, err: err}
		}()
	}
	close(start)
	wg.Wait()
	close(results)

	successes := 0
	duplicates := 0
	var successID int64
	for res := range results {
		switch {
		case res.err == nil:
			successes++
			successID = res.eventID
			if res.eventID <= 0 || res.seq != 1 {
				t.Fatalf("successful append returned id=%d seq=%d, want >0 and 1", res.eventID, res.seq)
			}
		case errors.Is(res.err, ErrDuplicate):
			duplicates++
			if res.eventID != 0 || res.seq != 0 {
				t.Fatalf("duplicate append returned id=%d seq=%d, want 0,0", res.eventID, res.seq)
			}
		default:
			t.Fatalf("unexpected concurrent error: %v", res.err)
		}
	}
	if successes != 1 || duplicates != 1 {
		t.Fatalf("concurrent results successes=%d duplicates=%d, want 1 and 1", successes, duplicates)
	}
	if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 1 {
		t.Fatalf("events after concurrent append = %d, want 1", n)
	}
	if n := env.count(`SELECT COALESCE(MAX(append_seq), 0) FROM container_events WHERE container_id = $1`, cid); n != 1 {
		t.Fatalf("max append_seq after concurrent append = %d, want 1", n)
	}
	if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 0 {
		t.Fatalf("reviews after concurrent append = %d, want 0", n)
	}
	snap, ok := env.projection(cid)
	if !ok {
		t.Fatal("projection missing after concurrent append")
	}
	want := projectionSnapshot{
		LocationMode:       "at_facility",
		FacilityID:         &env.facilityNorthID,
		LastFacilityID:     &env.facilityNorthID,
		LocationEventID:    &successID,
		LocationAt:         &fact,
		LoadStatus:         "full",
		LoadEventID:        &successID,
		LoadAt:             &fact,
		TripStatus:         "none",
		TechCondition:      "unknown",
		AvailabilityReason: "needs_review",
		Version:            1,
	}
	assertProjectionEqual(t, snap, want, true)
}

func TestSequentialDifferentGateInEventsBothSucceed(t *testing.T) {
	env := newTestEnv(t)
	cid := env.createContainer("CSQU3054383")
	actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
	fact1 := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	fact2 := fact1.Add(2 * time.Hour)
	event1, seq1, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:1", "seq-1", gateInEvent(env.facilityNorthID, "full", fact1))
	if err != nil || seq1 != 1 || event1 <= 0 {
		t.Fatalf("first append id=%d seq=%d err=%v", event1, seq1, err)
	}
	event2, seq2, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:2", "seq-2", gateInEvent(env.facilitySouthID, "empty", fact2))
	if err != nil || seq2 != 2 || event2 <= 0 {
		t.Fatalf("second append id=%d seq=%d err=%v", event2, seq2, err)
	}
	if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 2 {
		t.Fatalf("events after sequential appends = %d, want 2", n)
	}
	rows, err := env.pool.Query(context.Background(), `SELECT append_seq FROM container_events WHERE container_id = $1 ORDER BY append_seq`, cid)
	if err != nil {
		t.Fatalf("query append seq: %v", err)
	}
	var seqs []int
	for rows.Next() {
		var seq int
		if err := rows.Scan(&seq); err != nil {
			rows.Close()
			t.Fatalf("scan append seq: %v", err)
		}
		seqs = append(seqs, seq)
	}
	rows.Close()
	if len(seqs) != 2 || seqs[0] != 1 || seqs[1] != 2 {
		t.Fatalf("append_seq list = %v, want [1 2]", seqs)
	}
	snap, ok := env.projection(cid)
	if !ok {
		t.Fatal("projection missing")
	}
	want := projectionSnapshot{
		LocationMode:       "at_facility",
		FacilityID:         &env.facilitySouthID,
		LastFacilityID:     &env.facilitySouthID,
		LocationEventID:    &event2,
		LocationAt:         &fact2,
		LoadStatus:         "empty",
		LoadEventID:        &event2,
		LoadAt:             &fact2,
		TripStatus:         "none",
		TechCondition:      "unknown",
		AvailabilityReason: "needs_review",
		Version:            2,
	}
	assertProjectionEqual(t, snap, want, true)
	mismatch, err := env.store.RebuildAndCompare(context.Background(), cid)
	if err != nil || mismatch {
		t.Fatalf("RebuildAndCompare = %v, %v, want false, nil", mismatch, err)
	}
}

func TestReducedStateReturnsAxesAndFlags(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	cid := env.createContainer("CSQU3054383")

	state, flags, err := env.store.ReducedState(ctx, cid)
	if err != nil {
		t.Fatalf("ReducedState without projection: %v", err)
	}
	if state != (domain.AxisState{}) || flags != (domain.Flags{}) {
		t.Fatalf("ReducedState empty = %+v, %+v, want zero values", state, flags)
	}

	env.exec(`INSERT INTO leases (container_id, lessee, issued_on, daily_rate_minor, free_days, day_rule, vat_mode, vat_rate_bps, rounding_mode, timezone, terms_version) VALUES ($1, 'Test Lessee', '2026-12-01', 120000, 0, 'return_day_free', 'vat_on_top', 2200, 'total', 'Europe/Kaliningrad', 'v1')`, cid)
	env.exec(`INSERT INTO repair_jobs (container_id, contractor_facility_id, dispatched_by) VALUES ($1, $2, $3)`, cid, env.contractorID, env.dispatcherID)
	state, flags, err = env.store.ReducedState(ctx, cid)
	if err != nil {
		t.Fatalf("ReducedState with active rows: %v", err)
	}
	if state != (domain.AxisState{}) {
		t.Fatalf("ReducedState without projection state = %+v, want zero", state)
	}
	wantFlags := domain.Flags{HasActiveLease: true, HasActiveRepair: true}
	if flags != wantFlags {
		t.Fatalf("ReducedState flags = %+v, want %+v", flags, wantFlags)
	}

	cid2 := env.createContainer("CSQU3050080")
	inv := domain.InventoryConfirmedPayload{
		LocationMode:   "at_facility",
		FacilityID:     &env.facilityNorthID,
		LastFacilityID: &env.facilityNorthID,
		LoadStatus:     "full",
		TripStatus:     "none",
		TripNumber:     "",
		TechCondition:  "awaiting_survey",
	}
	ev := domain.Event{
		Type:     domain.EventInventoryConfirmed,
		Planned:  domain.Actual,
		FactDate: time.Date(2026, 12, 15, 11, 0, 0, 0, time.UTC),
		Reason:   "initial inventory",
		Payload:  mustJSON(inv),
	}
	actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
	_, seq, err := env.appendEvent(cid2, actor, env.dispatcherID, "inventory", "inventory:1", "inventory:1", ev)
	if err != nil || seq != 1 {
		t.Fatalf("append inventory confirmed: seq=%d err=%v", seq, err)
	}
	state, flags, err = env.store.ReducedState(ctx, cid2)
	if err != nil {
		t.Fatalf("ReducedState after inventory: %v", err)
	}
	wantState := domain.AxisState{
		LocationMode:   "at_facility",
		FacilityID:     &env.facilityNorthID,
		LastFacilityID: &env.facilityNorthID,
		LoadStatus:     "full",
		TripStatus:     "none",
		TripNumber:     "",
		TechCondition:  "awaiting_survey",
	}
	assertAxisStateEqual(t, state, wantState)
	wantFlags = domain.Flags{AwaitingSurvey: true}
	if flags != wantFlags {
		t.Fatalf("ReducedState flags after inventory = %+v, want %+v", flags, wantFlags)
	}

	if _, _, err := env.store.ReducedState(ctx, 999999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ReducedState missing container error = %v, want ErrNotFound", err)
	}
}

func TestRebuildAndCompareRepairsCorruptionAndRestoresMissingProjection(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	cid := env.createContainer("CSQU3054383")
	actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
	t0 := time.Date(2026, 12, 15, 8, 0, 0, 0, time.UTC)
	appendImport := func(sourceRef, externalID string, ev domain.Event) (int64, int) {
		t.Helper()
		id, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", sourceRef, externalID, ev)
		if err != nil {
			t.Fatalf("append %s: %v", externalID, err)
		}
		return id, seq
	}
	t1 := t0
	e1, _ := appendImport("sheet:1", "reb-1", gateInEvent(env.facilityNorthID, "full", t1))
	t2 := t0.Add(1 * time.Hour)
	e2, _ := appendImport("sheet:2", "reb-2", domain.Event{Type: domain.EventTripAssigned, Planned: domain.Planned, FactDate: t2, Reason: "assign trip", Payload: mustJSON(domain.TripAssignedPayload{TripNumber: "T-100"})})
	t3 := t0.Add(2 * time.Hour)
	e3, _ := appendImport("sheet:3", "reb-3", domain.Event{Type: domain.EventGateOut, Planned: domain.Actual, FactDate: t3, Reason: "depart", Payload: json.RawMessage("null")})
	t4 := t0.Add(3 * time.Hour)
	e4, _ := appendImport("sheet:4", "reb-4", domain.Event{Type: domain.EventTripReleased, Planned: domain.Actual, FactDate: t4, Reason: "released", Payload: mustJSON(domain.TripReleasedPayload{TripNumber: "T-100"})})
	t5 := t0.Add(4 * time.Hour)
	e5, _ := appendImport("sheet:5", "reb-5", domain.Event{Type: domain.EventLeaseIssued, Planned: domain.Actual, FactDate: t5, Reason: "lease issued", Payload: mustJSON(domain.LeaseIssuedPayload{LeaseID: 1})})
	env.exec(`INSERT INTO leases (container_id, lessee, issued_on, daily_rate_minor, free_days, day_rule, vat_mode, vat_rate_bps, rounding_mode, timezone, terms_version) VALUES ($1, 'Test Lessee', '2026-12-01', 120000, 0, 'return_day_free', 'vat_on_top', 2200, 'total', 'Europe/Kaliningrad', 'v1')`, cid)
	t6 := t0.Add(5 * time.Hour)
	e6, _ := appendImport("sheet:6", "reb-6", gateInEvent(env.facilitySouthID, "empty", t6))
	mid, ok := env.projection(cid)
	if !ok {
		t.Fatal("projection missing after leased gate in")
	}
	wantMid := projectionSnapshot{
		LocationMode:       "at_facility",
		FacilityID:         &env.facilitySouthID,
		LastFacilityID:     &env.facilitySouthID,
		LocationEventID:    &e6,
		LocationAt:         &t6,
		LoadStatus:         "full",
		LoadEventID:        &e1,
		LoadAt:             &t1,
		TripStatus:         "none",
		TripEventID:        &e4,
		TripAt:             &t4,
		TechCondition:      "unknown",
		AvailabilityReason: "needs_review",
		Version:            6,
	}
	assertProjectionEqual(t, mid, wantMid, true)

	t7 := t0.Add(6 * time.Hour)
	e7, _ := appendImport("sheet:7", "reb-7", domain.Event{Type: domain.EventLeaseReturned, Planned: domain.Actual, FactDate: t7, Reason: "leased return", Payload: mustJSON(domain.LeaseReturnedPayload{LeaseID: 1, FacilityID: env.facilityNorthID, LoadStatus: "empty"})})
	env.exec(`UPDATE leases SET status = 'closed', returned_on = '2026-12-15' WHERE container_id = $1 AND status = 'active'`, cid)
	t8 := t0.Add(7 * time.Hour)
	e8, _ := appendImport("sheet:8", "reb-8", domain.Event{Type: domain.EventSurveyCompleted, Planned: domain.Actual, FactDate: t8, Reason: "survey", Payload: mustJSON(domain.SurveyCompletedPayload{SurveyID: 1, Verdict: "damage"})})
	t9 := t0.Add(8 * time.Hour)
	var repairID, e9 int64
	if err := env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
		var err error
		repairID, err = tx.CreateRepairJob(ctx, env.contractorID, t9)
		if err != nil {
			return err
		}
		e9, _, err = env.store.AppendEvent(ctx, tx, locked.ID, actor.ID, "form", "form:repair", "reb-9", domain.Event{Type: domain.EventRepairDispatched, Planned: domain.Actual, FactDate: t9, Reason: "repair dispatch", Payload: mustJSON(domain.RepairDispatchedPayload{RepairJobID: repairID, ContractorFacilityID: env.contractorID})})
		return err
	}); err != nil {
		t.Fatalf("repair dispatch: %v", err)
	}
	t10 := t0.Add(9 * time.Hour)
	share := int64(50000)
	var e10 int64
	if err := env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
		var err error
		e10, _, err = env.store.AppendEvent(ctx, tx, locked.ID, actor.ID, "form", "form:repair", "reb-10", domain.Event{Type: domain.EventRepairCompleted, Planned: domain.Actual, FactDate: t10, Reason: "repair complete", Payload: mustJSON(domain.RepairCompletedPayload{RepairJobID: repairID, ResultCondition: "ok", CostMinor: 100000, Payer: "operator", CompanyShareMinor: &share})})
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE repair_jobs SET completed_at=$2, completed_by=$3, result_condition='ok', cost_minor=100000, payer='operator', company_share_minor=$4 WHERE id=$1`, repairID, t10, actor.ID, share)
		return err
	}); err != nil {
		t.Fatalf("repair completion: %v", err)
	}
	_ = e2
	_ = e3
	_ = e5
	_ = e8
	_ = e9

	want := projectionSnapshot{
		LocationMode:    "at_facility",
		FacilityID:      &env.facilityNorthID,
		LastFacilityID:  &env.facilityNorthID,
		LocationEventID: &e7,
		LocationAt:      &t7,
		LoadStatus:      "empty",
		LoadEventID:     &e7,
		LoadAt:          &t7,
		TripStatus:      "none",
		TripEventID:     &e4,
		TripAt:          &t4,
		TechCondition:   "ok",
		TechEventID:     &e10,
		TechAt:          &t10,
		Version:         10,
	}
	snap, ok := env.projection(cid)
	if !ok {
		t.Fatal("projection missing after rich sequence")
	}
	assertProjectionEqual(t, snap, want, true)

	mismatch, err := env.store.RebuildAndCompare(ctx, cid)
	if err != nil || mismatch {
		t.Fatalf("RebuildAndCompare matching journal = %v, %v, want false, nil", mismatch, err)
	}

	beforeCorrupt, _ := env.projection(cid)
	env.exec(`UPDATE container_state SET load_status = CASE WHEN load_status = 'empty' THEN 'full' ELSE 'empty' END, location_event_id = tech_event_id, location_at = NULL WHERE container_id = $1`, cid)
	mismatch, err = env.store.RebuildAndCompare(ctx, cid)
	if err != nil || !mismatch {
		t.Fatalf("RebuildAndCompare corrupt projection = %v, %v, want true, nil", mismatch, err)
	}
	repaired, ok := env.projection(cid)
	if !ok {
		t.Fatal("projection missing after repair")
	}
	assertProjectionEqual(t, repaired, beforeCorrupt, false)
	if repaired.Version != beforeCorrupt.Version+1 {
		t.Fatalf("repaired version = %d, want %d", repaired.Version, beforeCorrupt.Version+1)
	}
	mismatch, err = env.store.RebuildAndCompare(ctx, cid)
	if err != nil || mismatch {
		t.Fatalf("RebuildAndCompare after repair = %v, %v, want false, nil", mismatch, err)
	}

	env.exec(`DELETE FROM container_state WHERE container_id = $1`, cid)
	if _, ok := env.projection(cid); ok {
		t.Fatal("projection row still exists after manual delete")
	}
	mismatch, err = env.store.RebuildAndCompare(ctx, cid)
	if err != nil || mismatch {
		t.Fatalf("RebuildAndCompare missing projection = %v, %v, want false, nil", mismatch, err)
	}
	restored, ok := env.projection(cid)
	if !ok {
		t.Fatal("projection row not restored from journal")
	}
	assertProjectionEqual(t, restored, beforeCorrupt, false)
	if eventCount := int64(env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid)); restored.Version != eventCount || restored.Version <= 1 {
		t.Fatalf("restored version = %d, want deterministic event count %d (>1)", restored.Version, eventCount)
	}
	mismatch, err = env.store.RebuildAndCompare(ctx, cid)
	if err != nil || mismatch {
		t.Fatalf("RebuildAndCompare after restore = %v, %v, want false, nil", mismatch, err)
	}

	cid2 := env.createContainer("CSQU3050080")
	mismatch, err = env.store.RebuildAndCompare(ctx, cid2)
	if err != nil || mismatch {
		t.Fatalf("RebuildAndCompare empty container = %v, %v, want false, nil", mismatch, err)
	}
	if _, ok := env.projection(cid2); ok {
		t.Fatal("projection row created for container without events")
	}
	if _, err := env.store.RebuildAndCompare(ctx, 999999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("RebuildAndCompare missing container error = %v, want ErrNotFound", err)
	}
}

func TestMigrationHardening(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	cid := env.createContainer("CSQU3054383")

	_, err := env.pool.Exec(ctx, `INSERT INTO leases (container_id, lessee, issued_on, returned_on, daily_rate_minor, free_days, day_rule, vat_mode, vat_rate_bps, rounding_mode, timezone, terms_version, status) VALUES ($1, 'lessee', '2026-12-10', '2026-12-09', 100, 0, 'return_day_free', 'vat_on_top', 2200, 'total', 'UTC', 'v1', 'closed')`, cid)
	if err == nil {
		t.Fatal("lease with returned_on < issued_on was accepted")
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
		t.Fatalf("lease returned_on < issued_on error = %v (pgErr=%v), want SQLSTATE 23514", err, pgErr)
	}

	env.exec(`INSERT INTO leases (container_id, lessee, issued_on, returned_on, daily_rate_minor, free_days, day_rule, vat_mode, vat_rate_bps, rounding_mode, timezone, terms_version, status) VALUES ($1, 'lessee', '2026-12-01', '2026-12-05', 100, 0, 'return_day_free', 'vat_on_top', 2200, 'total', 'UTC', 'v1', 'closed')`, cid)
	_, err = env.pool.Exec(ctx, `INSERT INTO leases (container_id, lessee, issued_on, returned_on, daily_rate_minor, free_days, day_rule, vat_mode, vat_rate_bps, rounding_mode, timezone, terms_version, status) VALUES ($1, 'lessee', '2026-12-04', '2026-12-06', 100, 0, 'return_day_free', 'vat_on_top', 2200, 'total', 'UTC', 'v1', 'closed')`, cid)
	if err == nil {
		t.Fatal("overlapping lease was accepted")
	}
	pgErr = nil
	if !errors.As(err, &pgErr) || pgErr.Code != "23P01" {
		t.Fatalf("overlapping lease error = %v (pgErr=%v), want SQLSTATE 23P01", err, pgErr)
	}

	_, err = env.pool.Exec(ctx, `INSERT INTO container_events (container_id, append_seq, event_type, planned_or_actual, fact_date, author_id, source, external_id, payload, payload_hash) VALUES ($1, 1, 'GATE_IN', 'actual', now(), $2, 'import', '   ', '{}'::jsonb, repeat('a', 64))`, cid, env.dispatcherID)
	if err == nil {
		t.Fatal("whitespace-only event external_id was accepted")
	}
	pgErr = nil
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
		t.Fatalf("whitespace event external_id error = %v (pgErr=%v), want SQLSTATE 23514", err, pgErr)
	}

	_, err = env.pool.Exec(ctx, `INSERT INTO container_events (container_id, append_seq, event_type, planned_or_actual, fact_date, author_id, source, external_id, payload, payload_hash) VALUES ($1, 1, 'GATE_IN', 'actual', now(), $2, 'form', '', '{}'::jsonb, repeat('a', 64))`, cid, env.dispatcherID)
	if err == nil {
		t.Fatal("empty event external_id was accepted")
	}
	pgErr = nil
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
		t.Fatalf("empty event external_id error = %v (pgErr=%v), want SQLSTATE 23514", err, pgErr)
	}

	_, err = env.pool.Exec(ctx, `INSERT INTO event_reviews (container_id, candidate_payload, source, external_id) VALUES ($1, '{}'::jsonb, 'import', '   ')`, cid)
	if err == nil {
		t.Fatal("whitespace-only review external_id was accepted")
	}
	pgErr = nil
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
		t.Fatalf("whitespace review external_id error = %v (pgErr=%v), want SQLSTATE 23514", err, pgErr)
	}

	_, err = env.pool.Exec(ctx, `INSERT INTO event_reviews (container_id, candidate_payload, source, external_id) VALUES ($1, '{}'::jsonb, 'import', '')`, cid)
	if err == nil {
		t.Fatal("empty review external_id was accepted")
	}
	pgErr = nil
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
		t.Fatalf("empty review external_id error = %v (pgErr=%v), want SQLSTATE 23514", err, pgErr)
	}
}

func TestExternalIDStableAndIdempotentAcrossSources(t *testing.T) {
	for _, source := range []string{"form", "inventory", "import"} {
		t.Run(source, func(t *testing.T) {
			env := newTestEnv(t)
			ctx := context.Background()
			cid := env.createContainer("CSQU3054383")
			actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
			fact := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
			ev := inventoryConfirmedEvent(env.facilityNorthID, "full", "ok", fact)

			for _, blank := range []string{"", "   ", "\t\n"} {
				_, _, err := env.appendEvent(cid, actor, env.dispatcherID, source, "src:blank", blank, ev)
				if !errors.Is(err, ErrInvalid) {
					t.Fatalf("blank external_id %q error = %v, want ErrInvalid", blank, err)
				}
				if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 0 {
					t.Fatalf("events after blank external_id %q = %d, want 0", blank, n)
				}
				if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 0 {
					t.Fatalf("reviews after blank external_id %q = %d, want 0", blank, n)
				}
				if _, ok := env.projection(cid); ok {
					t.Fatalf("projection created after blank external_id %q", blank)
				}
			}

			eventID, seq, err := env.appendEvent(cid, actor, env.dispatcherID, source, "src:1", "stable-key", ev)
			if err != nil || eventID <= 0 || seq != 1 {
				t.Fatalf("seed event: id=%d seq=%d err=%v", eventID, seq, err)
			}
			beforeDup, _ := env.projection(cid)
			_, _, err = env.appendEvent(cid, actor, env.dispatcherID, source, "src:1", "stable-key", ev)
			if !errors.Is(err, ErrDuplicate) {
				t.Fatalf("same key and data error = %v, want ErrDuplicate", err)
			}
			if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 1 {
				t.Fatalf("events after duplicate = %d, want 1", n)
			}
			if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 0 {
				t.Fatalf("reviews after duplicate = %d, want 0", n)
			}
			afterDup, _ := env.projection(cid)
			assertProjectionEqual(t, afterDup, beforeDup, true)

			conflictEv := gateInEvent(env.facilitySouthID, "empty", fact.Add(time.Hour))
			_, _, err = env.appendEvent(cid, actor, env.dispatcherID, source, "src:2", "stable-key", conflictEv)
			if !errors.Is(err, ErrConflict) {
				t.Fatalf("same key different data error = %v, want ErrConflict", err)
			}
			var initial ConflictError
			if !errors.As(err, &initial) || initial.ReviewID <= 0 || initial.ExistingEventID != eventID || initial.Reason != "external_id_conflict" || initial.ReviewStatus != "pending" {
				t.Fatalf("conflict details = %+v (err=%v)", initial, err)
			}
			if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1 AND status = 'pending'`, cid); n != 1 {
				t.Fatalf("pending reviews after conflict = %d, want 1", n)
			}
			if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 1 {
				t.Fatalf("events after conflict = %d, want 1", n)
			}
			_, _, err = env.appendEvent(cid, actor, env.dispatcherID, source, "src:2", "stable-key", conflictEv)
			if !errors.Is(err, ErrConflict) {
				t.Fatalf("repeat pending conflict error = %v, want ErrConflict", err)
			}
			var repeatPending ConflictError
			if !errors.As(err, &repeatPending) || repeatPending.ReviewID != initial.ReviewID {
				t.Fatalf("repeat pending conflict = %+v, want review %d", repeatPending, initial.ReviewID)
			}
			if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 1 {
				t.Fatalf("reviews after repeat conflict = %d, want 1", n)
			}

			if err := env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
				return env.store.ApplyAcceptedReview(ctx, tx, initial.ReviewID, env.dispatcherID, false, "rejected", nil)
			}); err != nil {
				t.Fatalf("reject conflict review: %v", err)
			}
			rejected := env.review(initial.ReviewID)
			beforeDecisionRepeat, _ := env.projection(cid)
			eventsBeforeRepeat := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid)
			reviewsBeforeRepeat := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid)
			_, _, err = env.appendEvent(cid, actor, env.dispatcherID, source, "src:2", "stable-key", conflictEv)
			if !errors.Is(err, ErrConflict) {
				t.Fatalf("repeat after decision error = %v, want ErrConflict", err)
			}
			var afterDecision ConflictError
			if !errors.As(err, &afterDecision) || afterDecision.ReviewID != initial.ReviewID || afterDecision.ReviewStatus != "rejected" {
				t.Fatalf("repeat after decision = %+v, want review %d rejected", afterDecision, initial.ReviewID)
			}
			if rev := env.review(initial.ReviewID); !testReviewEqual(rev, rejected) {
				t.Fatalf("review changed on repeat after decision: got=%+v want=%+v", rev, rejected)
			}
			if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != eventsBeforeRepeat {
				t.Fatalf("events after repeat after decision = %d, want %d", n, eventsBeforeRepeat)
			}
			if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != reviewsBeforeRepeat {
				t.Fatalf("reviews after repeat after decision = %d, want %d", n, reviewsBeforeRepeat)
			}
			afterRepeat, _ := env.projection(cid)
			assertProjectionEqual(t, afterRepeat, beforeDecisionRepeat, true)
		})
	}
}

func TestCanonicalEventHashStable(t *testing.T) {
	payloadA := json.RawMessage(`{"load_status":"full","facility_id":7}`)
	payloadB := json.RawMessage(" { \n \"facility_id\" : 7, \"load_status\" : \"full\" } ")
	canonA, err := canonicalPayloadObject(payloadA, false)
	if err != nil {
		t.Fatalf("canonical payload A: %v", err)
	}
	canonB, err := canonicalPayloadObject(payloadB, false)
	if err != nil {
		t.Fatalf("canonical payload B: %v", err)
	}
	if string(canonA) != string(canonB) {
		t.Fatalf("canonical payload differs by key order/whitespace: %q vs %q", canonA, canonB)
	}

	evA := domain.Event{
		Type:     domain.EventGateIn,
		Planned:  domain.Actual,
		FactDate: time.Date(2026, 12, 10, 15, 30, 0, 0, time.UTC),
		DateOnly: true,
		Reason:   "gate in",
		Payload:  payloadA,
	}
	evB := evA
	evB.FactDate = time.Date(2026, 12, 10, 1, 15, 0, 0, time.UTC)
	evB.Payload = payloadB
	normalizedDate := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	hA, err := canonicalEventHash(1, evA, normalizedDate, canonA)
	if err != nil {
		t.Fatalf("hash A: %v", err)
	}
	hB, err := canonicalEventHash(1, evB, normalizedDate, canonB)
	if err != nil {
		t.Fatalf("hash B: %v", err)
	}
	if hA != hB {
		t.Fatalf("date-only hash differs across sentinel time/key order: %s vs %s", hA, hB)
	}
	hOtherContainer, err := canonicalEventHash(2, evA, normalizedDate, canonA)
	if err != nil {
		t.Fatalf("hash other container: %v", err)
	}
	if hOtherContainer == hA {
		t.Fatal("canonical hash did not include container_id")
	}
	dtA := evA
	dtA.DateOnly = false
	dtA.FactDate = time.Date(2026, 12, 10, 15, 30, 0, 0, time.UTC)
	dtB := dtA
	dtB.FactDate = time.Date(2026, 12, 10, 15, 31, 0, 0, time.UTC)
	hdtA, err := canonicalEventHash(1, dtA, dtA.FactDate, canonA)
	if err != nil {
		t.Fatalf("datetime hash A: %v", err)
	}
	hdtB, err := canonicalEventHash(1, dtB, dtB.FactDate, canonA)
	if err != nil {
		t.Fatalf("datetime hash B: %v", err)
	}
	if hdtA == hdtB {
		t.Fatal("datetime fact time must affect canonical hash")
	}
}

func TestIsLateOrAmbiguousFact(t *testing.T) {
	at := func(day, hour, minute int) time.Time {
		return time.Date(2026, 12, day, hour, minute, 0, 0, time.UTC)
	}
	local := func(day, hour, minute int) time.Time {
		return time.Date(2026, 12, day, hour, minute, 0, 0, operatorLocation())
	}
	cases := []struct {
		name             string
		incoming         time.Time
		incomingDateOnly bool
		existing         time.Time
		existingDateOnly bool
		want             bool
	}{
		{"datetime equal allowed", at(15, 10, 0), false, at(15, 10, 0), false, false},
		{"datetime earlier late", at(15, 9, 0), false, at(15, 10, 0), false, true},
		{"datetime later allowed", at(15, 11, 0), false, at(15, 10, 0), false, false},
		{"date-only incoming after previous local day datetime allowed", at(16, 0, 0), true, at(15, 21, 30), false, false},
		{"date-only incoming same local day as early local datetime pending", at(15, 0, 0), true, local(15, 0, 30), false, true},
		{"date-only incoming same day as datetime pending", at(15, 0, 0), true, at(15, 10, 0), false, true},
		{"date-only incoming at local start is ambiguous", at(15, 0, 0), true, at(14, 22, 0), false, true},
		{"date-only incoming just before local start is allowed", at(15, 0, 0), true, at(14, 22, 0).Add(-time.Nanosecond), false, false},
		{"date-only incoming earlier than datetime pending", at(14, 0, 0), true, at(15, 10, 0), false, true},
		{"date-only incoming sentinel same day pending", at(15, 23, 0), true, at(15, 10, 0), false, true},
		{"datetime incoming same day as date-only existing pending", at(15, 10, 0), false, at(15, 0, 0), true, true},
		{"datetime incoming early local same local day as date-only existing pending", local(15, 0, 30), false, at(15, 0, 0), true, true},
		{"datetime incoming at next local day start allowed", local(16, 0, 30), false, at(15, 0, 0), true, false},
		{"datetime incoming late local same local day as date-only existing pending", at(15, 21, 30), false, at(15, 0, 0), true, true},
		{"datetime incoming at exact local end is allowed", at(15, 22, 0), false, at(15, 0, 0), true, false},
		{"datetime incoming just before local end is ambiguous", at(15, 22, 0).Add(-time.Nanosecond), false, at(15, 0, 0), true, true},
		{"datetime incoming earlier than date-only existing pending", at(14, 23, 0), false, at(15, 0, 0), true, true},
		{"date-only same day pending", at(15, 0, 0), true, at(15, 0, 0), true, true},
		{"date-only next day allowed", at(16, 0, 0), true, at(15, 0, 0), true, false},
		{"date-only earlier day pending", at(14, 0, 0), true, at(15, 0, 0), true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := isLateOrAmbiguousFact(tc.incoming, tc.incomingDateOnly, tc.existing, tc.existingDateOnly)
			if got != tc.want {
				t.Fatalf("isLateOrAmbiguousFact() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestDateOnlyFallbackUsesOperatorDate(t *testing.T) {
	fallback := time.Date(2026, 12, 14, 22, 30, 0, 0, time.UTC)
	want := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	if got := normalizeFactDate(time.Time{}, true, fallback); !got.Equal(want) {
		t.Fatalf("date-only fallback = %v, want %v", got, want)
	}
}

func TestDateOnlyFactStorageAndDuplicate(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	cid := env.createContainer("CSQU3054383")
	actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
	ev := domain.Event{
		Type:     domain.EventGateIn,
		Planned:  domain.Actual,
		FactDate: time.Date(2026, 12, 15, 0, 0, 0, 0, operatorLocation()),
		DateOnly: true,
		Reason:   "gate in",
		Payload:  mustJSON(domain.GateInPayload{FacilityID: env.facilityNorthID, LoadStatus: "full"}),
	}
	eventID, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:date", "date-row", ev)
	if err != nil || eventID <= 0 || seq != 1 {
		t.Fatalf("append date-only event: id=%d seq=%d err=%v", eventID, seq, err)
	}
	wantFact := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	var storedFact time.Time
	var storedDateOnly bool
	if err := env.pool.QueryRow(ctx, `SELECT fact_date, date_only FROM container_events WHERE id = $1`, eventID).Scan(&storedFact, &storedDateOnly); err != nil {
		t.Fatalf("load stored date-only event: %v", err)
	}
	if !storedFact.Equal(wantFact) || !storedDateOnly {
		t.Fatalf("stored date-only fact = %v date_only=%v, want %v true", storedFact, storedDateOnly, wantFact)
	}
	snap, ok := env.projection(cid)
	if !ok {
		t.Fatal("projection missing after date-only event")
	}
	if !testTimePtrEqual(snap.LocationAt, &wantFact) || !testTimePtrEqual(snap.LoadAt, &wantFact) {
		t.Fatalf("projection timestamps = loc:%v load:%v, want %v", snap.LocationAt, snap.LoadAt, wantFact)
	}

	dupEv := ev
	dupEv.FactDate = time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	_, _, err = env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:date", "date-row", dupEv)
	if !errors.Is(err, ErrDuplicate) {
		t.Fatalf("T8 UTC midnight replay duplicate error = %v, want ErrDuplicate", err)
	}
	if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 1 {
		t.Fatalf("events after date-only duplicate = %d, want 1", n)
	}
	if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 0 {
		t.Fatalf("reviews after date-only duplicate = %d, want 0", n)
	}
	after, _ := env.projection(cid)
	assertProjectionEqual(t, after, snap, true)
}

func TestCrossContainerSameExternalIDConflicts(t *testing.T) {
	env := newTestEnv(t)
	cid1 := env.createContainer("CSQU3054383")
	cid2 := env.createContainer("CSQU3050080")
	actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
	fact := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	ev := gateInEvent(env.facilityNorthID, "full", fact)
	eventID, seq, err := env.appendEvent(cid1, actor, env.dispatcherID, "import", "sheet:1", "shared-row", ev)
	if err != nil || eventID <= 0 || seq != 1 {
		t.Fatalf("first container append: id=%d seq=%d err=%v", eventID, seq, err)
	}
	_, _, err = env.appendEvent(cid2, actor, env.dispatcherID, "import", "sheet:1", "shared-row", ev)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("cross-container same external_id error = %v, want ErrConflict", err)
	}
	var ce ConflictError
	if !errors.As(err, &ce) || ce.ReviewID <= 0 || ce.ExistingEventID != eventID || ce.Reason != "external_id_conflict" {
		t.Fatalf("cross-container conflict details = %+v (err=%v)", ce, err)
	}
	if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid2); n != 0 {
		t.Fatalf("second container events = %d, want 0", n)
	}
	if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1 AND status = 'pending' AND external_id = 'shared-row'`, cid2); n != 1 {
		t.Fatalf("second container pending reviews = %d, want 1", n)
	}
	if rev := env.review(ce.ReviewID); rev.Status != "pending" {
		t.Fatalf("cross-container review status = %q, want pending", rev.Status)
	}
	if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid1); n != 1 {
		t.Fatalf("first container events = %d, want 1", n)
	}
	if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid1); n != 0 {
		t.Fatalf("first container reviews = %d, want 0", n)
	}
}

func (e *testEnv) pendingReview(containerID int64) (int64, string, []byte) {
	e.t.Helper()
	var id int64
	var externalID string
	var candidate []byte
	err := e.pool.QueryRow(context.Background(), `SELECT id, external_id, candidate_payload FROM event_reviews WHERE container_id = $1 AND status = 'pending' ORDER BY id LIMIT 1`, containerID).Scan(&id, &externalID, &candidate)
	if err != nil {
		e.t.Fatalf("load pending review for container %d: %v", containerID, err)
	}
	return id, externalID, candidate
}

func TestLateAndDateOnlyFactEvaluation(t *testing.T) {
	t.Run("late gate in creates pending review", func(t *testing.T) {
		env := newTestEnv(t)
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		newFact := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
		eventID, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:1", "late-new", gateInEvent(env.facilityNorthID, "full", newFact))
		if err != nil || eventID <= 0 || seq != 1 {
			t.Fatalf("seed late test event: id=%d seq=%d err=%v", eventID, seq, err)
		}
		before, _ := env.projection(cid)
		lateEv := gateInEvent(env.facilitySouthID, "empty", time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC))
		_, _, err = env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:2", "late-old", lateEv)
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("late event error = %v, want ErrConflict", err)
		}
		var ce ConflictError
		if !errors.As(err, &ce) || ce.ReviewID <= 0 || ce.ExistingEventID != eventID || ce.Reason != "late_or_ambiguous_fact" {
			t.Fatalf("late conflict details = %+v (err=%v)", ce, err)
		}
		if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 1 {
			t.Fatalf("events after late event = %d, want 1", n)
		}
		if n := env.count(`SELECT COALESCE(MAX(append_seq), 0) FROM container_events WHERE container_id = $1`, cid); n != 1 {
			t.Fatalf("max append_seq after late event = %d, want 1", n)
		}
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1 AND status = 'pending'`, cid); n != 1 {
			t.Fatalf("pending reviews after late event = %d, want 1", n)
		}
		after, _ := env.projection(cid)
		assertProjectionEqual(t, after, before, true)

		reviewID, reviewExternal, candidateBytes := env.pendingReview(cid)
		if reviewID != ce.ReviewID || reviewExternal != "late-old" {
			t.Fatalf("late review id=%d external=%q, want id=%d external=late-old", reviewID, reviewExternal, ce.ReviewID)
		}
		var candidate map[string]any
		if err := json.Unmarshal(candidateBytes, &candidate); err != nil {
			t.Fatalf("late candidate_payload: %v", err)
		}
		if candidate["pending_reason"] != "late_or_ambiguous_fact" || candidate["external_id"] != "late-old" || candidate["event_type"] != "GATE_IN" {
			t.Fatalf("late candidate_payload fields = %v", candidate)
		}

		_, _, repeatErr := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:2", "late-old", lateEv)
		if !errors.Is(repeatErr, ErrConflict) {
			t.Fatalf("repeated late event error = %v, want ErrConflict", repeatErr)
		}
		var repeatCE ConflictError
		if !errors.As(repeatErr, &repeatCE) || repeatCE.ReviewID != reviewID || repeatCE.ExistingEventID != eventID || repeatCE.Reason != "late_or_ambiguous_fact" {
			t.Fatalf("repeated late conflict details = %+v", repeatCE)
		}
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1 AND status = 'pending'`, cid); n != 1 {
			t.Fatalf("pending reviews after repeated late event = %d, want 1", n)
		}
		if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 1 {
			t.Fatalf("events after repeated late event = %d, want 1", n)
		}
	})

	t.Run("late event on axis without confirming event allowed", func(t *testing.T) {
		env := newTestEnv(t)
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		if _, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:1", "row-axis-gate", gateInEvent(env.facilityNorthID, "full", time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC))); err != nil || seq != 1 {
			t.Fatalf("seed gate event: seq=%d err=%v", seq, err)
		}
		tripEv := domain.Event{
			Type:     domain.EventTripAssigned,
			Planned:  domain.Planned,
			FactDate: time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC),
			Reason:   "assign trip",
			Payload:  mustJSON(domain.TripAssignedPayload{TripNumber: "T-1"}),
		}
		eventID, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:2", "row-axis-trip", tripEv)
		if err != nil || eventID <= 0 || seq != 2 {
			t.Fatalf("late event on empty trip axis: id=%d seq=%d err=%v", eventID, seq, err)
		}
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 0 {
			t.Fatalf("reviews after allowed late event = %d, want 0", n)
		}
		snap, ok := env.projection(cid)
		if !ok || snap.TripStatus != "active" || snap.TripNumber != "T-1" || !testInt64PtrEqual(snap.TripEventID, &eventID) {
			t.Fatalf("projection after late trip assignment = %+v (ok=%v)", snap, ok)
		}
	})

	t.Run("date-only same day pending", func(t *testing.T) {
		env := newTestEnv(t)
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		seedID, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:1", "row-dt", gateInEvent(env.facilityNorthID, "full", time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)))
		if err != nil || seq != 1 {
			t.Fatalf("seed datetime event: seq=%d err=%v", seq, err)
		}
		before, _ := env.projection(cid)
		sameDay := gateInEvent(env.facilitySouthID, "empty", time.Date(2026, 12, 15, 23, 0, 0, 0, time.UTC))
		sameDay.DateOnly = true
		_, _, err = env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:2", "row-sameday", sameDay)
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("date-only same-day error = %v, want ErrConflict", err)
		}
		var ce ConflictError
		if !errors.As(err, &ce) || ce.ReviewID <= 0 || ce.ExistingEventID != seedID || ce.Reason != "late_or_ambiguous_fact" {
			t.Fatalf("date-only same-day conflict = %+v", ce)
		}
		if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 1 {
			t.Fatalf("events after date-only same-day = %d, want 1", n)
		}
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1 AND status = 'pending'`, cid); n != 1 {
			t.Fatalf("reviews after date-only same-day = %d, want 1", n)
		}
		after, _ := env.projection(cid)
		assertProjectionEqual(t, after, before, true)
	})

	t.Run("date-only earlier day pending", func(t *testing.T) {
		env := newTestEnv(t)
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		if _, _, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:1", "row-d2", gateInEvent(env.facilityNorthID, "full", time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC))); err != nil {
			t.Fatalf("seed datetime event: %v", err)
		}
		earlier := gateInEvent(env.facilitySouthID, "empty", time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC))
		earlier.DateOnly = true
		_, _, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:2", "row-earlier", earlier)
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("date-only earlier-day error = %v, want ErrConflict", err)
		}
		var ce ConflictError
		if !errors.As(err, &ce) || ce.Reason != "late_or_ambiguous_fact" {
			t.Fatalf("date-only earlier-day conflict = %+v", ce)
		}
		if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 1 {
			t.Fatalf("events after date-only earlier-day = %d, want 1", n)
		}
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1 AND status = 'pending'`, cid); n != 1 {
			t.Fatalf("reviews after date-only earlier-day = %d, want 1", n)
		}
	})

	t.Run("date-only strictly next day after existing datetime allowed", func(t *testing.T) {
		env := newTestEnv(t)
		ctx := context.Background()
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		if _, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:1", "row-next-a", gateInEvent(env.facilityNorthID, "full", time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC))); err != nil || seq != 1 {
			t.Fatalf("seed datetime event: seq=%d err=%v", seq, err)
		}
		nextDay := gateInEvent(env.facilitySouthID, "empty", time.Date(2026, 12, 16, 23, 45, 0, 0, time.UTC))
		nextDay.DateOnly = true
		eventID, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:2", "row-next-b", nextDay)
		if err != nil || eventID <= 0 || seq != 2 {
			t.Fatalf("next-day date-only event: id=%d seq=%d err=%v", eventID, seq, err)
		}
		wantFact := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
		var storedFact time.Time
		var storedDateOnly bool
		if err := env.pool.QueryRow(ctx, `SELECT fact_date, date_only FROM container_events WHERE id = $1`, eventID).Scan(&storedFact, &storedDateOnly); err != nil {
			t.Fatalf("load next-day event: %v", err)
		}
		if !storedFact.Equal(wantFact) || !storedDateOnly {
			t.Fatalf("next-day stored fact = %v date_only=%v, want %v true", storedFact, storedDateOnly, wantFact)
		}
		snap, ok := env.projection(cid)
		if !ok || !testInt64PtrEqual(snap.LocationEventID, &eventID) || !testTimePtrEqual(snap.LocationAt, &wantFact) {
			t.Fatalf("projection after next-day event = %+v (ok=%v)", snap, ok)
		}
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 0 {
			t.Fatalf("reviews after next-day event = %d, want 0", n)
		}
	})

	t.Run("late form event stores explicit review key", func(t *testing.T) {
		env := newTestEnv(t)
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		seedID, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "form", "form:1", "form-late-seed", gateInEvent(env.facilityNorthID, "full", time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)))
		if err != nil || seedID <= 0 || seq != 1 {
			t.Fatalf("seed form event: id=%d seq=%d err=%v", seedID, seq, err)
		}
		lateEv := gateInEvent(env.facilitySouthID, "empty", time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC))
		_, _, err = env.appendEvent(cid, actor, env.dispatcherID, "form", "form:2", "form-late-row", lateEv)
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("late form event error = %v, want ErrConflict", err)
		}
		var ce ConflictError
		if !errors.As(err, &ce) || ce.ReviewID <= 0 || ce.ExistingEventID != seedID || ce.Reason != "late_or_ambiguous_fact" {
			t.Fatalf("late form conflict = %+v", ce)
		}
		if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 1 {
			t.Fatalf("events after late form event = %d, want 1", n)
		}
		reviewID, reviewExternal, candidateBytes := env.pendingReview(cid)
		if reviewID != ce.ReviewID || reviewExternal != "form-late-row" {
			t.Fatalf("late form review id=%d external=%q, want id=%d external=form-late-row", reviewID, reviewExternal, ce.ReviewID)
		}
		var candidate map[string]any
		if err := json.Unmarshal(candidateBytes, &candidate); err != nil {
			t.Fatalf("late form candidate_payload: %v", err)
		}
		if candidate["external_id"] != "form-late-row" || candidate["pending_reason"] != "late_or_ambiguous_fact" {
			t.Fatalf("late form candidate fields = %v", candidate)
		}
		_, _, repeatErr := env.appendEvent(cid, actor, env.dispatcherID, "form", "form:2", "form-late-row", lateEv)
		if !errors.Is(repeatErr, ErrConflict) {
			t.Fatalf("repeat late form event error = %v, want ErrConflict", repeatErr)
		}
		var repeatCE ConflictError
		if !errors.As(repeatErr, &repeatCE) || repeatCE.ReviewID != reviewID {
			t.Fatalf("repeat late form conflict review = %d, want %d", repeatCE.ReviewID, reviewID)
		}
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 1 {
			t.Fatalf("reviews after repeat late form = %d, want 1", n)
		}
	})
}

func TestValidationNegatives(t *testing.T) {
	baseEv := func(env *testEnv) domain.Event {
		return domain.Event{
			Type:     domain.EventGateIn,
			Planned:  domain.Actual,
			FactDate: time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC),
			Reason:   "gate in",
			Payload:  mustJSON(domain.GateInPayload{FacilityID: env.facilityNorthID, LoadStatus: "full"}),
		}
	}
	cases := []struct {
		name           string
		source         string
		externalID     string
		mutate         func(*testEnv, *domain.Event)
		wantTransition bool
	}{
		{"invalid source", "email", "v-1", nil, false},
		{"empty planned", "form", "v-1", func(_ *testEnv, ev *domain.Event) { ev.Planned = "" }, false},
		{"invalid planned", "form", "v-1", func(_ *testEnv, ev *domain.Event) { ev.Planned = "maybe" }, false},
		{"unknown event type", "form", "v-1", func(_ *testEnv, ev *domain.Event) { ev.Type = "BOGUS" }, false},
		{"non-object array payload", "form", "v-1", func(_ *testEnv, ev *domain.Event) { ev.Payload = json.RawMessage("[]") }, false},
		{"string payload", "form", "v-1", func(_ *testEnv, ev *domain.Event) { ev.Payload = json.RawMessage(`"text"`) }, false},
		{"malformed payload", "form", "v-1", func(_ *testEnv, ev *domain.Event) { ev.Payload = json.RawMessage("{") }, false},
		{"trailing payload", "form", "v-1", func(_ *testEnv, ev *domain.Event) { ev.Payload = json.RawMessage("{} {}") }, false},
		{"null payload gate in", "form", "v-1", func(_ *testEnv, ev *domain.Event) { ev.Payload = json.RawMessage("null") }, false},
		{"gate out non-object payload", "form", "v-1", func(_ *testEnv, ev *domain.Event) {
			ev.Type = domain.EventGateOut
			ev.Payload = json.RawMessage("[]")
		}, false},
		{"whitespace external id", "import", "   ", nil, false},
		{"empty import external id", "import", "", nil, false},
		{"tab import external id", "import", "\t", nil, false},
		{"empty form external id", "form", "", nil, false},
		{"whitespace form external id", "form", "   ", nil, false},
		{"tab newline form external id", "form", "\t\n", nil, false},
		{"empty inventory external id", "inventory", "", nil, false},
		{"whitespace inventory external id", "inventory", " \t ", nil, false},
		{"invalid reducer transition", "form", "v-1", func(_ *testEnv, ev *domain.Event) {
			ev.Type = domain.EventSurveyCompleted
			ev.Payload = mustJSON(domain.SurveyCompletedPayload{SurveyID: 1, Verdict: "wear"})
		}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnv(t)
			cid := env.createContainer("CSQU3054383")
			actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
			ev := baseEv(env)
			if tc.mutate != nil {
				tc.mutate(env, &ev)
			}
			_, _, err := env.appendEvent(cid, actor, env.dispatcherID, tc.source, "test-ref", tc.externalID, ev)
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("error = %v, want ErrInvalid", err)
			}
			if tc.wantTransition {
				var te domain.ErrTransition
				if !errors.As(err, &te) {
					t.Fatalf("error = %v, want errors.As domain.ErrTransition", err)
				}
			}
			if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 0 {
				t.Fatalf("events after rejected input = %d, want 0", n)
			}
			if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 0 {
				t.Fatalf("reviews after rejected input = %d, want 0", n)
			}
			if _, ok := env.projection(cid); ok {
				t.Fatal("projection row exists after rejected input")
			}
		})
	}
}

func TestApplyReviewCrossContainerAndPayloadValidation(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	cid1 := env.createContainer("CSQU3054383")
	cid2 := env.createContainer("CSQU3050080")
	actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
	fact := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	seedID, seq, err := env.appendEvent(cid1, actor, env.dispatcherID, "import", "sheet:1", "row-cross", gateInEvent(env.facilityNorthID, "full", fact))
	if err != nil || seedID <= 0 || seq != 1 {
		t.Fatalf("seed event: id=%d seq=%d err=%v", seedID, seq, err)
	}
	_, _, err = env.appendEvent(cid1, actor, env.dispatcherID, "import", "sheet:1", "row-cross", gateInEvent(env.facilitySouthID, "empty", fact.Add(time.Hour)))
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("seed conflict error = %v, want ErrConflict", err)
	}
	var ce ConflictError
	if !errors.As(err, &ce) || ce.ReviewID <= 0 {
		t.Fatalf("seed conflict details = %+v", ce)
	}
	reviewID := ce.ReviewID
	before, _ := env.projection(cid1)

	validCorrection := mustJSON(domain.CorrectionPayload{
		TargetEventID:  seedID,
		LocationMode:   "at_facility",
		FacilityID:     &env.facilityNorthID,
		LastFacilityID: &env.facilityNorthID,
		LoadStatus:     "full",
		TripStatus:     "none",
		TripNumber:     "",
		TechCondition:  "ok",
	})
	err = env.gateway.WithCommand(ctx, cid2, actor, func(tx *Tx, locked Container) error {
		return env.store.ApplyAcceptedReview(ctx, tx, reviewID, env.dispatcherID, true, "cross", validCorrection)
	})
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-container review error = %v, want ErrNotFound", err)
	}
	if rev := env.review(reviewID); rev.Status != "pending" {
		t.Fatalf("cross-container attempt changed review status = %q", rev.Status)
	}
	if _, ok := env.projection(cid2); ok {
		t.Fatal("cross-container attempt created projection on cid2")
	}

	badPayloads := []json.RawMessage{nil, json.RawMessage("null"), json.RawMessage("[]"), json.RawMessage("{}"), json.RawMessage("{")}
	for i, bad := range badPayloads {
		payload := bad
		err = env.gateway.WithCommand(ctx, cid1, actor, func(tx *Tx, locked Container) error {
			return env.store.ApplyAcceptedReview(ctx, tx, reviewID, env.dispatcherID, true, "bad payload", payload)
		})
		if !errors.Is(err, ErrInvalid) {
			t.Fatalf("bad payload %d error = %v, want ErrInvalid", i, err)
		}
		if rev := env.review(reviewID); rev.Status != "pending" {
			t.Fatalf("bad payload %d changed review status = %q", i, rev.Status)
		}
		if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid1); n != 1 {
			t.Fatalf("events after bad payload %d = %d, want 1", i, n)
		}
		after, _ := env.projection(cid1)
		assertProjectionEqual(t, after, before, true)
	}
}

func TestAvailabilityReasonForState(t *testing.T) {
	goodID := int64(42)
	badID := int64(0)
	good := domain.AxisState{
		LocationMode:   "at_facility",
		FacilityID:     &goodID,
		LastFacilityID: &goodID,
		LoadStatus:     "full",
		TripStatus:     "none",
		TripNumber:     "",
		TechCondition:  "ok",
	}
	mk := func(mod func(*domain.AxisState)) domain.AxisState {
		s := good
		mod(&s)
		return s
	}
	cases := []struct {
		name  string
		state domain.AxisState
		flags domain.Flags
		want  string
	}{
		{"zero needs review", domain.AxisState{}, domain.Flags{}, "needs_review"},
		{"known idle", good, domain.Flags{}, ""},
		{"active lease", good, domain.Flags{HasActiveLease: true}, "lease_active"},
		{"active repair flag", good, domain.Flags{HasActiveRepair: true}, "in_repair"},
		{"awaiting survey flag", good, domain.Flags{AwaitingSurvey: true}, "awaiting_survey"},
		{"active lease beats trip active", mk(func(s *domain.AxisState) {
			s.TripStatus = "active"
			s.TripNumber = "T-1"
		}), domain.Flags{HasActiveLease: true}, "lease_active"},
		{"damaged beats active lease", mk(func(s *domain.AxisState) { s.TechCondition = "damaged" }), domain.Flags{HasActiveLease: true}, "damaged"},
		{"in repair", mk(func(s *domain.AxisState) { s.TechCondition = "in_repair" }), domain.Flags{}, "in_repair"},
		{"awaiting survey", mk(func(s *domain.AxisState) { s.TechCondition = "awaiting_survey" }), domain.Flags{}, "awaiting_survey"},
		{"damaged", mk(func(s *domain.AxisState) { s.TechCondition = "damaged" }), domain.Flags{}, "damaged"},
		{"trip active", mk(func(s *domain.AxisState) {
			s.TripStatus = "active"
			s.TripNumber = "T-1"
		}), domain.Flags{}, "trip_active"},
		{"unknown tech needs review", mk(func(s *domain.AxisState) { s.TechCondition = "unknown" }), domain.Flags{}, "needs_review"},
		{"unknown location needs review", mk(func(s *domain.AxisState) {
			s.LocationMode = "unknown"
			s.FacilityID = nil
		}), domain.Flags{}, "needs_review"},
		{"unknown load needs review", mk(func(s *domain.AxisState) { s.LoadStatus = "unknown" }), domain.Flags{}, "needs_review"},
		{"at facility missing facility", mk(func(s *domain.AxisState) {
			s.LocationMode = "at_facility"
			s.FacilityID = nil
		}), domain.Flags{}, "needs_review"},
		{"none trip with number", mk(func(s *domain.AxisState) { s.TripNumber = "T-9" }), domain.Flags{}, "needs_review"},
		{"nonpositive last facility", mk(func(s *domain.AxisState) { s.LastFacilityID = &badID }), domain.Flags{}, "needs_review"},
		{"active trip missing number", mk(func(s *domain.AxisState) {
			s.TripStatus = "active"
			s.TripNumber = ""
		}), domain.Flags{}, "needs_review"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := availabilityReasonForState(tc.state, tc.flags); got != tc.want {
				t.Fatalf("availabilityReasonForState() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAvailabilityReasonDeterministicAndRebuilt(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	cid := env.createContainer("CSQU3054383")
	actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
	if _, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "form", "form:1", "form:1", gateInEvent(env.facilityNorthID, "full", time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC))); err != nil || seq != 1 {
		t.Fatalf("seed gate in: seq=%d err=%v", seq, err)
	}
	snap, ok := env.projection(cid)
	if !ok || snap.AvailabilityReason != "needs_review" {
		t.Fatalf("initial availability_reason = %q (ok=%v), want needs_review", snap.AvailabilityReason, ok)
	}
	inv := domain.InventoryConfirmedPayload{
		LocationMode:   "at_facility",
		FacilityID:     &env.facilitySouthID,
		LastFacilityID: &env.facilitySouthID,
		LoadStatus:     "empty",
		TripStatus:     "none",
		TripNumber:     "",
		TechCondition:  "awaiting_survey",
	}
	invEv := domain.Event{
		Type:     domain.EventInventoryConfirmed,
		Planned:  domain.Actual,
		FactDate: time.Date(2026, 12, 10, 11, 0, 0, 0, time.UTC),
		Reason:   "inventory",
		Payload:  mustJSON(inv),
	}
	eventID, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "form", "form:2", "form:2", invEv)
	if err != nil || eventID <= 0 || seq != 2 {
		t.Fatalf("append inventory confirmed: id=%d seq=%d err=%v", eventID, seq, err)
	}
	snapAfter, ok := env.projection(cid)
	if !ok || snapAfter.AvailabilityReason != "awaiting_survey" || snapAfter.Version != 2 {
		t.Fatalf("after inventory availability_reason=%q version=%d ok=%v", snapAfter.AvailabilityReason, snapAfter.Version, ok)
	}
	env.exec(`UPDATE container_state SET availability_reason = 'manual_wrong' WHERE container_id = $1`, cid)
	mismatch, err := env.store.RebuildAndCompare(ctx, cid)
	if err != nil || !mismatch {
		t.Fatalf("RebuildAndCompare corrupt availability = %v, %v, want true, nil", mismatch, err)
	}
	repaired, ok := env.projection(cid)
	if !ok || repaired.AvailabilityReason != "awaiting_survey" || repaired.Version != snapAfter.Version+1 {
		t.Fatalf("repaired projection = %+v (ok=%v), want availability awaiting_survey version %d", repaired, ok, snapAfter.Version+1)
	}
	env.exec(`DELETE FROM container_state WHERE container_id = $1`, cid)
	mismatch, err = env.store.RebuildAndCompare(ctx, cid)
	if err != nil || mismatch {
		t.Fatalf("RebuildAndCompare missing projection = %v, %v, want false, nil", mismatch, err)
	}
	restored, ok := env.projection(cid)
	if !ok || restored.AvailabilityReason != "awaiting_survey" || restored.Version != 2 {
		t.Fatalf("restored projection = %+v (ok=%v), want availability awaiting_survey version 2", restored, ok)
	}
	mismatch, err = env.store.RebuildAndCompare(ctx, cid)
	if err != nil || mismatch {
		t.Fatalf("RebuildAndCompare after availability restore = %v, %v, want false, nil", mismatch, err)
	}
}

func TestEventReviewsDecisionImmutable(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	cid := env.createContainer("CSQU3054383")
	actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
	fact := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	if _, _, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:1", "row-imm", gateInEvent(env.facilityNorthID, "full", fact)); err != nil {
		t.Fatalf("seed event: %v", err)
	}
	_, _, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:1", "row-imm", gateInEvent(env.facilitySouthID, "empty", fact.Add(time.Hour)))
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("conflict error = %v, want ErrConflict", err)
	}
	var ce ConflictError
	if !errors.As(err, &ce) || ce.ReviewID <= 0 {
		t.Fatalf("conflict details = %+v", ce)
	}
	reviewID := ce.ReviewID
	err = env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
		return env.store.ApplyAcceptedReview(ctx, tx, reviewID, env.dispatcherID, false, "rejected once", nil)
	})
	if err != nil {
		t.Fatalf("reject review: %v", err)
	}
	rejected := env.review(reviewID)
	if rejected.Status != "rejected" {
		t.Fatalf("review status = %q, want rejected", rejected.Status)
	}

	_, err = env.pool.Exec(ctx, `UPDATE event_reviews SET reason = 'tampered' WHERE id = $1`, reviewID)
	if err == nil {
		t.Fatal("decided event_reviews row update was accepted")
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23000" {
		t.Fatalf("decided review update error = %v (pgErr=%v), want SQLSTATE 23000", err, pgErr)
	}
	pgErr = nil
	_, err = env.pool.Exec(ctx, `UPDATE event_reviews SET status = 'pending', reviewed_by = NULL, reviewed_at = NULL, accepted_event_id = NULL WHERE id = $1`, reviewID)
	if err == nil {
		t.Fatal("decided event_reviews status reset was accepted")
	}
	if !errors.As(err, &pgErr) || pgErr.Code != "23000" {
		t.Fatalf("decided review status reset error = %v (pgErr=%v), want SQLSTATE 23000", err, pgErr)
	}
	pgErr = nil
	_, err = env.pool.Exec(ctx, `DELETE FROM event_reviews WHERE id = $1`, reviewID)
	if err == nil {
		t.Fatal("event_reviews delete was accepted")
	}
	if !errors.As(err, &pgErr) || pgErr.Code != "23000" {
		t.Fatalf("event_reviews delete error = %v (pgErr=%v), want SQLSTATE 23000", err, pgErr)
	}
	if rev := env.review(reviewID); !testReviewEqual(rev, rejected) {
		t.Fatalf("decided review changed: got=%+v want=%+v", rev, rejected)
	}
}

func TestApplyAcceptedReviewBypassesLateCheckForDateOnlyToday(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	cid := env.createContainer("CSQU3054383")
	actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
	now := time.Now().UTC()
	fact := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	origEv := gateInEvent(env.facilityNorthID, "full", fact)
	origEv.DateOnly = true
	origID, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:today", "today-row", origEv)
	if err != nil || origID <= 0 || seq != 1 {
		t.Fatalf("seed date-only today event: id=%d seq=%d err=%v", origID, seq, err)
	}
	conflictEv := gateInEvent(env.facilitySouthID, "empty", fact.Add(time.Hour))
	_, _, err = env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:today", "today-row", conflictEv)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("conflict append error = %v, want ErrConflict", err)
	}
	var ce ConflictError
	if !errors.As(err, &ce) || ce.ReviewID <= 0 {
		t.Fatalf("conflict details = %+v", ce)
	}
	reviewID := ce.ReviewID
	if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1 AND status = 'pending'`, cid); n != 1 {
		t.Fatalf("pending reviews before accept = %d, want 1", n)
	}
	correction := mustJSON(domain.CorrectionPayload{
		TargetEventID:  origID,
		LocationMode:   "at_facility",
		FacilityID:     &env.facilitySouthID,
		LastFacilityID: &env.facilitySouthID,
		LoadStatus:     "empty",
		TripStatus:     "none",
		TripNumber:     "",
		TechCondition:  "ok",
	})
	err = env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
		return env.store.ApplyAcceptedReview(ctx, tx, reviewID, env.dispatcherID, true, "confirmed today correction", correction)
	})
	if err != nil {
		t.Fatalf("accept date-only today review: %v", err)
	}
	if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1 AND status = 'pending'`, cid); n != 0 {
		t.Fatalf("pending reviews after accept = %d, want 0", n)
	}
	var corrID int64
	var corrSeq int
	var corrExternal, corrType string
	if err := env.pool.QueryRow(ctx, `SELECT id, append_seq, event_type, external_id FROM container_events WHERE container_id = $1 AND event_type = 'CORRECTION'`, cid).Scan(&corrID, &corrSeq, &corrType, &corrExternal); err != nil {
		t.Fatalf("load correction event: %v", err)
	}
	wantExternal := fmt.Sprintf("review:%d", reviewID)
	if corrID <= 0 || corrSeq != 2 || corrType != "CORRECTION" || corrExternal != wantExternal {
		t.Fatalf("correction event = id=%d seq=%d type=%q external=%q, want seq2 external %q", corrID, corrSeq, corrType, corrExternal, wantExternal)
	}
	gotReview := env.review(reviewID)
	if gotReview.Status != "accepted" || !testInt64PtrEqual(gotReview.AcceptedEventID, &corrID) {
		t.Fatalf("accepted review = %+v, want accepted event %d", gotReview, corrID)
	}
	var corrFact time.Time
	if err := env.pool.QueryRow(ctx, `SELECT fact_date FROM container_events WHERE id = $1`, corrID).Scan(&corrFact); err != nil {
		t.Fatalf("load correction fact_date: %v", err)
	}
	wantProjection := projectionSnapshot{
		LocationMode:    "at_facility",
		FacilityID:      &env.facilitySouthID,
		LastFacilityID:  &env.facilitySouthID,
		LocationEventID: &corrID,
		LocationAt:      &corrFact,
		LoadStatus:      "empty",
		LoadEventID:     &corrID,
		LoadAt:          &corrFact,
		TripStatus:      "none",
		TripNumber:      "",
		TripEventID:     nil,
		TripAt:          nil,
		TechCondition:   "ok",
		TechEventID:     &corrID,
		TechAt:          &corrFact,
		Version:         2,
	}
	snap, ok := env.projection(cid)
	if !ok {
		t.Fatal("projection missing after accepted correction")
	}
	assertProjectionEqual(t, snap, wantProjection, true)
	if err := env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
		return env.store.ApplyAcceptedReview(ctx, tx, reviewID, env.dispatcherID, true, "confirmed today correction", correction)
	}); err != nil {
		t.Fatalf("replay accept: %v", err)
	}
	if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 2 {
		t.Fatalf("events after replay accept = %d, want 2", n)
	}
	if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 1 {
		t.Fatalf("reviews after replay accept = %d, want 1", n)
	}
	if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1 AND status = 'pending'`, cid); n != 0 {
		t.Fatalf("pending reviews after replay accept = %d, want 0", n)
	}
	mismatch, err := env.store.RebuildAndCompare(ctx, cid)
	if err != nil || mismatch {
		t.Fatalf("RebuildAndCompare = %v, %v, want false, nil", mismatch, err)
	}
}

func TestApplyAcceptedReviewValidatesCorrectionTarget(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	cid1 := env.createContainer("CSQU3054383")
	cid2 := env.createContainer("CSQU3050080")
	actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
	fact := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	seedID, _, err := env.appendEvent(cid1, actor, env.dispatcherID, "import", "sheet:1", "row-target", gateInEvent(env.facilityNorthID, "full", fact))
	if err != nil {
		t.Fatalf("seed cid1 event: %v", err)
	}
	otherID, _, err := env.appendEvent(cid2, actor, env.dispatcherID, "import", "sheet:2", "row-other", gateInEvent(env.facilityNorthID, "full", fact))
	if err != nil {
		t.Fatalf("seed cid2 event: %v", err)
	}
	_, _, err = env.appendEvent(cid1, actor, env.dispatcherID, "import", "sheet:1", "row-target", gateInEvent(env.facilitySouthID, "empty", fact.Add(time.Hour)))
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("conflict append error = %v, want ErrConflict", err)
	}
	var ce ConflictError
	if !errors.As(err, &ce) || ce.ReviewID <= 0 {
		t.Fatalf("conflict details = %+v", ce)
	}
	reviewID := ce.ReviewID
	before, _ := env.projection(cid1)
	base := domain.CorrectionPayload{
		LocationMode:   "at_facility",
		FacilityID:     &env.facilitySouthID,
		LastFacilityID: &env.facilitySouthID,
		LoadStatus:     "empty",
		TripStatus:     "none",
		TripNumber:     "",
		TechCondition:  "ok",
	}
	withTarget := func(id int64) domain.CorrectionPayload {
		p := base
		p.TargetEventID = id
		return p
	}
	invalidTargets := []struct {
		name    string
		payload []byte
	}{
		{"missing target", mustJSON(base)},
		{"zero target", mustJSON(withTarget(0))},
		{"negative target", mustJSON(withTarget(-1))},
		{"nonexistent target", mustJSON(withTarget(999999))},
		{"cross-container target", mustJSON(withTarget(otherID))},
		{"malformed target", []byte(`{"target_event_id":"bad","location_mode":"at_facility","facility_id":1,"last_facility_id":1,"load_status":"empty","trip_status":"none","trip_number":"","tech_condition":"ok"}`)},
	}
	for _, tc := range invalidTargets {
		t.Run(tc.name, func(t *testing.T) {
			err := env.gateway.WithCommand(ctx, cid1, actor, func(tx *Tx, locked Container) error {
				return env.store.ApplyAcceptedReview(ctx, tx, reviewID, env.dispatcherID, true, "invalid target", tc.payload)
			})
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("error = %v, want ErrInvalid", err)
			}
			if rev := env.review(reviewID); rev.Status != "pending" || rev.AcceptedEventID != nil {
				t.Fatalf("review changed after invalid target: %+v", rev)
			}
			if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid1); n != 1 {
				t.Fatalf("cid1 events after invalid target = %d, want 1", n)
			}
			after, _ := env.projection(cid1)
			assertProjectionEqual(t, after, before, true)
		})
	}
	valid := withTarget(seedID)
	if err := env.gateway.WithCommand(ctx, cid1, actor, func(tx *Tx, locked Container) error {
		return env.store.ApplyAcceptedReview(ctx, tx, reviewID, env.dispatcherID, true, "valid target", mustJSON(valid))
	}); err != nil {
		t.Fatalf("valid target accept: %v", err)
	}
	rev := env.review(reviewID)
	if rev.Status != "accepted" || rev.AcceptedEventID == nil || *rev.AcceptedEventID <= 0 {
		t.Fatalf("accepted review = %+v", rev)
	}
	if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid1); n != 2 {
		t.Fatalf("cid1 events after valid accept = %d, want 2", n)
	}
}

func inventoryConfirmedEvent(facilityID int64, load, tech string, fact time.Time) domain.Event {
	return domain.Event{
		Type:     domain.EventInventoryConfirmed,
		Planned:  domain.Actual,
		FactDate: fact,
		Reason:   "inventory",
		Payload: mustJSON(domain.InventoryConfirmedPayload{
			LocationMode:   "at_facility",
			FacilityID:     &facilityID,
			LastFacilityID: &facilityID,
			LoadStatus:     load,
			TripStatus:     "none",
			TripNumber:     "",
			TechCondition:  tech,
		}),
	}
}

func correctionPayloadFor(targetID, facilityID int64, load, tech string) json.RawMessage {
	return mustJSON(domain.CorrectionPayload{
		TargetEventID:  targetID,
		LocationMode:   "at_facility",
		FacilityID:     &facilityID,
		LastFacilityID: &facilityID,
		LoadStatus:     load,
		TripStatus:     "none",
		TripNumber:     "",
		TechCondition:  tech,
	})
}

func TestRepairDispatchAllowsOwnNewRepairJobAndRejectsOtherActiveRepair(t *testing.T) {
	t.Run("own inserted repair job is excluded from active repair flag", func(t *testing.T) {
		env := newTestEnv(t)
		ctx := context.Background()
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		if _, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "form", "form:inv", "form:inv", inventoryConfirmedEvent(env.facilityNorthID, "empty", "damaged", time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC))); err != nil || seq != 1 {
			t.Fatalf("seed damaged inventory: seq=%d err=%v", seq, err)
		}
		var repairID, dispatchEventID int64
		dispatchEv := domain.Event{
			Type:     domain.EventRepairDispatched,
			Planned:  domain.Actual,
			FactDate: time.Date(2026, 12, 10, 11, 0, 0, 0, time.UTC),
			Reason:   "repair dispatch",
			Payload:  mustJSON(domain.RepairDispatchedPayload{RepairJobID: 0, ContractorFacilityID: env.contractorID}),
		}
		err := env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
			var err error
			repairID, err = tx.CreateRepairJob(ctx, env.contractorID, dispatchEv.FactDate)
			if err != nil {
				return err
			}
			dispatchEv.Payload = mustJSON(domain.RepairDispatchedPayload{RepairJobID: repairID, ContractorFacilityID: env.contractorID})
			dispatchEventID, _, err = env.store.AppendEvent(ctx, tx, locked.ID, env.dispatcherID, "form", "form:repair", "form:repair", dispatchEv)
			return err
		})
		if err != nil {
			t.Fatalf("append repair dispatched with own repair job: %v", err)
		}
		if repairID <= 0 || dispatchEventID <= 0 {
			t.Fatalf("repairID=%d dispatchEventID=%d, want positive", repairID, dispatchEventID)
		}
		snap, ok := env.projection(cid)
		if !ok {
			t.Fatal("projection missing after repair dispatch")
		}
		if snap.TechCondition != "in_repair" || snap.AvailabilityReason != "in_repair" || snap.Version != 2 || !testInt64PtrEqual(snap.TechEventID, &dispatchEventID) {
			t.Fatalf("projection after own repair dispatch = %+v", snap)
		}
		if n := env.count(`SELECT count(*) FROM repair_jobs WHERE container_id = $1 AND completed_at IS NULL`, cid); n != 1 {
			t.Fatalf("active repair jobs = %d, want 1", n)
		}
	})

	t.Run("wrong payload ID rolls back typed repair insert", func(t *testing.T) {
		env := newTestEnv(t)
		ctx := context.Background()
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		if _, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "form", "form:inv", "form:inv", inventoryConfirmedEvent(env.facilityNorthID, "empty", "damaged", time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC))); err != nil || seq != 1 {
			t.Fatalf("seed damaged inventory: seq=%d err=%v", seq, err)
		}
		before, beforeOK := env.projection(cid)
		if !beforeOK {
			t.Fatal("projection missing before negative repair dispatch")
		}
		var ownRepairID int64
		err := env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
			dispatchAt := time.Date(2026, 12, 10, 11, 0, 0, 0, time.UTC)
			var err error
			ownRepairID, err = tx.CreateRepairJob(ctx, env.contractorID, dispatchAt)
			if err != nil {
				return err
			}
			dispatchEv := domain.Event{
				Type:     domain.EventRepairDispatched,
				Planned:  domain.Actual,
				FactDate: dispatchAt,
				Reason:   "repair dispatch",
				Payload:  mustJSON(domain.RepairDispatchedPayload{RepairJobID: ownRepairID + 1000, ContractorFacilityID: env.contractorID}),
			}
			_, _, appendErr := env.store.AppendEvent(ctx, tx, locked.ID, env.dispatcherID, "form", "form:repair", "form:repair", dispatchEv)
			return appendErr
		})
		if !errors.Is(err, ErrInvalid) {
			t.Fatalf("dispatch with another active repair error = %v, want ErrInvalid", err)
		}
		if n := env.count(`SELECT count(*) FROM repair_jobs WHERE container_id = $1`, cid); n != 0 {
			t.Fatalf("repair jobs after rollback = %d, want 0", n)
		}
		if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 1 {
			t.Fatalf("events after rollback = %d, want 1", n)
		}
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 0 {
			t.Fatalf("reviews after rollback = %d, want 0", n)
		}
		after, _ := env.projection(cid)
		assertProjectionEqual(t, after, before, true)
	})
}

func TestAppendAvailabilityReasonUsesFlagsAndPendingReview(t *testing.T) {
	t.Run("active lease", func(t *testing.T) {
		env := newTestEnv(t)
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		if _, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "form", "form:inv", "form:inv", inventoryConfirmedEvent(env.facilityNorthID, "full", "ok", time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC))); err != nil || seq != 1 {
			t.Fatalf("seed inventory: seq=%d err=%v", seq, err)
		}
		env.exec(`INSERT INTO leases (container_id, lessee, issued_on, daily_rate_minor, free_days, day_rule, vat_mode, vat_rate_bps, rounding_mode, timezone, terms_version) VALUES ($1, 'Test Lessee', '2026-12-01', 120000, 0, 'return_day_free', 'vat_on_top', 2200, 'total', 'Europe/Kaliningrad', 'v1')`, cid)
		if _, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "form", "form:gate", "form:gate", gateInEvent(env.facilitySouthID, "empty", time.Date(2026, 12, 10, 11, 0, 0, 0, time.UTC))); err != nil || seq != 2 {
			t.Fatalf("append gate in during lease: seq=%d err=%v", seq, err)
		}
		snap, ok := env.projection(cid)
		if !ok || snap.AvailabilityReason != "lease_active" {
			t.Fatalf("projection with active lease = %+v (ok=%v), want lease_active", snap, ok)
		}
	})
	t.Run("active repair flag", func(t *testing.T) {
		env := newTestEnv(t)
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		if _, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "form", "form:inv", "form:inv", inventoryConfirmedEvent(env.facilityNorthID, "full", "ok", time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC))); err != nil || seq != 1 {
			t.Fatalf("seed inventory: seq=%d err=%v", seq, err)
		}
		env.exec(`INSERT INTO repair_jobs (container_id, contractor_facility_id, dispatched_by) VALUES ($1, $2, $3)`, cid, env.contractorID, env.dispatcherID)
		if _, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "form", "form:gate", "form:gate", gateInEvent(env.facilitySouthID, "empty", time.Date(2026, 12, 10, 11, 0, 0, 0, time.UTC))); err != nil || seq != 2 {
			t.Fatalf("append gate in with active repair: seq=%d err=%v", seq, err)
		}
		snap, ok := env.projection(cid)
		if !ok || snap.AvailabilityReason != "in_repair" {
			t.Fatalf("projection with active repair flag = %+v (ok=%v), want in_repair", snap, ok)
		}
	})
	t.Run("pending review", func(t *testing.T) {
		env := newTestEnv(t)
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		fact := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
		if _, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:1", "pending-seed", inventoryConfirmedEvent(env.facilityNorthID, "full", "ok", fact)); err != nil || seq != 1 {
			t.Fatalf("seed inventory: seq=%d err=%v", seq, err)
		}
		if snap, ok := env.projection(cid); !ok || snap.AvailabilityReason != "" {
			t.Fatalf("seed projection availability = %q (ok=%v), want empty", snap.AvailabilityReason, ok)
		}
		_, _, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:2", "pending-seed", gateInEvent(env.facilitySouthID, "empty", fact.Add(time.Hour)))
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("conflict append error = %v, want ErrConflict", err)
		}
		if _, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "form", "form:gate", "form:gate", gateInEvent(env.facilitySouthID, "empty", fact.Add(2*time.Hour))); err != nil || seq != 2 {
			t.Fatalf("append while pending review exists: seq=%d err=%v", seq, err)
		}
		snap, ok := env.projection(cid)
		if !ok || snap.AvailabilityReason != "" || snap.Version != 2 {
			t.Fatalf("projection with pending review = %+v (ok=%v), want base reason empty and version 2", snap, ok)
		}
		env.assertAvailability(cid, "needs_review")
	})
}

func TestCleanConflictPathDoesNotWriteProjection(t *testing.T) {
	t.Run("existing projection", func(t *testing.T) {
		env := newTestEnv(t)
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		fact := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
		if _, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:1", "row-clean-avail", inventoryConfirmedEvent(env.facilityNorthID, "full", "damaged", fact)); err != nil || seq != 1 {
			t.Fatalf("seed inventory: seq=%d err=%v", seq, err)
		}
		before, ok := env.projection(cid)
		if !ok || before.AvailabilityReason != "damaged" {
			t.Fatalf("seed projection = %+v (ok=%v), want damaged availability", before, ok)
		}
		_, _, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:2", "row-clean-avail", gateInEvent(env.facilitySouthID, "empty", fact.Add(time.Hour)))
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("conflict append error = %v, want ErrConflict", err)
		}
		var ce ConflictError
		if !errors.As(err, &ce) || ce.ReviewID <= 0 || ce.ReviewStatus != "pending" {
			t.Fatalf("conflict error = %+v (err=%v)", ce, err)
		}
		after, ok := env.projection(cid)
		if !ok {
			t.Fatal("projection missing after clean conflict")
		}
		assertProjectionEqual(t, after, before, true)
		env.assertAvailability(cid, "needs_review")
		if mismatch, err := env.store.RebuildAndCompare(context.Background(), cid); err != nil || mismatch {
			t.Fatalf("RebuildAndCompare while pending = %v, %v, want false, nil", mismatch, err)
		}
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1 AND status = 'pending'`, cid); n != 1 {
			t.Fatalf("pending reviews = %d, want 1", n)
		}
	})
	t.Run("absent projection is not created", func(t *testing.T) {
		env := newTestEnv(t)
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		fact := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
		if _, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:1", "row-absent-avail", gateInEvent(env.facilityNorthID, "full", fact)); err != nil || seq != 1 {
			t.Fatalf("seed gate in: seq=%d err=%v", seq, err)
		}
		env.exec(`DELETE FROM container_state WHERE container_id = $1`, cid)
		if _, ok := env.projection(cid); ok {
			t.Fatal("projection still exists after manual delete")
		}
		_, _, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:2", "row-absent-avail", gateInEvent(env.facilitySouthID, "empty", fact.Add(time.Hour)))
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("conflict append error = %v, want ErrConflict", err)
		}
		if _, ok := env.projection(cid); ok {
			t.Fatal("clean conflict created projection row for container without state")
		}
		env.assertAvailability(cid, "needs_review")
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1 AND status = 'pending'`, cid); n != 1 {
			t.Fatalf("pending reviews = %d, want 1", n)
		}
	})
}

func TestRebuildAndCompareAvailabilityFlagsPendingReviewRepairAndRestore(t *testing.T) {
	ctx := context.Background()
	t.Run("active lease corrupt repair and missing restore", func(t *testing.T) {
		env := newTestEnv(t)
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		fact := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
		if _, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "form", "form:inv", "form:inv", inventoryConfirmedEvent(env.facilityNorthID, "full", "ok", fact)); err != nil || seq != 1 {
			t.Fatalf("seed inventory: seq=%d err=%v", seq, err)
		}
		if err := env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
			if _, _, err := env.store.AppendEvent(ctx, tx, locked.ID, actor.ID, "form", "form:lease", "form:lease", domain.Event{Type: domain.EventLeaseIssued, Planned: domain.Actual, FactDate: fact.Add(time.Hour), Reason: "lease issued", Payload: mustJSON(domain.LeaseIssuedPayload{LeaseID: 1})}); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO leases (container_id, lessee, issued_on, daily_rate_minor, free_days, day_rule, vat_mode, vat_rate_bps, rounding_mode, timezone, terms_version) VALUES ($1, 'Test Lessee', '2026-12-01', 120000, 0, 'return_day_free', 'vat_on_top', 2200, 'total', 'Europe/Kaliningrad', 'v1')`, locked.ID)
			return err
		}); err != nil {
			t.Fatalf("issue lease: %v", err)
		}
		before, ok := env.projection(cid)
		if !ok || before.AvailabilityReason != "lease_active" || before.Version != 2 {
			t.Fatalf("projection with replayed active lease = %+v (ok=%v)", before, ok)
		}
		env.exec(`UPDATE container_state SET availability_reason = 'manual_wrong' WHERE container_id = $1`, cid)
		mismatch, err := env.store.RebuildAndCompare(ctx, cid)
		if err != nil || !mismatch {
			t.Fatalf("RebuildAndCompare corrupt lease availability = %v, %v, want true, nil", mismatch, err)
		}
		repaired, ok := env.projection(cid)
		if !ok || repaired.AvailabilityReason != "lease_active" || repaired.Version != before.Version+1 {
			t.Fatalf("repaired lease projection = %+v (ok=%v), want lease_active version %d", repaired, ok, before.Version+1)
		}
		env.exec(`DELETE FROM container_state WHERE container_id = $1`, cid)
		mismatch, err = env.store.RebuildAndCompare(ctx, cid)
		if err != nil || mismatch {
			t.Fatalf("RebuildAndCompare missing lease projection = %v, %v, want false, nil", mismatch, err)
		}
		restored, ok := env.projection(cid)
		if !ok || restored.AvailabilityReason != "lease_active" || restored.Version != 2 {
			t.Fatalf("restored lease projection = %+v (ok=%v), want lease_active version 2", restored, ok)
		}
		if mismatch, err := env.store.RebuildAndCompare(ctx, cid); err != nil || mismatch {
			t.Fatalf("RebuildAndCompare after lease restore = %v, %v, want false, nil", mismatch, err)
		}
	})

	t.Run("active repair flag corrupt repair and missing restore", func(t *testing.T) {
		env := newTestEnv(t)
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		fact := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
		if _, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "form", "form:inv", "form:inv", inventoryConfirmedEvent(env.facilityNorthID, "empty", "damaged", fact)); err != nil || seq != 1 {
			t.Fatalf("seed damaged inventory: seq=%d err=%v", seq, err)
		}
		var repairID int64
		err := env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
			var err error
			repairID, err = tx.CreateRepairJob(ctx, env.contractorID, fact.Add(time.Hour))
			if err != nil {
				return err
			}
			_, _, appendErr := env.store.AppendEvent(ctx, tx, locked.ID, env.dispatcherID, "form", "form:repair", "form:repair", domain.Event{
				Type:     domain.EventRepairDispatched,
				Planned:  domain.Actual,
				FactDate: fact.Add(time.Hour),
				Reason:   "repair dispatch",
				Payload:  mustJSON(domain.RepairDispatchedPayload{RepairJobID: repairID, ContractorFacilityID: env.contractorID}),
			})
			return appendErr
		})
		if err != nil {
			t.Fatalf("append repair dispatched: %v", err)
		}
		if _, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "form", "form:inv2", "form:inv2", inventoryConfirmedEvent(env.facilityNorthID, "full", "ok", fact.Add(2*time.Hour))); err != nil || seq != 3 {
			t.Fatalf("append inventory with active repair: seq=%d err=%v", seq, err)
		}
		before, ok := env.projection(cid)
		if !ok || before.TechCondition != "ok" || before.AvailabilityReason != "in_repair" || before.Version != 3 {
			t.Fatalf("projection with active repair flag = %+v (ok=%v), want in_repair", before, ok)
		}
		env.exec(`UPDATE container_state SET availability_reason = 'manual_wrong' WHERE container_id = $1`, cid)
		mismatch, err := env.store.RebuildAndCompare(ctx, cid)
		if err != nil || !mismatch {
			t.Fatalf("RebuildAndCompare corrupt repair availability = %v, %v, want true, nil", mismatch, err)
		}
		repaired, ok := env.projection(cid)
		if !ok || repaired.AvailabilityReason != "in_repair" || repaired.Version != before.Version+1 {
			t.Fatalf("repaired repair projection = %+v (ok=%v), want in_repair version %d", repaired, ok, before.Version+1)
		}
		env.exec(`DELETE FROM container_state WHERE container_id = $1`, cid)
		mismatch, err = env.store.RebuildAndCompare(ctx, cid)
		if err != nil || mismatch {
			t.Fatalf("RebuildAndCompare missing repair projection = %v, %v, want false, nil", mismatch, err)
		}
		restored, ok := env.projection(cid)
		if !ok || restored.AvailabilityReason != "in_repair" || restored.Version != 3 {
			t.Fatalf("restored repair projection = %+v (ok=%v), want in_repair version 3", restored, ok)
		}
		if mismatch, err := env.store.RebuildAndCompare(ctx, cid); err != nil || mismatch {
			t.Fatalf("RebuildAndCompare after repair restore = %v, %v, want false, nil", mismatch, err)
		}
	})

	t.Run("pending review corrupt repair and missing restore", func(t *testing.T) {
		env := newTestEnv(t)
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		fact := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
		if _, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:1", "reb-pending-seed", inventoryConfirmedEvent(env.facilityNorthID, "full", "ok", fact)); err != nil || seq != 1 {
			t.Fatalf("seed inventory: seq=%d err=%v", seq, err)
		}
		_, _, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:2", "reb-pending-seed", gateInEvent(env.facilitySouthID, "empty", fact.Add(time.Hour)))
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("conflict append error = %v, want ErrConflict", err)
		}
		before, ok := env.projection(cid)
		if !ok || before.AvailabilityReason != "" || before.Version != 1 {
			t.Fatalf("projection with pending review = %+v (ok=%v), want base reason empty and version 1", before, ok)
		}
		env.exec(`UPDATE container_state SET availability_reason = 'manual_wrong' WHERE container_id = $1`, cid)
		mismatch, err := env.store.RebuildAndCompare(ctx, cid)
		if err != nil || !mismatch {
			t.Fatalf("RebuildAndCompare corrupt pending availability = %v, %v, want true, nil", mismatch, err)
		}
		repaired, ok := env.projection(cid)
		if !ok || repaired.AvailabilityReason != "" || repaired.Version != before.Version+1 {
			t.Fatalf("repaired pending projection = %+v (ok=%v), want base reason empty and version %d", repaired, ok, before.Version+1)
		}
		env.exec(`DELETE FROM container_state WHERE container_id = $1`, cid)
		mismatch, err = env.store.RebuildAndCompare(ctx, cid)
		if err != nil || mismatch {
			t.Fatalf("RebuildAndCompare missing pending projection = %v, %v, want false, nil", mismatch, err)
		}
		restored, ok := env.projection(cid)
		if !ok || restored.AvailabilityReason != "" || restored.Version != 1 {
			t.Fatalf("restored pending projection = %+v (ok=%v), want base reason empty and version 1", restored, ok)
		}
		env.assertAvailability(cid, "needs_review")
		if mismatch, err := env.store.RebuildAndCompare(ctx, cid); err != nil || mismatch {
			t.Fatalf("RebuildAndCompare after pending restore = %v, %v, want false, nil", mismatch, err)
		}
	})
}

func TestDateOnlyComparisonUsesOperatorLocalDay(t *testing.T) {
	t.Run("early local datetime makes same local day date-only ambiguous", func(t *testing.T) {
		env := newTestEnv(t)
		ctx := context.Background()
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		earlyLocal := time.Date(2026, 12, 15, 0, 30, 0, 0, operatorLocation())
		seedID, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:1", "tz-early-seed", gateInEvent(env.facilityNorthID, "full", earlyLocal))
		if err != nil || seedID <= 0 || seq != 1 {
			t.Fatalf("seed early local event: id=%d seq=%d err=%v", seedID, seq, err)
		}
		wantStored := time.Date(2026, 12, 14, 22, 30, 0, 0, time.UTC)
		var stored time.Time
		if err := env.pool.QueryRow(ctx, `SELECT fact_date FROM container_events WHERE id = $1`, seedID).Scan(&stored); err != nil {
			t.Fatalf("load early local fact_date: %v", err)
		}
		if !stored.Equal(wantStored) {
			t.Fatalf("stored early local fact_date = %v, want previous UTC date %v", stored, wantStored)
		}
		before, _ := env.projection(cid)
		dateOnly := gateInEvent(env.facilitySouthID, "empty", time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
		dateOnly.DateOnly = true
		_, _, err = env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:2", "tz-early-date", dateOnly)
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("same local day date-only error = %v, want ErrConflict", err)
		}
		var ce ConflictError
		if !errors.As(err, &ce) || ce.ReviewID <= 0 || ce.Reason != "late_or_ambiguous_fact" {
			t.Fatalf("date-only conflict details = %+v", ce)
		}
		if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 1 {
			t.Fatalf("events after ambiguous date-only = %d, want 1", n)
		}
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1 AND status = 'pending'`, cid); n != 1 {
			t.Fatalf("pending reviews after ambiguous date-only = %d, want 1", n)
		}
		after, _ := env.projection(cid)
		assertProjectionEqual(t, after, before, true)
	})

	t.Run("next local day datetime after date-only is allowed", func(t *testing.T) {
		env := newTestEnv(t)
		ctx := context.Background()
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		dateOnly := gateInEvent(env.facilityNorthID, "full", time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
		dateOnly.DateOnly = true
		if _, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:1", "tz-next-a", dateOnly); err != nil || seq != 1 {
			t.Fatalf("seed date-only event: seq=%d err=%v", seq, err)
		}
		nextLocal := time.Date(2026, 12, 16, 0, 30, 0, 0, operatorLocation())
		eventID, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:2", "tz-next-b", gateInEvent(env.facilitySouthID, "empty", nextLocal))
		if err != nil || eventID <= 0 || seq != 2 {
			t.Fatalf("next local day datetime: id=%d seq=%d err=%v", eventID, seq, err)
		}
		wantStored := time.Date(2026, 12, 15, 22, 30, 0, 0, time.UTC)
		var stored time.Time
		if err := env.pool.QueryRow(ctx, `SELECT fact_date FROM container_events WHERE id = $1`, eventID).Scan(&stored); err != nil {
			t.Fatalf("load next local fact_date: %v", err)
		}
		if !stored.Equal(wantStored) {
			t.Fatalf("stored next local fact_date = %v, want %v", stored, wantStored)
		}
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 0 {
			t.Fatalf("reviews after next local day event = %d, want 0", n)
		}
		snap, ok := env.projection(cid)
		if !ok || !testInt64PtrEqual(snap.LocationEventID, &eventID) || snap.Version != 2 {
			t.Fatalf("projection after next local day event = %+v (ok=%v)", snap, ok)
		}
	})
}

func TestRepeatCandidateAfterDecisionIsIdempotent(t *testing.T) {
	ctx := context.Background()
	t.Run("accepted conflict repeat returns existing decision and changed payload creates new pending review", func(t *testing.T) {
		env := newTestEnv(t)
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		fact := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
		seedID, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:1", "row-acc-conflict", gateInEvent(env.facilityNorthID, "full", fact))
		if err != nil || seedID <= 0 || seq != 1 {
			t.Fatalf("seed event: id=%d seq=%d err=%v", seedID, seq, err)
		}
		conflictEv := gateInEvent(env.facilitySouthID, "empty", fact.Add(time.Hour))
		_, _, err = env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:2", "row-acc-conflict", conflictEv)
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("initial conflict error = %v, want ErrConflict", err)
		}
		var initial ConflictError
		if !errors.As(err, &initial) || initial.ReviewID <= 0 || initial.ReviewStatus != "pending" {
			t.Fatalf("initial conflict details = %+v (err=%v)", initial, err)
		}
		if err := env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
			return env.store.ApplyAcceptedReview(ctx, tx, initial.ReviewID, env.dispatcherID, true, "accepted", correctionPayloadFor(seedID, env.facilitySouthID, "empty", "ok"))
		}); err != nil {
			t.Fatalf("accept conflict review: %v", err)
		}
		acceptedReview := env.review(initial.ReviewID)
		if acceptedReview.Status != "accepted" {
			t.Fatalf("review status after accept = %q, want accepted", acceptedReview.Status)
		}
		beforeRepeat, _ := env.projection(cid)
		_, _, err = env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:2", "row-acc-conflict", conflictEv)
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("repeat after accept error = %v, want ErrConflict", err)
		}
		var repeat ConflictError
		if !errors.As(err, &repeat) || repeat.ReviewID != initial.ReviewID || repeat.ReviewStatus != "accepted" ||
			repeat.ExistingEventID != seedID || repeat.Reason != "external_id_conflict" {
			t.Fatalf("repeat conflict decision = %+v (err=%v), want review %d accepted", repeat, err, initial.ReviewID)
		}
		if rev := env.review(initial.ReviewID); !testReviewEqual(rev, acceptedReview) {
			t.Fatalf("accepted review changed on repeat: got=%+v want=%+v", rev, acceptedReview)
		}
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 1 {
			t.Fatalf("reviews after accepted repeat = %d, want 1", n)
		}
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1 AND status = 'pending'`, cid); n != 0 {
			t.Fatalf("pending reviews after accepted repeat = %d, want 0", n)
		}
		if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 2 {
			t.Fatalf("events after accepted repeat = %d, want 2", n)
		}
		afterRepeat, _ := env.projection(cid)
		assertProjectionEqual(t, afterRepeat, beforeRepeat, true)

		changedEv := gateInEvent(env.facilityNorthID, "empty", fact.Add(2*time.Hour))
		_, _, err = env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:3", "row-acc-conflict", changedEv)
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("changed payload conflict error = %v, want ErrConflict", err)
		}
		var changed ConflictError
		if !errors.As(err, &changed) || changed.ReviewID <= 0 || changed.ReviewID == initial.ReviewID || changed.ReviewStatus != "pending" {
			t.Fatalf("changed payload conflict details = %+v (err=%v)", changed, err)
		}
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 2 {
			t.Fatalf("reviews after changed payload = %d, want 2", n)
		}
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1 AND status = 'pending'`, cid); n != 1 {
			t.Fatalf("pending reviews after changed payload = %d, want 1", n)
		}
		if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 2 {
			t.Fatalf("events after changed payload = %d, want 2", n)
		}
	})

	t.Run("rejected conflict repeat returns existing decision and changed payload creates new pending review", func(t *testing.T) {
		env := newTestEnv(t)
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		fact := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
		if _, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:1", "row-rej-conflict", gateInEvent(env.facilityNorthID, "full", fact)); err != nil || seq != 1 {
			t.Fatalf("seed event: seq=%d err=%v", seq, err)
		}
		conflictEv := gateInEvent(env.facilitySouthID, "empty", fact.Add(time.Hour))
		_, _, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:2", "row-rej-conflict", conflictEv)
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("initial conflict error = %v, want ErrConflict", err)
		}
		var initial ConflictError
		if !errors.As(err, &initial) || initial.ReviewID <= 0 || initial.ReviewStatus != "pending" {
			t.Fatalf("initial conflict details = %+v (err=%v)", initial, err)
		}
		if err := env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
			return env.store.ApplyAcceptedReview(ctx, tx, initial.ReviewID, env.dispatcherID, false, "rejected", nil)
		}); err != nil {
			t.Fatalf("reject conflict review: %v", err)
		}
		rejectedReview := env.review(initial.ReviewID)
		if rejectedReview.Status != "rejected" {
			t.Fatalf("review status after reject = %q, want rejected", rejectedReview.Status)
		}
		beforeRepeat, _ := env.projection(cid)
		_, _, err = env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:2", "row-rej-conflict", conflictEv)
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("repeat after reject error = %v, want ErrConflict", err)
		}
		var repeat ConflictError
		if !errors.As(err, &repeat) || repeat.ReviewID != initial.ReviewID || repeat.ReviewStatus != "rejected" {
			t.Fatalf("repeat conflict decision = %+v (err=%v), want review %d rejected", repeat, err, initial.ReviewID)
		}
		if rev := env.review(initial.ReviewID); !testReviewEqual(rev, rejectedReview) {
			t.Fatalf("rejected review changed on repeat: got=%+v want=%+v", rev, rejectedReview)
		}
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 1 {
			t.Fatalf("reviews after rejected repeat = %d, want 1", n)
		}
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1 AND status = 'pending'`, cid); n != 0 {
			t.Fatalf("pending reviews after rejected repeat = %d, want 0", n)
		}
		if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 1 {
			t.Fatalf("events after rejected repeat = %d, want 1", n)
		}
		afterRepeat, _ := env.projection(cid)
		assertProjectionEqual(t, afterRepeat, beforeRepeat, true)

		changedEv := gateInEvent(env.facilityNorthID, "empty", fact.Add(2*time.Hour))
		_, _, err = env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:3", "row-rej-conflict", changedEv)
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("changed payload conflict error = %v, want ErrConflict", err)
		}
		var changed ConflictError
		if !errors.As(err, &changed) || changed.ReviewID <= 0 || changed.ReviewID == initial.ReviewID || changed.ReviewStatus != "pending" {
			t.Fatalf("changed payload conflict details = %+v (err=%v)", changed, err)
		}
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 2 {
			t.Fatalf("reviews after changed payload = %d, want 2", n)
		}
	})

	t.Run("accepted late repeat returns existing decision", func(t *testing.T) {
		env := newTestEnv(t)
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		seedID, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:1", "late-acc-seed", gateInEvent(env.facilityNorthID, "full", time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)))
		if err != nil || seedID <= 0 || seq != 1 {
			t.Fatalf("seed event: id=%d seq=%d err=%v", seedID, seq, err)
		}
		lateEv := gateInEvent(env.facilitySouthID, "empty", time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC))
		_, _, err = env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:2", "late-acc-row", lateEv)
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("late conflict error = %v, want ErrConflict", err)
		}
		var initial ConflictError
		if !errors.As(err, &initial) || initial.ReviewID <= 0 || initial.ReviewStatus != "pending" || initial.Reason != "late_or_ambiguous_fact" {
			t.Fatalf("late conflict details = %+v (err=%v)", initial, err)
		}
		if err := env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
			return env.store.ApplyAcceptedReview(ctx, tx, initial.ReviewID, env.dispatcherID, true, "accepted late", correctionPayloadFor(seedID, env.facilitySouthID, "empty", "ok"))
		}); err != nil {
			t.Fatalf("accept late review: %v", err)
		}
		acceptedReview := env.review(initial.ReviewID)
		if acceptedReview.Status != "accepted" {
			t.Fatalf("late review status after accept = %q, want accepted", acceptedReview.Status)
		}
		beforeRepeat, _ := env.projection(cid)
		_, _, err = env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:2", "late-acc-row", lateEv)
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("repeat accepted late error = %v, want ErrConflict", err)
		}
		var repeat ConflictError
		if !errors.As(err, &repeat) || repeat.ReviewID != initial.ReviewID || repeat.ReviewStatus != "accepted" {
			t.Fatalf("repeat late decision = %+v (err=%v), want review %d accepted", repeat, err, initial.ReviewID)
		}
		if rev := env.review(initial.ReviewID); !testReviewEqual(rev, acceptedReview) {
			t.Fatalf("accepted late review changed on repeat: got=%+v want=%+v", rev, acceptedReview)
		}
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 1 {
			t.Fatalf("reviews after accepted late repeat = %d, want 1", n)
		}
		if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 2 {
			t.Fatalf("events after accepted late repeat = %d, want 2", n)
		}
		afterRepeat, _ := env.projection(cid)
		assertProjectionEqual(t, afterRepeat, beforeRepeat, true)
	})

	t.Run("rejected late repeat returns existing decision and changed payload creates new pending review", func(t *testing.T) {
		env := newTestEnv(t)
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		if _, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:1", "late-rej-seed", gateInEvent(env.facilityNorthID, "full", time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC))); err != nil || seq != 1 {
			t.Fatalf("seed event: seq=%d err=%v", seq, err)
		}
		lateEv := gateInEvent(env.facilitySouthID, "empty", time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC))
		_, _, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:2", "late-rej-row", lateEv)
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("late conflict error = %v, want ErrConflict", err)
		}
		var initial ConflictError
		if !errors.As(err, &initial) || initial.ReviewID <= 0 || initial.ReviewStatus != "pending" || initial.Reason != "late_or_ambiguous_fact" {
			t.Fatalf("late conflict details = %+v (err=%v)", initial, err)
		}
		if err := env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
			return env.store.ApplyAcceptedReview(ctx, tx, initial.ReviewID, env.dispatcherID, false, "rejected late", nil)
		}); err != nil {
			t.Fatalf("reject late review: %v", err)
		}
		rejectedReview := env.review(initial.ReviewID)
		if rejectedReview.Status != "rejected" {
			t.Fatalf("late review status after reject = %q, want rejected", rejectedReview.Status)
		}
		beforeRepeat, _ := env.projection(cid)
		_, _, err = env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:2", "late-rej-row", lateEv)
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("repeat rejected late error = %v, want ErrConflict", err)
		}
		var repeat ConflictError
		if !errors.As(err, &repeat) || repeat.ReviewID != initial.ReviewID || repeat.ReviewStatus != "rejected" {
			t.Fatalf("repeat late decision = %+v (err=%v), want review %d rejected", repeat, err, initial.ReviewID)
		}
		if rev := env.review(initial.ReviewID); !testReviewEqual(rev, rejectedReview) {
			t.Fatalf("rejected late review changed on repeat: got=%+v want=%+v", rev, rejectedReview)
		}
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 1 {
			t.Fatalf("reviews after rejected late repeat = %d, want 1", n)
		}
		if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 1 {
			t.Fatalf("events after rejected late repeat = %d, want 1", n)
		}
		afterRepeat, _ := env.projection(cid)
		assertProjectionEqual(t, afterRepeat, beforeRepeat, true)

		changedLate := gateInEvent(env.facilitySouthID, "full", time.Date(2026, 12, 14, 11, 0, 0, 0, time.UTC))
		_, _, err = env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:3", "late-rej-row", changedLate)
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("changed late conflict error = %v, want ErrConflict", err)
		}
		var changed ConflictError
		if !errors.As(err, &changed) || changed.ReviewID <= 0 || changed.ReviewID == initial.ReviewID || changed.ReviewStatus != "pending" {
			t.Fatalf("changed late conflict details = %+v (err=%v)", changed, err)
		}
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 2 {
			t.Fatalf("reviews after changed late payload = %d, want 2", n)
		}
	})
}

func TestInvalidCandidateDoesNotCreateReview(t *testing.T) {
	seed := func(t *testing.T, env *testEnv, cid int64, actor Actor) int64 {
		t.Helper()
		id, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:1", "inv-candidate-seed", gateInEvent(env.facilityNorthID, "full", time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)))
		if err != nil || id <= 0 || seq != 1 {
			t.Fatalf("seed event: id=%d seq=%d err=%v", id, seq, err)
		}
		return id
	}
	t.Run("invalid conflict payload", func(t *testing.T) {
		env := newTestEnv(t)
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		seed(t, env, cid, actor)
		before, _ := env.projection(cid)
		invalidEv := gateInEvent(env.facilitySouthID, "full", time.Date(2026, 12, 15, 11, 0, 0, 0, time.UTC))
		invalidEv.Payload = mustJSON(domain.GateInPayload{FacilityID: 0, LoadStatus: "full"})
		_, _, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:2", "inv-candidate-seed", invalidEv)
		if !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid conflict error = %v, want ErrInvalid", err)
		}
		var transition domain.ErrTransition
		if !errors.As(err, &transition) {
			t.Fatalf("invalid conflict error = %v, want domain.ErrTransition", err)
		}
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 0 {
			t.Fatalf("reviews after invalid conflict = %d, want 0", n)
		}
		if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 1 {
			t.Fatalf("events after invalid conflict = %d, want 1", n)
		}
		after, _ := env.projection(cid)
		assertProjectionEqual(t, after, before, true)
	})
	t.Run("invalid late transition", func(t *testing.T) {
		env := newTestEnv(t)
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		seed(t, env, cid, actor)
		before, _ := env.projection(cid)
		invalidLate := domain.Event{
			Type:     domain.EventSurveyCompleted,
			Planned:  domain.Actual,
			FactDate: time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC),
			Reason:   "late invalid survey",
			Payload:  mustJSON(domain.SurveyCompletedPayload{SurveyID: 1, Verdict: "damage"}),
		}
		_, _, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:2", "inv-late-row", invalidLate)
		if !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid late transition error = %v, want ErrInvalid", err)
		}
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 0 {
			t.Fatalf("reviews after invalid late transition = %d, want 0", n)
		}
		if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 1 {
			t.Fatalf("events after invalid late transition = %d, want 1", n)
		}
		after, _ := env.projection(cid)
		assertProjectionEqual(t, after, before, true)
	})
	t.Run("unsupported event type with existing external id", func(t *testing.T) {
		env := newTestEnv(t)
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		seed(t, env, cid, actor)
		before, _ := env.projection(cid)
		ev := gateInEvent(env.facilitySouthID, "empty", time.Date(2026, 12, 15, 11, 0, 0, 0, time.UTC))
		ev.Type = "UNSUPPORTED"
		_, _, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:2", "inv-candidate-seed", ev)
		if !errors.Is(err, ErrInvalid) {
			t.Fatalf("unsupported event error = %v, want ErrInvalid", err)
		}
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 0 {
			t.Fatalf("reviews after unsupported event = %d, want 0", n)
		}
		if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 1 {
			t.Fatalf("events after unsupported event = %d, want 1", n)
		}
		after, _ := env.projection(cid)
		assertProjectionEqual(t, after, before, true)
	})
	t.Run("malformed payload conflict", func(t *testing.T) {
		env := newTestEnv(t)
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		seed(t, env, cid, actor)
		before, _ := env.projection(cid)
		ev := gateInEvent(env.facilitySouthID, "empty", time.Date(2026, 12, 15, 11, 0, 0, 0, time.UTC))
		ev.Payload = json.RawMessage("[]")
		_, _, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:2", "inv-candidate-seed", ev)
		if !errors.Is(err, ErrInvalid) {
			t.Fatalf("malformed payload conflict error = %v, want ErrInvalid", err)
		}
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 0 {
			t.Fatalf("reviews after malformed payload = %d, want 0", n)
		}
		if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 1 {
			t.Fatalf("events after malformed payload = %d, want 1", n)
		}
		after, _ := env.projection(cid)
		assertProjectionEqual(t, after, before, true)
	})
}

func TestRejectReviewUpdatesEffectiveAvailabilityOnly(t *testing.T) {
	ctx := context.Background()
	reject := func(t *testing.T, env *testEnv, actor Actor, cid, reviewID int64) {
		t.Helper()
		if err := env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
			return env.store.ApplyAcceptedReview(ctx, tx, reviewID, env.dispatcherID, false, "rejected in test", nil)
		}); err != nil {
			t.Fatalf("reject review %d: %v", reviewID, err)
		}
	}
	t.Run("restores clean availability and rebuild agrees", func(t *testing.T) {
		env := newTestEnv(t)
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		fact := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
		if _, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:1", "rej-avail-row", inventoryConfirmedEvent(env.facilityNorthID, "full", "ok", fact)); err != nil || seq != 1 {
			t.Fatalf("seed inventory: seq=%d err=%v", seq, err)
		}
		before, ok := env.projection(cid)
		if !ok || before.AvailabilityReason != "" {
			t.Fatalf("seed projection = %+v (ok=%v), want empty availability", before, ok)
		}
		conflictEv := gateInEvent(env.facilitySouthID, "empty", fact.Add(time.Hour))
		_, _, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:2", "rej-avail-row", conflictEv)
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("conflict append error = %v, want ErrConflict", err)
		}
		var ce ConflictError
		if !errors.As(err, &ce) || ce.ReviewID <= 0 || ce.ReviewStatus != "pending" {
			t.Fatalf("conflict details = %+v (err=%v)", ce, err)
		}
		during, ok := env.projection(cid)
		if !ok {
			t.Fatal("projection missing during pending review")
		}
		assertProjectionEqual(t, during, before, true)
		env.assertAvailability(cid, "needs_review")

		reject(t, env, actor, cid, ce.ReviewID)
		after, ok := env.projection(cid)
		if !ok {
			t.Fatal("projection missing after reject")
		}
		assertProjectionEqual(t, after, before, true)
		env.assertAvailability(cid, "")
		if mismatch, err := env.store.RebuildAndCompare(ctx, cid); err != nil || mismatch {
			t.Fatalf("RebuildAndCompare after reject = %v, %v, want false, nil", mismatch, err)
		}
	})

	t.Run("multiple pending reviews keep needs_review until last rejected", func(t *testing.T) {
		env := newTestEnv(t)
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		fact := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
		if _, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:1", "multi-seed", inventoryConfirmedEvent(env.facilityNorthID, "full", "ok", fact)); err != nil || seq != 1 {
			t.Fatalf("seed inventory: seq=%d err=%v", seq, err)
		}
		before, ok := env.projection(cid)
		if !ok || before.AvailabilityReason != "" {
			t.Fatalf("seed projection = %+v (ok=%v), want empty availability", before, ok)
		}
		var reviewIDs []int64
		for i, externalID := range []string{"multi-late-a", "multi-late-b"} {
			lateEv := gateInEvent(env.facilitySouthID, "empty", fact.Add(-time.Duration(i+1)*time.Hour))
			_, _, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:late", externalID, lateEv)
			if !errors.Is(err, ErrConflict) {
				t.Fatalf("late conflict %d error = %v, want ErrConflict", i, err)
			}
			var ce ConflictError
			if !errors.As(err, &ce) || ce.ReviewID <= 0 || ce.ReviewStatus != "pending" {
				t.Fatalf("late conflict %d details = %+v (err=%v)", i, ce, err)
			}
			reviewIDs = append(reviewIDs, ce.ReviewID)
		}
		env.assertAvailability(cid, "needs_review")

		reject(t, env, actor, cid, reviewIDs[0])
		snap, _ := env.projection(cid)
		assertProjectionEqual(t, snap, before, true)
		env.assertAvailability(cid, "needs_review")
		if mismatch, err := env.store.RebuildAndCompare(ctx, cid); err != nil || mismatch {
			t.Fatalf("RebuildAndCompare after first reject = %v, %v, want false, nil", mismatch, err)
		}

		reject(t, env, actor, cid, reviewIDs[1])
		after, ok := env.projection(cid)
		if !ok {
			t.Fatal("projection missing after final reject")
		}
		assertProjectionEqual(t, after, before, true)
		env.assertAvailability(cid, "")
		if mismatch, err := env.store.RebuildAndCompare(ctx, cid); err != nil || mismatch {
			t.Fatalf("RebuildAndCompare after final reject = %v, %v, want false, nil", mismatch, err)
		}
	})
}

func TestDecidedCandidateRepeatIsIdempotentDespiteStateChange(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name       string
		accept     bool
		wantStatus string
	}{
		{"rejected late candidate", false, "rejected"},
		{"accepted late candidate", true, "accepted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnv(t)
			cid := env.createContainer("CSQU3054383")
			actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
			t0 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
			seedID, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:1", "idem-seed", inventoryConfirmedEvent(env.facilityNorthID, "full", "ok", t0))
			if err != nil || seedID <= 0 || seq != 1 {
				t.Fatalf("seed inventory: id=%d seq=%d err=%v", seedID, seq, err)
			}
			if _, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:2", "idem-trip", domain.Event{
				Type:     domain.EventTripAssigned,
				Planned:  domain.Planned,
				FactDate: t0.Add(time.Hour),
				Reason:   "assign trip",
				Payload:  mustJSON(domain.TripAssignedPayload{TripNumber: "T-1"}),
			}); err != nil || seq != 2 {
				t.Fatalf("assign trip: seq=%d err=%v", seq, err)
			}
			if _, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:3", "idem-release", domain.Event{
				Type:     domain.EventTripReleased,
				Planned:  domain.Actual,
				FactDate: t0.Add(2 * time.Hour),
				Reason:   "release trip",
				Payload:  mustJSON(domain.TripReleasedPayload{TripNumber: "T-1"}),
			}); err != nil || seq != 3 {
				t.Fatalf("release trip: seq=%d err=%v", seq, err)
			}
			candidate := domain.Event{
				Type:     domain.EventTripAssigned,
				Planned:  domain.Planned,
				FactDate: t0.Add(90 * time.Minute),
				Reason:   "late assign",
				Payload:  mustJSON(domain.TripAssignedPayload{TripNumber: "T-2"}),
			}
			_, _, err = env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:4", "idem-candidate", candidate)
			if !errors.Is(err, ErrConflict) {
				t.Fatalf("late candidate error = %v, want ErrConflict", err)
			}
			var initial ConflictError
			if !errors.As(err, &initial) || initial.ReviewID <= 0 || initial.ReviewStatus != "pending" || initial.Reason != "late_or_ambiguous_fact" {
				t.Fatalf("late candidate details = %+v (err=%v)", initial, err)
			}
			if err := env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
				if tc.accept {
					return env.store.ApplyAcceptedReview(ctx, tx, initial.ReviewID, env.dispatcherID, true, "accepted late", correctionPayloadFor(initial.ExistingEventID, env.facilitySouthID, "empty", "ok"))
				}
				return env.store.ApplyAcceptedReview(ctx, tx, initial.ReviewID, env.dispatcherID, false, "rejected late", nil)
			}); err != nil {
				t.Fatalf("decide review: %v", err)
			}
			if rev := env.review(initial.ReviewID); rev.Status != tc.wantStatus {
				t.Fatalf("review status = %q, want %q", rev.Status, tc.wantStatus)
			}

			if _, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "form", "form:active-trip", "form:active-trip", domain.Event{
				Type:     domain.EventTripAssigned,
				Planned:  domain.Planned,
				FactDate: time.Now().UTC().Add(time.Hour),
				Reason:   "assign active trip",
				Payload:  mustJSON(domain.TripAssignedPayload{TripNumber: "T-3"}),
			}); err != nil || seq <= 0 {
				t.Fatalf("assign active trip: seq=%d err=%v", seq, err)
			}
			beforeSnapshot, ok := env.projection(cid)
			if !ok || beforeSnapshot.TripStatus != "active" || beforeSnapshot.TripNumber != "T-3" {
				t.Fatalf("projection before repeat = %+v (ok=%v), want active T-3", beforeSnapshot, ok)
			}
			reviewsBefore := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid)
			eventsBefore := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid)

			_, _, err = env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:4", "idem-candidate", candidate)
			if !errors.Is(err, ErrConflict) {
				t.Fatalf("repeat decided candidate error = %v, want ErrConflict", err)
			}
			var repeat ConflictError
			if !errors.As(err, &repeat) || repeat.ReviewID != initial.ReviewID || repeat.ReviewStatus != tc.wantStatus || repeat.Reason != "late_or_ambiguous_fact" {
				t.Fatalf("repeat decided candidate details = %+v (err=%v), want review %d %s", repeat, err, initial.ReviewID, tc.wantStatus)
			}
			if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != reviewsBefore {
				t.Fatalf("reviews after decided repeat = %d, want %d", n, reviewsBefore)
			}
			if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != eventsBefore {
				t.Fatalf("events after decided repeat = %d, want %d", n, eventsBefore)
			}
			afterSnapshot, _ := env.projection(cid)
			assertProjectionEqual(t, afterSnapshot, beforeSnapshot, true)
		})
	}
}

func TestRepairDispatchRejectsUnownedJobIDs(t *testing.T) {
	for _, name := range []string{"old active with matching ID", "foreign active", "missing"} {
		t.Run(name, func(t *testing.T) {
			env := newTestEnv(t)
			ctx := context.Background()
			cid := env.createContainer("CSQU3054383")
			actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
			fact := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
			if _, _, err := env.appendEvent(cid, actor, actor.ID, "form", "form:inventory", "inv", inventoryConfirmedEvent(env.facilityNorthID, "empty", "damaged", fact)); err != nil {
				t.Fatal(err)
			}
			before, _ := env.projection(cid)
			jobID := int64(99999)
			if name != "missing" {
				owner := cid
				if name == "foreign active" {
					owner = env.createContainer("TGHU7599330")
				}
				if err := env.pool.QueryRow(ctx, `INSERT INTO repair_jobs (container_id, contractor_facility_id, dispatched_by) VALUES ($1, $2, $3) RETURNING id`, owner, env.contractorID, actor.ID).Scan(&jobID); err != nil {
					t.Fatal(err)
				}
			}
			_, _, err := env.appendEvent(cid, actor, actor.ID, "form", "form:dispatch", "dispatch", domain.Event{
				Type: domain.EventRepairDispatched, Planned: domain.Actual, FactDate: fact.Add(time.Hour), Reason: "dispatch",
				Payload: mustJSON(domain.RepairDispatchedPayload{RepairJobID: jobID, ContractorFacilityID: env.contractorID}),
			})
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("dispatch = %v, want ErrInvalid", err)
			}
			after, ok := env.projection(cid)
			if !ok {
				t.Fatal("projection missing after rejected dispatch")
			}
			assertProjectionEqual(t, after, before, true)
			if events, reviews := env.count(`SELECT count(*) FROM container_events`), env.count(`SELECT count(*) FROM event_reviews`); events != 1 || reviews != 0 {
				t.Fatalf("events=%d reviews=%d, want 1 and 0", events, reviews)
			}
		})
	}
}

func seedPendingReview(t *testing.T, env *testEnv, actor Actor) (containerID, reviewID int64, correction json.RawMessage) {
	t.Helper()
	cid := env.createContainer("CSQU3054383")
	fact := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	seedID, _, err := env.appendEvent(cid, actor, actor.ID, "import", "sheet:1", "review-seed", inventoryConfirmedEvent(env.facilityNorthID, "full", "ok", fact))
	if err != nil {
		t.Fatalf("seed event: %v", err)
	}
	_, _, err = env.appendEvent(cid, actor, actor.ID, "import", "sheet:1", "review-seed", gateInEvent(env.facilitySouthID, "empty", fact.Add(time.Hour)))
	var ce ConflictError
	if !errors.As(err, &ce) || ce.ReviewStatus != "pending" || ce.ReviewID <= 0 {
		t.Fatalf("seed pending review: %v", err)
	}
	return cid, ce.ReviewID, correctionPayloadFor(seedID, env.facilitySouthID, "empty", "ok")
}

func TestReviewDecisionRollsBackWhenCommandFails(t *testing.T) {
	for _, tc := range []struct {
		status string
		accept bool
	}{
		{"accepted", true}, {"rejected", false},
	} {
		t.Run(tc.status, func(t *testing.T) {
			env := newTestEnv(t)
			ctx := context.Background()
			actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
			cid, reviewID, correction := seedPendingReview(t, env, actor)
			beforeReview := env.review(reviewID)
			beforeProjection, ok := env.projection(cid)
			if !ok {
				t.Fatal("seed projection missing")
			}
			wantErr := errors.New("synthetic callback failure after decision")
			err := env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, _ Container) error {
				if err := env.store.ApplyAcceptedReview(ctx, tx, reviewID, actor.ID, tc.accept, "decided", correction); err != nil {
					return err
				}
				var status string
				var acceptedID, locationEventID *int64
				if err := tx.QueryRow(ctx, `SELECT er.status, er.accepted_event_id, cs.location_event_id
FROM event_reviews er JOIN container_state cs ON cs.container_id = er.container_id WHERE er.id = $1`, reviewID).Scan(&status, &acceptedID, &locationEventID); err != nil {
					return err
				}
				if status != tc.status || (tc.accept && (acceptedID == nil || !testInt64PtrEqual(acceptedID, locationEventID))) || (!tc.accept && acceptedID != nil) {
					return fmt.Errorf("decision not applied in transaction: status=%q accepted event=%v location event=%v", status, acceptedID, locationEventID)
				}
				return wantErr
			})
			if !errors.Is(err, wantErr) {
				t.Fatalf("command error = %v, want callback failure after decision", err)
			}
			if got := env.review(reviewID); !testReviewEqual(got, beforeReview) {
				t.Fatalf("review after rollback = %+v, want %+v", got, beforeReview)
			}
			after, ok := env.projection(cid)
			if !ok {
				t.Fatal("projection missing after rollback")
			}
			assertProjectionEqual(t, after, beforeProjection, true)
			if count := env.count(`SELECT count(*) FROM container_events WHERE container_id=$1`, cid); count != 1 {
				t.Fatalf("events after rollback = %d, want 1", count)
			}
			env.assertAvailability(cid, "needs_review")
		})
	}
}

func TestConcurrentAcceptAndRejectApplyExactlyOneDecision(t *testing.T) {
	env := newTestEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
	cid, reviewID, correction := seedPendingReview(t, env, actor)
	before, ok := env.projection(cid)
	if !ok {
		t.Fatal("seed projection missing")
	}
	type result struct {
		accepted bool
		err      error
	}
	ready := make(chan struct{}, 2)
	start := make(chan struct{})
	results := make(chan result, 2)
	for _, accept := range []bool{true, false} {
		go func(accept bool) {
			ready <- struct{}{}
			<-start
			err := env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, _ Container) error {
				return env.store.ApplyAcceptedReview(ctx, tx, reviewID, actor.ID, accept, "race decision", correction)
			})
			results <- result{accepted: accept, err: err}
		}(accept)
	}
	<-ready
	<-ready
	close(start)
	first, second := <-results, <-results
	if first.err != nil {
		first, second = second, first
	}
	if first.err != nil || !errors.Is(second.err, ErrReviewDecided) {
		t.Fatalf("race results = %+v and %+v, want one success and one ErrReviewDecided", first, second)
	}
	review := env.review(reviewID)
	after, ok := env.projection(cid)
	if !ok {
		t.Fatal("projection missing after race")
	}
	wantCount := 1
	if first.accepted {
		wantCount = 2
		if review.Status != "accepted" || review.AcceptedEventID == nil || after.Version != before.Version+1 || after.LoadStatus != "empty" ||
			!testInt64PtrEqual(after.LocationEventID, review.AcceptedEventID) || !testInt64PtrEqual(after.FacilityID, &env.facilitySouthID) {
			t.Fatalf("winning accept: review=%+v projection=%+v", review, after)
		}
	} else {
		if review.Status != "rejected" || review.AcceptedEventID != nil {
			t.Fatalf("winning reject: review=%+v", review)
		}
		assertProjectionEqual(t, after, before, true)
	}
	if review.ReviewedAt == nil || !testInt64PtrEqual(review.ReviewedBy, &actor.ID) {
		t.Fatalf("missing decision audit: %+v", review)
	}
	if count := env.count(`SELECT count(*) FROM container_events WHERE container_id=$1`, cid); count != wantCount {
		t.Fatalf("events after race = %d, want %d", count, wantCount)
	}
	env.assertAvailability(cid, "")
}

func TestRepairDispatchConflictPersistsPendingReviewAndRollsBackJob(t *testing.T) {
	ctx := context.Background()
	t.Run("late repair dispatch keeps pending review and rolls back job", func(t *testing.T) {
		env := newTestEnv(t)
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		seedFact := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
		seedID, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "form", "form:inv", "form:inv", inventoryConfirmedEvent(env.facilityNorthID, "empty", "damaged", seedFact))
		if err != nil || seedID <= 0 || seq != 1 {
			t.Fatalf("seed damaged inventory: id=%d seq=%d err=%v", seedID, seq, err)
		}
		before, ok := env.projection(cid)
		if !ok || before.AvailabilityReason != "damaged" || !testInt64PtrEqual(before.TechEventID, &seedID) {
			t.Fatalf("seed projection = %+v (ok=%v)", before, ok)
		}
		env.assertAvailability(cid, "damaged")

		dispatchAt := seedFact.Add(-time.Hour)
		err = env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
			jobID, err := tx.CreateRepairJob(ctx, env.contractorID, dispatchAt)
			if err != nil {
				return err
			}
			ev := domain.Event{
				Type:     domain.EventRepairDispatched,
				Planned:  domain.Actual,
				FactDate: dispatchAt,
				Reason:   "repair dispatch late",
				Payload:  mustJSON(domain.RepairDispatchedPayload{RepairJobID: jobID, ContractorFacilityID: env.contractorID}),
			}
			_, _, appendErr := env.store.AppendEvent(ctx, tx, locked.ID, actor.ID, "form", "form:repair", "repair-late-row", ev)
			return appendErr
		})
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("late repair dispatch error = %v, want ErrConflict", err)
		}
		var ce ConflictError
		if !errors.As(err, &ce) || ce.ReviewID <= 0 || ce.ReviewStatus != "pending" ||
			ce.Reason != "late_or_ambiguous_fact" || ce.ExistingEventID != seedID {
			t.Fatalf("late repair conflict = %+v (err=%v)", ce, err)
		}
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE id = $1 AND container_id = $2 AND status = 'pending'`, ce.ReviewID, cid); n != 1 {
			t.Fatalf("pending review row for id %d exists count = %d, want 1", ce.ReviewID, n)
		}
		if n := env.count(`SELECT count(*) FROM repair_jobs WHERE container_id = $1`, cid); n != 0 {
			t.Fatalf("repair_jobs after conflict = %d, want 0", n)
		}
		if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 1 {
			t.Fatalf("events after conflict = %d, want 1", n)
		}
		after, ok := env.projection(cid)
		if !ok {
			t.Fatal("projection missing after conflict")
		}
		assertProjectionEqual(t, after, before, true)
		if after.AvailabilityReason != "damaged" {
			t.Fatalf("base availability_reason = %q, want damaged", after.AvailabilityReason)
		}
		env.assertAvailability(cid, "needs_review")
		var candBytes []byte
		if err := env.pool.QueryRow(ctx, `SELECT candidate_payload FROM event_reviews WHERE id = $1`, ce.ReviewID).Scan(&candBytes); err != nil {
			t.Fatalf("load late repair candidate: %v", err)
		}
		var cand map[string]any
		if err := json.Unmarshal(candBytes, &cand); err != nil {
			t.Fatalf("decode late repair candidate: %v", err)
		}
		if cand["event_type"] != "REPAIR_DISPATCHED" || cand["pending_reason"] != "late_or_ambiguous_fact" ||
			cand["existing_event_id"] != float64(seedID) {
			t.Fatalf("late repair candidate = %v", cand)
		}
	})

	t.Run("identity repair dispatch keeps pending review and rolls back job", func(t *testing.T) {
		env := newTestEnv(t)
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		fact := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
		seedID, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "form", "form:inv", "repair-shared-row", inventoryConfirmedEvent(env.facilityNorthID, "empty", "damaged", fact))
		if err != nil || seedID <= 0 || seq != 1 {
			t.Fatalf("seed damaged inventory: id=%d seq=%d err=%v", seedID, seq, err)
		}
		before, ok := env.projection(cid)
		if !ok || before.AvailabilityReason != "damaged" {
			t.Fatalf("seed projection = %+v (ok=%v)", before, ok)
		}
		dispatchAt := fact.Add(time.Hour)
		err = env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
			jobID, err := tx.CreateRepairJob(ctx, env.contractorID, dispatchAt)
			if err != nil {
				return err
			}
			ev := domain.Event{
				Type:     domain.EventRepairDispatched,
				Planned:  domain.Actual,
				FactDate: dispatchAt,
				Reason:   "repair dispatch identity conflict",
				Payload:  mustJSON(domain.RepairDispatchedPayload{RepairJobID: jobID, ContractorFacilityID: env.contractorID}),
			}
			_, _, appendErr := env.store.AppendEvent(ctx, tx, locked.ID, actor.ID, "form", "form:repair", "repair-shared-row", ev)
			return appendErr
		})
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("identity repair dispatch error = %v, want ErrConflict", err)
		}
		var ce ConflictError
		if !errors.As(err, &ce) || ce.ReviewID <= 0 || ce.ReviewStatus != "pending" ||
			ce.Reason != "external_id_conflict" || ce.ExistingEventID != seedID {
			t.Fatalf("identity repair conflict = %+v (err=%v)", ce, err)
		}
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE id = $1 AND container_id = $2 AND status = 'pending'`, ce.ReviewID, cid); n != 1 {
			t.Fatalf("pending review row for id %d exists count = %d, want 1", ce.ReviewID, n)
		}
		if n := env.count(`SELECT count(*) FROM repair_jobs WHERE container_id = $1`, cid); n != 0 {
			t.Fatalf("repair_jobs after identity conflict = %d, want 0", n)
		}
		if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 1 {
			t.Fatalf("events after identity conflict = %d, want 1", n)
		}
		after, ok := env.projection(cid)
		if !ok {
			t.Fatal("projection missing after identity conflict")
		}
		assertProjectionEqual(t, after, before, true)
		env.assertAvailability(cid, "needs_review")
	})

	t.Run("control late gate in without repair job still commits review", func(t *testing.T) {
		env := newTestEnv(t)
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		fact := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
		seedID, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:1", "late-control-seed", inventoryConfirmedEvent(env.facilityNorthID, "full", "ok", fact))
		if err != nil || seedID <= 0 || seq != 1 {
			t.Fatalf("seed inventory: id=%d seq=%d err=%v", seedID, seq, err)
		}
		before, ok := env.projection(cid)
		if !ok || before.AvailabilityReason != "" {
			t.Fatalf("seed projection = %+v (ok=%v), want clean", before, ok)
		}
		lateEv := gateInEvent(env.facilitySouthID, "empty", fact.Add(-time.Hour))
		_, _, err = env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:2", "late-control-row", lateEv)
		if !errors.Is(err, ErrConflict) {
			t.Fatalf("late control error = %v, want ErrConflict", err)
		}
		var ce ConflictError
		if !errors.As(err, &ce) || ce.ReviewID <= 0 || ce.ReviewStatus != "pending" || ce.Reason != "late_or_ambiguous_fact" || ce.ExistingEventID != seedID {
			t.Fatalf("late control conflict = %+v (err=%v)", ce, err)
		}
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE id = $1 AND container_id = $2 AND status = 'pending'`, ce.ReviewID, cid); n != 1 {
			t.Fatalf("late control review row exists count = %d, want 1", n)
		}
		if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 1 {
			t.Fatalf("events after late control = %d, want 1", n)
		}
		after, ok := env.projection(cid)
		if !ok {
			t.Fatal("projection missing after late control")
		}
		assertProjectionEqual(t, after, before, true)
		env.assertAvailability(cid, "needs_review")
	})
}

func TestMovementOnlyCorrectionPreservesTechProvenanceAndRebuilds(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	cid := env.createContainer("CSQU3054383")
	actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
	seedFact := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	seedID, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "form", "form:inv", "form:inv", inventoryConfirmedEvent(env.facilityNorthID, "full", "damaged", seedFact))
	if err != nil || seedID <= 0 || seq != 1 {
		t.Fatalf("seed damaged inventory: id=%d seq=%d err=%v", seedID, seq, err)
	}
	before, ok := env.projection(cid)
	if !ok || before.TechCondition != "damaged" || !testInt64PtrEqual(before.TechEventID, &seedID) ||
		!testTimePtrEqual(before.TechAt, &seedFact) || !testInt64PtrEqual(before.TripEventID, &seedID) ||
		!testTimePtrEqual(before.TripAt, &seedFact) {
		t.Fatalf("seed projection = %+v (ok=%v)", before, ok)
	}
	_, _, err = env.appendEvent(cid, actor, env.dispatcherID, "form", "form:conflict", "form:inv", gateInEvent(env.facilitySouthID, "empty", seedFact.Add(time.Hour)))
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("conflict append error = %v, want ErrConflict", err)
	}
	var ce ConflictError
	if !errors.As(err, &ce) || ce.ReviewID <= 0 || ce.ReviewStatus != "pending" {
		t.Fatalf("conflict details = %+v (err=%v)", ce, err)
	}
	payload := correctionPayloadFor(seedID, env.facilitySouthID, "empty", "damaged")
	if err := env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
		return env.store.ApplyAcceptedReview(ctx, tx, ce.ReviewID, env.dispatcherID, true, "movement-only correction", payload)
	}); err != nil {
		t.Fatalf("accept movement-only correction: %v", err)
	}
	var corrID int64
	var corrFact time.Time
	if err := env.pool.QueryRow(ctx, `SELECT id, fact_date FROM container_events WHERE container_id = $1 AND event_type = 'CORRECTION'`, cid).Scan(&corrID, &corrFact); err != nil {
		t.Fatalf("load correction event: %v", err)
	}
	after, ok := env.projection(cid)
	if !ok {
		t.Fatal("projection missing after correction")
	}
	want := projectionSnapshot{
		LocationMode:       "at_facility",
		FacilityID:         &env.facilitySouthID,
		LastFacilityID:     &env.facilitySouthID,
		LocationEventID:    &corrID,
		LocationAt:         &corrFact,
		LoadStatus:         "empty",
		LoadEventID:        &corrID,
		LoadAt:             &corrFact,
		TripStatus:         "none",
		TripNumber:         "",
		TripEventID:        &seedID,
		TripAt:             &seedFact,
		TechCondition:      "damaged",
		TechEventID:        &seedID,
		TechAt:             &seedFact,
		AvailabilityReason: "damaged",
		Version:            2,
	}
	assertProjectionEqual(t, after, want, true)
	if mismatch, err := env.store.RebuildAndCompare(ctx, cid); err != nil || mismatch {
		t.Fatalf("RebuildAndCompare after movement-only correction = %v, %v, want false, nil", mismatch, err)
	}
	futureFact := time.Now().UTC().Add(48 * time.Hour)
	gateOut := domain.Event{
		Type:     domain.EventGateOut,
		Planned:  domain.Actual,
		FactDate: futureFact,
		Reason:   "выезд после коррекции",
		Payload:  json.RawMessage(`{}`),
	}
	if _, _, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:after", "after-correction", gateOut); err != nil {
		t.Fatalf("late-check flow after correction: %v", err)
	}
	if mismatch, err := env.store.RebuildAndCompare(ctx, cid); err != nil || mismatch {
		t.Fatalf("RebuildAndCompare after late-check flow = %v, %v, want false, nil", mismatch, err)
	}
}

func TestAcceptedReviewTargetMustMatchConflictSourceEvent(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	cid := env.createContainer("CSQU3054383")
	actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
	fact := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	seedID, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:1", "row-source", gateInEvent(env.facilityNorthID, "full", fact))
	if err != nil || seedID <= 0 || seq != 1 {
		t.Fatalf("seed source event: id=%d seq=%d err=%v", seedID, seq, err)
	}
	extraID, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:2", "row-extra", gateInEvent(env.facilityNorthID, "full", fact.Add(30*time.Minute)))
	if err != nil || extraID <= 0 || seq != 2 {
		t.Fatalf("append extra event: id=%d seq=%d err=%v", extraID, seq, err)
	}
	_, _, err = env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:3", "row-source", gateInEvent(env.facilitySouthID, "empty", fact.Add(time.Hour)))
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("conflict append error = %v, want ErrConflict", err)
	}
	var ce ConflictError
	if !errors.As(err, &ce) || ce.ReviewID <= 0 || ce.ExistingEventID != seedID {
		t.Fatalf("conflict details = %+v (err=%v)", ce, err)
	}
	before, _ := env.projection(cid)
	err = env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
		return env.store.ApplyAcceptedReview(ctx, tx, ce.ReviewID, env.dispatcherID, true, "wrong source", correctionPayloadFor(extraID, env.facilitySouthID, "empty", "ok"))
	})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("non-source target error = %v, want ErrInvalid", err)
	}
	if rev := env.review(ce.ReviewID); rev.Status != "pending" || rev.AcceptedEventID != nil {
		t.Fatalf("review changed after non-source target: %+v", rev)
	}
	if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 2 {
		t.Fatalf("events after invalid target = %d, want 2", n)
	}
	after, _ := env.projection(cid)
	assertProjectionEqual(t, after, before, true)
	env.assertAvailability(cid, "needs_review")
}

func TestCrossContainerConflictReviewRejectsForeignTarget(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	cid1 := env.createContainer("CSQU3054383")
	cid2 := env.createContainer("CSQU3050080")
	actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
	fact := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	foreignEventID, seq, err := env.appendEvent(cid1, actor, env.dispatcherID, "import", "sheet:1", "shared-cross-row", gateInEvent(env.facilityNorthID, "full", fact))
	if err != nil || foreignEventID <= 0 || seq != 1 {
		t.Fatalf("seed foreign event: id=%d seq=%d err=%v", foreignEventID, seq, err)
	}
	_, _, err = env.appendEvent(cid2, actor, env.dispatcherID, "import", "sheet:2", "shared-cross-row", gateInEvent(env.facilityNorthID, "full", fact))
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("cross-container conflict error = %v, want ErrConflict", err)
	}
	var ce ConflictError
	if !errors.As(err, &ce) || ce.ReviewID <= 0 || ce.ExistingEventID != foreignEventID || ce.Reason != "external_id_conflict" {
		t.Fatalf("cross-container conflict = %+v (err=%v)", ce, err)
	}
	env.assertAvailability(cid2, "needs_review")
	foreignPayload := correctionPayloadFor(foreignEventID, env.facilityNorthID, "full", "ok")
	err = env.gateway.WithCommand(ctx, cid2, actor, func(tx *Tx, locked Container) error {
		return env.store.ApplyAcceptedReview(ctx, tx, ce.ReviewID, env.dispatcherID, true, "foreign target", foreignPayload)
	})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("foreign target accept error = %v, want ErrInvalid", err)
	}
	if rev := env.review(ce.ReviewID); rev.Status != "pending" || rev.AcceptedEventID != nil {
		t.Fatalf("review changed after foreign target: %+v", rev)
	}
	if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid2); n != 0 {
		t.Fatalf("cid2 events after foreign target = %d, want 0", n)
	}
	if _, ok := env.projection(cid2); ok {
		t.Fatal("cid2 projection created after foreign target")
	}

	localEventID, seq, err := env.appendEvent(cid2, actor, env.dispatcherID, "form", "form:local", "local-cid2-row", gateInEvent(env.facilityNorthID, "full", fact.Add(time.Minute)))
	if err != nil || localEventID <= 0 || seq != 1 {
		t.Fatalf("seed local cid2 event: id=%d seq=%d err=%v", localEventID, seq, err)
	}
	before, ok := env.projection(cid2)
	if !ok {
		t.Fatal("cid2 projection missing after local event")
	}
	err = env.gateway.WithCommand(ctx, cid2, actor, func(tx *Tx, locked Container) error {
		return env.store.ApplyAcceptedReview(ctx, tx, ce.ReviewID, env.dispatcherID, true, "mismatched target", correctionPayloadFor(localEventID, env.facilityNorthID, "full", "ok"))
	})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("mismatched local target error = %v, want ErrInvalid", err)
	}
	if rev := env.review(ce.ReviewID); rev.Status != "pending" || rev.AcceptedEventID != nil {
		t.Fatalf("review changed after mismatched target: %+v", rev)
	}
	if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid2); n != 1 {
		t.Fatalf("cid2 events after mismatched target = %d, want 1", n)
	}
	after, _ := env.projection(cid2)
	assertProjectionEqual(t, after, before, true)
	env.assertAvailability(cid2, "needs_review")
}

func TestApplyAcceptedReviewDecidedChecksActionBeforePayload(t *testing.T) {
	ctx := context.Background()
	t.Run("accepted review ignores empty or same payload and rejects different or malformed", func(t *testing.T) {
		env := newTestEnv(t)
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		cid, reviewID, correction := seedPendingReview(t, env, actor)
		if err := env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
			return env.store.ApplyAcceptedReview(ctx, tx, reviewID, env.dispatcherID, true, "accept once", correction)
		}); err != nil {
			t.Fatalf("accept review: %v", err)
		}
		accepted := env.review(reviewID)
		before, ok := env.projection(cid)
		if !ok {
			t.Fatal("projection missing after accept")
		}
		eventsBefore := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid)

		call := func(accept bool, reason string, payload json.RawMessage) error {
			return env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
				return env.store.ApplyAcceptedReview(ctx, tx, reviewID, env.dispatcherID, accept, reason, payload)
			})
		}
		for _, blank := range []json.RawMessage{nil, json.RawMessage(``), json.RawMessage(`   `), json.RawMessage(`null`)} {
			if err := call(true, "   ", blank); err != nil {
				t.Fatalf("replay accept with blank payload %q and blank reason: %v", blank, err)
			}
		}
		var correctionObj map[string]any
		if err := json.Unmarshal(correction, &correctionObj); err != nil {
			t.Fatalf("decode correction: %v", err)
		}
		delete(correctionObj, "tech_condition")
		semanticDispatcherPayload := mustJSON(correctionObj)
		if err := call(true, "other reason", semanticDispatcherPayload); err != nil {
			t.Fatalf("replay accept with semantic dispatcher payload: %v", err)
		}
		targetEventID := int64(correctionObj["target_event_id"].(float64))
		reordered := json.RawMessage(fmt.Sprintf(`{"trip_number":"","target_event_id":%d,"tech_condition":"ok","load_status":"empty","trip_status":"none","location_mode":"at_facility","last_facility_id":%d,"facility_id":%d}`,
			targetEventID, env.facilitySouthID, env.facilitySouthID))
		if err := call(true, "reordered", reordered); err != nil {
			t.Fatalf("replay accept with reordered same payload: %v", err)
		}
		different := correctionPayloadFor(targetEventID, env.facilityNorthID, "full", "ok")
		for _, tc := range []struct {
			name    string
			payload json.RawMessage
		}{
			{"different payload", different},
			{"malformed payload", json.RawMessage(`{`)},
			{"array payload", json.RawMessage(`[]`)},
			{"empty object", json.RawMessage(`{}`)},
			{"different tech condition", correctionPayloadFor(targetEventID, env.facilitySouthID, "empty", "damaged")},
		} {
			if err := call(true, "repeat", tc.payload); !errors.Is(err, ErrReviewDecided) {
				t.Fatalf("%s error = %v, want ErrReviewDecided", tc.name, err)
			}
		}
		if err := call(false, "   ", json.RawMessage(`{`)); !errors.Is(err, ErrReviewDecided) {
			t.Fatalf("reject after accept with malformed payload error = %v, want ErrReviewDecided", err)
		}
		if got := env.review(reviewID); !testReviewEqual(got, accepted) {
			t.Fatalf("accepted review changed on repeats: got=%+v want=%+v", got, accepted)
		}
		after, _ := env.projection(cid)
		assertProjectionEqual(t, after, before, true)
		if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != eventsBefore {
			t.Fatalf("events after repeats = %d, want %d", n, eventsBefore)
		}
	})

	t.Run("rejected review allows repeat reject with any reason and ignores payload", func(t *testing.T) {
		env := newTestEnv(t)
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		cid, reviewID, correction := seedPendingReview(t, env, actor)
		if err := env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
			return env.store.ApplyAcceptedReview(ctx, tx, reviewID, env.dispatcherID, false, "reject once", nil)
		}); err != nil {
			t.Fatalf("reject review: %v", err)
		}
		rejected := env.review(reviewID)
		before, ok := env.projection(cid)
		if !ok {
			t.Fatal("projection missing after reject")
		}
		eventsBefore := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid)
		call := func(accept bool, reason string, payload json.RawMessage) error {
			return env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
				return env.store.ApplyAcceptedReview(ctx, tx, reviewID, env.dispatcherID, accept, reason, payload)
			})
		}
		for _, tc := range []struct {
			reason  string
			payload json.RawMessage
		}{
			{"reject once", nil},
			{"different reason", nil},
			{"   ", nil},
			{"", json.RawMessage(`{`)},
			{"reject again", correction},
		} {
			if err := call(false, tc.reason, tc.payload); err != nil {
				t.Fatalf("repeat reject reason=%q payload=%q: %v", tc.reason, tc.payload, err)
			}
		}
		for _, payload := range []json.RawMessage{nil, correction, json.RawMessage(`{`)} {
			if err := call(true, "   ", payload); !errors.Is(err, ErrReviewDecided) {
				t.Fatalf("accept after reject payload=%q error = %v, want ErrReviewDecided", payload, err)
			}
		}
		if got := env.review(reviewID); !testReviewEqual(got, rejected) {
			t.Fatalf("rejected review changed on repeats: got=%+v want=%+v", got, rejected)
		}
		after, _ := env.projection(cid)
		assertProjectionEqual(t, after, before, true)
		if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != eventsBefore {
			t.Fatalf("events after rejects = %d, want %d", n, eventsBefore)
		}
	})
}
func TestPendingRepairDispatchConflictAtomicallyCommitsReview(t *testing.T) {
	ctx := context.Background()

	t.Run("late repair dispatch commits pending review and rolls back repair job", func(t *testing.T) {
		env := newTestEnv(t)
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		t0 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
		if _, seq, err := env.appendEvent(cid, actor, actor.ID, "import", "sheet:1", "repair-late-seed", inventoryConfirmedEvent(env.facilityNorthID, "empty", "damaged", t0)); err != nil || seq != 1 {
			t.Fatalf("seed damaged inventory: seq=%d err=%v", seq, err)
		}
		if _, seq, err := env.appendEvent(cid, actor, actor.ID, "import", "sheet:2", "repair-late-newer", inventoryConfirmedEvent(env.facilityNorthID, "empty", "damaged", t0.Add(2*time.Hour))); err != nil || seq != 2 {
			t.Fatalf("seed newer tech event: seq=%d err=%v", seq, err)
		}
		before, ok := env.projection(cid)
		if !ok || before.TechCondition != "damaged" || before.AvailabilityReason != "damaged" {
			t.Fatalf("seed projection = %+v (ok=%v)", before, ok)
		}
		eventsBefore := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid)
		jobsBefore := env.count(`SELECT count(*) FROM repair_jobs WHERE container_id = $1`, cid)
		dispatchFact := t0.Add(time.Hour)
		err := env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
			repairID, err := tx.CreateRepairJob(ctx, env.contractorID, dispatchFact)
			if err != nil {
				return err
			}
			_, _, appendErr := env.store.AppendEvent(ctx, tx, locked.ID, actor.ID, "form", "form:repair", "repair-late-dispatch", domain.Event{
				Type:     domain.EventRepairDispatched,
				Planned:  domain.Actual,
				FactDate: dispatchFact,
				Reason:   "repair dispatch",
				Payload:  mustJSON(domain.RepairDispatchedPayload{RepairJobID: repairID, ContractorFacilityID: env.contractorID}),
			})
			return appendErr
		})
		var ce ConflictError
		if !errors.Is(err, ErrConflict) || !errors.As(err, &ce) || ce.ReviewStatus != "pending" || ce.ReviewID <= 0 {
			t.Fatalf("late repair dispatch error = %v (conflict=%+v), want ErrConflict pending", err, ce)
		}
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE id = $1 AND container_id = $2 AND status = 'pending'`, ce.ReviewID, cid); n != 1 {
			t.Fatalf("pending review row for id %d = %d, want 1", ce.ReviewID, n)
		}
		if n := env.count(`SELECT count(*) FROM repair_jobs WHERE container_id = $1`, cid); n != jobsBefore {
			t.Fatalf("repair_jobs after late conflict = %d, want %d", n, jobsBefore)
		}
		if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != eventsBefore {
			t.Fatalf("events after late conflict = %d, want %d", n, eventsBefore)
		}
		after, ok := env.projection(cid)
		if !ok {
			t.Fatal("projection missing after late conflict")
		}
		assertProjectionEqual(t, after, before, true)
		env.assertAvailability(cid, "needs_review")
	})

	t.Run("identity conflict commits pending review and rolls back repair job", func(t *testing.T) {
		env := newTestEnv(t)
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		t0 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
		if _, seq, err := env.appendEvent(cid, actor, actor.ID, "form", "form:identity", "repair-identity-key", inventoryConfirmedEvent(env.facilityNorthID, "empty", "damaged", t0)); err != nil || seq != 1 {
			t.Fatalf("seed damaged inventory: seq=%d err=%v", seq, err)
		}
		before, ok := env.projection(cid)
		if !ok {
			t.Fatal("seed projection missing")
		}
		eventsBefore := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid)
		jobsBefore := env.count(`SELECT count(*) FROM repair_jobs WHERE container_id = $1`, cid)
		err := env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
			repairID, err := tx.CreateRepairJob(ctx, env.contractorID, t0.Add(time.Hour))
			if err != nil {
				return err
			}
			_, _, appendErr := env.store.AppendEvent(ctx, tx, locked.ID, actor.ID, "form", "form:repair", "repair-identity-key", domain.Event{
				Type:     domain.EventRepairDispatched,
				Planned:  domain.Actual,
				FactDate: t0.Add(2 * time.Hour),
				Reason:   "repair dispatch",
				Payload:  mustJSON(domain.RepairDispatchedPayload{RepairJobID: repairID, ContractorFacilityID: env.contractorID}),
			})
			return appendErr
		})
		var ce ConflictError
		if !errors.Is(err, ErrConflict) || !errors.As(err, &ce) || ce.ReviewStatus != "pending" || ce.ReviewID <= 0 {
			t.Fatalf("identity repair dispatch error = %v (conflict=%+v), want ErrConflict pending", err, ce)
		}
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE id = $1 AND container_id = $2 AND status = 'pending'`, ce.ReviewID, cid); n != 1 {
			t.Fatalf("pending review row for id %d = %d, want 1", ce.ReviewID, n)
		}
		if n := env.count(`SELECT count(*) FROM repair_jobs WHERE container_id = $1`, cid); n != jobsBefore {
			t.Fatalf("repair_jobs after identity conflict = %d, want %d", n, jobsBefore)
		}
		if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != eventsBefore {
			t.Fatalf("events after identity conflict = %d, want %d", n, eventsBefore)
		}
		after, ok := env.projection(cid)
		if !ok {
			t.Fatal("projection missing after identity conflict")
		}
		assertProjectionEqual(t, after, before, true)
		env.assertAvailability(cid, "needs_review")
	})

	t.Run("control late GATE_IN commits one pending review", func(t *testing.T) {
		env := newTestEnv(t)
		cid := env.createContainer("CSQU3054383")
		actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
		t0 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
		if _, seq, err := env.appendEvent(cid, actor, actor.ID, "import", "sheet:1", "late-control-seed", inventoryConfirmedEvent(env.facilityNorthID, "full", "ok", t0)); err != nil || seq != 1 {
			t.Fatalf("seed inventory: seq=%d err=%v", seq, err)
		}
		before, ok := env.projection(cid)
		if !ok {
			t.Fatal("seed projection missing")
		}
		eventsBefore := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid)
		_, _, err := env.appendEvent(cid, actor, actor.ID, "import", "sheet:2", "late-control-row", gateInEvent(env.facilitySouthID, "empty", t0.Add(-time.Hour)))
		var ce ConflictError
		if !errors.Is(err, ErrConflict) || !errors.As(err, &ce) || ce.ReviewStatus != "pending" || ce.ReviewID <= 0 {
			t.Fatalf("control late conflict error = %v (conflict=%+v), want ErrConflict pending", err, ce)
		}
		if n := env.count(`SELECT count(*) FROM event_reviews WHERE id = $1 AND container_id = $2 AND status = 'pending'`, ce.ReviewID, cid); n != 1 {
			t.Fatalf("pending review row = %d, want 1", n)
		}
		if n := env.count(`SELECT count(*) FROM repair_jobs WHERE container_id = $1`, cid); n != 0 {
			t.Fatalf("repair_jobs after control conflict = %d, want 0", n)
		}
		if n := env.count(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != eventsBefore {
			t.Fatalf("events after control conflict = %d, want %d", n, eventsBefore)
		}
		after, ok := env.projection(cid)
		if !ok {
			t.Fatal("projection missing after control conflict")
		}
		assertProjectionEqual(t, after, before, true)
		env.assertAvailability(cid, "needs_review")
	})
}

func TestCorrectionPreservesUnchangedAxisProvenance(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	cid := env.createContainer("CSQU3054383")
	actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
	now := time.Now().UTC()
	t0 := now.Add(-48 * time.Hour).Truncate(time.Microsecond)
	seedID, seq, err := env.appendEvent(cid, actor, actor.ID, "import", "sheet:1", "prov-seed", inventoryConfirmedEvent(env.facilityNorthID, "full", "ok", t0))
	if err != nil || seq != 1 {
		t.Fatalf("seed inventory: id=%d seq=%d err=%v", seedID, seq, err)
	}
	_, _, err = env.appendEvent(cid, actor, actor.ID, "import", "sheet:1", "prov-seed", gateInEvent(env.facilitySouthID, "empty", t0.Add(time.Hour)))
	var ce ConflictError
	if !errors.As(err, &ce) || ce.ReviewID <= 0 {
		t.Fatalf("seed pending review: err=%v conflict=%+v", err, ce)
	}
	correction := mustJSON(domain.CorrectionPayload{
		TargetEventID:  seedID,
		LocationMode:   "at_facility",
		FacilityID:     &env.facilitySouthID,
		LastFacilityID: &env.facilitySouthID,
		LoadStatus:     "empty",
		TripStatus:     "none",
		TripNumber:     "",
		TechCondition:  "ok",
	})
	if err := env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
		return env.store.ApplyAcceptedReview(ctx, tx, ce.ReviewID, actor.ID, true, "movement only correction", correction)
	}); err != nil {
		t.Fatalf("accept movement-only correction: %v", err)
	}
	var corrID int64
	if err := env.pool.QueryRow(ctx, `SELECT id FROM container_events WHERE container_id = $1 AND event_type = 'CORRECTION'`, cid).Scan(&corrID); err != nil {
		t.Fatalf("load correction event: %v", err)
	}
	snap, ok := env.projection(cid)
	if !ok {
		t.Fatal("projection missing after correction")
	}
	if snap.LocationEventID == nil || *snap.LocationEventID != corrID || snap.LoadEventID == nil || *snap.LoadEventID != corrID {
		t.Fatalf("changed axes refs = location %v load %v, want correction %d", snap.LocationEventID, snap.LoadEventID, corrID)
	}
	if snap.TripEventID == nil || *snap.TripEventID != seedID {
		t.Fatalf("unchanged trip ref = %v, want seed %d", snap.TripEventID, seedID)
	}
	if snap.TechEventID == nil || *snap.TechEventID != seedID {
		t.Fatalf("unchanged tech ref = %v, want seed %d", snap.TechEventID, seedID)
	}
	if snap.TechAt == nil || !snap.TechAt.Equal(t0) {
		t.Fatalf("unchanged tech_at = %v, want %v", snap.TechAt, t0)
	}
	if mismatch, err := env.store.RebuildAndCompare(ctx, cid); err != nil || mismatch {
		t.Fatalf("RebuildAndCompare after movement-only correction = %v, %v, want false, nil", mismatch, err)
	}
	blocking, late, err := checkLateEvent(ctx, env.pool, cid, domain.EventSurveyCompleted, now.Add(-24*time.Hour), false)
	if err != nil || late || blocking != 0 {
		t.Fatalf("late check against preserved tech provenance = blocking %d late %v err %v, want 0 false nil", blocking, late, err)
	}
}

func TestAcceptedReviewReplayErrorClassification(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	cid := env.createContainer("CSQU3054383")
	actor := Actor{ID: env.dispatcherID, Role: "dispatcher"}
	t0 := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	seedID, _, err := env.appendEvent(cid, actor, actor.ID, "import", "sheet:1", "replay-err-seed", gateInEvent(env.facilityNorthID, "full", t0))
	if err != nil {
		t.Fatalf("seed gate event: %v", err)
	}
	_, _, err = env.appendEvent(cid, actor, actor.ID, "import", "sheet:1", "replay-err-seed", gateInEvent(env.facilitySouthID, "empty", t0.Add(time.Hour)))
	var ce ConflictError
	if !errors.As(err, &ce) || ce.ReviewID <= 0 {
		t.Fatalf("create pending review: err=%v conflict=%+v", err, ce)
	}
	payload := correctionPayloadFor(seedID, env.facilitySouthID, "empty", "ok")
	if err := env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
		return env.store.ApplyAcceptedReview(ctx, tx, ce.ReviewID, actor.ID, true, "accepted", payload)
	}); err != nil {
		t.Fatalf("accept review: %v", err)
	}
	// Canonically same payload with different object key order stays idempotent.
	reordered := mustJSON(domain.CorrectionPayload{
		TechCondition:  "ok",
		TripNumber:     "",
		TripStatus:     "none",
		LoadStatus:     "empty",
		LastFacilityID: &env.facilitySouthID,
		FacilityID:     &env.facilitySouthID,
		LocationMode:   "at_facility",
		TargetEventID:  seedID,
	})
	if err := env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
		return env.store.ApplyAcceptedReview(ctx, tx, ce.ReviewID, actor.ID, true, "accepted", reordered)
	}); err != nil {
		t.Fatalf("repeat accept with same canonical payload: %v", err)
	}
	for _, tc := range []struct {
		name    string
		payload []byte
	}{
		{"malformed payload", []byte("{")},
		{"empty object", []byte(`{}`)},
		{"different payload", correctionPayloadFor(seedID, env.facilityNorthID, "full", "ok")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
				return env.store.ApplyAcceptedReview(ctx, tx, ce.ReviewID, actor.ID, true, "accepted", tc.payload)
			})
			if !errors.Is(err, ErrReviewDecided) {
				t.Fatalf("repeat accept error = %v, want ErrReviewDecided", err)
			}
		})
	}
	var nonCorrectionReviewID int64
	if err := env.pool.QueryRow(ctx, `
INSERT INTO event_reviews (container_id, candidate_payload, source, external_id, status, reviewed_by, reviewed_at, reason, accepted_event_id)
VALUES ($1, '{"payload_hash":"missing-correction"}'::jsonb, 'form', 'accepted-non-correction', 'accepted', $2, now(), 'accepted', $3)
RETURNING id`, cid, actor.ID, seedID).Scan(&nonCorrectionReviewID); err != nil {
		t.Fatalf("seed accepted review without correction payload: %v", err)
	}
	err = env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
		return env.store.ApplyAcceptedReview(ctx, tx, nonCorrectionReviewID, actor.ID, true, "accepted", payload)
	})
	if !errors.Is(err, ErrReviewDecided) {
		t.Fatalf("repeat accept with missing stored payload error = %v, want ErrReviewDecided", err)
	}
}

func TestAppendCurrentEventSkipsHistoricalLateCheckForGeneratedSurvey(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	loc, err := time.LoadLocation(domain.DefaultOperatorTimezone)
	if err != nil {
		t.Fatalf("load operator timezone: %v", err)
	}
	nowLocal := time.Now().In(loc)
	today := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, time.UTC)
	dispatcher := Actor{ID: env.dispatcherID, Role: "dispatcher"}
	terminal := Actor{ID: env.terminalWorkerID, Role: "terminal_worker"}

	seedAwaiting := func(number string) int64 {
		cid := env.createContainer(number)
		seed := domain.Event{
			Type:     domain.EventInventoryConfirmed,
			Planned:  domain.Actual,
			FactDate: today,
			DateOnly: true,
			Reason:   "same-day inventory",
			Payload: mustJSON(domain.InventoryConfirmedPayload{
				LocationMode:   "at_facility",
				FacilityID:     &env.facilityNorthID,
				LastFacilityID: &env.facilityNorthID,
				LoadStatus:     "empty",
				TripStatus:     "none",
				TripNumber:     "",
				TechCondition:  "awaiting_survey",
			}),
		}
		if _, _, err := env.appendEvent(cid, dispatcher, env.dispatcherID, "inventory", "seed:"+number, "seed:"+number, seed); err != nil {
			t.Fatalf("seed awaiting container %s: %v", number, err)
		}
		return cid
	}
	survey := func() domain.Event {
		return domain.Event{
			Type:     domain.EventSurveyCompleted,
			Planned:  domain.Actual,
			FactDate: time.Now().UTC(),
			DateOnly: false,
			Reason:   "same-day survey",
			Payload:  mustJSON(domain.SurveyCompletedPayload{SurveyID: 1, Verdict: "wear"}),
		}
	}

	// The generic public path keeps conservative late/ambiguous behavior.
	cidRegular := seedAwaiting("CSQU3054383")
	if _, _, err := env.appendEvent(cidRegular, terminal, env.terminalWorkerID, "form", "survey:regular", "form-survey-regular", survey()); !errors.Is(err, ErrConflict) {
		t.Fatalf("generic AppendEvent same-day survey error = %v, want ErrConflict", err)
	}
	if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1 AND status = 'pending'`, cidRegular); n != 1 {
		t.Fatalf("generic same-day survey pending reviews = %d, want 1", n)
	}

	// A generated current command skips the historical late check while still
	// validating the locked transition and updating the projection.
	cidCurrent := seedAwaiting("CSQU3050080")
	var eventID int64
	var seq int
	err = env.gateway.WithCommand(ctx, cidCurrent, terminal, func(tx *Tx, locked Container) error {
		var appendErr error
		eventID, seq, appendErr = env.store.AppendCurrentEvent(ctx, tx, locked.ID, env.terminalWorkerID, "form", "survey:current", "form-survey-current", survey())
		return appendErr
	})
	if err != nil {
		t.Fatalf("AppendCurrentEvent same-day survey error: %v", err)
	}
	if eventID <= 0 || seq != 2 {
		t.Fatalf("AppendCurrentEvent result = id %d seq %d, want positive id and seq 2", eventID, seq)
	}
	if n := env.count(`SELECT count(*) FROM event_reviews WHERE container_id = $1 AND status = 'pending'`, cidCurrent); n != 0 {
		t.Fatalf("current same-day survey pending reviews = %d, want 0", n)
	}
	snap, ok := env.projection(cidCurrent)
	if !ok || snap.TechCondition != "ok" || snap.TechEventID == nil || *snap.TechEventID != eventID {
		t.Fatalf("projection after current survey = %+v (ok=%v), want tech ok with event %d", snap, ok, eventID)
	}
	if mismatch, err := env.store.RebuildAndCompare(ctx, cidCurrent); err != nil || mismatch {
		t.Fatalf("RebuildAndCompare after current survey = %v, %v, want false, nil", mismatch, err)
	}
}
