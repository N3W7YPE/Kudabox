package inspections

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"kudabox/internal/containers"
	"kudabox/internal/domain"
)

func lookupRepairUserID(t *testing.T, pool *pgxpool.Pool, username string) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `SELECT id FROM users WHERE username = $1`, username).Scan(&id); err != nil {
		t.Fatalf("lookup user %s: %v", username, err)
	}
	return id
}

func lookupRepairFacility(t *testing.T, pool *pgxpool.Pool, normalized string) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `SELECT id FROM facilities WHERE name_normalized = $1`, normalized).Scan(&id); err != nil {
		t.Fatalf("lookup facility %s: %v", normalized, err)
	}
	return id
}

func createRepairSurvey(t *testing.T, env *inspectionEnv, containerID, returnEventID int64, verdict string) int64 {
	t.Helper()
	photo := makeJPEGBytes(t, 32, 32)
	tmp := saveTempBytes(t, env.photoStore, photo)
	opID := fmt.Sprintf("repair-survey-%d-%s", containerID, verdict)
	surveyID, err := env.inspectionSt.CreateSurvey(context.Background(), containerID, returnEventID, verdict, "", "", "Осмотр перед ремонтом", env.terminalID, opID, tmp)
	if err != nil {
		t.Fatalf("CreateSurvey(%s, %s): %v", verdict, opID, err)
	}
	return surveyID
}

