// Package leases реализует жизненный цикл аренды контейнеров и формирование
// исходного (ORIGINAL) арендного начисления в одной транзакции с журналом событий.
package leases

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"kudabox/internal/containers"
	"kudabox/internal/domain"
)

var (
	// ErrNotFound возвращается, когда аренда или начисление не найдены.
	ErrNotFound = errors.New("leases: not found")
	// ErrInvalid возвращается при некорректных входных параметрах команды.
	ErrInvalid = errors.New("leases: invalid input")
	// ErrAlreadyLeased возвращается при попытке выдать контейнер, уже находящийся в активной аренде.
	ErrAlreadyLeased = errors.New("leases: container already has an active lease")
	// ErrLeaseOverlap возвращается при пересечении интервалов аренды (включая backdated).
	ErrLeaseOverlap = errors.New("leases: lease interval overlaps existing lease")
	// ErrContainerUnavailable возвращается, когда состояние контейнера запрещает выдачу в аренду.
	ErrContainerUnavailable = errors.New("leases: container is unavailable for lease")
	// ErrReturnConflict возвращается при повторном возврате той же аренды с другими данными.
	ErrReturnConflict = errors.New("leases: return replay data mismatch")
	// ErrLateReturn возвращается, когда дата возврата конфликтует с более новыми
	// событиями контейнера (вместо создания неразрешимого operational event_reviews).
	ErrLateReturn = errors.New("leases: return date conflicts with newer container events")
)

// CommandCheck выполняет дополнительные проверки (например, прав и версии формы)
// внутри транзакции под блокировкой строки containers.
type CommandCheck func(ctx context.Context, tx *containers.Tx, locked containers.Container) error

// CommandOptions задает дополнительные проверки и токен веб-формы
// внутри транзакции Gateway.WithCommand.
type CommandOptions struct {
	// FormToken фиксирует внешний ключ события из веб-формы (опционально).
	FormToken string
	// BeforeWrite выполняется под блокировкой строки containers до записи
	// события и доменных строк.
	BeforeWrite CommandCheck
}

// ReturnResult содержит идентификаторы подтвержденного события возврата и
// созданного исходного начисления (контракт связки T10/T11).
type ReturnResult struct {
	ReturnEventID int64
	AccrualID     int64
}

// Lease описывает запись аренды с замороженным снапшотом условий.
type Lease struct {
	ID              int64
	ContainerID     int64
	Lessee          string
	IssuedOn        time.Time
	ReturnedOn      *time.Time
	DailyRateMinor  int64
	FreeDays        int
	DayRule         domain.DayRule
	VatMode         domain.TaxMode
	VatRateBps      int
	RoundingMode    string
	Currency        string
	Timezone        string
	TermsVersion    string
	Status          string
	IssuedEventID   *int64
	ReturnedEventID *int64
	CreatedAt       time.Time
}

// Accrual описывает арендное начисление (ORIGINAL или ADJUSTMENT).
type Accrual struct {
	ID              int64
	Number          string
	LeaseID         int64
	ContainerID     int64
	ContainerNumber string
	Lessee          string
	Kind            string
	AdjustsID       *int64
	DateFrom        time.Time
	DateToExclusive time.Time
	PeriodDays      int
	PaidDays        int
	FreeDaysApplied int
	RateMinor       int64
	FreeDays        int
	DayRule         domain.DayRule
	Timezone        string
	Currency        string
	VatMode         domain.TaxMode
	VatRateBps      int
	RoundingMode    string
	BaseMinor       int64
	VatMinor        int64
	TotalMinor      int64
	IssueEventID    *int64
	ReturnEventID   *int64
	TermsVersion    string
	Reason          string
	CreatedAt       time.Time
}

// AccrualFilter задает фильтры списка начислений.
type AccrualFilter struct {
	ContainerNumber string
	LeaseID         int64
	Kind            string
}

// DefaultTerms возвращает договорные правила аренды демо по умолчанию (ADR-0004).
func DefaultTerms() domain.Terms {
	return domain.Terms{
		DayRule:    domain.DayRuleReturnDayFree,
		Timezone:   domain.DefaultOperatorTimezone,
		TaxMode:    domain.TaxModeVATOnTop,
		VatRateBps: 2200,
		Rounding:   domain.RoundingTotal,
		Version:    "demo-return-day-free-v1",
	}
}

