package leases

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"kudabox/internal/containers"
	"kudabox/internal/db"
	"kudabox/internal/domain"
	"kudabox/internal/imports"
)

func openTestPool(t *testing.T) (*pgxpool.Pool, int64, int64, int64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	pgContainer, err := postgres.Run(ctx,
		"postgres:16-alpine",
		postgres.WithDatabase("kudabox_test"),
		postgres.WithUsername("kudabox"),
		postgres.WithPassword("kudabox"),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).
				WithStartupTimeout(60*time.Second),
		),
	)
	if err != nil {
		t.Skipf("postgres testcontainer unavailable: %v", err)
	}
	t.Cleanup(func() {
		_ = pgContainer.Terminate(context.Background())
	})

	dsn, err := pgContainer.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("connection string: %v", err)
	}
	pool, err := db.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("db.Connect: %v", err)
	}
	t.Cleanup(pool.Close)

	if err := db.Migrate(pool); err != nil {
		t.Fatalf("db.Migrate: %v", err)
	}

	var containerID int64
	if err := pool.QueryRow(ctx, `
INSERT INTO containers (container_number, size_type_code, owner_code)
VALUES ('CSQU3054383', '45G1', 'CSQU')
RETURNING id`).Scan(&containerID); err != nil {
		t.Fatalf("insert container: %v", err)
	}

	var facilityID int64
	if err := pool.QueryRow(ctx, `SELECT id FROM facilities ORDER BY id LIMIT 1`).Scan(&facilityID); err != nil {
		t.Fatalf("select facility: %v", err)
	}

	var userID int64
	if err := pool.QueryRow(ctx, `SELECT id FROM users WHERE role = 'lease_manager' LIMIT 1`).Scan(&userID); err != nil {
		t.Fatalf("select user: %v", err)
	}

	return pool, containerID, facilityID, userID
}

func TestLeaseLifecycleReferenceAndReplay(t *testing.T) {
	pool, containerID, facilityID, authorID := openTestPool(t)
	ctx := context.Background()

	cStore := containers.NewStore(pool)
	gw := containers.NewGateway(pool, cStore)
	lStore := NewStore(pool, gw, cStore, DefaultTerms())

	dec3 := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	dec10 := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)

	leaseID, err := lStore.Issue(ctx, containerID, "OOO Demo Renter", dec3, 2, 120000, authorID)
	if err != nil {
		t.Fatalf("Issue() error: %v", err)
	}

	// Mutate store config after Issue: frozen snapshot on lease must keep original amounts.
	lStore.SetTerms(domain.Terms{
		DayRule:    domain.DayRuleBothEdgeDays,
		Timezone:   domain.DefaultOperatorTimezone,
		TaxMode:    domain.TaxModeVATIncluded,
		VatRateBps: 2000,
		Rounding:   domain.RoundingPerDay,
		Version:    "mutated-v2",
	})

	// Return earlier than issue must fail.
	if _, err := lStore.Return(ctx, leaseID, dec3.AddDate(0, 0, -1), facilityID, "empty", authorID); !errors.Is(err, domain.ErrBadPeriod) {
		t.Fatalf("Return(before issue) error = %v, want ErrBadPeriod", err)
	}

	res1, err := lStore.Return(ctx, leaseID, dec10, facilityID, "empty", authorID)
	if err != nil {
		t.Fatalf("Return() error: %v", err)
	}
	if res1.ReturnEventID <= 0 || res1.AccrualID <= 0 {
		t.Fatalf("unexpected ReturnResult: %+v", res1)
	}

	acc, err := lStore.GetAccrual(ctx, res1.AccrualID)
	if err != nil {
		t.Fatalf("GetAccrual() error: %v", err)
	}
	if acc.BaseMinor != 600000 || acc.VatMinor != 132000 || acc.TotalMinor != 732000 {
		t.Fatalf("accrual amounts = %d/%d/%d, want 600000/132000/732000", acc.BaseMinor, acc.VatMinor, acc.TotalMinor)
	}
	if acc.ReturnEventID == nil || *acc.ReturnEventID != res1.ReturnEventID {
		t.Fatalf("accrual ReturnEventID = %v, want %d", acc.ReturnEventID, res1.ReturnEventID)
	}

	// Exact replay returns the same ReturnEventID and AccrualID without duplicates.
	res2, err := lStore.Return(ctx, leaseID, dec10, facilityID, "empty", authorID)
	if err != nil {
		t.Fatalf("Return(replay) error: %v", err)
	}
	if res2 != res1 {
		t.Fatalf("Return(replay) = %+v, want %+v", res2, res1)
	}

	// Replay with changed data returns ErrReturnConflict.
	if _, err := lStore.Return(ctx, leaseID, dec10.AddDate(0, 0, 1), facilityID, "empty", authorID); !errors.Is(err, ErrReturnConflict) {
		t.Fatalf("Return(modified date) error = %v, want ErrReturnConflict", err)
	}
	if _, err := lStore.Return(ctx, leaseID, dec10, facilityID, "full", authorID); !errors.Is(err, ErrReturnConflict) {
		t.Fatalf("Return(modified load) error = %v, want ErrReturnConflict", err)
	}

	// Second ORIGINAL accrual in DB must fail unique index.
	if _, err := pool.Exec(ctx, `
INSERT INTO accruals (
    lease_id, kind, date_from, date_to_exclusive,
    period_days, paid_days, free_days_applied,
    rate_minor, free_days, day_rule, timezone, currency,
    vat_mode, vat_rate_bps, rounding_mode,
    base_minor, vat_minor, total_minor,
    issue_event_id, return_event_id, terms_version, reason
) VALUES (
    $1, 'ORIGINAL', $2, $3,
    7, 5, 2,
    120000, 2, 'return_day_free', 'Europe/Kaliningrad', 'RUB',
    'vat_on_top', 2200, 'total',
    600000, 132000, 732000,
    $4, $5, 'v1', ''
)`, leaseID, dec3, dec10, acc.IssueEventID, acc.ReturnEventID); err == nil {
		t.Fatalf("expected unique constraint error on second ORIGINAL accrual")
	}
}

