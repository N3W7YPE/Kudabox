package web

import (
	"context"
	"net/http"
	"net/url"
	"testing"
)

const seedDemoPassword = "JLObx6p2Yw-2qmHKMphuRPVgyoi01rQN"

func TestDemoSeedUsersLogin(t *testing.T) {
	pool := startWebTestDBWithSeedPasswords(t)
	deps := Deps{DB: pool, PhotoDir: t.TempDir()}
	ts := startTestServer(t, withMiddleware(deps, routesMux(deps)))

	users := []struct {
		username string
		role     string
	}{
		{"dispatcher", "dispatcher"},
		{"lease_mgr", "lease_manager"},
		{"terminal", "terminal_worker"},
		{"accountant", "accountant"},
	}
	for _, u := range users {
		t.Run(u.username, func(t *testing.T) {
			client := newBrowser()
			loginClient(t, client, ts.URL, u.username, seedDemoPassword)
			var role string
			if err := pool.QueryRow(context.Background(), `SELECT u.role FROM sessions s JOIN users u ON u.id = s.user_id WHERE s.revoked_at IS NULL ORDER BY s.id DESC LIMIT 1`).Scan(&role); err != nil {
				t.Fatalf("read latest session role: %v", err)
			}
			if role != u.role {
				t.Fatalf("role = %q, want %q", role, u.role)
			}
		})
	}

	t.Run("wrong password", func(t *testing.T) {
		client := newBrowser()
		csrf := getLoginCSRF(t, client, ts.URL)
		var before int
		if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM sessions`).Scan(&before); err != nil {
			t.Fatalf("count sessions before: %v", err)
		}
		resp := postForm(t, client, ts.URL+"/login", url.Values{
			"username":   {"dispatcher"},
			"password":   {seedDemoPassword + "-wrong"},
			"csrf_token": {csrf},
		})
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", resp.StatusCode)
		}
		var after int
		if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM sessions`).Scan(&after); err != nil {
			t.Fatalf("count sessions after: %v", err)
		}
		if after != before {
			t.Fatalf("sessions after wrong password = %d, want %d", after, before)
		}
	})
}
