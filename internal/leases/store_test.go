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