func TestLeaseConcurrentIssueOnlyOneSucceeds(t *testing.T) {
	pool, containerID, _, authorID := openTestPool(t)
	ctx := context.Background()

	cStore := containers.NewStore(pool)
	gw := containers.NewGateway(pool, cStore)
	lStore := NewStore(pool, gw, cStore, DefaultTerms())

	dec3 := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, errs[idx] = lStore.Issue(ctx, containerID, "Concurrent Lessee", dec3, 2, 120000, authorID)
		}(i)
	}
	wg.Wait()

	successes := 0
	for _, err := range errs {
		if err == nil {
			successes++
		}
	}
	if successes != 1 {
		t.Fatalf("concurrent Issue successes = %d, want 1 (errs=%v)", successes, errs)
	}
}

func TestDefaultTermsValidation(t *testing.T) {
	terms := DefaultTerms()
	if terms.DayRule != domain.DayRuleReturnDayFree {
		t.Fatalf("DayRule = %q, want %q", terms.DayRule, domain.DayRuleReturnDayFree)
	}
	if terms.TaxMode != domain.TaxModeVATOnTop || terms.VatRateBps != 2200 {
		t.Fatalf("unexpected VAT defaults: %+v", terms)
	}
}

func TestNormalizeTermsDefaultsPreservesExplicitZeroVAT(t *testing.T) {
	terms := normalizeTermsDefaults(domain.Terms{
		DayRule:    domain.DayRuleReturnDayFree,
		TaxMode:    domain.TaxModeVATOnTop,
		VatRateBps: 0,
	})
	if terms.VatRateBps != 0 {
		t.Fatalf("VatRateBps = %d, want 0 (explicit 0%% VAT must not be overwritten)", terms.VatRateBps)
	}
}

