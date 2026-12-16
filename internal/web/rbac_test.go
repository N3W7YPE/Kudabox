package web

import (
	"errors"
	"testing"
)

func TestAuthorizeMatrixCommandRecordField(t *testing.T) {
	containerScope := RecordScope{ContainerID: 1, ObjectContainerID: 1}
	photoScope := RecordScope{ContainerID: 1, ObjectContainerID: 1, PhotoID: 7, SurveyID: 3}

	tests := []struct {
		name   string
		role   string
		action string
		scope  RecordScope
		allow  bool
	}{
		// Read card and timeline: all four roles.
		{name: "dispatcher reads card", role: RoleDispatcher, action: ActionReadCard, scope: containerScope, allow: true},
		{name: "lease manager reads card", role: RoleLeaseManager, action: ActionReadCard, scope: containerScope, allow: true},
		{name: "terminal reads card", role: RoleTerminalWorker, action: ActionReadCard, scope: containerScope, allow: true},
		{name: "accountant reads card", role: RoleAccountant, action: ActionReadCard, scope: containerScope, allow: true},
		{name: "dispatcher reads timeline", role: RoleDispatcher, action: ActionReadTimeline, scope: containerScope, allow: true},
		{name: "terminal reads timeline", role: RoleTerminalWorker, action: ActionReadTimeline, scope: containerScope, allow: true},

		// Registry, inventory, movements, trips, operational conflict review: dispatcher write only.
		{name: "dispatcher imports registry", role: RoleDispatcher, action: ActionImportRegistry, allow: true},
		{name: "accountant cannot import registry", role: RoleAccountant, action: ActionImportRegistry, allow: false},
		{name: "dispatcher confirms opening inventory", role: RoleDispatcher, action: ActionOpeningInventory, allow: true},
		{name: "terminal cannot confirm opening inventory", role: RoleTerminalWorker, action: ActionOpeningInventory, allow: false},
		{name: "dispatcher records movement", role: RoleDispatcher, action: ActionRecordMovement, allow: true},
		{name: "lease manager cannot record movement", role: RoleLeaseManager, action: ActionRecordMovement, allow: false},
		{name: "dispatcher assigns trip", role: RoleDispatcher, action: ActionAssignTrip, allow: true},
		{name: "accountant cannot assign trip", role: RoleAccountant, action: ActionAssignTrip, allow: false},
		{name: "dispatcher releases trip", role: RoleDispatcher, action: ActionReleaseTrip, allow: true},
		{name: "dispatcher reviews operational conflict", role: RoleDispatcher, action: ActionReviewOperationalConflict, allow: true},
		{name: "accountant cannot review operational conflict", role: RoleAccountant, action: ActionReviewOperationalConflict, allow: false},
		{name: "dispatcher corrects operational fact", role: RoleDispatcher, action: ActionCorrectOperational, allow: true},

		// Lease: lease_manager writes; terminal only returns.
		{name: "lease manager issues lease", role: RoleLeaseManager, action: ActionIssueLease, allow: true},
		{name: "dispatcher cannot issue lease", role: RoleDispatcher, action: ActionIssueLease, allow: false},
		{name: "accountant cannot issue lease", role: RoleAccountant, action: ActionIssueLease, allow: false},
		{name: "terminal returns lease", role: RoleTerminalWorker, action: ActionReturnLease, allow: true},
		{name: "lease manager cannot return lease", role: RoleLeaseManager, action: ActionReturnLease, allow: false},

		// Survey, photo, repair dispatch and operational completion: terminal_worker write.
		{name: "terminal completes survey", role: RoleTerminalWorker, action: ActionCompleteSurvey, allow: true},
		{name: "dispatcher cannot complete survey", role: RoleDispatcher, action: ActionCompleteSurvey, allow: false},
		{name: "terminal uploads photo", role: RoleTerminalWorker, action: ActionUploadPhoto, allow: true},
		{name: "accountant cannot upload photo", role: RoleAccountant, action: ActionUploadPhoto, allow: false},
		{name: "terminal dispatches repair", role: RoleTerminalWorker, action: ActionDispatchRepair, allow: true},
		{name: "lease manager cannot dispatch repair", role: RoleLeaseManager, action: ActionDispatchRepair, allow: false},
		{name: "terminal completes repair operationally", role: RoleTerminalWorker, action: ActionCompleteRepair, allow: true},
		{name: "accountant cannot complete repair operationally", role: RoleAccountant, action: ActionCompleteRepair, allow: false},

		// Photo view is explicit and record scoped.
		{name: "dispatcher views photo", role: RoleDispatcher, action: ActionViewPhoto, scope: photoScope, allow: true},
		{name: "terminal views photo", role: RoleTerminalWorker, action: ActionViewPhoto, scope: photoScope, allow: true},
		{name: "accountant views photo", role: RoleAccountant, action: ActionViewPhoto, scope: photoScope, allow: true},
		{name: "lease manager cannot view photo", role: RoleLeaseManager, action: ActionViewPhoto, scope: photoScope, allow: false},

		// Financial actions: accountant confirms share, 1C, accrual corrections.
		{name: "accountant confirms repair share", role: RoleAccountant, action: ActionConfirmRepairShare, allow: true},
		{name: "terminal cannot confirm repair share", role: RoleTerminalWorker, action: ActionConfirmRepairShare, allow: false},
		{name: "lease manager cannot confirm repair share", role: RoleLeaseManager, action: ActionConfirmRepairShare, allow: false},
		{name: "dispatcher cannot confirm repair share", role: RoleDispatcher, action: ActionConfirmRepairShare, allow: false},
		{name: "accountant sends 1c exchange", role: RoleAccountant, action: ActionSendExchange, allow: true},
		{name: "terminal cannot send 1c exchange", role: RoleTerminalWorker, action: ActionSendExchange, allow: false},
		{name: "accountant refreshes 1c exchange", role: RoleAccountant, action: ActionRefreshExchange, allow: true},
		{name: "lease manager cannot refresh 1c exchange", role: RoleLeaseManager, action: ActionRefreshExchange, allow: false},
		{name: "accountant adjusts accrual", role: RoleAccountant, action: ActionAdjustAccrual, allow: true},
		{name: "dispatcher cannot adjust accrual", role: RoleDispatcher, action: ActionAdjustAccrual, allow: false},
		{name: "accountant corrects financial fact", role: RoleAccountant, action: ActionCorrectFinancial, allow: true},
		{name: "dispatcher cannot correct financial fact", role: RoleDispatcher, action: ActionCorrectFinancial, allow: false},

		// Repair expense metric: lease_manager and accountant only.
		{name: "lease manager reads repair expense", role: RoleLeaseManager, action: ActionReadRepairExpense, allow: true},
		{name: "accountant reads repair expense", role: RoleAccountant, action: ActionReadRepairExpense, allow: true},
		{name: "dispatcher cannot read repair expense", role: RoleDispatcher, action: ActionReadRepairExpense, allow: false},
		{name: "terminal cannot read repair expense", role: RoleTerminalWorker, action: ActionReadRepairExpense, allow: false},

		// Accrual read: finance-authorized roles only.
		{name: "lease manager reads accrual", role: RoleLeaseManager, action: ActionReadAccrual, allow: true},
		{name: "accountant reads accrual", role: RoleAccountant, action: ActionReadAccrual, allow: true},
		{name: "dispatcher cannot read accrual", role: RoleDispatcher, action: ActionReadAccrual, allow: false},
		{name: "terminal cannot read accrual", role: RoleTerminalWorker, action: ActionReadAccrual, allow: false},

		// No role administration UI exists for any role.
		{name: "dispatcher cannot manage users", role: RoleDispatcher, action: ActionManageUsers, allow: false},
		{name: "lease manager cannot manage users", role: RoleLeaseManager, action: ActionManageUsers, allow: false},
		{name: "terminal cannot manage users", role: RoleTerminalWorker, action: ActionManageUsers, allow: false},
		{name: "accountant cannot manage users", role: RoleAccountant, action: ActionManageUsers, allow: false},

		// Record scope: cross-container object IDs are always denied.
		{name: "dispatcher denied cross container movement", role: RoleDispatcher, action: ActionRecordMovement, scope: RecordScope{ContainerID: 1, ObjectContainerID: 2}, allow: false},
		{name: "terminal denied cross container survey", role: RoleTerminalWorker, action: ActionCompleteSurvey, scope: RecordScope{ContainerID: 1, ObjectContainerID: 2}, allow: false},
		{name: "accountant denied cross container share", role: RoleAccountant, action: ActionConfirmRepairShare, scope: RecordScope{ContainerID: 1, ObjectContainerID: 2}, allow: false},

		// Unknown role or action is denied.
		{name: "unknown role denied", role: "admin", action: ActionReadCard, allow: false},
		{name: "unknown action denied", role: RoleDispatcher, action: "drop_database", allow: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Authorize(tt.role, tt.action, tt.scope)
			if tt.allow && err != nil {
				t.Fatalf("Authorize(%q, %q, %+v) error = %v, want nil", tt.role, tt.action, tt.scope, err)
			}
			if !tt.allow {
				if err == nil {
					t.Fatalf("Authorize(%q, %q, %+v) error = nil, want forbidden", tt.role, tt.action, tt.scope)
				}
				if !errors.Is(err, ErrForbidden) {
					t.Fatalf("Authorize(%q, %q, %+v) error = %v, want ErrForbidden", tt.role, tt.action, tt.scope, err)
				}
			}
		})
	}
}

