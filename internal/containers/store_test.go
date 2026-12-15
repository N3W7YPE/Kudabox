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
		ctr, err := postgres.Run(ctx, "postgres:16-alpine")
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
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open postgres pool: %v\n", err)
		os.Exit(1)
	}
	if err := pool.Ping(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "ping postgres: %v\n", err)
		pool.Close()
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
	eventID, seq, err := env.appendEvent(cid, actor, env.dispatcherID, "form", "form:gate-in:1", "", ev)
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
		LocationMode:    "at_facility",
		FacilityID:      &env.facilityNorthID,
		LastFacilityID:  &env.facilityNorthID,
		LocationEventID: &eventID,
		LocationAt:      &fact,
		LoadStatus:      "full",
		LoadEventID:     &eventID,
		LoadAt:          &fact,
		TripStatus:      "none",
		TripNumber:      "",
		TechCondition:   "unknown",
		Version:         1,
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
	if storedSeq != 1 || storedSource != "form" || storedRef != "form:gate-in:1" || storedExternal != "" || storedPlanned != "actual" || !storedFact.Equal(fact) || storedReason != "gate in" || len(storedHash) != 64 {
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

	var reviewContainer int64
	var candidateBytes []byte
	var reviewSource, reviewExternal, reviewStatus string
	var reviewedBy *int64
	var reviewedAt *time.Time
	var acceptedEventID *int64
	err = env.pool.QueryRow(ctx, `SELECT container_id, candidate_payload, source, external_id, status, reviewed_by, reviewed_at, accepted_event_id FROM event_reviews WHERE container_id = $1 ORDER BY id LIMIT 1`, cid).Scan(&reviewContainer, &candidateBytes, &reviewSource, &reviewExternal, &reviewStatus, &reviewedBy, &reviewedAt, &acceptedEventID)
	if err != nil {
		t.Fatalf("load review: %v", err)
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
	if _, _, err := env.appendEvent(cid, actor, env.dispatcherID, "import", "sheet:1", "row-clean", gateInEvent(env.facilityNorthID, "full", fact)); err != nil {
		t.Fatalf("seed event: %v", err)
	}
	before, _ := env.projection(cid)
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
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("WithCommand error = %v, want ErrConflict", err)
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
	fact := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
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
	if corrID <= 0 || corrSeq != 2 || corrType != "CORRECTION" || corrPlanned != "actual" || corrSource != "form" || corrRef != wantRef || corrExternal != "" || corrReason != reason || corrFact.IsZero() {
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
		TripEventID:     &corrID,
		TripAt:          &corrFact,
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

	err = env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
		return env.store.ApplyAcceptedReview(ctx, tx, reviewID, env.dispatcherID, false, "reject after accept", nil)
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
	fact := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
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

	correction := domain.CorrectionPayload{
		TargetEventID:  origID,
		LocationMode:   "at_facility",
		FacilityID:     &env.facilityNorthID,
		LastFacilityID: &env.facilityNorthID,
		LoadStatus:     "full",
		TripStatus:     "none",
		TripNumber:     "",
		TechCondition:  "ok",
	}
	err = env.gateway.WithCommand(ctx, cid, actor, func(tx *Tx, locked Container) error {
		return env.store.ApplyAcceptedReview(ctx, tx, reviewID, env.dispatcherID, true, "accept after reject", mustJSON(correction))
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
			if _, _, err := env.store.AppendEvent(ctx, tx, locked.ID, env.dispatcherID, "form", "form:fail", "", gateInEvent(env.facilityNorthID, "full", fact)); err != nil {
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
			if _, _, err := env.store.AppendEvent(ctx, tx, locked.ID, env.dispatcherID, "form", "form:fail", "", gateInEvent(env.facilityNorthID, "full", fact)); err != nil {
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
		LocationMode:    "at_facility",
		FacilityID:      &env.facilityNorthID,
		LastFacilityID:  &env.facilityNorthID,
		LocationEventID: &successID,
		LocationAt:      &fact,
		LoadStatus:      "full",
		LoadEventID:     &successID,
		LoadAt:          &fact,
		TripStatus:      "none",
		TechCondition:   "unknown",
		Version:         1,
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
		LocationMode:    "at_facility",
		FacilityID:      &env.facilitySouthID,
		LastFacilityID:  &env.facilitySouthID,
		LocationEventID: &event2,
		LocationAt:      &fact2,
		LoadStatus:      "empty",
		LoadEventID:     &event2,
		LoadAt:          &fact2,
		TripStatus:      "none",
		TechCondition:   "unknown",
		Version:         2,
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
	_, seq, err := env.appendEvent(cid2, actor, env.dispatcherID, "inventory", "inventory:1", "", ev)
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
		LocationMode:    "at_facility",
		FacilityID:      &env.facilitySouthID,
		LastFacilityID:  &env.facilitySouthID,
		LocationEventID: &e6,
		LocationAt:      &t6,
		LoadStatus:      "full",
		LoadEventID:     &e1,
		LoadAt:          &t1,
		TripStatus:      "none",
		TripEventID:     &e4,
		TripAt:          &t4,
		TechCondition:   "unknown",
		Version:         6,
	}
	assertProjectionEqual(t, mid, wantMid, true)

	t7 := t0.Add(6 * time.Hour)
	e7, _ := appendImport("sheet:7", "reb-7", domain.Event{Type: domain.EventLeaseReturned, Planned: domain.Actual, FactDate: t7, Reason: "leased return", Payload: mustJSON(domain.LeaseReturnedPayload{LeaseID: 1, FacilityID: env.facilityNorthID, LoadStatus: "empty"})})
	env.exec(`UPDATE leases SET status = 'closed', returned_on = '2026-12-15' WHERE container_id = $1 AND status = 'active'`, cid)
	t8 := t0.Add(7 * time.Hour)
	e8, _ := appendImport("sheet:8", "reb-8", domain.Event{Type: domain.EventSurveyCompleted, Planned: domain.Actual, FactDate: t8, Reason: "survey", Payload: mustJSON(domain.SurveyCompletedPayload{SurveyID: 1, Verdict: "damage"})})
	t9 := t0.Add(8 * time.Hour)
	e9, _ := appendImport("sheet:9", "reb-9", domain.Event{Type: domain.EventRepairDispatched, Planned: domain.Actual, FactDate: t9, Reason: "repair dispatch", Payload: mustJSON(domain.RepairDispatchedPayload{RepairJobID: 1, ContractorFacilityID: env.contractorID})})
	t10 := t0.Add(9 * time.Hour)
	share := int64(50000)
	e10, _ := appendImport("sheet:10", "reb-10", domain.Event{Type: domain.EventRepairCompleted, Planned: domain.Actual, FactDate: t10, Reason: "repair complete", Payload: mustJSON(domain.RepairCompletedPayload{RepairJobID: 1, ResultCondition: "ok", CostMinor: 100000, Payer: "operator", CompanyShareMinor: &share})})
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

	_, err = env.pool.Exec(ctx, `INSERT INTO event_reviews (container_id, candidate_payload, source, external_id) VALUES ($1, '{}'::jsonb, 'import', '   ')`, cid)
	if err == nil {
		t.Fatal("whitespace-only review external_id was accepted")
	}
	pgErr = nil
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
		t.Fatalf("whitespace review external_id error = %v (pgErr=%v), want SQLSTATE 23514", err, pgErr)
	}
}
