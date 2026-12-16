package web

import "testing"

func TestExchangeRBACAccountantOnly(t *testing.T) {
	tests := []struct {
		role   string
		action string
		wantOK bool
	}{
		{RoleAccountant, ActionSendExchange, true},
		{RoleAccountant, ActionRefreshExchange, true},
		{RoleLeaseManager, ActionSendExchange, false},
		{RoleLeaseManager, ActionRefreshExchange, false},
		{RoleTerminalWorker, ActionSendExchange, false},
		{RoleTerminalWorker, ActionRefreshExchange, false},
		{RoleDispatcher, ActionSendExchange, false},
		{RoleDispatcher, ActionRefreshExchange, false},
	}

	for _, tc := range tests {
		err := Authorize(tc.role, tc.action, RecordScope{})
		if tc.wantOK && err != nil {
			t.Fatalf("Authorize(%s, %s) unexpected error: %v", tc.role, tc.action, err)
		}
		if !tc.wantOK && err == nil {
			t.Fatalf("Authorize(%s, %s) = nil, want ErrForbidden", tc.role, tc.action)
		}
	}
}