func countRepairJobs(t *testing.T, pool *pgxpool.Pool, containerID int64) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM repair_jobs WHERE container_id = $1`, containerID).Scan(&n); err != nil {
		t.Fatalf("count repair jobs: %v", err)
	}
	return n
}

func readProjectionRepair(t *testing.T, pool *pgxpool.Pool, containerID int64) (tech, location, load string, facilityID *int64, version int64) {
	t.Helper()
	if err := pool.QueryRow(context.Background(), `
		SELECT tech_condition, location_mode, load_status, facility_id, version
		FROM container_state WHERE container_id = $1`, containerID).
		Scan(&tech, &location, &load, &facilityID, &version); err != nil {
		t.Fatalf("read projection for container %d: %v", containerID, err)
	}
	return tech, location, load, facilityID, version
}

func TestRepairSurveyVerdictsAndDispatchPreconditions(t *testing.T) {
	env := openInspectionTestEnv(t)
	ctx := context.Background()
	contractorID := lookupRepairFacility(t, env.pool, "contractor-severny")

	dispatchAt := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second)

	t.Run("wear verdict becomes ok and blocks dispatch", func(t *testing.T) {
		containerID, returnEventID := env.createReturnedContainer(t, "CSQU3054383", 3, 10)
		createRepairSurvey(t, env, containerID, returnEventID, "wear")
		tech, _, _, _, _ := readProjectionRepair(t, env.pool, containerID)
		if tech != "ok" {
			t.Fatalf("wear verdict tech_condition = %q, want ok", tech)
		}
		eventsBefore := countTableRows(t, env.pool, "container_events")
		if _, err := env.inspectionSt.DispatchRepair(ctx, containerID, contractorID, dispatchAt, env.terminalID, "op-wear-dispatch"); !errors.Is(err, ErrRepairNotAllowed) {
			t.Fatalf("DispatchRepair(ok) error = %v, want ErrRepairNotAllowed", err)
		}
		if got := countRepairJobs(t, env.pool, containerID); got != 0 {
			t.Fatalf("repair jobs after ok dispatch = %d, want 0", got)
		}
		if got := countTableRows(t, env.pool, "container_events"); got != eventsBefore {
			t.Fatalf("events after ok dispatch = %d, want %d", got, eventsBefore)
		}
	})

	t.Run("damage and bad_repair verdicts become damaged and require contractor", func(t *testing.T) {
		containerID, returnEventID := env.createReturnedContainer(t, "CSQU3050080", 3, 10)
		createRepairSurvey(t, env, containerID, returnEventID, "damage")
		tech, _, _, _, _ := readProjectionRepair(t, env.pool, containerID)
		if tech != "damaged" {
			t.Fatalf("damage verdict tech_condition = %q, want damaged", tech)
		}
		// A terminal facility is not a repair contractor.
		if _, err := env.inspectionSt.DispatchRepair(ctx, containerID, env.northID, dispatchAt, env.terminalID, "op-bad-contractor"); !errors.Is(err, ErrInvalid) {
			t.Fatalf("DispatchRepair(terminal facility) error = %v, want ErrInvalid", err)
		}
		if _, err := env.inspectionSt.DispatchRepair(ctx, containerID, 999999, dispatchAt, env.terminalID, "op-unknown-contractor"); !errors.Is(err, ErrInvalid) {
			t.Fatalf("DispatchRepair(unknown facility) error = %v, want ErrInvalid", err)
		}
		if got := countRepairJobs(t, env.pool, containerID); got != 0 {
			t.Fatalf("repair jobs after invalid contractors = %d, want 0", got)
		}

		badRepairContainer, badRepairReturn := env.createReturnedContainer(t, "TGHU1234567", 3, 10)
		createRepairSurvey(t, env, badRepairContainer, badRepairReturn, "bad_repair")
		tech, _, _, _, _ = readProjectionRepair(t, env.pool, badRepairContainer)
		if tech != "damaged" {
			t.Fatalf("bad_repair verdict tech_condition = %q, want damaged", tech)
		}
		jobID, err := env.inspectionSt.DispatchRepair(ctx, badRepairContainer, contractorID, dispatchAt, env.terminalID, "op-badrepair-dispatch")
		if err != nil {
			t.Fatalf("DispatchRepair(bad_repair damaged) error = %v", err)
		}
		if jobID <= 0 {
			t.Fatalf("DispatchRepair job id = %d, want positive", jobID)
		}
		tech, _, _, _, _ = readProjectionRepair(t, env.pool, badRepairContainer)
		if tech != "in_repair" {
			t.Fatalf("tech_condition after dispatch = %q, want in_repair", tech)
		}
	})

	t.Run("in_repair and second active job are rejected", func(t *testing.T) {
		// TGHU1234567 is in_repair from the previous subtest. A new dispatch on
		// it must fail because it is no longer damaged and already has an active job.
		var containerID int64
		if err := env.pool.QueryRow(ctx, `SELECT id FROM containers WHERE container_number = 'TGHU1234567'`).Scan(&containerID); err != nil {
			t.Fatalf("lookup in_repair container: %v", err)
		}
		if _, err := env.inspectionSt.DispatchRepair(ctx, containerID, contractorID, dispatchAt.Add(time.Hour), env.terminalID, "op-second-dispatch"); !errors.Is(err, ErrRepairNotAllowed) {
			t.Fatalf("second dispatch error = %v, want ErrRepairNotAllowed", err)
		}
		if got := countRepairJobs(t, env.pool, containerID); got != 1 {
			t.Fatalf("active repair jobs = %d, want 1", got)
		}
	})
}

func TestRepairDispatchLifecycleIdempotencyLocationAndConflict(t *testing.T) {
	env := openInspectionTestEnv(t)
	ctx := context.Background()
	contractorID := lookupRepairFacility(t, env.pool, "contractor-severny")

	containerID, returnEventID := env.createReturnedContainer(t, "CSQU3054383", 3, 10)
	surveyID := createRepairSurvey(t, env, containerID, returnEventID, "damage")
	_ = surveyID
	techBefore, locBefore, loadBefore, facilityBefore, versionBefore := readProjectionRepair(t, env.pool, containerID)
	if techBefore != "damaged" || locBefore != "at_facility" || facilityBefore == nil || *facilityBefore != env.northID || loadBefore != "empty" {
		t.Fatalf("pre-dispatch projection = tech %s loc %s load %s facility %v", techBefore, locBefore, loadBefore, facilityBefore)
	}
	eventsBefore := countTableRows(t, env.pool, "container_events")
	dispatchAt := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second)

	jobID, err := env.inspectionSt.DispatchRepair(ctx, containerID, contractorID, dispatchAt, env.terminalID, "repair-dispatch-op-1")
	if err != nil {
		t.Fatalf("DispatchRepair() error = %v", err)
	}
	if jobID <= 0 {
		t.Fatalf("DispatchRepair job id = %d", jobID)
	}
	job, err := env.inspectionSt.GetRepairJob(ctx, jobID)
	if err != nil {
		t.Fatalf("GetRepairJob() error = %v", err)
	}
	if job.ContainerID != containerID || job.ContractorFacilityID != contractorID || job.DispatchedBy != env.terminalID {
		t.Fatalf("dispatched job = %+v", job)
	}
	if !job.DispatchedAt.Equal(dispatchAt) || job.CompletedAt != nil {
		t.Fatalf("dispatched_at=%v completed_at=%v", job.DispatchedAt, job.CompletedAt)
	}

	tech, loc, load, facilityID, versionAfter := readProjectionRepair(t, env.pool, containerID)
	if tech != "in_repair" || loc != locBefore || load != loadBefore || facilityID == nil || *facilityID != *facilityBefore {
		t.Fatalf("post-dispatch projection = tech %s loc %s load %s facility %v, want in_repair and unchanged location", tech, loc, load, facilityID)
	}
	if versionAfter != versionBefore+1 {
		t.Fatalf("version after dispatch = %d, want %d", versionAfter, versionBefore+1)
	}
	if got := countTableRows(t, env.pool, "container_events"); got != eventsBefore+1 {
		t.Fatalf("events after dispatch = %d, want %d", got, eventsBefore+1)
	}

	var eventType string
	var payloadRaw []byte
	if err := env.pool.QueryRow(ctx, `
		SELECT event_type, payload FROM container_events
		WHERE container_id = $1 AND event_type = 'REPAIR_DISPATCHED'
		ORDER BY id DESC LIMIT 1`, containerID).Scan(&eventType, &payloadRaw); err != nil {
		t.Fatalf("load REPAIR_DISPATCHED event: %v", err)
	}
	var dispatchedPayload domain.RepairDispatchedPayload
	if err := json.Unmarshal(payloadRaw, &dispatchedPayload); err != nil {
		t.Fatalf("decode REPAIR_DISPATCHED payload: %v", err)
	}
	if dispatchedPayload.RepairJobID != jobID || dispatchedPayload.ContractorFacilityID != contractorID {
		t.Fatalf("REPAIR_DISPATCHED payload = %+v, want job %d contractor %d", dispatchedPayload, jobID, contractorID)
	}

	// Exact replay returns the same job without another job/event/version change.
	replayedID, err := env.inspectionSt.DispatchRepair(ctx, containerID, contractorID, dispatchAt, env.terminalID, "repair-dispatch-op-1")
	if err != nil {
		t.Fatalf("exact replay DispatchRepair() error = %v", err)
	}
	if replayedID != jobID {
		t.Fatalf("replayed job id = %d, want %d", replayedID, jobID)
	}
	if got := countRepairJobs(t, env.pool, containerID); got != 1 {
		t.Fatalf("repair jobs after replay = %d, want 1", got)
	}
	if got := countTableRows(t, env.pool, "container_events"); got != eventsBefore+1 {
		t.Fatalf("events after replay = %d, want %d", got, eventsBefore+1)
	}
	_, _, _, _, versionReplay := readProjectionRepair(t, env.pool, containerID)
	if versionReplay != versionAfter {
		t.Fatalf("version after replay = %d, want %d", versionReplay, versionAfter)
	}

	// Same form identity with different data conflicts.
	if _, err := env.inspectionSt.DispatchRepair(ctx, containerID, contractorID, dispatchAt.Add(time.Hour), env.terminalID, "repair-dispatch-op-1"); !errors.Is(err, ErrRepairConflict) {
		t.Fatalf("changed replay DispatchRepair() error = %v, want ErrRepairConflict", err)
	}
	if got := countRepairJobs(t, env.pool, containerID); got != 1 {
		t.Fatalf("repair jobs after conflicting replay = %d, want 1", got)
	}

	// A second active job with a fresh token is rejected.
	if _, err := env.inspectionSt.DispatchRepair(ctx, containerID, contractorID, dispatchAt.Add(2*time.Hour), env.terminalID, "repair-dispatch-op-2"); !errors.Is(err, ErrRepairNotAllowed) {
		t.Fatalf("second active DispatchRepair() error = %v, want ErrRepairNotAllowed", err)
	}

	// Unknown container is not found.
	if _, err := env.inspectionSt.DispatchRepair(ctx, 999999, contractorID, dispatchAt, env.terminalID, "repair-dispatch-missing"); !errors.Is(err, containers.ErrNotFound) {
		t.Fatalf("DispatchRepair(unknown container) error = %v, want containers.ErrNotFound", err)
	}
	if _, err := env.inspectionSt.DispatchRepair(ctx, containerID, contractorID, dispatchAt, env.terminalID, ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("DispatchRepair(empty token) error = %v, want ErrInvalid", err)
	}

	// T5 conflict path: a late dispatch rolls back the repair job and commits
	// only a pending review; effective availability becomes needs_review.
	conflictContainerID, conflictReturnEventID := env.createReturnedContainer(t, "TESU0000001", 3, 10)
	createRepairSurvey(t, env, conflictContainerID, conflictReturnEventID, "damage")
	eventsBeforeConflict := countTableRows(t, env.pool, "container_events")
	lateAt := time.Now().UTC().Add(-48 * time.Hour)
	_, err = env.inspectionSt.DispatchRepair(ctx, conflictContainerID, contractorID, lateAt, env.terminalID, "repair-dispatch-late")
	if !errors.Is(err, containers.ErrConflict) {
		t.Fatalf("late DispatchRepair() error = %v, want containers.ErrConflict", err)
	}
	var conflictErr containers.ConflictError
	if !errors.As(err, &conflictErr) || conflictErr.ReviewID <= 0 || conflictErr.ReviewStatus != "pending" {
		t.Fatalf("late DispatchRepair() conflict = %+v, want pending review with positive ID", err)
	}
	if got := countRepairJobs(t, env.pool, conflictContainerID); got != 0 {
		t.Fatalf("repair jobs after late conflict = %d, want 0", got)
	}
	if got := countTableRows(t, env.pool, "container_events"); got != eventsBeforeConflict {
		t.Fatalf("events after late conflict = %d, want %d", got, eventsBeforeConflict)
	}
	techConflict, _, _, _, _ := readProjectionRepair(t, env.pool, conflictContainerID)
	if techConflict != "damaged" {
		t.Fatalf("projection after late conflict = %q, want damaged", techConflict)
	}
	var effectiveReason string
	if err := env.pool.QueryRow(ctx, `SELECT availability_reason FROM container_availability WHERE container_id = $1`, conflictContainerID).Scan(&effectiveReason); err != nil {
		t.Fatalf("read effective availability after conflict: %v", err)
	}
	if effectiveReason != "needs_review" {
		t.Fatalf("effective availability after conflict = %q, want needs_review", effectiveReason)
	}
}

func TestRepairCompletionValidationReplayAndShareConfirmation(t *testing.T) {
	env := openInspectionTestEnv(t)
	ctx := context.Background()
	contractorID := lookupRepairFacility(t, env.pool, "contractor-severny")
	accountantID := lookupRepairUserID(t, env.pool, "accountant")

	containerID, returnEventID := env.createReturnedContainer(t, "CSQU3054383", 3, 10)
	createRepairSurvey(t, env, containerID, returnEventID, "damage")
	dispatchAt := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second)
	jobID, err := env.inspectionSt.DispatchRepair(ctx, containerID, contractorID, dispatchAt, env.terminalID, "repair-dispatch-complete")
	if err != nil {
		t.Fatalf("DispatchRepair() error = %v", err)
	}
	_, locBefore, loadBefore, facilityBefore, _ := readProjectionRepair(t, env.pool, containerID)

	// Confirmation is not allowed before completion.
	if err := env.inspectionSt.ConfirmRepairShare(ctx, jobID, "ООО Компания", 480000, accountantID); !errors.Is(err, ErrRepairNotAllowed) {
		t.Fatalf("ConfirmRepairShare(active job) error = %v, want ErrRepairNotAllowed", err)
	}
	if err := env.inspectionSt.CompleteRepair(ctx, 999999, dispatchAt.Add(time.Hour), "ok", 100, "Плательщик", nil, env.terminalID, "op-unknown-job"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("CompleteRepair(unknown job) error = %v, want ErrNotFound", err)
	}
	if err := env.inspectionSt.ConfirmRepairShare(ctx, 999999, "Плательщик", 0, accountantID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ConfirmRepairShare(unknown job) error = %v, want ErrNotFound", err)
	}

	completedAt := dispatchAt.Add(3 * time.Hour)
	validShare := int64(480000)
	shareTooHigh := int64(600001)
	negativeShare := int64(-1)
	eventsBefore := countTableRows(t, env.pool, "container_events")

	invalidCases := []struct {
		name      string
		completed time.Time
		result    string
		cost      int64
		payer     string
		share     *int64
	}{
		{"chronology equal", dispatchAt, "ok", 600000, "ООО Компания", &validShare},
		{"chronology before", dispatchAt.Add(-time.Minute), "ok", 600000, "ООО Компания", &validShare},
		{"invalid result", completedAt, "broken", 600000, "ООО Компания", &validShare},
		{"negative cost", completedAt, "ok", -1, "ООО Компания", nil},
		{"empty payer", completedAt, "ok", 600000, "   ", &validShare},
		{"share above cost", completedAt, "ok", 600000, "ООО Компания", &shareTooHigh},
		{"negative share", completedAt, "ok", 600000, "ООО Компания", &negativeShare},
	}
	for i, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			err := env.inspectionSt.CompleteRepair(ctx, jobID, tc.completed, tc.result, tc.cost, tc.payer, tc.share, env.terminalID, fmt.Sprintf("op-invalid-complete-%d", i))
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("CompleteRepair(%s) error = %v, want ErrInvalid", tc.name, err)
			}
		})
	}
	if got := countTableRows(t, env.pool, "container_events"); got != eventsBefore {
		t.Fatalf("events after invalid completions = %d, want %d", got, eventsBefore)
	}
	job, err := env.inspectionSt.GetRepairJob(ctx, jobID)
	if err != nil {
		t.Fatalf("GetRepairJob(active) error = %v", err)
	}
	if job.CompletedAt != nil || job.CostMinor != nil || job.Payer != nil || job.CompanyShareMinor != nil {
		t.Fatalf("job changed after invalid completions: %+v", job)
	}

	// Valid completion with omitted (unknown) company share keeps it NULL pending.
	if err := env.inspectionSt.CompleteRepair(ctx, jobID, completedAt, "ok", 600000, "ООО Компания", nil, env.terminalID, "repair-complete-op-1"); err != nil {
		t.Fatalf("CompleteRepair() error = %v", err)
	}
	job, err = env.inspectionSt.GetRepairJob(ctx, jobID)
	if err != nil {
		t.Fatalf("GetRepairJob(completed) error = %v", err)
	}
	if job.CompletedAt == nil || !job.CompletedAt.Equal(completedAt) || job.CompletedBy == nil || *job.CompletedBy != env.terminalID {
		t.Fatalf("completed_at/by = %v/%v", job.CompletedAt, job.CompletedBy)
	}
	if job.CostMinor == nil || *job.CostMinor != 600000 || job.Payer == nil || *job.Payer != "ООО Компания" {
		t.Fatalf("cost/payer = %v/%v", job.CostMinor, job.Payer)
	}
	if job.CompanyShareMinor != nil || job.ShareConfirmedAt != nil || job.ShareConfirmedBy != nil {
		t.Fatalf("unknown share became confirmed: share=%v confirmed_by=%v at=%v", job.CompanyShareMinor, job.ShareConfirmedBy, job.ShareConfirmedAt)
	}
	tech, loc, load, facilityID, _ := readProjectionRepair(t, env.pool, containerID)
	if tech != "ok" || loc != locBefore || load != loadBefore || facilityID == nil || *facilityID != *facilityBefore {
		t.Fatalf("projection after completion = tech %s loc %s load %s facility %v", tech, loc, load, facilityID)
	}
	if got := countTableRows(t, env.pool, "container_events"); got != eventsBefore+1 {
		t.Fatalf("events after completion = %d, want %d", got, eventsBefore+1)
	}
	var completedPayloadRaw []byte
	if err := env.pool.QueryRow(ctx, `
		SELECT payload FROM container_events
		WHERE container_id = $1 AND event_type = 'REPAIR_COMPLETED'
		ORDER BY id DESC LIMIT 1`, containerID).Scan(&completedPayloadRaw); err != nil {
		t.Fatalf("load REPAIR_COMPLETED payload: %v", err)
	}
	var completedPayload domain.RepairCompletedPayload
	if err := json.Unmarshal(completedPayloadRaw, &completedPayload); err != nil {
		t.Fatalf("decode REPAIR_COMPLETED payload: %v", err)
	}
	if completedPayload.RepairJobID != jobID || completedPayload.ResultCondition != "ok" ||
		completedPayload.CostMinor != 600000 || completedPayload.Payer != "ООО Компания" ||
		completedPayload.CompanyShareMinor != nil {
		t.Fatalf("REPAIR_COMPLETED payload = %+v", completedPayload)
	}

	// Exact completion replay is idempotent; changed data conflicts; another
	// completion token cannot close the already completed job.
	eventsAfterComplete := countTableRows(t, env.pool, "container_events")
	if err := env.inspectionSt.CompleteRepair(ctx, jobID, completedAt, "ok", 600000, "ООО Компания", nil, env.terminalID, "repair-complete-op-1"); err != nil {
		t.Fatalf("exact completion replay error = %v", err)
	}
	if got := countTableRows(t, env.pool, "container_events"); got != eventsAfterComplete {
		t.Fatalf("events after completion replay = %d, want %d", got, eventsAfterComplete)
	}
	if err := env.inspectionSt.CompleteRepair(ctx, jobID, completedAt, "damaged", 600000, "ООО Компания", nil, env.terminalID, "repair-complete-op-1"); !errors.Is(err, ErrRepairConflict) {
		t.Fatalf("changed completion replay error = %v, want ErrRepairConflict", err)
	}
	if err := env.inspectionSt.CompleteRepair(ctx, jobID, completedAt, "ok", 600000, "ООО Компания", nil, env.terminalID, "repair-complete-op-2"); !errors.Is(err, ErrRepairNotAllowed) {
		t.Fatalf("second completion error = %v, want ErrRepairNotAllowed", err)
	}

	// Confirm share validation and idempotency; no duplicate event or row.
	if err := env.inspectionSt.ConfirmRepairShare(ctx, jobID, " ", 480000, accountantID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("ConfirmRepairShare(empty payer) error = %v, want ErrInvalid", err)
	}
	if err := env.inspectionSt.ConfirmRepairShare(ctx, jobID, "ООО Компания", 600001, accountantID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("ConfirmRepairShare(share > cost) error = %v, want ErrInvalid", err)
	}
	if err := env.inspectionSt.ConfirmRepairShare(ctx, jobID, "ООО Компания", -1, accountantID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("ConfirmRepairShare(negative share) error = %v, want ErrInvalid", err)
	}
	if err := env.inspectionSt.ConfirmRepairShare(ctx, jobID, "ООО Компания", 480000, accountantID); err != nil {
		t.Fatalf("ConfirmRepairShare(480000) error = %v", err)
	}
	job, err = env.inspectionSt.GetRepairJob(ctx, jobID)
	if err != nil {
		t.Fatalf("GetRepairJob(confirmed) error = %v", err)
	}
	if job.CompanyShareMinor == nil || *job.CompanyShareMinor != 480000 ||
		job.ShareConfirmedBy == nil || *job.ShareConfirmedBy != accountantID ||
		job.ShareConfirmedAt == nil {
		t.Fatalf("confirmed share fields = share %v by %v at %v", job.CompanyShareMinor, job.ShareConfirmedBy, job.ShareConfirmedAt)
	}
	confirmedAt := *job.ShareConfirmedAt
	if got := countTableRows(t, env.pool, "container_events"); got != eventsAfterComplete {
		t.Fatalf("events after confirm-share = %d, want %d (no duplicate event)", got, eventsAfterComplete)
	}
	if got := countRepairJobs(t, env.pool, containerID); got != 1 {
		t.Fatalf("repair rows after confirm-share = %d, want 1", got)
	}
	// Same values are idempotent, different values conflict and leave confirmed values unchanged.
	if err := env.inspectionSt.ConfirmRepairShare(ctx, jobID, "ООО Компания", 480000, accountantID); err != nil {
		t.Fatalf("idempotent ConfirmRepairShare() error = %v", err)
	}
	job, _ = env.inspectionSt.GetRepairJob(ctx, jobID)
	if job.ShareConfirmedAt == nil || !job.ShareConfirmedAt.Equal(confirmedAt) {
		t.Fatalf("idempotent confirm changed share_confirmed_at: %v, want %v", job.ShareConfirmedAt, confirmedAt)
	}
	if err := env.inspectionSt.ConfirmRepairShare(ctx, jobID, "ООО Компания", 480001, accountantID); !errors.Is(err, ErrRepairConflict) {
		t.Fatalf("changed ConfirmRepairShare(share) error = %v, want ErrRepairConflict", err)
	}
	if err := env.inspectionSt.ConfirmRepairShare(ctx, jobID, "Другой плательщик", 480000, accountantID); !errors.Is(err, ErrRepairConflict) {
		t.Fatalf("changed ConfirmRepairShare(payer) error = %v, want ErrRepairConflict", err)
	}
	job, _ = env.inspectionSt.GetRepairJob(ctx, jobID)
	if job.CompanyShareMinor == nil || *job.CompanyShareMinor != 480000 || job.Payer == nil || *job.Payer != "ООО Компания" {
		t.Fatalf("conflict changed confirmed values: share %v payer %v", job.CompanyShareMinor, job.Payer)
	}

	// A separate job with result damaged, proposed share and confirmed 0 share.
	zeroContainerID, zeroReturnEventID := env.createReturnedContainer(t, "CSQU3050080", 3, 10)
	createRepairSurvey(t, env, zeroContainerID, zeroReturnEventID, "damage")
	zeroDispatchAt := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Second)
	zeroJobID, err := env.inspectionSt.DispatchRepair(ctx, zeroContainerID, contractorID, zeroDispatchAt, env.terminalID, "repair-dispatch-zero")
	if err != nil {
		t.Fatalf("DispatchRepair(zero container) error = %v", err)
	}
	proposed := int64(12345)
	if err := env.inspectionSt.CompleteRepair(ctx, zeroJobID, zeroDispatchAt.Add(time.Hour), "damaged", 100000, "Клиент", &proposed, env.terminalID, "repair-complete-zero"); err != nil {
		t.Fatalf("CompleteRepair(proposed share) error = %v", err)
	}
	job, _ = env.inspectionSt.GetRepairJob(ctx, zeroJobID)
	if job.CompanyShareMinor == nil || *job.CompanyShareMinor != proposed || job.ShareConfirmedAt != nil {
		t.Fatalf("proposed share before confirmation = share %v confirmed_at %v", job.CompanyShareMinor, job.ShareConfirmedAt)
	}
	tech, _, _, _, _ = readProjectionRepair(t, env.pool, zeroContainerID)
	if tech != "damaged" {
		t.Fatalf("damaged completion tech_condition = %q, want damaged", tech)
	}
	if err := env.inspectionSt.ConfirmRepairShare(ctx, zeroJobID, "Клиент", 0, accountantID); err != nil {
		t.Fatalf("ConfirmRepairShare(0) error = %v", err)
	}
	job, _ = env.inspectionSt.GetRepairJob(ctx, zeroJobID)
	if job.CompanyShareMinor == nil || *job.CompanyShareMinor != 0 || job.ShareConfirmedAt == nil {
		t.Fatalf("confirmed zero share = share %v confirmed_at %v, want 0 confirmed", job.CompanyShareMinor, job.ShareConfirmedAt)
	}
}

func createDateOnlyDamagedFixtureContainer(t *testing.T, env *inspectionEnv, number string) int64 {
	t.Helper()
	ctx := context.Background()
	var containerID int64
	if err := env.pool.QueryRow(ctx, `
		INSERT INTO containers (container_number, size_type_code) VALUES ($1, '42G1') RETURNING id`, number).Scan(&containerID); err != nil {
		t.Fatalf("insert container %s: %v", number, err)
	}
	northID := lookupRepairFacility(t, env.pool, "terminal-severny")
	dispatcherID := lookupRepairUserID(t, env.pool, "dispatcher")
	loc := time.FixedZone("Europe/Kaliningrad", 2*60*60)
	nowLocal := time.Now().In(loc)
	fact := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, time.UTC)
	payload, err := json.Marshal(domain.InventoryConfirmedPayload{
		LocationMode:   "at_facility",
		FacilityID:     &northID,
		LastFacilityID: &northID,
		LoadStatus:     "empty",
		TripStatus:     "none",
		TechCondition:  "damaged",
	})
	if err != nil {
		t.Fatalf("marshal date-only inventory payload: %v", err)
	}
	err = env.gateway.WithCommand(ctx, containerID, containers.Actor{ID: dispatcherID, Role: "dispatcher"}, func(tx *containers.Tx, locked containers.Container) error {
		_, _, appendErr := env.containerSt.AppendEvent(ctx, tx, locked.ID, dispatcherID, "inventory", "date-only-"+number, "date-only-"+number, domain.Event{
			Type:     domain.EventInventoryConfirmed,
			Planned:  domain.Actual,
			FactDate: fact,
			DateOnly: true,
			Reason:   "Date-only damaged today",
			Payload:  payload,
		})
		return appendErr
	})
	if err != nil {
		t.Fatalf("append date-only damaged event: %v", err)
	}
	return containerID
}

func countPendingRepairReviews(t *testing.T, pool *pgxpool.Pool, containerID int64) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM event_reviews WHERE container_id = $1 AND status = 'pending'`, containerID).Scan(&n); err != nil {
		t.Fatalf("count pending repair reviews: %v", err)
	}
	return n
}

