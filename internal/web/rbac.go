package web

import (
	"errors"
	"fmt"
	"strings"
)

// Roles are the four pre-created Kudabox roles. There is no role administration UI.
const (
	RoleDispatcher     = "dispatcher"
	RoleLeaseManager   = "lease_manager"
	RoleTerminalWorker = "terminal_worker"
	RoleAccountant     = "accountant"
)

// Roles lists all application roles.
var Roles = []string{RoleDispatcher, RoleLeaseManager, RoleTerminalWorker, RoleAccountant}

// Actions are the server-side command and read permissions from the
// command + record + field matrix (DONE_REVIEW R-09).
const (
	ActionReadCard          = "read_card"
	ActionReadTimeline      = "read_timeline"
	ActionReadSummary       = "read_summary"
	ActionReadLease         = "read_lease"
	ActionReadAccrual       = "read_accrual"
	ActionReadRepairExpense = "read_repair_expense"
	ActionViewPhoto         = "view_photo"

	ActionImportRegistry            = "import_registry"
	ActionOpeningInventory          = "opening_inventory"
	ActionRecordMovement            = "record_movement"
	ActionAssignTrip                = "assign_trip"
	ActionReleaseTrip               = "release_trip"
	ActionReviewOperationalConflict = "review_operational_conflict"
	ActionCorrectOperational        = "correct_operational"

	ActionIssueLease  = "issue_lease"
	ActionReturnLease = "return_lease"

	ActionCompleteSurvey = "complete_survey"
	ActionUploadPhoto    = "upload_photo"
	ActionDispatchRepair = "dispatch_repair"
	ActionCompleteRepair = "complete_repair"

	ActionConfirmRepairShare = "confirm_repair_share"
	ActionSendExchange       = "send_exchange"
	ActionRefreshExchange    = "refresh_exchange"
	ActionAdjustAccrual      = "adjust_accrual"
	ActionCorrectFinancial   = "correct_financial"

	ActionManageUsers = "manage_users"
)

// Field names used by FieldVisible to decide whether a value may be rendered.
const (
	FieldContainerNumber   = "container_number"
	FieldLocation          = "location"
	FieldLoadStatus        = "load_status"
	FieldTripStatus        = "trip_status"
	FieldTechCondition     = "tech_condition"
	FieldMoney             = "money"
	FieldBaseMinor         = "base_minor"
	FieldVatMinor          = "vat_minor"
	FieldTotalMinor        = "total_minor"
	FieldDailyRateMinor    = "daily_rate_minor"
	FieldCostMinor         = "cost_minor"
	FieldCompanyShareMinor = "company_share_minor"
	FieldRepairExpense     = "repair_expense"
	FieldRepairCost        = "repair_cost"
	FieldInvoiceNumber     = "invoice_number"
)

// ErrForbidden is returned when a role, action or record scope is not allowed.
var ErrForbidden = errors.New("forbidden")

// RecordScope describes the record addressed by a command or read. Zero IDs
// mean the request did not address that relation. When both ContainerID and
// ObjectContainerID are set, the referenced object must belong to the
// addressed container; direct object IDs from hidden fields or URLs are never
// trusted to cross that boundary.
type RecordScope struct {
	ContainerID       int64
	ObjectContainerID int64
	PhotoID           int64
	SurveyID          int64
}

func roleSet(roles ...string) map[string]struct{} {
	set := make(map[string]struct{}, len(roles))
	for _, role := range roles {
		set[role] = struct{}{}
	}
	return set
}