func TestLeaseSameDayBothRules(t *testing.T) {
	pool, containerID, facilityID, authorID := openTestPool(t)
	ctx := context.Background()

	cStore := containers.NewStore(pool)
	gw := containers.NewGateway(pool, cStore)
	dec3 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

	// 1. return_day_free: same-day -> 0 days, 0 minor.
	lStore := NewStore(pool, gw, cStore, DefaultTerms())
	lease1, err := lStore.Issue(ctx, containerID, "SameDay Free", dec3, 0, 120000, authorID)
	if err != nil {
		t.Fatalf("Issue(return_day_free) error: %v", err)
	}
	res1, err := lStore.Return(ctx, lease1, dec3, facilityID, "empty", authorID)
	if err != nil {
		t.Fatalf("Return(return_day_free same-day) error: %v", err)
	}
	acc1, err := lStore.GetAccrual(ctx, res1.AccrualID)
	if err != nil {
		t.Fatalf("GetAccrual(1) error: %v", err)
	}
	if acc1.PeriodDays != 0 || acc1.PaidDays != 0 || acc1.TotalMinor != 0 {
		t.Fatalf("return_day_free same-day accrual = %+v, want 0/0/0", acc1)
	}

	// Clear awaiting_survey via INVENTORY_CONFIRMED so container can be leased again.
	if _, err := pool.Exec(ctx, `UPDATE container_state SET tech_condition = 'ok' WHERE container_id = $1`, containerID); err != nil {
		t.Fatalf("reset tech_condition: %v", err)
	}

	// 2. both_edge_days on another date: same-day -> 1 day, 120000 base / 26400 vat / 146400 total.
	lStore.SetTerms(domain.Terms{
		DayRule:    domain.DayRuleBothEdgeDays,
		Timezone:   domain.DefaultOperatorTimezone,
		TaxMode:    domain.TaxModeVATOnTop,
		VatRateBps: 2200,
		Rounding:   domain.RoundingTotal,
		Version:    "both-edge-v1",
	})
	dec5 := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	lease2, err := lStore.Issue(ctx, containerID, "SameDay BothEdge", dec5, 0, 120000, authorID)
	if err != nil {
		t.Fatalf("Issue(both_edge_days) error: %v", err)
	}
	res2, err := lStore.Return(ctx, lease2, dec5, facilityID, "empty", authorID)
	if err != nil {
		t.Fatalf("Return(both_edge_days same-day) error: %v", err)
	}
	acc2, err := lStore.GetAccrual(ctx, res2.AccrualID)
	if err != nil {
		t.Fatalf("GetAccrual(2) error: %v", err)
	}
	if acc2.PeriodDays != 1 || acc2.PaidDays != 1 || acc2.BaseMinor != 120000 || acc2.VatMinor != 26400 || acc2.TotalMinor != 146400 {
		t.Fatalf("both_edge_days same-day accrual = %+v, want 1/1/120000/26400/146400", acc2)
	}
}