func TestRepairDispatchDateOnlyTodayCurrentTimeSkipsLateCheck(t *testing.T) {
	env := openInspectionTestEnv(t)
	ctx := context.Background()
	contractorID := lookupRepairFacility(t, env.pool, "contractor-severny")

	// Explicit historical/ambiguous dispatch still uses conservative late check
	// and becomes a pending review with no active job.
	explicitContainerID := createDateOnlyDamagedFixtureContainer(t, env, "CSQU3054383")
	loc := time.FixedZone("Europe/Kaliningrad", 2*60*60)
	nowLocal := time.Now().In(loc)
	ambiguousAt := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 12, 0, 0, 0, loc).UTC()
	if _, err := env.inspectionSt.DispatchRepair(ctx, explicitContainerID, contractorID, ambiguousAt, env.terminalID, "date-only-explicit-ambiguous"); !errors.Is(err, containers.ErrConflict) {
		t.Fatalf("explicit ambiguous date-only DispatchRepair() error = %v, want containers.ErrConflict", err)
	}
	if got := countRepairJobs(t, env.pool, explicitContainerID); got != 0 {
		t.Fatalf("repair jobs after explicit ambiguous dispatch = %d, want 0", got)
	}
	if got := countPendingRepairReviews(t, env.pool, explicitContainerID); got != 1 {
		t.Fatalf("pending reviews after explicit ambiguous dispatch = %d, want 1", got)
	}

	// Blank/server-current dispatch is a current command: it skips the
	// historical late check and succeeds the same day as date-only damaged.
	currentContainerID := createDateOnlyDamagedFixtureContainer(t, env, "CSQU3050080")
	eventsBefore := countTableRows(t, env.pool, "container_events")
	jobID, err := env.inspectionSt.DispatchRepair(ctx, currentContainerID, contractorID, time.Time{}, env.terminalID, "date-only-current-blank")
	if err != nil {
		t.Fatalf("current-time DispatchRepair() on date-only damaged today error = %v", err)
	}
	if jobID <= 0 {
		t.Fatalf("current-time DispatchRepair() job id = %d, want positive", jobID)
	}
	if got := countRepairJobs(t, env.pool, currentContainerID); got != 1 {
		t.Fatalf("repair jobs after current-time dispatch = %d, want 1", got)
	}
	if got := countPendingRepairReviews(t, env.pool, currentContainerID); got != 0 {
		t.Fatalf("pending reviews after current-time dispatch = %d, want 0", got)
	}
	if got := countTableRows(t, env.pool, "container_events"); got != eventsBefore+1 {
		t.Fatalf("events after current-time dispatch = %d, want %d", got, eventsBefore+1)
	}
	tech, _, _, _, _ := readProjectionRepair(t, env.pool, currentContainerID)
	if tech != "in_repair" {
		t.Fatalf("tech condition after current-time dispatch = %q, want in_repair", tech)
	}
}