var actionRoles = map[string]map[string]struct{}{
	ActionReadCard:          roleSet(RoleDispatcher, RoleLeaseManager, RoleTerminalWorker, RoleAccountant),
	ActionReadTimeline:      roleSet(RoleDispatcher, RoleLeaseManager, RoleTerminalWorker, RoleAccountant),
	ActionReadSummary:       roleSet(RoleDispatcher, RoleLeaseManager, RoleTerminalWorker, RoleAccountant),
	ActionReadLease:         roleSet(RoleDispatcher, RoleLeaseManager, RoleTerminalWorker, RoleAccountant),
	ActionReadAccrual:       roleSet(RoleLeaseManager, RoleAccountant),
	ActionReadRepairExpense: roleSet(RoleLeaseManager, RoleAccountant),
	// Photo access is an explicit permission, not implied by reading the card.
	ActionViewPhoto: roleSet(RoleDispatcher, RoleTerminalWorker, RoleAccountant),

	ActionImportRegistry:            roleSet(RoleDispatcher),
	ActionOpeningInventory:          roleSet(RoleDispatcher),
	ActionRecordMovement:            roleSet(RoleDispatcher),
	ActionAssignTrip:                roleSet(RoleDispatcher),
	ActionReleaseTrip:               roleSet(RoleDispatcher),
	ActionReviewOperationalConflict: roleSet(RoleDispatcher),
	ActionCorrectOperational:        roleSet(RoleDispatcher),

	ActionIssueLease:  roleSet(RoleLeaseManager),
	ActionReturnLease: roleSet(RoleTerminalWorker),

	ActionCompleteSurvey: roleSet(RoleTerminalWorker),
	ActionUploadPhoto:    roleSet(RoleTerminalWorker),
	ActionDispatchRepair: roleSet(RoleTerminalWorker),
	ActionCompleteRepair: roleSet(RoleTerminalWorker),

	ActionConfirmRepairShare: roleSet(RoleAccountant),
	ActionSendExchange:       roleSet(RoleAccountant),
	ActionRefreshExchange:    roleSet(RoleAccountant),
	ActionAdjustAccrual:      roleSet(RoleAccountant),
	ActionCorrectFinancial:   roleSet(RoleAccountant),

	// No role may administer users or sessions; the UI does not exist.
	ActionManageUsers: roleSet(),
}

func isKnownRole(role string) bool {
	_, ok := actionRoles[ActionReadCard][role]
	return ok
}

// Can reports whether a role is permitted to perform an action at all,
// ignoring record scope. It is intended for rendering menus and buttons; the
// server still calls Authorize for every request.
func Can(role, action string) bool {
	if !isKnownRole(role) {
		return false
	}
	allowed, ok := actionRoles[action]
	if !ok {
		return false
	}
	_, ok = allowed[role]
	return ok
}

// Authorize enforces the command + record + field matrix. The caller must pass
// the record scope resolved from the database, not raw form or path values.
func Authorize(role, action string, rec RecordScope) error {
	if !isKnownRole(role) {
		return fmt.Errorf("%w: unknown role %q", ErrForbidden, role)
	}
	if rec.ContainerID < 0 || rec.ObjectContainerID < 0 || rec.PhotoID < 0 || rec.SurveyID < 0 {
		return fmt.Errorf("%w: invalid record scope", ErrForbidden)
	}
	if rec.ContainerID > 0 && rec.ObjectContainerID > 0 && rec.ContainerID != rec.ObjectContainerID {
		return fmt.Errorf("%w: object belongs to another container", ErrForbidden)
	}
	allowed, ok := actionRoles[action]
	if !ok {
		return fmt.Errorf("%w: unknown action %q", ErrForbidden, action)
	}
	if _, ok := allowed[role]; !ok {
		return fmt.Errorf("%w: role %s cannot %s", ErrForbidden, role, action)
	}
	return nil
}

// RoleCanViewMoney reports the field-level view_money permission.
func RoleCanViewMoney(role string) bool {
	return role == RoleLeaseManager || role == RoleAccountant
}

// FieldVisible applies the field-level policy. Financial sums and related
// finance fields are visible only to lease_manager and accountant (view_money);
// dispatcher and terminal_worker never receive them. Unknown roles see nothing.
func FieldVisible(role, field string) bool {
	if !isKnownRole(role) {
		return false
	}
	if isMoneyField(field) {
		return RoleCanViewMoney(role)
	}
	return true
}

func isMoneyField(field string) bool {
	normalized := strings.ToLower(strings.TrimSpace(field))
	if normalized == "" {
		return false
	}
	switch normalized {
	case "money", "amount", "base_minor", "vat_minor", "total_minor",
		"daily_rate_minor", "rate_minor", "cost_minor", "company_share_minor",
		"repair_expense", "repair_cost", "repair_expense_minor", "repair_cost_minor",
		"invoice_number", "first_invoice_number", "current_invoice_number",
		"price", "cost", "share":
		return true
	}
	for _, token := range []string{
		"money", "amount", "minor", "cost", "share", "vat",
		"daily_rate", "repair_expense", "invoice",
	} {
		if strings.Contains(normalized, token) {
			return true
		}
	}
	return false
}
