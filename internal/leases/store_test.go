package leases

import (
	"context"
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

func TestLeaseLateReturnRejectedWithoutStuckReview(t *testing.T) {
	pool, containerID, facilityID, authorID := openTestPool(t)
	ctx := context.Background()

	cStore := containers.NewStore(pool)
	gw := containers.NewGateway(pool, cStore)
	lStore := NewStore(pool, gw, cStore, DefaultTerms())

	dec3 := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	dec10 := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	dec12 := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

	leaseID, err := lStore.Issue(ctx, containerID, "LateReturn Lessee", dec3, 2, 120000, authorID)
	if err != nil {
		t.Fatalf("Issue() error: %v", err)
	}

	// Record a newer GATE_IN on Dec 12 while lease is active.
	if err := gw.WithCommand(ctx, containerID, containers.Actor{ID: authorID, Role: "dispatcher"}, func(tx *containers.Tx, _ containers.Container) error {
		_, _, err := cStore.AppendEvent(ctx, tx, containerID, authorID, "form", "gate-in-dec12", "gate-in-dec12", domain.Event{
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

	// Attempting to return on Dec 10 (earlier than Dec 12 axis event) must fail with ErrLateReturn,
	// leaving lease active, creating 0 accruals and 0 stuck event_reviews.
	if _, err := lStore.Return(ctx, leaseID, dec10, facilityID, "empty", authorID); !errors.Is(err, ErrLateReturn) {
		t.Fatalf("Return(late) error = %v, want ErrLateReturn", err)
	}

	var status string
	if err := pool.QueryRow(ctx, `SELECT status FROM leases WHERE id = $1`, leaseID).Scan(&status); err != nil {
		t.Fatalf("query lease status: %v", err)
	}
	if status != "active" {
		t.Fatalf("lease status = %q, want active", status)
	}
	var reviewCount, accrualCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM event_reviews`).Scan(&reviewCount); err != nil {
		t.Fatalf("count event_reviews: %v", err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM accruals`).Scan(&accrualCount); err != nil {
		t.Fatalf("count accruals: %v", err)
	}
	if reviewCount != 0 || accrualCount != 0 {
		t.Fatalf("reviewCount=%d accrualCount=%d, want 0/0", reviewCount, accrualCount)
	}
}
