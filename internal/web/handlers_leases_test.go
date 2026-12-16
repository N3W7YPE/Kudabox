package web

import (
	"testing"
)

func TestLeaseRBACBoundaries(t *testing.T) {
	tests := []struct {
		name   string
		role   string
		action string
		wantOK bool
	}{
		{"lease_manager can issue lease", RoleLeaseManager, ActionIssueLease, true},
		{"terminal_worker cannot issue lease", RoleTerminalWorker, ActionIssueLease, false},
		{"dispatcher cannot issue lease", RoleDispatcher, ActionIssueLease, false},
		{"accountant cannot issue lease", RoleAccountant, ActionIssueLease, false},

		{"terminal_worker can return lease", RoleTerminalWorker, ActionReturnLease, true},
		{"lease_manager cannot return lease", RoleLeaseManager, ActionReturnLease, false},
		{"dispatcher cannot return lease", RoleDispatcher, ActionReturnLease, false},
		{"accountant cannot return lease", RoleAccountant, ActionReturnLease, false},

		{"lease_manager can read accruals", RoleLeaseManager, ActionReadAccrual, true},
		{"accountant can read accruals", RoleAccountant, ActionReadAccrual, true},
		{"terminal_worker cannot read accruals", RoleTerminalWorker, ActionReadAccrual, false},
		{"dispatcher cannot read accruals", RoleDispatcher, ActionReadAccrual, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := Authorize(tc.role, tc.action, RecordScope{})
			if tc.wantOK && err != nil {
				t.Fatalf("Authorize(%s, %s) unexpected error: %v", tc.role, tc.action, err)
			}
			if !tc.wantOK && err == nil {
				t.Fatalf("Authorize(%s, %s) = nil, want ErrForbidden", tc.role, tc.action)
			}
		})
	}
}

func TestFormatMinorRUB(t *testing.T) {
	if got := formatMinorRUB(732000); got != "7320,00 ₽" {
		t.Fatalf("formatMinorRUB(732000) = %q, want 7320,00 ₽", got)
	}
	if got := formatMinorRUB(108197); got != "1081,97 ₽" {
		t.Fatalf("formatMinorRUB(108197) = %q, want 1081,97 ₽", got)
	}
}
