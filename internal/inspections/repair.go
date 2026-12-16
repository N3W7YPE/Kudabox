package inspections

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"kudabox/internal/containers"
	"kudabox/internal/domain"
)

// Repair workflow errors mapped by HTTP handlers to 409/400/404.
var (
	// ErrRepairNotAllowed means the container/job state does not permit the repair action.
	ErrRepairNotAllowed = errors.New("inspections: repair action is not allowed in current state")
	// ErrRepairConflict means an idempotent repair operation was repeated with other data.
	ErrRepairConflict = errors.New("inspections: repair operation conflicts with existing data")
)

// RepairCommandOptions carries authorization and optimistic version checks run
// inside the container command transaction.
type RepairCommandOptions struct {
	BeforeWrite CommandCheck
	CheckFresh  CommandCheck
}

// RepairJob describes a repair work order and its accountant-confirmed share.
type RepairJob struct {
	ID                   int64
	ContainerID          int64
	ContainerNumber      string
	ContractorFacilityID int64
	ContractorName       string
	DispatchedAt         time.Time
	CompletedAt          *time.Time
	DispatchedBy         int64
	CompletedBy          *int64
	CostMinor            *int64
	Payer                *string
	CompanyShareMinor    *int64
	ResultCondition      *string
	ShareConfirmedBy     *int64
	ShareConfirmedAt     *time.Time
	CreatedAt            time.Time
}

// RepairJobFilter filters ListRepairJobs.
type RepairJobFilter struct {
	ContainerID   int64
	CompletedOnly bool
}

// DispatchRepair creates an active repair job from a confirmed damaged state
// and appends REPAIR_DISPATCHED in one command transaction.
func (s *Store) DispatchRepair(ctx context.Context, containerID, contractorFacilityID int64, dispatchedAt time.Time, authorID int64, formToken string) (int64, error) {
	return s.DispatchRepairWithOptions(ctx, containerID, contractorFacilityID, dispatchedAt, authorID, formToken, RepairCommandOptions{})
}