// Store управляет арендами и начислениями поверх общего командного шлюза.
type Store struct {
	pool           *pgxpool.Pool
	gateway        *containers.Gateway
	containerStore *containers.Store

	termsMu sync.RWMutex
	terms   domain.Terms
}

// NewStore создает хранилище аренд и начислений.
func NewStore(pool *pgxpool.Pool, gateway *containers.Gateway, containerStore *containers.Store, terms domain.Terms) *Store {
	if containerStore == nil && pool != nil {
		containerStore = containers.NewStore(pool)
	}
	if gateway == nil && pool != nil {
		gateway = containers.NewGateway(pool, containerStore)
	}
	terms = normalizeTermsDefaults(terms)
	return &Store{
		pool:           pool,
		gateway:        gateway,
		containerStore: containerStore,
		terms:          terms,
	}
}

// SetTerms обновляет текущие правила для новых аренд; ранее выданные аренды
// сохраняют свой зафиксированный снапшот и не меняются.
func (s *Store) SetTerms(terms domain.Terms) {
	s.termsMu.Lock()
	defer s.termsMu.Unlock()
	s.terms = normalizeTermsDefaults(terms)
}

func (s *Store) currentTerms() domain.Terms {
	s.termsMu.RLock()
	defer s.termsMu.RUnlock()
	return s.terms
}

func normalizeTermsDefaults(t domain.Terms) domain.Terms {
	def := DefaultTerms()
	if t.DayRule == "" {
		t.DayRule = def.DayRule
	}
	if strings.TrimSpace(t.Timezone) == "" {
		t.Timezone = def.Timezone
	}
	if t.TaxMode == "" {
		t.TaxMode = def.TaxMode
		if t.VatRateBps == 0 {
			t.VatRateBps = def.VatRateBps
		}
	}
	if t.Rounding == "" {
		t.Rounding = def.Rounding
	}
	if strings.TrimSpace(t.Version) == "" {
		t.Version = def.Version
	}
	return t
}

// Issue выдает контейнер в аренду в одной транзакции через командный шлюз:
// проверяет доступность контейнера, отсутствие активной аренды и пересечений
// интервалов, фиксирует снапшот Terms и записывает событие LEASE_ISSUED.
func (s *Store) Issue(ctx context.Context, containerID int64, lessee string, issuedOn time.Time, freeDays int, rateMinor int64, authorID int64) (int64, error) {
	return s.IssueWithOptions(ctx, containerID, lessee, issuedOn, freeDays, rateMinor, authorID, CommandOptions{})
}