func TestLeaseOverlapBackdatedAndAdjacency(t *testing.T) {
	pool, containerID, facilityID, authorID := openTestPool(t)
	ctx := context.Background()

	cStore := containers.NewStore(pool)
	gw := containers.NewGateway(pool, cStore)
	lStore := NewStore(pool, gw, cStore, DefaultTerms())

	dec3 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	dec10 := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	dec5 := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

	lease1, err := lStore.Issue(ctx, containerID, "First Lessee", dec3, 2, 120000, authorID)
	if err != nil {
		t.Fatalf("Issue(1) error: %v", err)
	}
	if _, err := lStore.Return(ctx, lease1, dec10, facilityID, "empty", authorID); err != nil {
		t.Fatalf("Return(1) error: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE container_state SET tech_condition = 'ok' WHERE container_id = $1`, containerID); err != nil {
		t.Fatalf("reset tech_condition: %v", err)
	}

	// Backdated overlap inside closed lease [Dec 3, Dec 10) must fail with ErrLeaseOverlap.
	if _, err := lStore.Issue(ctx, containerID, "Backdated Lessee", dec5, 0, 120000, authorID); !errors.Is(err, ErrLeaseOverlap) {
		t.Fatalf("Issue(backdated overlap) error = %v, want ErrLeaseOverlap", err)
	}

	// Adjacency on Dec 10 after ordered return under return_day_free is allowed (even when new lease uses both_edge_days, matching DB trigger).
	lStore.SetTerms(domain.Terms{
		DayRule:    domain.DayRuleBothEdgeDays,
		Timezone:   domain.DefaultOperatorTimezone,
		TaxMode:    domain.TaxModeVATOnTop,
		VatRateBps: 2200,
		Rounding:   domain.RoundingTotal,
		Version:    "both-edge-v1",
	})
	lease2, err := lStore.Issue(ctx, containerID, "Adjacent Lessee", dec10, 0, 120000, authorID)
	if err != nil {
		t.Fatalf("Issue(adjacent Dec 10) unexpected error: %v", err)
	}
	dec15 := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	if _, err := lStore.Return(ctx, lease2, dec15, facilityID, "empty", authorID); err != nil {
		t.Fatalf("Return(2) error: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE container_state SET tech_condition = 'ok' WHERE container_id = $1`, containerID); err != nil {
		t.Fatalf("reset tech_condition: %v", err)
	}

	// Adjacency on Dec 15 after both_edge_days lease [Dec 10, Dec 15] must fail with ErrLeaseOverlap.
	if _, err := lStore.Issue(ctx, containerID, "Touching BothEdge", dec15, 0, 120000, authorID); !errors.Is(err, ErrLeaseOverlap) {
		t.Fatalf("Issue(touching both_edge_days) error = %v, want ErrLeaseOverlap", err)
	}
}

func TestLeaseReturnEventTypeAndListFilters(t *testing.T) {
	pool, containerID, facilityID, authorID := openTestPool(t)
	ctx := context.Background()

	cStore := containers.NewStore(pool)
	gw := containers.NewGateway(pool, cStore)
	lStore := NewStore(pool, gw, cStore, DefaultTerms())

	dec3 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	dec10 := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	leaseID, err := lStore.Issue(ctx, containerID, "Filter Lessee", dec3, 2, 120000, authorID)
	if err != nil {
		t.Fatalf("Issue() error: %v", err)
	}
	res, err := lStore.Return(ctx, leaseID, dec10, facilityID, "empty", authorID)
	if err != nil {
		t.Fatalf("Return() error: %v", err)
	}

	// Verify ReturnEventID points specifically to a LEASE_RETURNED event in container_events.
	var eventType string
	if err := pool.QueryRow(ctx, `SELECT event_type FROM container_events WHERE id = $1`, res.ReturnEventID).Scan(&eventType); err != nil {
		t.Fatalf("query container_events: %v", err)
	}
	if eventType != string(domain.EventLeaseReturned) {
		t.Fatalf("event_type = %q, want %q", eventType, domain.EventLeaseReturned)
	}

	byContainer, err := lStore.ListAccruals(ctx, AccrualFilter{ContainerNumber: "csqu 3054383"})
	if err != nil || len(byContainer) != 1 || byContainer[0].ID != res.AccrualID {
		t.Fatalf("ListAccruals(container) = (%+v, %v), want 1 matching accrual", byContainer, err)
	}
	byLease, err := lStore.ListAccruals(ctx, AccrualFilter{LeaseID: leaseID, Kind: "ORIGINAL"})
	if err != nil || len(byLease) != 1 || byLease[0].ID != res.AccrualID {
		t.Fatalf("ListAccruals(lease+kind) = (%+v, %v), want 1 matching accrual", byLease, err)
	}
	empty, err := lStore.ListAccruals(ctx, AccrualFilter{Kind: "ADJUSTMENT"})
	if err != nil || len(empty) != 0 {
		t.Fatalf("ListAccruals(ADJUSTMENT) = (%+v, %v), want empty", empty, err)
	}
}

func TestCalendarDatePreservesDateOnlyAcrossTimezones(t *testing.T) {
	dateOnly := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	for _, tz := range []string{"Asia/Kamchatka", "America/New_York", "Europe/Kaliningrad"} {
		loc, err := time.LoadLocation(tz)
		if err != nil {
			t.Fatalf("LoadLocation(%s): %v", tz, err)
		}
		got := calendarDate(dateOnly, loc)
		if got.Format("2006-01-02") != "2026-12-10" {
			t.Fatalf("calendarDate(dateOnly, %s) = %s, want 2026-12-10", tz, got.Format("2006-01-02"))
		}
	}
}

func TestLeaseLateAndSameDayReturnCreatesResolvablePendingReview(t *testing.T) {
	pool, containerID, facilityID, authorID := openTestPool(t)
	ctx := context.Background()

	cStore := containers.NewStore(pool)
	gw := containers.NewGateway(pool, cStore)
	lStore := NewStore(pool, gw, cStore, DefaultTerms())
	evImporter := imports.NewEventsImporter(pool)

	var dispatcherID int64
	if err := pool.QueryRow(ctx, `SELECT id FROM users WHERE role = 'dispatcher' LIMIT 1`).Scan(&dispatcherID); err != nil {
		t.Fatalf("select dispatcher: %v", err)
	}

	dec3 := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	dec10 := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	dec12 := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)

	leaseID, err := lStore.Issue(ctx, containerID, "LateReturn Lessee", dec3, 2, 120000, authorID)
	if err != nil {
		t.Fatalf("Issue() error: %v", err)
	}

	// Record a newer date-only GATE_IN on Dec 12 while lease is active.
	if err := gw.WithCommand(ctx, containerID, containers.Actor{ID: dispatcherID, Role: "dispatcher"}, func(tx *containers.Tx, _ containers.Container) error {
		_, _, err := cStore.AppendEvent(ctx, tx, containerID, dispatcherID, "form", "gate-in-dec12", "gate-in-dec12", domain.Event{
			Type:     domain.EventGateIn,
			Planned:  domain.Actual,
			FactDate: dec12,
			DateOnly: true,
			Payload:  []byte(`{"facility_id":1,"load_status":"empty"}`),
		})
		return err
	}); err != nil {
		t.Fatalf("append newer GATE_IN: %v", err)
	}

	// 1. Late return on Dec 10 creates a pending event_reviews row without closing lease or creating accrual.
	_, err = lStore.Return(ctx, leaseID, dec10, facilityID, "empty", authorID)
	var conflict containers.ConflictError
	if !errors.As(err, &conflict) || conflict.ReviewID <= 0 || conflict.ReviewStatus != "pending" {
		t.Fatalf("Return(late) error = %v, want ConflictError{pending}", err)
	}

	var status string
	if err := pool.QueryRow(ctx, `SELECT status FROM leases WHERE id = $1`, leaseID).Scan(&status); err != nil {
		t.Fatalf("query lease status: %v", err)
	}
	if status != "active" {
		t.Fatalf("lease status = %q, want active", status)
	}
	var accrualCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM accruals`).Scan(&accrualCount); err != nil {
		t.Fatalf("count accruals: %v", err)
	}
	if accrualCount != 0 {
		t.Fatalf("accrualCount = %d, want 0", accrualCount)
	}

	// Dispatcher cannot accept raw financial LEASE_RETURNED fact, but CAN reject the pending review.
	if err := evImporter.AcceptReview(ctx, conflict.ReviewID, dispatcherID, "dispatcher", "try accept", []byte(`{"target_event_id":1}`)); !errors.Is(err, imports.ErrForbidden) {
		t.Fatalf("AcceptReview(LEASE_RETURNED) error = %v, want imports.ErrForbidden", err)
	}
	if err := evImporter.RejectReview(ctx, conflict.ReviewID, dispatcherID, "dispatcher", "doubtful return date rejected"); err != nil {
		t.Fatalf("RejectReview(LEASE_RETURNED) unexpected error: %v", err)
	}
	var reviewStatus string
	if err := pool.QueryRow(ctx, `SELECT status FROM event_reviews WHERE id = $1`, conflict.ReviewID).Scan(&reviewStatus); err != nil {
		t.Fatalf("query review status: %v", err)
	}
	if reviewStatus != "rejected" {
		t.Fatalf("review status = %q, want rejected", reviewStatus)
	}

	// 2. Same-day date-only return on Dec 12 also goes to pending review (matches T5 conservative append).
	_, err = lStore.ReturnWithOptions(ctx, leaseID, dec12, facilityID, "empty", authorID, CommandOptions{FormToken: "same-day-dec12"})
	var sameDayConflict containers.ConflictError
	if !errors.As(err, &sameDayConflict) || sameDayConflict.ReviewID <= 0 || sameDayConflict.ReviewStatus != "pending" {
		t.Fatalf("Return(same-day date-only conflict) error = %v, want ConflictError{pending}", err)
	}
	if err := evImporter.RejectReview(ctx, sameDayConflict.ReviewID, dispatcherID, "dispatcher", "same-day ambiguous return rejected"); err != nil {
		t.Fatalf("RejectReview(same-day LEASE_RETURNED) unexpected error: %v", err)
	}
}

func TestLeaseReturnBeforeIssuePrecedesLateReturnCheck(t *testing.T) {
	pool, containerID, facilityID, authorID := openTestPool(t)
	ctx := context.Background()

	cStore := containers.NewStore(pool)
	gw := containers.NewGateway(pool, cStore)
	lStore := NewStore(pool, gw, cStore, DefaultTerms())

	invPayload, err := json.Marshal(domain.InventoryConfirmedPayload{
		LocationMode:   "at_facility",
		FacilityID:     &facilityID,
		LastFacilityID: &facilityID,
		LoadStatus:     "empty",
		TripStatus:     "none",
		TechCondition:  "ok",
	})
	if err != nil {
		t.Fatalf("marshal inventory payload: %v", err)
	}
	invAt := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if err := gw.WithCommand(ctx, containerID, containers.Actor{ID: authorID, Role: "dispatcher"}, func(tx *containers.Tx, _ containers.Container) error {
		_, _, err := cStore.AppendEvent(ctx, tx, containerID, authorID, "inventory", "inv-dec1", "inv-dec1", domain.Event{
			Type:     domain.EventInventoryConfirmed,
			Planned:  domain.Actual,
			FactDate: invAt,
			Reason:   "Initial inventory before lease",
			Payload:  invPayload,
		})
		return err
	}); err != nil {
		t.Fatalf("append initial inventory: %v", err)
	}

	dec3 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	leaseID, err := lStore.Issue(ctx, containerID, "PeriodCheck Lessee", dec3, 0, 120000, authorID)
	if err != nil {
		t.Fatalf("Issue() error: %v", err)
	}

	// Returning on 2026-12-01 (same day as datetime inventory event, but before issued_on=2026-12-03)
	// must report ErrBadPeriod (400), not ErrLateReturn (409).
	dec1 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	if _, err := lStore.Return(ctx, leaseID, dec1, facilityID, "empty", authorID); !errors.Is(err, domain.ErrBadPeriod) {
		t.Fatalf("Return(before issue with same-day inventory) error = %v, want ErrBadPeriod", err)
	}
}

func TestLeaseSameDayDateOnlyAndTimezoneLateReturnCreatesResolvablePendingReview(t *testing.T) {
	pool, containerID, facilityID, authorID := openTestPool(t)
	ctx := context.Background()

	cStore := containers.NewStore(pool)
	gw := containers.NewGateway(pool, cStore)
	lStore := NewStore(pool, gw, cStore, DefaultTerms())
	evImporter := imports.NewEventsImporter(pool)

	var dispatcherID int64
	if err := pool.QueryRow(ctx, `SELECT id FROM users WHERE role = 'dispatcher' LIMIT 1`).Scan(&dispatcherID); err != nil {
		t.Fatalf("select dispatcher: %v", err)
	}

	dec3 := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	dec10 := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)

	leaseID, err := lStore.Issue(ctx, containerID, "SameDay DateOnly Lessee", dec3, 0, 120000, authorID)
	if err != nil {
		t.Fatalf("Issue(1) error: %v", err)
	}

	// Same-day date-only GATE_IN on 2026-12-10 conflicts with date-only LEASE_RETURNED on 2026-12-10
	// in containers.Store.AppendEvent; Return must create a pending review (resolvable via RejectReview).
	if err := gw.WithCommand(ctx, containerID, containers.Actor{ID: dispatcherID, Role: "dispatcher"}, func(tx *containers.Tx, _ containers.Container) error {
		_, _, err := cStore.AppendEvent(ctx, tx, containerID, dispatcherID, "form", "gate-in-dec10-dateonly", "gate-in-dec10-dateonly", domain.Event{
			Type:     domain.EventGateIn,
			Planned:  domain.Actual,
			FactDate: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC),
			DateOnly: true,
			Payload:  []byte(`{"facility_id":1,"load_status":"empty"}`),
		})
		return err
	}); err != nil {
		t.Fatalf("append same-day date-only GATE_IN: %v", err)
	}

	_, err = lStore.Return(ctx, leaseID, dec10, facilityID, "empty", authorID)
	var conflict1 containers.ConflictError
	if !errors.As(err, &conflict1) || conflict1.ReviewID <= 0 || conflict1.ReviewStatus != "pending" {
		t.Fatalf("Return(same-day date-only) error = %v, want ConflictError{pending}", err)
	}
	if err := evImporter.RejectReview(ctx, conflict1.ReviewID, dispatcherID, "dispatcher", "same-day ambiguous return rejected"); err != nil {
		t.Fatalf("RejectReview(same-day) error: %v", err)
	}

	// Non-Kaliningrad lease timezone still uses T5 conservative append in Europe/Kaliningrad:
	// 2026-12-09 22:30 UTC is 2026-12-10 00:30 +02:00.
	var container2ID int64
	if err := pool.QueryRow(ctx, `
INSERT INTO containers (container_number, size_type_code, owner_code)
VALUES ('CSQU3050080', '45G1', 'CSQU')
RETURNING id`).Scan(&container2ID); err != nil {
		t.Fatalf("insert second container: %v", err)
	}
	utcTerms := DefaultTerms()
	utcTerms.Timezone = "UTC"
	utcStore := NewStore(pool, gw, cStore, utcTerms)
	lease2ID, err := utcStore.Issue(ctx, container2ID, "UTC Timezone Lessee", dec3, 0, 120000, authorID)
	if err != nil {
		t.Fatalf("Issue(2) error: %v", err)
	}
	if err := gw.WithCommand(ctx, container2ID, containers.Actor{ID: dispatcherID, Role: "dispatcher"}, func(tx *containers.Tx, _ containers.Container) error {
		_, _, err := cStore.AppendEvent(ctx, tx, container2ID, dispatcherID, "form", "gate-in-dec09-2230utc", "gate-in-dec09-2230utc", domain.Event{
			Type:     domain.EventGateIn,
			Planned:  domain.Actual,
			FactDate: time.Date(2026, 12, 9, 22, 30, 0, 0, time.UTC),
			DateOnly: false,
			Payload:  []byte(`{"facility_id":1,"load_status":"empty"}`),
		})
		return err
	}); err != nil {
		t.Fatalf("append UTC boundary datetime GATE_IN: %v", err)
	}

	_, err = utcStore.Return(ctx, lease2ID, dec10, facilityID, "empty", authorID)
	var conflict2 containers.ConflictError
	if !errors.As(err, &conflict2) || conflict2.ReviewID <= 0 || conflict2.ReviewStatus != "pending" {
		t.Fatalf("Return(UTC lease on Kaliningrad boundary) error = %v, want ConflictError{pending}", err)
	}
	if err := evImporter.RejectReview(ctx, conflict2.ReviewID, dispatcherID, "dispatcher", "boundary ambiguous return rejected"); err != nil {
		t.Fatalf("RejectReview(UTC boundary) error: %v", err)
	}
}

func TestLeaseVATIncludedAccrualAndPartialContainerSearch(t *testing.T) {
	pool, containerID, facilityID, authorID := openTestPool(t)
	ctx := context.Background()

	cStore := containers.NewStore(pool)
	gw := containers.NewGateway(pool, cStore)
	terms := DefaultTerms()
	terms.TaxMode = domain.TaxModeVATIncluded
	terms.Version = "demo-vat-included-v1"
	lStore := NewStore(pool, gw, cStore, terms)

	dec3 := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	dec10 := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)

	leaseID, err := lStore.Issue(ctx, containerID, "VAT Included Lessee", dec3, 2, 120000, authorID)
	if err != nil {
		t.Fatalf("Issue() error: %v", err)
	}
	res, err := lStore.Return(ctx, leaseID, dec10, facilityID, "empty", authorID)
	if err != nil {
		t.Fatalf("Return() error: %v", err)
	}

	acc, err := lStore.GetAccrual(ctx, res.AccrualID)
	if err != nil {
		t.Fatalf("GetAccrual() error: %v", err)
	}
	if acc.BaseMinor != 491803 || acc.VatMinor != 108197 || acc.TotalMinor != 600000 {
		t.Fatalf("vat_included accrual = %d/%d/%d, want 491803/108197/600000", acc.BaseMinor, acc.VatMinor, acc.TotalMinor)
	}

	partial, err := lStore.ListAccruals(ctx, AccrualFilter{ContainerNumber: "csqu 3054"})
	if err != nil || len(partial) != 1 || partial[0].ID != res.AccrualID {
		t.Fatalf("ListAccruals(partial) = (%+v, %v), want 1 matching accrual", partial, err)
	}
}