// DispatchRepairWithOptions performs repair dispatch with web authorization
// and optimistic version checks inside Gateway.WithCommand.
func (s *Store) DispatchRepairWithOptions(ctx context.Context, containerID, contractorFacilityID int64, dispatchedAt time.Time, authorID int64, formToken string, opts RepairCommandOptions) (int64, error) {
	if s == nil || s.pool == nil || s.gateway == nil || s.containerStore == nil {
		return 0, fmt.Errorf("%w: inspection store is not initialized", ErrInvalid)
	}
	if containerID <= 0 || contractorFacilityID <= 0 || authorID <= 0 {
		return 0, fmt.Errorf("%w: container, contractor and author are required", ErrInvalid)
	}
	token, err := normalizeRepairOperationToken(formToken)
	if err != nil {
		return 0, err
	}
	providedAt := !dispatchedAt.IsZero()
	effectiveAt := time.Now().UTC()
	if providedAt {
		effectiveAt = dispatchedAt.UTC()
	}
	sourceRef := "repair-dispatch:" + token
	externalID := "form-repair-dispatch-" + token

	var resultJobID int64
	err = s.gateway.WithCommand(ctx, containerID, containers.Actor{ID: authorID, Role: "terminal_worker"}, func(tx *containers.Tx, locked containers.Container) error {
		if opts.BeforeWrite != nil {
			if err := opts.BeforeWrite(ctx, tx, locked); err != nil {
				return err
			}
		}

		// Exact operation replay is decided before optimistic version checks.
		var existingID, existingContainerID int64
		var existingType string
		var existingFact time.Time
		err := tx.QueryRow(ctx, `
			SELECT id, container_id, event_type, fact_date
			FROM container_events
			WHERE source = 'form' AND external_id = $1`, externalID).
			Scan(&existingID, &existingContainerID, &existingType, &existingFact)
		if err == nil {
			if existingContainerID != containerID || existingType != string(domain.EventRepairDispatched) {
				return fmt.Errorf("%w: form identity already used", ErrRepairConflict)
			}
			var payloadRaw []byte
			if err := tx.QueryRow(ctx, `SELECT payload FROM container_events WHERE id = $1`, existingID).Scan(&payloadRaw); err != nil {
				return fmt.Errorf("load existing repair dispatch payload: %w", err)
			}
			var payload domain.RepairDispatchedPayload
			if err := json.Unmarshal(payloadRaw, &payload); err != nil {
				return fmt.Errorf("%w: decode existing repair dispatch payload: %v", ErrRepairConflict, err)
			}
			if payload.RepairJobID <= 0 || payload.ContractorFacilityID != contractorFacilityID {
				return fmt.Errorf("%w: repair dispatch replay data differs", ErrRepairConflict)
			}
			if providedAt && !existingFact.UTC().Equal(effectiveAt) {
				return fmt.Errorf("%w: repair dispatch replay time differs", ErrRepairConflict)
			}
			var jobExists bool
			if err := tx.QueryRow(ctx, `
				SELECT EXISTS (
					SELECT 1 FROM repair_jobs
					WHERE id = $1 AND container_id = $2 AND contractor_facility_id = $3
				)`, payload.RepairJobID, containerID, contractorFacilityID).Scan(&jobExists); err != nil {
				return fmt.Errorf("verify replayed repair job: %w", err)
			}
			if !jobExists {
				return fmt.Errorf("%w: replayed repair job is missing", ErrRepairConflict)
			}
			resultJobID = payload.RepairJobID
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("lookup repair dispatch form identity: %w", err)
		}

		if opts.CheckFresh != nil {
			if err := opts.CheckFresh(ctx, tx, locked); err != nil {
				return err
			}
		}

		var facilityType string
		err = tx.QueryRow(ctx, `SELECT type FROM facilities WHERE id = $1`, contractorFacilityID).Scan(&facilityType)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: unknown contractor facility %d", ErrInvalid, contractorFacilityID)
		}
		if err != nil {
			return fmt.Errorf("validate contractor facility %d: %w", contractorFacilityID, err)
		}
		if facilityType != "contractor" {
			return fmt.Errorf("%w: facility %d has type %s, want contractor", ErrInvalid, contractorFacilityID, facilityType)
		}

		var techCondition string
		err = tx.QueryRow(ctx, `
			SELECT COALESCE((SELECT tech_condition FROM container_state WHERE container_id = $1), '')
		`, containerID).Scan(&techCondition)
		if err != nil {
			return fmt.Errorf("load container tech condition for repair: %w", err)
		}
		if techCondition != "damaged" {
			return fmt.Errorf("%w: tech condition is %q, want damaged", ErrRepairNotAllowed, techCondition)
		}

		var hasActiveRepair bool
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM repair_jobs WHERE container_id = $1 AND completed_at IS NULL
			)`, containerID).Scan(&hasActiveRepair); err != nil {
			return fmt.Errorf("check active repair job: %w", err)
		}
		if hasActiveRepair {
			return fmt.Errorf("%w: container already has an active repair job", ErrRepairNotAllowed)
		}

		jobID, err := tx.CreateRepairJob(ctx, contractorFacilityID, effectiveAt)
		if err != nil {
			return mapRepairDBError(err)
		}
		payload, err := json.Marshal(domain.RepairDispatchedPayload{
			RepairJobID:          jobID,
			ContractorFacilityID: contractorFacilityID,
		})
		if err != nil {
			return fmt.Errorf("marshal REPAIR_DISPATCHED payload: %w", err)
		}
		appendEvent := s.containerStore.AppendEvent
		if !providedAt {
			// Server-current dispatch is a current command (same-day date-only
			// damaged precondition is valid); explicit/historical times keep
			// conservative late/ambiguous review behavior.
			appendEvent = s.containerStore.AppendCurrentEvent
		}
		if _, _, err := appendEvent(
			ctx, tx, containerID, authorID, "form", sourceRef, externalID,
			domain.Event{
				Type:     domain.EventRepairDispatched,
				Planned:  domain.Actual,
				FactDate: effectiveAt,
				DateOnly: false,
				Reason:   "",
				Payload:  payload,
			},
		); err != nil {
			return err
		}
		resultJobID = jobID
		return nil
	})
	if err != nil {
		return 0, err
	}
	return resultJobID, nil
}

// CompleteRepair records the operational repair result, cost, payer and
// optional proposed company share, then appends REPAIR_COMPLETED.
func (s *Store) CompleteRepair(ctx context.Context, repairJobID int64, completedAt time.Time, resultCondition string, costMinor int64, payer string, companyShareMinor *int64, authorID int64, formToken string) error {
	return s.CompleteRepairWithOptions(ctx, repairJobID, completedAt, resultCondition, costMinor, payer, companyShareMinor, authorID, formToken, RepairCommandOptions{})
}

// CompleteRepairWithOptions performs repair completion with web checks.
func (s *Store) CompleteRepairWithOptions(ctx context.Context, repairJobID int64, completedAt time.Time, resultCondition string, costMinor int64, payer string, companyShareMinor *int64, authorID int64, formToken string, opts RepairCommandOptions) error {
	if s == nil || s.pool == nil || s.gateway == nil || s.containerStore == nil {
		return fmt.Errorf("%w: inspection store is not initialized", ErrInvalid)
	}
	if repairJobID <= 0 || authorID <= 0 {
		return fmt.Errorf("%w: repair job and author are required", ErrInvalid)
	}
	token, err := normalizeRepairOperationToken(formToken)
	if err != nil {
		return err
	}
	resultCondition = strings.ToLower(strings.TrimSpace(resultCondition))
	payer = strings.TrimSpace(payer)
	switch resultCondition {
	case "ok", "damaged":
	default:
		return fmt.Errorf("%w: result_condition must be ok or damaged", ErrInvalid)
	}
	if costMinor < 0 {
		return fmt.Errorf("%w: cost_minor must be non-negative", ErrInvalid)
	}
	if payer == "" {
		return fmt.Errorf("%w: payer is required", ErrInvalid)
	}
	if companyShareMinor != nil && (*companyShareMinor < 0 || *companyShareMinor > costMinor) {
		return fmt.Errorf("%w: company_share_minor must be between 0 and cost_minor", ErrInvalid)
	}
	providedAt := !completedAt.IsZero()
	effectiveAt := time.Now().UTC()
	if providedAt {
		effectiveAt = completedAt.UTC()
	}

	containerID, err := s.repairJobContainerID(ctx, repairJobID)
	if err != nil {
		return err
	}
	sourceRef := "repair-complete:" + token
	externalID := "form-repair-complete-" + token

	return s.gateway.WithCommand(ctx, containerID, containers.Actor{ID: authorID, Role: "terminal_worker"}, func(tx *containers.Tx, locked containers.Container) error {
		if opts.BeforeWrite != nil {
			if err := opts.BeforeWrite(ctx, tx, locked); err != nil {
				return err
			}
		}

		var existingID, existingContainerID int64
		var existingType string
		var existingFact time.Time
		err := tx.QueryRow(ctx, `
			SELECT id, container_id, event_type, fact_date
			FROM container_events
			WHERE source = 'form' AND external_id = $1`, externalID).
			Scan(&existingID, &existingContainerID, &existingType, &existingFact)
		if err == nil {
			if existingContainerID != containerID || existingType != string(domain.EventRepairCompleted) {
				return fmt.Errorf("%w: form identity already used", ErrRepairConflict)
			}
			var payloadRaw []byte
			if err := tx.QueryRow(ctx, `SELECT payload FROM container_events WHERE id = $1`, existingID).Scan(&payloadRaw); err != nil {
				return fmt.Errorf("load existing repair completion payload: %w", err)
			}
			var payload domain.RepairCompletedPayload
			if err := json.Unmarshal(payloadRaw, &payload); err != nil {
				return fmt.Errorf("%w: decode existing repair completion payload: %v", ErrRepairConflict, err)
			}
			if payload.RepairJobID != repairJobID ||
				payload.ResultCondition != resultCondition ||
				payload.CostMinor != costMinor ||
				strings.TrimSpace(payload.Payer) != payer ||
				!equalInt64Ptr(payload.CompanyShareMinor, companyShareMinor) {
				return fmt.Errorf("%w: repair completion replay data differs", ErrRepairConflict)
			}
			if providedAt && !existingFact.UTC().Equal(effectiveAt) {
				return fmt.Errorf("%w: repair completion replay time differs", ErrRepairConflict)
			}
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("lookup repair completion form identity: %w", err)
		}

		if opts.CheckFresh != nil {
			if err := opts.CheckFresh(ctx, tx, locked); err != nil {
				return err
			}
		}

		var (
			jobContainerID int64
			dispatchedAt   time.Time
			completedAtRow *time.Time
		)
		err = tx.QueryRow(ctx, `
			SELECT container_id, dispatched_at, completed_at
			FROM repair_jobs WHERE id = $1 FOR UPDATE`, repairJobID).
			Scan(&jobContainerID, &dispatchedAt, &completedAtRow)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: repair job %d", ErrNotFound, repairJobID)
		}
		if err != nil {
			return fmt.Errorf("lock repair job %d: %w", repairJobID, err)
		}
		if jobContainerID != containerID {
			return fmt.Errorf("%w: repair job %d belongs to another container", ErrNotFound, repairJobID)
		}
		if completedAtRow != nil {
			return fmt.Errorf("%w: repair job %d is already completed", ErrRepairNotAllowed, repairJobID)
		}
		if !effectiveAt.After(dispatchedAt.UTC()) {
			return fmt.Errorf("%w: completed_at must be after dispatched_at", ErrInvalid)
		}

		var techCondition string
		if err := tx.QueryRow(ctx, `
			SELECT COALESCE((SELECT tech_condition FROM container_state WHERE container_id = $1), '')
		`, containerID).Scan(&techCondition); err != nil {
			return fmt.Errorf("load tech condition for repair completion: %w", err)
		}
		if techCondition != "in_repair" {
			return fmt.Errorf("%w: tech condition is %q, want in_repair", ErrRepairNotAllowed, techCondition)
		}

		var shareArg any
		if companyShareMinor != nil {
			shareArg = *companyShareMinor
		}
		if _, err := tx.Exec(ctx, `
			UPDATE repair_jobs
			SET completed_at = $2,
			    completed_by = $3,
			    cost_minor = $4,
			    payer = $5,
			    company_share_minor = $6,
			    result_condition = $7
			WHERE id = $1 AND completed_at IS NULL`,
			repairJobID, effectiveAt, authorID, costMinor, payer, shareArg, resultCondition,
		); err != nil {
			return mapRepairDBError(err)
		}

		var share *int64
		if companyShareMinor != nil {
			value := *companyShareMinor
			share = &value
		}
		payload, err := json.Marshal(domain.RepairCompletedPayload{
			RepairJobID:       repairJobID,
			ResultCondition:   resultCondition,
			CostMinor:         costMinor,
			Payer:             payer,
			CompanyShareMinor: share,
		})
		if err != nil {
			return fmt.Errorf("marshal REPAIR_COMPLETED payload: %w", err)
		}
		if _, _, err := s.containerStore.AppendEvent(
			ctx, tx, containerID, authorID, "form", sourceRef, externalID,
			domain.Event{
				Type:     domain.EventRepairCompleted,
				Planned:  domain.Actual,
				FactDate: effectiveAt,
				DateOnly: false,
				Reason:   "",
				Payload:  payload,
			},
		); err != nil {
			return err
		}
		return nil
	})
}

// ConfirmRepairShare confirms payer and company share (including 0) for a
// completed repair job without appending another event or expense row.
func (s *Store) ConfirmRepairShare(ctx context.Context, repairJobID int64, payer string, companyShareMinor int64, accountantID int64) error {
	return s.ConfirmRepairShareWithOptions(ctx, repairJobID, payer, companyShareMinor, accountantID, RepairCommandOptions{})
}

// ConfirmRepairShareWithOptions performs share confirmation with web checks.
func (s *Store) ConfirmRepairShareWithOptions(ctx context.Context, repairJobID int64, payer string, companyShareMinor int64, accountantID int64, opts RepairCommandOptions) error {
	if s == nil || s.pool == nil || s.gateway == nil {
		return fmt.Errorf("%w: inspection store is not initialized", ErrInvalid)
	}
	if repairJobID <= 0 || accountantID <= 0 {
		return fmt.Errorf("%w: repair job and accountant are required", ErrInvalid)
	}
	payer = strings.TrimSpace(payer)
	if payer == "" {
		return fmt.Errorf("%w: payer is required", ErrInvalid)
	}
	if companyShareMinor < 0 {
		return fmt.Errorf("%w: company_share_minor must be non-negative", ErrInvalid)
	}
	containerID, err := s.repairJobContainerID(ctx, repairJobID)
	if err != nil {
		return err
	}
	return s.gateway.WithCommand(ctx, containerID, containers.Actor{ID: accountantID, Role: "accountant"}, func(tx *containers.Tx, locked containers.Container) error {
		if opts.BeforeWrite != nil {
			if err := opts.BeforeWrite(ctx, tx, locked); err != nil {
				return err
			}
		}
		if opts.CheckFresh != nil {
			if err := opts.CheckFresh(ctx, tx, locked); err != nil {
				return err
			}
		}

		var (
			jobContainerID   int64
			completedAt      *time.Time
			costMinor        *int64
			existingPayer    *string
			existingShare    *int64
			shareConfirmedBy *int64
			shareConfirmedAt *time.Time
			resultCondition  *string
		)
		err := tx.QueryRow(ctx, `
			SELECT container_id, completed_at, cost_minor, payer, company_share_minor,
			       share_confirmed_by, share_confirmed_at, result_condition
			FROM repair_jobs WHERE id = $1 FOR UPDATE`, repairJobID).
			Scan(&jobContainerID, &completedAt, &costMinor, &existingPayer, &existingShare,
				&shareConfirmedBy, &shareConfirmedAt, &resultCondition)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: repair job %d", ErrNotFound, repairJobID)
		}
		if err != nil {
			return fmt.Errorf("lock repair job %d for share confirmation: %w", repairJobID, err)
		}
		if jobContainerID != containerID {
			return fmt.Errorf("%w: repair job %d belongs to another container", ErrNotFound, repairJobID)
		}
		if completedAt == nil {
			return fmt.Errorf("%w: repair job %d is not completed", ErrRepairNotAllowed, repairJobID)
		}
		if costMinor == nil {
			return fmt.Errorf("%w: repair job %d has no recorded cost", ErrRepairNotAllowed, repairJobID)
		}
		if companyShareMinor > *costMinor {
			return fmt.Errorf("%w: company_share_minor must not exceed cost_minor", ErrInvalid)
		}
		if shareConfirmedAt != nil || shareConfirmedBy != nil {
			if shareConfirmedAt != nil && existingShare != nil && *existingShare == companyShareMinor &&
				existingPayer != nil && strings.TrimSpace(*existingPayer) == payer {
				return nil
			}
			return fmt.Errorf("%w: repair share already confirmed with different values", ErrRepairConflict)
		}

		if _, err := tx.Exec(ctx, `
			UPDATE repair_jobs
			SET payer = $2,
			    company_share_minor = $3,
			    share_confirmed_by = $4,
			    share_confirmed_at = now()
			WHERE id = $1 AND completed_at IS NOT NULL AND share_confirmed_at IS NULL`,
			repairJobID, payer, companyShareMinor, accountantID,
		); err != nil {
			return mapRepairDBError(err)
		}
		return nil
	})
}

// GetRepairJob loads a single repair job with container and contractor names.
func (s *Store) GetRepairJob(ctx context.Context, repairJobID int64) (RepairJob, error) {
	if s == nil || s.pool == nil {
		return RepairJob{}, fmt.Errorf("%w: inspection store is not initialized", ErrInvalid)
	}
	if repairJobID <= 0 {
		return RepairJob{}, fmt.Errorf("%w: repair job id must be positive", ErrInvalid)
	}
	return scanRepairJob(s.pool.QueryRow(ctx, selectRepairJobSQL+` WHERE rj.id = $1`, repairJobID))
}

// ListRepairJobs returns repair jobs ordered newest first.
func (s *Store) ListRepairJobs(ctx context.Context, filter RepairJobFilter) ([]RepairJob, error) {
	if s == nil || s.pool == nil {
		return nil, fmt.Errorf("%w: inspection store is not initialized", ErrInvalid)
	}
	query := selectRepairJobSQL + ` WHERE 1 = 1`
	var args []any
	if filter.ContainerID > 0 {
		args = append(args, filter.ContainerID)
		query += fmt.Sprintf(" AND rj.container_id = $%d", len(args))
	}
	if filter.CompletedOnly {
		query += " AND rj.completed_at IS NOT NULL"
	}
	query += " ORDER BY (rj.completed_at IS NULL) DESC, rj.id DESC"
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list repair jobs: %w", err)
	}
	defer rows.Close()
	var list []RepairJob
	for rows.Next() {
		job, err := scanRepairJob(rows)
		if err != nil {
			return nil, fmt.Errorf("scan repair job: %w", err)
		}
		list = append(list, job)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate repair jobs: %w", err)
	}
	return list, nil
}

const selectRepairJobSQL = `
SELECT rj.id, rj.container_id, c.container_number,
       rj.contractor_facility_id, COALESCE(f.name_display, ''),
       rj.dispatched_at, rj.completed_at, rj.dispatched_by, rj.completed_by,
       rj.cost_minor, rj.payer, rj.company_share_minor, rj.result_condition,
       rj.share_confirmed_by, rj.share_confirmed_at, rj.created_at
FROM repair_jobs rj
JOIN containers c ON c.id = rj.container_id
JOIN facilities f ON f.id = rj.contractor_facility_id`

type repairJobScanner interface {
	Scan(dest ...any) error
}

func scanRepairJob(s repairJobScanner) (RepairJob, error) {
	var job RepairJob
	err := s.Scan(
		&job.ID, &job.ContainerID, &job.ContainerNumber,
		&job.ContractorFacilityID, &job.ContractorName,
		&job.DispatchedAt, &job.CompletedAt, &job.DispatchedBy, &job.CompletedBy,
		&job.CostMinor, &job.Payer, &job.CompanyShareMinor, &job.ResultCondition,
		&job.ShareConfirmedBy, &job.ShareConfirmedAt, &job.CreatedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return RepairJob{}, fmt.Errorf("%w: repair job", ErrNotFound)
	}
	if err != nil {
		return RepairJob{}, err
	}
	return job, nil
}

func (s *Store) repairJobContainerID(ctx context.Context, repairJobID int64) (int64, error) {
	var containerID int64
	err := s.pool.QueryRow(ctx, `SELECT container_id FROM repair_jobs WHERE id = $1`, repairJobID).Scan(&containerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("%w: repair job %d", ErrNotFound, repairJobID)
	}
	if err != nil {
		return 0, fmt.Errorf("lookup repair job %d container: %w", repairJobID, err)
	}
	return containerID, nil
}

func normalizeRepairOperationToken(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 128 {
		return "", fmt.Errorf("%w: form token is required and bounded", ErrInvalid)
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			continue
		}
		return "", fmt.Errorf("%w: invalid form token", ErrInvalid)
	}
	return raw, nil
}

func equalInt64Ptr(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func mapRepairDBError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "23505":
			if strings.Contains(pgErr.ConstraintName, "repair_jobs_one_active_per_container") {
				return fmt.Errorf("%w: %s", ErrRepairNotAllowed, pgErr.ConstraintName)
			}
			return fmt.Errorf("%w: %s", ErrRepairConflict, pgErr.ConstraintName)
		case "23514":
			return fmt.Errorf("%w: %s", ErrInvalid, pgErr.Message)
		}
	}
	return err
}