// IssueWithOptions выполняет выдачу в аренду с дополнительными проверками и токеном формы под блокировкой контейнера.
func (s *Store) IssueWithOptions(ctx context.Context, containerID int64, lessee string, issuedOn time.Time, freeDays int, rateMinor int64, authorID int64, opts CommandOptions) (int64, error) {
	if s == nil || s.pool == nil || s.gateway == nil || s.containerStore == nil {
		return 0, fmt.Errorf("%w: lease store is not initialized", ErrInvalid)
	}
	lessee = strings.TrimSpace(lessee)
	if containerID <= 0 || authorID <= 0 || lessee == "" || issuedOn.IsZero() || freeDays < 0 || rateMinor < 0 {
		return 0, fmt.Errorf("%w: container, author, lessee, issuedOn, non-negative freeDays and rateMinor are required", ErrInvalid)
	}

	snapshot := s.currentTerms()
	snapshot.FreeDays = freeDays
	snapshot.RateMinor = rateMinor

	loc, err := loadTimezone(snapshot.Timezone)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	issuedDate := calendarDate(issuedOn, loc)

	var leaseID int64
	err = s.gateway.WithCommand(ctx, containerID, containers.Actor{ID: authorID, Role: "lease_manager"}, func(tx *containers.Tx, locked containers.Container) error {
		if opts.BeforeWrite != nil {
			if err := opts.BeforeWrite(ctx, tx, locked); err != nil {
				return err
			}
		}
		if err := checkContainerEligibleForLease(ctx, tx, containerID); err != nil {
			return err
		}
		if err := checkLeaseIntervals(ctx, tx, containerID, issuedDate, snapshot.DayRule); err != nil {
			return err
		}

		if err := tx.QueryRow(ctx, `SELECT nextval(pg_get_serial_sequence('leases', 'id'))`).Scan(&leaseID); err != nil {
			return fmt.Errorf("allocate lease id: %w", err)
		}

		termsJSON, err := json.Marshal(snapshot)
		if err != nil {
			return fmt.Errorf("marshal lease terms snapshot: %w", err)
		}
		payloadJSON, err := json.Marshal(domain.LeaseIssuedPayload{
			LeaseID: leaseID,
			Terms:   termsJSON,
		})
		if err != nil {
			return fmt.Errorf("marshal LEASE_ISSUED payload: %w", err)
		}

		sourceRef := fmt.Sprintf("lease-issue:%d", leaseID)
		externalID := fmt.Sprintf("lease-issue-%d", leaseID)
		if tok := strings.TrimSpace(opts.FormToken); tok != "" {
			sourceRef = "lease-issue:" + tok
			externalID = "form-lease-issue-" + tok
		}

		eventID, _, err := s.containerStore.AppendEvent(
			ctx, tx, containerID, authorID,
			"form",
			sourceRef,
			externalID,
			domain.Event{
				Type:     domain.EventLeaseIssued,
				Planned:  domain.Actual,
				FactDate: issuedDate,
				DateOnly: true,
				Payload:  payloadJSON,
			},
		)
		if err != nil {
			return err
		}

		if _, err := tx.Exec(ctx, `
INSERT INTO leases (
    id, container_id, lessee, issued_on, daily_rate_minor, free_days,
    day_rule, vat_mode, vat_rate_bps, rounding_mode, currency,
    timezone, terms_version, status, issued_event_id
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 'RUB', $11, $12, 'active', $13)`,
			leaseID, containerID, lessee, issuedDate, snapshot.RateMinor, snapshot.FreeDays,
			string(snapshot.DayRule), string(snapshot.TaxMode), snapshot.VatRateBps,
			snapshot.Rounding, snapshot.Timezone, snapshot.Version, eventID,
		); err != nil {
			return mapLeaseDBError(err)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return leaseID, nil
}

// Return оформляет возврат из аренды в одной транзакции:
// записывает LEASE_RETURNED (обновляя проекцию на awaiting_survey), закрывает аренду
// и создает единственное ORIGINAL-начисление по замороженному снапшоту условий.
// Точный повтор возвращает те же ReturnEventID и AccrualID; измененные данные
// для уже закрытой аренды возвращают ErrReturnConflict.
func (s *Store) Return(ctx context.Context, leaseID int64, returnedOn time.Time, facilityID int64, loadStatus string, authorID int64) (ReturnResult, error) {
	return s.ReturnWithOptions(ctx, leaseID, returnedOn, facilityID, loadStatus, authorID, CommandOptions{})
}

// ReturnWithOptions оформляет возврат из аренды с дополнительными проверками и токеном формы под блокировкой контейнера.
func (s *Store) ReturnWithOptions(ctx context.Context, leaseID int64, returnedOn time.Time, facilityID int64, loadStatus string, authorID int64, opts CommandOptions) (ReturnResult, error) {
	if s == nil || s.pool == nil || s.gateway == nil || s.containerStore == nil {
		return ReturnResult{}, fmt.Errorf("%w: lease store is not initialized", ErrInvalid)
	}
	loadStatus = strings.TrimSpace(loadStatus)
	if leaseID <= 0 || authorID <= 0 || facilityID <= 0 || returnedOn.IsZero() {
		return ReturnResult{}, fmt.Errorf("%w: leaseID, authorID, facilityID and returnedOn are required", ErrInvalid)
	}
	if loadStatus != "full" && loadStatus != "empty" {
		return ReturnResult{}, fmt.Errorf("%w: invalid load_status %q", ErrInvalid, loadStatus)
	}

	var containerID int64
	if err := s.pool.QueryRow(ctx, `SELECT container_id FROM leases WHERE id = $1`, leaseID).Scan(&containerID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ReturnResult{}, fmt.Errorf("%w: lease %d", ErrNotFound, leaseID)
		}
		return ReturnResult{}, fmt.Errorf("lookup lease container: %w", err)
	}

	var result ReturnResult
	err := s.gateway.WithCommand(ctx, containerID, containers.Actor{ID: authorID, Role: "terminal_worker"}, func(tx *containers.Tx, locked containers.Container) error {
		if opts.BeforeWrite != nil {
			if err := opts.BeforeWrite(ctx, tx, locked); err != nil {
				return err
			}
		}
		lease, err := loadLeaseForUpdate(ctx, tx, leaseID)
		if err != nil {
			return err
		}
		if lease.ContainerID != locked.ID {
			return fmt.Errorf("%w: lease %d belongs to container %d, not %d", ErrInvalid, lease.ID, lease.ContainerID, locked.ID)
		}

		loc, err := loadTimezone(lease.Timezone)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		returnedDate := calendarDate(returnedOn, loc)

		if lease.Status == "closed" {
			replayRes, err := verifyReturnReplay(ctx, tx, lease, returnedDate, facilityID, loadStatus)
			if err != nil {
				return err
			}
			result = replayRes
			return nil
		}

		var facilityExists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM facilities WHERE id = $1)`, facilityID).Scan(&facilityExists); err != nil {
			return fmt.Errorf("validate facility %d: %w", facilityID, err)
		}
		if !facilityExists {
			return fmt.Errorf("%w: unknown facility %d", ErrInvalid, facilityID)
		}

		if err := checkLateReturnConflict(ctx, tx, containerID, returnedDate, loc); err != nil {
			return err
		}

		frozenTerms := domain.Terms{
			DayRule:    lease.DayRule,
			Timezone:   lease.Timezone,
			TaxMode:    lease.VatMode,
			VatRateBps: lease.VatRateBps,
			Rounding:   lease.RoundingMode,
			RateMinor:  lease.DailyRateMinor,
			FreeDays:   lease.FreeDays,
			Version:    lease.TermsVersion,
		}
		issuedInLoc := calendarDateInLocation(lease.IssuedOn, loc)
		returnedInLoc := calendarDateInLocation(returnedDate, loc)
		rent, err := domain.CalcRent(issuedInLoc, returnedInLoc, frozenTerms, loc)
		if err != nil {
			return err
		}

		payloadJSON, err := json.Marshal(domain.LeaseReturnedPayload{
			LeaseID:    lease.ID,
			FacilityID: facilityID,
			LoadStatus: loadStatus,
		})
		if err != nil {
			return fmt.Errorf("marshal LEASE_RETURNED payload: %w", err)
		}

		sourceRef := fmt.Sprintf("lease-return:%d", lease.ID)
		externalID := fmt.Sprintf("lease-return-%d", lease.ID)
		if tok := strings.TrimSpace(opts.FormToken); tok != "" {
			sourceRef = "lease-return:" + tok
			externalID = "form-lease-return-" + tok
		}

		returnEventID, _, err := s.containerStore.AppendEvent(
			ctx, tx, containerID, authorID,
			"form",
			sourceRef,
			externalID,
			domain.Event{
				Type:     domain.EventLeaseReturned,
				Planned:  domain.Actual,
				FactDate: returnedDate,
				DateOnly: true,
				Payload:  payloadJSON,
			},
		)
		if err != nil {
			return err
		}

		if _, err := tx.Exec(ctx, `
UPDATE leases
SET status = 'closed', returned_on = $1, returned_event_id = $2
WHERE id = $3`,
			returnedDate, returnEventID, lease.ID,
		); err != nil {
			return mapLeaseDBError(err)
		}

		// По 0001_schema.sql CHECK (period_days = date_to_exclusive - date_from).
		dateFrom := lease.IssuedOn
		dateToExclusive := dateFrom.AddDate(0, 0, rent.PeriodDays)

		var accrualID int64
		if err := tx.QueryRow(ctx, `
INSERT INTO accruals (
    lease_id, kind, date_from, date_to_exclusive,
    period_days, paid_days, free_days_applied,
    rate_minor, free_days, day_rule, timezone, currency,
    vat_mode, vat_rate_bps, rounding_mode,
    base_minor, vat_minor, total_minor,
    issue_event_id, return_event_id, terms_version, reason
) VALUES (
    $1, 'ORIGINAL', $2, $3,
    $4, $5, $6,
    $7, $8, $9, $10, $11,
    $12, $13, $14,
    $15, $16, $17,
    $18, $19, $20, ''
) RETURNING id`,
			lease.ID, dateFrom, dateToExclusive,
			rent.PeriodDays, rent.PaidDays, rent.FreeApplied,
			lease.DailyRateMinor, lease.FreeDays, string(lease.DayRule), lease.Timezone, lease.Currency,
			string(lease.VatMode), lease.VatRateBps, lease.RoundingMode,
			rent.BaseMinor, rent.VatMinor, rent.TotalMinor,
			lease.IssuedEventID, returnEventID, lease.TermsVersion,
		).Scan(&accrualID); err != nil {
			return fmt.Errorf("insert original accrual: %w", err)
		}

		result = ReturnResult{
			ReturnEventID: returnEventID,
			AccrualID:     accrualID,
		}
		return nil
	})
	if err != nil {
		return ReturnResult{}, err
	}
	return result, nil
}

// GetAccrual возвращает одно начисление по его ID.
func (s *Store) GetAccrual(ctx context.Context, id int64) (Accrual, error) {
	if s == nil || s.pool == nil {
		return Accrual{}, fmt.Errorf("%w: lease store is not initialized", ErrInvalid)
	}
	row := s.pool.QueryRow(ctx, selectAccrualsBaseSQL+` WHERE a.id = $1`, id)
	acc, err := scanAccrual(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return Accrual{}, fmt.Errorf("%w: accrual %d", ErrNotFound, id)
	}
	if err != nil {
		return Accrual{}, fmt.Errorf("get accrual %d: %w", id, err)
	}
	return acc, nil
}

// ListAccruals возвращает список начислений с фильтрацией.
func (s *Store) ListAccruals(ctx context.Context, filter AccrualFilter) ([]Accrual, error) {
	if s == nil || s.pool == nil {
		return nil, fmt.Errorf("%w: lease store is not initialized", ErrInvalid)
	}
	var conds []string
	var args []any
	argN := 1

	if num := strings.TrimSpace(filter.ContainerNumber); num != "" {
		conds = append(conds, fmt.Sprintf("c.container_number = $%d", argN))
		args = append(args, domain.Normalize(num))
		argN++
	}
	if filter.LeaseID > 0 {
		conds = append(conds, fmt.Sprintf("a.lease_id = $%d", argN))
		args = append(args, filter.LeaseID)
		argN++
	}
	if kind := strings.TrimSpace(filter.Kind); kind != "" {
		conds = append(conds, fmt.Sprintf("a.kind = $%d", argN))
		args = append(args, kind)
		argN++
	}

	query := selectAccrualsBaseSQL
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}
	query += " ORDER BY a.created_at DESC, a.id DESC"

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list accruals: %w", err)
	}
	defer rows.Close()

	var list []Accrual
	for rows.Next() {
		acc, err := scanAccrual(rows)
		if err != nil {
			return nil, fmt.Errorf("scan accrual: %w", err)
		}
		list = append(list, acc)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate accruals: %w", err)
	}
	return list, nil
}

const selectAccrualsBaseSQL = `
SELECT
    a.id, a.number, a.lease_id, l.container_id, c.container_number, l.lessee,
    a.kind, a.adjusts_accrual_id, a.date_from, a.date_to_exclusive,
    a.period_days, a.paid_days, a.free_days_applied,
    a.rate_minor, a.free_days, a.day_rule, a.timezone, a.currency,
    a.vat_mode, a.vat_rate_bps, a.rounding_mode,
    a.base_minor, a.vat_minor, a.total_minor,
    a.issue_event_id, a.return_event_id, a.terms_version, a.reason, a.created_at
FROM accruals a
JOIN leases l ON l.id = a.lease_id
JOIN containers c ON c.id = l.container_id`

type scanner interface {
	Scan(dest ...any) error
}

func scanAccrual(s scanner) (Accrual, error) {
	var a Accrual
	var dayRule, vatMode string
	err := s.Scan(
		&a.ID, &a.Number, &a.LeaseID, &a.ContainerID, &a.ContainerNumber, &a.Lessee,
		&a.Kind, &a.AdjustsID, &a.DateFrom, &a.DateToExclusive,
		&a.PeriodDays, &a.PaidDays, &a.FreeDaysApplied,
		&a.RateMinor, &a.FreeDays, &dayRule, &a.Timezone, &a.Currency,
		&vatMode, &a.VatRateBps, &a.RoundingMode,
		&a.BaseMinor, &a.VatMinor, &a.TotalMinor,
		&a.IssueEventID, &a.ReturnEventID, &a.TermsVersion, &a.Reason, &a.CreatedAt,
	)
	if err != nil {
		return Accrual{}, err
	}
	a.DayRule = domain.DayRule(dayRule)
	a.VatMode = domain.TaxMode(vatMode)
	return a, nil
}

func checkContainerEligibleForLease(ctx context.Context, tx *containers.Tx, containerID int64) error {
	var hasActiveLease bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM leases WHERE container_id = $1 AND status = 'active')`, containerID).Scan(&hasActiveLease); err != nil {
		return fmt.Errorf("check active lease: %w", err)
	}
	if hasActiveLease {
		return ErrAlreadyLeased
	}

	var hasActiveRepair bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM repair_jobs WHERE container_id = $1 AND completed_at IS NULL)`, containerID).Scan(&hasActiveRepair); err != nil {
		return fmt.Errorf("check active repair: %w", err)
	}
	if hasActiveRepair {
		return fmt.Errorf("%w: active repair job exists", ErrContainerUnavailable)
	}

	var tripStatus, techCondition string
	err := tx.QueryRow(ctx, `SELECT trip_status, tech_condition FROM container_state WHERE container_id = $1`, containerID).Scan(&tripStatus, &techCondition)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("read container_state: %w", err)
	}
	if err == nil {
		if tripStatus == "active" {
			return fmt.Errorf("%w: container has an active trip assignment", ErrContainerUnavailable)
		}
		switch techCondition {
		case "damaged", "in_repair", "awaiting_survey":
			return fmt.Errorf("%w: technical condition is %s", ErrContainerUnavailable, techCondition)
		}
	}
	return nil
}

func checkLeaseIntervals(ctx context.Context, tx *containers.Tx, containerID int64, issuedDate time.Time, _ domain.DayRule) error {
	rows, err := tx.Query(ctx, `SELECT issued_on, returned_on, day_rule FROM leases WHERE container_id = $1`, containerID)
	if err != nil {
		return fmt.Errorf("query existing leases: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var exIssued time.Time
		var exReturned *time.Time
		var exRule string
		if err := rows.Scan(&exIssued, &exReturned, &exRule); err != nil {
			return fmt.Errorf("scan existing lease: %w", err)
		}
		var exEnd time.Time
		if exReturned != nil {
			exEnd = *exReturned
		}
		// Соответствует DB trigger/EXCLUDE (0001_schema.sql): границы каждого
		// существующего интервала определяются его собственным day_rule.
		if domain.IntervalsOverlap(exIssued, exEnd, issuedDate, time.Time{}, domain.DayRule(exRule)) {
			return ErrLeaseOverlap
		}
	}
	return rows.Err()
}

// checkLateReturnConflict проверяет, не конфликтует ли date-only дата возврата
// с более новыми событиями по осям location/load/tech. При конфликте возврат
// отклоняется явной ошибкой ErrLateReturn без создания неразрешимого event_reviews.
func checkLateReturnConflict(ctx context.Context, tx *containers.Tx, containerID int64, returnedDate time.Time, loc *time.Location) error {
	var locEventID, loadEventID, techEventID *int64
	err := tx.QueryRow(ctx, `
SELECT location_event_id, load_event_id, tech_event_id
FROM container_state
WHERE container_id = $1`, containerID).Scan(&locEventID, &loadEventID, &techEventID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load container_state axis events: %w", err)
	}

	var ids []int64
	for _, p := range []*int64{locEventID, loadEventID, techEventID} {
		if p != nil && *p > 0 {
			ids = append(ids, *p)
		}
	}
	if len(ids) == 0 {
		return nil
	}

	rows, err := tx.Query(ctx, `SELECT fact_date, date_only FROM container_events WHERE id = ANY($1)`, ids)
	if err != nil {
		return fmt.Errorf("query axis events for late return check: %w", err)
	}
	defer rows.Close()

	retDayStart := calendarDateInLocation(returnedDate, loc)
	for rows.Next() {
		var factDate time.Time
		var dateOnly bool
		if err := rows.Scan(&factDate, &dateOnly); err != nil {
			return fmt.Errorf("scan axis event: %w", err)
		}
		if dateOnly {
			exDate := time.Date(factDate.UTC().Year(), factDate.UTC().Month(), factDate.UTC().Day(), 0, 0, 0, 0, time.UTC)
			if returnedDate.Before(exDate) {
				return fmt.Errorf("%w: return date %s precedes existing axis event %s", ErrLateReturn, returnedDate.Format("2006-01-02"), exDate.Format("2006-01-02"))
			}
			continue
		}
		if !factDate.In(loc).Before(retDayStart) {
			return fmt.Errorf("%w: return date %s conflicts with datetime axis event %s", ErrLateReturn, returnedDate.Format("2006-01-02"), factDate.In(loc).Format(time.RFC3339))
		}
	}
	return rows.Err()
}

func loadLeaseForUpdate(ctx context.Context, tx *containers.Tx, leaseID int64) (Lease, error) {
	var l Lease
	var dayRule, vatMode string
	err := tx.QueryRow(ctx, `
SELECT
    id, container_id, lessee, issued_on, returned_on,
    daily_rate_minor, free_days, day_rule, vat_mode, vat_rate_bps,
    rounding_mode, currency, timezone, terms_version, status,
    issued_event_id, returned_event_id, created_at
FROM leases
WHERE id = $1
FOR UPDATE`, leaseID).Scan(
		&l.ID, &l.ContainerID, &l.Lessee, &l.IssuedOn, &l.ReturnedOn,
		&l.DailyRateMinor, &l.FreeDays, &dayRule, &vatMode, &l.VatRateBps,
		&l.RoundingMode, &l.Currency, &l.Timezone, &l.TermsVersion, &l.Status,
		&l.IssuedEventID, &l.ReturnedEventID, &l.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Lease{}, fmt.Errorf("%w: lease %d", ErrNotFound, leaseID)
	}
	if err != nil {
		return Lease{}, fmt.Errorf("lock lease %d: %w", leaseID, err)
	}
	l.DayRule = domain.DayRule(dayRule)
	l.VatMode = domain.TaxMode(vatMode)
	return l, nil
}

func verifyReturnReplay(ctx context.Context, tx *containers.Tx, lease Lease, returnedDate time.Time, facilityID int64, loadStatus string) (ReturnResult, error) {
	if lease.ReturnedOn == nil || lease.ReturnedEventID == nil {
		return ReturnResult{}, fmt.Errorf("%w: closed lease %d is missing return event reference", ErrReturnConflict, lease.ID)
	}
	if !sameCalendarDate(*lease.ReturnedOn, returnedDate) {
		return ReturnResult{}, fmt.Errorf("%w: returned_on differs from original return", ErrReturnConflict)
	}

	var payloadRaw []byte
	if err := tx.QueryRow(ctx, `SELECT payload FROM container_events WHERE id = $1`, *lease.ReturnedEventID).Scan(&payloadRaw); err != nil {
		return ReturnResult{}, fmt.Errorf("load return event payload: %w", err)
	}
	var payload domain.LeaseReturnedPayload
	if err := json.Unmarshal(payloadRaw, &payload); err != nil {
		return ReturnResult{}, fmt.Errorf("decode return event payload: %w", err)
	}
	if payload.FacilityID != facilityID || payload.LoadStatus != loadStatus {
		return ReturnResult{}, fmt.Errorf("%w: facility or load_status differs from original return", ErrReturnConflict)
	}

	var accrualID int64
	if err := tx.QueryRow(ctx, `SELECT id FROM accruals WHERE lease_id = $1 AND kind = 'ORIGINAL'`, lease.ID).Scan(&accrualID); err != nil {
		return ReturnResult{}, fmt.Errorf("load original accrual for lease %d: %w", lease.ID, err)
	}
	return ReturnResult{
		ReturnEventID: *lease.ReturnedEventID,
		AccrualID:     accrualID,
	}, nil
}

func mapLeaseDBError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "23505": // unique_violation
			if strings.Contains(pgErr.ConstraintName, "leases_one_active_per_container") {
				return ErrAlreadyLeased
			}
		case "23P01": // exclusion_violation
			return ErrLeaseOverlap
		}
	}
	return err
}

func loadTimezone(tz string) (*time.Location, error) {
	if strings.TrimSpace(tz) == "" {
		tz = domain.DefaultOperatorTimezone
	}
	return time.LoadLocation(tz)
}

func calendarDate(t time.Time, loc *time.Location) time.Time {
	y, m, d := t.In(loc).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func calendarDateInLocation(dateUTC time.Time, loc *time.Location) time.Time {
	y, m, d := dateUTC.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, loc)
}

func sameCalendarDate(a, b time.Time) bool {
	ya, ma, da := a.Date()
	yb, mb, db := b.Date()
	return ya == yb && ma == mb && da == db
}