func TestFieldVisibleMoneyHiding(t *testing.T) {
	moneyFields := []string{
		FieldMoney,
		FieldBaseMinor,
		FieldVatMinor,
		FieldTotalMinor,
		FieldDailyRateMinor,
		FieldCostMinor,
		FieldCompanyShareMinor,
		FieldRepairExpense,
		FieldRepairCost,
		FieldInvoiceNumber,
		"amount",
		"total_minor",
		"accrual.total_minor",
		"repair_cost_minor",
	}

	for _, field := range moneyFields {
		if FieldVisible(RoleDispatcher, field) {
			t.Errorf("FieldVisible(dispatcher, %q) = true, want false", field)
		}
		if FieldVisible(RoleTerminalWorker, field) {
			t.Errorf("FieldVisible(terminal_worker, %q) = true, want false", field)
		}
		if !FieldVisible(RoleLeaseManager, field) {
			t.Errorf("FieldVisible(lease_manager, %q) = false, want true", field)
		}
		if !FieldVisible(RoleAccountant, field) {
			t.Errorf("FieldVisible(accountant, %q) = false, want true", field)
		}
	}

	operationalFields := []string{
		FieldContainerNumber,
		FieldLocation,
		FieldLoadStatus,
		FieldTripStatus,
		FieldTechCondition,
		"timeline",
		"survey_verdict",
		"repair_contractor",
	}
	for _, field := range operationalFields {
		for _, role := range Roles {
			if !FieldVisible(role, field) {
				t.Errorf("FieldVisible(%q, %q) = false, want true", role, field)
			}
		}
	}

	if FieldVisible("admin", FieldTotalMinor) {
		t.Error("FieldVisible(unknown role, money) = true, want false")
	}
	if FieldVisible("admin", FieldContainerNumber) {
		t.Error("FieldVisible(unknown role, operational) = true, want false")
	}
	field := " " + FieldTotalMinor + " "
	if FieldVisible(RoleDispatcher, field) {
		t.Errorf("FieldVisible(dispatcher, %q) = true, want false for normalized field", field)
	}
}

func TestOperationTokenValidation(t *testing.T) {
	if err := ValidateOperationToken(OperationToken{Version: 3}, 3); err != nil {
		t.Fatalf("ValidateOperationToken(current) error = %v, want nil", err)
	}
	err := ValidateOperationToken(OperationToken{Version: 2}, 3)
	if err == nil {
		t.Fatal("ValidateOperationToken(stale) error = nil, want error")
	}
	if !errors.Is(err, ErrStaleOperation) {
		t.Fatalf("ValidateOperationToken(stale) error = %v, want ErrStaleOperation", err)
	}
}
