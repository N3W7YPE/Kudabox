package web

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"golang.org/x/crypto/bcrypt"

	"kudabox/internal/db"
)

const postgresAuthTestImage = "postgres:16-alpine"

const testDemoPassword = "test-demo-password-42"

var loginCSRFPattern = regexp.MustCompile(`name="csrf_token"[^>]*value="([^"]+)"`)

func startWebTestDBWithSeedPasswords(t *testing.T) *pgxpool.Pool {
	t.Helper()
	ctx := context.Background()

	container, err := tcpostgres.Run(ctx, postgresAuthTestImage,
		tcpostgres.WithDatabase("kudabox_test"),
		tcpostgres.WithUsername("kudabox"),
		tcpostgres.WithPassword("kudabox"),
		tcpostgres.BasicWaitStrategies(),
	)
	if err != nil {
		t.Fatalf("start postgres container: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := container.Terminate(cleanupCtx); err != nil {
			t.Logf("terminate postgres container: %v", err)
		}
	})

	dsn, err := container.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("postgres connection string: %v", err)
	}

	pool, err := db.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("Connect() error = %v", err)
	}
	t.Cleanup(pool.Close)

	if err := db.Migrate(pool); err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}
	return pool
}

func startWebTestDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := startWebTestDBWithSeedPasswords(t)
	setTestPasswords(t, pool)
	return pool
}

func setTestPasswords(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	hash, err := bcrypt.GenerateFromPassword([]byte(testDemoPassword), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("hash test password: %v", err)
	}
	ctx := context.Background()
	for _, username := range []string{"dispatcher", "lease_mgr", "terminal", "accountant"} {
		if _, err := pool.Exec(ctx, `UPDATE users SET password_hash = $1 WHERE username = $2`, string(hash), username); err != nil {
			t.Fatalf("set test password for %s: %v", username, err)
		}
	}
}

func newBrowser() *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{
		Jar: jar,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func startTestServer(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(handler)
	t.Cleanup(ts.Close)
	return ts
}

func getLoginCSRF(t *testing.T, client *http.Client, baseURL string) string {
	t.Helper()
	resp, err := client.Get(baseURL + "/login")
	if err != nil {
		t.Fatalf("GET /login: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read login body: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /login status = %d, want 200; body=%s", resp.StatusCode, body)
	}
	match := loginCSRFPattern.FindSubmatch(body)
	if len(match) != 2 || len(match[1]) == 0 {
		t.Fatalf("login form csrf token missing: %s", body)
	}
	return string(match[1])
}

func postForm(t *testing.T, client *http.Client, target string, values url.Values) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, target, strings.NewReader(values.Encode()))
	if err != nil {
		t.Fatalf("create POST %s: %v", target, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", target, err)
	}
	return resp
}

func postMultipart(t *testing.T, client *http.Client, target string, fields map[string]string, headers map[string]string) *http.Response {
	t.Helper()
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	for name, value := range fields {
		if err := writer.WriteField(name, value); err != nil {
			t.Fatalf("write multipart field %s: %v", name, err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close multipart writer: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, target, &buf)
	if err != nil {
		t.Fatalf("create multipart POST %s: %v", target, err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("multipart POST %s: %v", target, err)
	}
	return resp
}

func loginClient(t *testing.T, client *http.Client, baseURL, username, password string) {
	t.Helper()
	csrf := getLoginCSRF(t, client, baseURL)
	resp := postForm(t, client, baseURL+"/login", url.Values{
		"username":   {username},
		"password":   {password},
		"csrf_token": {csrf},
	})
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /login as %s status = %d, want 303; body=%s", username, resp.StatusCode, body)
	}
	if loc := resp.Header.Get("Location"); loc != "/" {
		t.Fatalf("POST /login Location = %q, want /", loc)
	}
}

func responseCookie(resp *http.Response, name string) *http.Cookie {
	for _, cookie := range resp.Cookies() {
		if cookie.Name == name {
			return cookie
		}
	}
	return nil
}

func latestSessionCSRF(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var csrf string
	if err := pool.QueryRow(context.Background(), `SELECT csrf_token FROM sessions ORDER BY id DESC LIMIT 1`).Scan(&csrf); err != nil {
		t.Fatalf("read latest session csrf: %v", err)
	}
	return csrf
}

func getWithClient(t *testing.T, client *http.Client, target string) (*http.Response, string) {
	t.Helper()
	resp, err := client.Get(target)
	if err != nil {
		t.Fatalf("GET %s: %v", target, err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, string(body)
}

func TestDummyPasswordHashIsDistinctFromSeedHashes(t *testing.T) {
	seedHashes := []string{
		"$2a$10$lEkZjL0al.OSNG3oZXAC2OzjT/0VwVy.ZSszX37/.ZmCipobcxRu6",
		"$2a$10$Qd3F7xck.59nUcRKH8BPjOUAM.W4pccENOFAd1EXTnazMNlTVmUQK",
		"$2a$10$KftpImycwumTRjqBfI5LAueiKpaHnmBfc5Wwy9ECkzeRYY/4ZhVJ2",
		"$2a$10$0R.43oNDOwQtVYPvOEsBvOvL2YIHdBtd1xSdjOSVrvuxAFy.D53pS",
	}
	for _, seed := range seedHashes {
		if string(dummyPasswordHash) == seed {
			t.Fatalf("dummyPasswordHash equals seed hash %q", seed)
		}
	}
	if _, err := bcrypt.Cost(dummyPasswordHash); err != nil {
		t.Fatalf("dummyPasswordHash is not a valid bcrypt hash: %v", err)
	}
}

func TestLoginSuccessCookieAttributesAndSecurityHeaders(t *testing.T) {
	pool := startWebTestDB(t)
	deps := Deps{DB: pool, PhotoDir: t.TempDir()}
	ts := startTestServer(t, withMiddleware(deps, routesMux(deps)))
	client := newBrowser()

	resp, err := client.Get(ts.URL + "/login")
	if err != nil {
		t.Fatalf("GET /login: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /login status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("Content-Type = %q, want text/html", ct)
	}
	if !strings.Contains(string(body), "Вход") {
		t.Fatalf("login page is not Russian: %s", body)
	}
	for header, want := range map[string]string{
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "DENY",
	} {
		if got := resp.Header.Get(header); got != want {
			t.Errorf("header %s = %q, want %q", header, got, want)
		}
	}
	if resp.Header.Get("Content-Security-Policy") == "" {
		t.Error("Content-Security-Policy header is empty")
	}
	if got := resp.Header.Get("Cache-Control"); !strings.Contains(got, "no-store") {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	csrfCookie := responseCookie(resp, CSRFCookieName)
	if csrfCookie == nil {
		t.Fatal("csrf cookie missing")
	}
	if !csrfCookie.HttpOnly || csrfCookie.SameSite != http.SameSiteLaxMode || csrfCookie.Path != "/" {
		t.Fatalf("csrf cookie attributes = %+v, want HttpOnly, SameSite=Lax, Path=/", csrfCookie)
	}
	if csrfCookie.Secure {
		t.Fatal("csrf cookie Secure = true over plain HTTP, want false")
	}

	csrf := getLoginCSRF(t, client, ts.URL)
	loginResp := postForm(t, client, ts.URL+"/login", url.Values{
		"username":   {"dispatcher"},
		"password":   {testDemoPassword},
		"csrf_token": {csrf},
	})
	loginResp.Body.Close()
	if loginResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST /login status = %d, want 303", loginResp.StatusCode)
	}
	sessionCookie := responseCookie(loginResp, SessionCookieName)
	if sessionCookie == nil {
		t.Fatal("session cookie missing")
	}
	if sessionCookie.Value == "" || !sessionCookie.HttpOnly || sessionCookie.SameSite != http.SameSiteLaxMode || sessionCookie.Path != "/" {
		t.Fatalf("session cookie attributes = %+v", sessionCookie)
	}
	if sessionCookie.Secure {
		t.Fatal("session cookie Secure = true over plain HTTP, want false")
	}

	ctx := context.Background()
	var tokenHash, storedCSRF string
	var expiresAfterCreated, lastSeenSet bool
	if err := pool.QueryRow(ctx, `
		SELECT s.token_hash, s.csrf_token, s.expires_at > s.created_at, s.last_seen_at IS NOT NULL
		FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE u.username = 'dispatcher' ORDER BY s.id DESC LIMIT 1`).
		Scan(&tokenHash, &storedCSRF, &expiresAfterCreated, &lastSeenSet); err != nil {
		t.Fatalf("read session row: %v", err)
	}
	if tokenHash == sessionCookie.Value {
		t.Fatal("session token stored in plaintext")
	}
	wantHash := hashSessionToken(sessionCookie.Value)
	if tokenHash != wantHash {
		t.Fatalf("token_hash = %q, want sha256 hex %q", tokenHash, wantHash)
	}
	if storedCSRF == "" || !expiresAfterCreated || !lastSeenSet {
		t.Fatalf("session fields csrf=%q expiresAfterCreated=%v lastSeen=%v", storedCSRF, expiresAfterCreated, lastSeenSet)
	}

	// A valid session can reach a protected route; missing photo returns 404 rather than 403.
	photoResp, _ := getWithClient(t, client, ts.URL+"/photos/999999")
	if photoResp.StatusCode != http.StatusNotFound {
		t.Fatalf("authenticated GET missing photo status = %d, want 404", photoResp.StatusCode)
	}
}

func TestLoginSecureCookiesOverTLS(t *testing.T) {
	pool := startWebTestDB(t)
	deps := Deps{DB: pool, PhotoDir: t.TempDir()}
	handler := withMiddleware(deps, routesMux(deps))

	getReq := httptest.NewRequest(http.MethodGet, "/login", nil)
	getReq.TLS = &tls.ConnectionState{}
	getRec := httptest.NewRecorder()
	handler.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET /login status = %d, want 200", getRec.Code)
	}
	csrfCookie := responseCookie(getRec.Result(), CSRFCookieName)
	if csrfCookie == nil || !csrfCookie.Secure {
		t.Fatalf("csrf cookie over TLS = %+v, want Secure", csrfCookie)
	}
	match := loginCSRFPattern.FindSubmatch(getRec.Body.Bytes())
	if len(match) != 2 {
		t.Fatal("csrf token missing from TLS login page")
	}

	form := url.Values{
		"username":   {"dispatcher"},
		"password":   {testDemoPassword},
		"csrf_token": {string(match[1])},
	}
	postReq := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(form.Encode()))
	postReq.TLS = &tls.ConnectionState{}
	postReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	postReq.AddCookie(csrfCookie)
	postRec := httptest.NewRecorder()
	handler.ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusSeeOther {
		t.Fatalf("POST /login over TLS status = %d, want 303; body=%s", postRec.Code, postRec.Body.String())
	}
	sessionCookie := responseCookie(postRec.Result(), SessionCookieName)
	if sessionCookie == nil || !sessionCookie.Secure {
		t.Fatalf("session cookie over TLS = %+v, want Secure", sessionCookie)
	}
}

func TestLoginRejectsBadCredentialsAndMissingCSRFToken(t *testing.T) {
	pool := startWebTestDB(t)
	deps := Deps{DB: pool, PhotoDir: t.TempDir()}
	ts := startTestServer(t, withMiddleware(deps, routesMux(deps)))

	countSessions := func() int {
		var n int
		if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM sessions`).Scan(&n); err != nil {
			t.Fatalf("count sessions: %v", err)
		}
		return n
	}

	t.Run("wrong password", func(t *testing.T) {
		client := newBrowser()
		csrf := getLoginCSRF(t, client, ts.URL)
		resp := postForm(t, client, ts.URL+"/login", url.Values{
			"username":   {"dispatcher"},
			"password":   {"wrong-password"},
			"csrf_token": {csrf},
		})
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", resp.StatusCode)
		}
		if !strings.Contains(string(body), "Неверный") {
			t.Fatalf("error message missing: %s", body)
		}
		if got := countSessions(); got != 0 {
			t.Fatalf("sessions after failed login = %d, want 0", got)
		}
	})

	t.Run("unknown username", func(t *testing.T) {
		client := newBrowser()
		csrf := getLoginCSRF(t, client, ts.URL)
		resp := postForm(t, client, ts.URL+"/login", url.Values{
			"username":   {"nobody"},
			"password":   {testDemoPassword},
			"csrf_token": {csrf},
		})
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", resp.StatusCode)
		}
		if got := countSessions(); got != 0 {
			t.Fatalf("sessions after unknown login = %d, want 0", got)
		}
	})

	t.Run("inactive user", func(t *testing.T) {
		if _, err := pool.Exec(context.Background(), `UPDATE users SET is_active = FALSE WHERE username = 'accountant'`); err != nil {
			t.Fatalf("deactivate accountant: %v", err)
		}
		t.Cleanup(func() {
			_, _ = pool.Exec(context.Background(), `UPDATE users SET is_active = TRUE WHERE username = 'accountant'`)
		})
		client := newBrowser()
		csrf := getLoginCSRF(t, client, ts.URL)
		resp := postForm(t, client, ts.URL+"/login", url.Values{
			"username":   {"accountant"},
			"password":   {testDemoPassword},
			"csrf_token": {csrf},
		})
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("status = %d, want 401", resp.StatusCode)
		}
	})

	t.Run("missing csrf field", func(t *testing.T) {
		client := newBrowser()
		// Load the csrf cookie first so the failure is specifically the missing form token.
		_ = getLoginCSRF(t, client, ts.URL)
		resp := postForm(t, client, ts.URL+"/login", url.Values{
			"username": {"dispatcher"},
			"password": {testDemoPassword},
		})
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", resp.StatusCode)
		}
		if got := countSessions(); got != 0 {
			t.Fatalf("sessions after missing csrf = %d, want 0", got)
		}
	})

	t.Run("wrong csrf field", func(t *testing.T) {
		client := newBrowser()
		_ = getLoginCSRF(t, client, ts.URL)
		resp := postForm(t, client, ts.URL+"/login", url.Values{
			"username":   {"dispatcher"},
			"password":   {testDemoPassword},
			"csrf_token": {"not-the-cookie-token"},
		})
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", resp.StatusCode)
		}
	})

	t.Run("missing csrf cookie", func(t *testing.T) {
		client := newBrowser()
		resp := postForm(t, client, ts.URL+"/login", url.Values{
			"username":   {"dispatcher"},
			"password":   {testDemoPassword},
			"csrf_token": {"some-token"},
		})
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", resp.StatusCode)
		}
		if got := countSessions(); got != 0 {
			t.Fatalf("sessions after missing csrf cookie = %d, want 0", got)
		}
	})

	t.Run("oversized login body", func(t *testing.T) {
		client := newBrowser()
		csrf := getLoginCSRF(t, client, ts.URL)
		resp := postForm(t, client, ts.URL+"/login", url.Values{
			"username":   {"dispatcher"},
			"password":   {testDemoPassword},
			"csrf_token": {csrf},
			"extra":      {strings.Repeat("a", maxLoginBodyBytes+1024)},
		})
		resp.Body.Close()
		if resp.StatusCode != http.StatusRequestEntityTooLarge && resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("oversized login status = %d, want 413 or 400", resp.StatusCode)
		}
		if got := countSessions(); got != 0 {
			t.Fatalf("sessions after oversized login = %d, want 0", got)
		}
	})
}

func TestRequireRoleAndRoleChangeReevaluated(t *testing.T) {
	pool := startWebTestDB(t)
	deps := Deps{DB: pool, PhotoDir: t.TempDir()}
	mux := routesMux(deps)
	mux.Handle("GET /protected/import", RequireRole(ActionImportRegistry)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})))
	ts := startTestServer(t, withMiddleware(deps, mux))

	dispatcher := newBrowser()
	loginClient(t, dispatcher, ts.URL, "dispatcher", testDemoPassword)
	resp, _ := getWithClient(t, dispatcher, ts.URL+"/protected/import")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dispatcher GET protected status = %d, want 200", resp.StatusCode)
	}

	accountant := newBrowser()
	loginClient(t, accountant, ts.URL, "accountant", testDemoPassword)
	resp, _ = getWithClient(t, accountant, ts.URL+"/protected/import")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("accountant GET protected status = %d, want 403", resp.StatusCode)
	}

	anonymous := newBrowser()
	resp, _ = getWithClient(t, anonymous, ts.URL+"/protected/import")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous GET protected status = %d, want 401", resp.StatusCode)
	}

	// The role is read from the DB on every request, so an existing session is re-evaluated.
	if _, err := pool.Exec(context.Background(), `UPDATE users SET role = 'accountant' WHERE username = 'dispatcher'`); err != nil {
		t.Fatalf("change dispatcher role: %v", err)
	}
	resp, _ = getWithClient(t, dispatcher, ts.URL+"/protected/import")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("dispatcher after role change status = %d, want 403", resp.StatusCode)
	}
	if _, err := pool.Exec(context.Background(), `UPDATE users SET role = 'dispatcher' WHERE username = 'dispatcher'`); err != nil {
		t.Fatalf("restore dispatcher role: %v", err)
	}
	resp, _ = getWithClient(t, dispatcher, ts.URL+"/protected/import")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dispatcher after role restore status = %d, want 200", resp.StatusCode)
	}

	if _, err := pool.Exec(context.Background(), `UPDATE users SET role = 'dispatcher' WHERE username = 'accountant'`); err != nil {
		t.Fatalf("grant accountant dispatcher role: %v", err)
	}
	resp, _ = getWithClient(t, accountant, ts.URL+"/protected/import")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("accountant after role grant status = %d, want 200", resp.StatusCode)
	}
}

func TestCSRFRequiredAndStaleOperationTokenConflict(t *testing.T) {
	pool := startWebTestDB(t)
	deps := Deps{DB: pool, PhotoDir: t.TempDir()}
	mux := routesMux(deps)
	writeCalled := false
	mux.Handle("POST /protected/write", RequireRole(ActionRecordMovement)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeCalled = true
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})))
	multipartCalled := false
	mux.Handle("POST /protected/multipart", RequireRole(ActionRecordMovement)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		multipartCalled = true
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})))
	mux.Handle("POST /protected/op",
		RequireRole(ActionRecordMovement)(
			RequireOperationToken(func(*http.Request) (int64, error) { return 5, nil })(
				http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte("ok"))
				}))))
	ts := startTestServer(t, withMiddleware(deps, mux))

	client := newBrowser()
	loginClient(t, client, ts.URL, "dispatcher", testDemoPassword)
	csrf := latestSessionCSRF(t, pool)

	t.Run("missing csrf on mutating form", func(t *testing.T) {
		writeCalled = false
		resp := postForm(t, client, ts.URL+"/protected/write", url.Values{"field": {"value"}})
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", resp.StatusCode)
		}
		if writeCalled {
			t.Fatal("handler was called without CSRF token")
		}
	})

	t.Run("wrong csrf on mutating form", func(t *testing.T) {
		writeCalled = false
		resp := postForm(t, client, ts.URL+"/protected/write", url.Values{
			"field":      {"value"},
			"csrf_token": {"wrong"},
		})
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", resp.StatusCode)
		}
		if writeCalled {
			t.Fatal("handler was called with wrong CSRF token")
		}
	})

	t.Run("valid csrf on mutating form", func(t *testing.T) {
		writeCalled = false
		resp := postForm(t, client, ts.URL+"/protected/write", url.Values{
			"field":      {"value"},
			"csrf_token": {csrf},
		})
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200", resp.StatusCode)
		}
		if !writeCalled {
			t.Fatal("handler was not called with valid CSRF token")
		}
	})

	t.Run("oversized mutating form rejected before handler", func(t *testing.T) {
		writeCalled = false
		resp := postForm(t, client, ts.URL+"/protected/write", url.Values{
			"field":      {strings.Repeat("a", int(DefaultMutatingBodyLimit)+1024)},
			"csrf_token": {csrf},
		})
		resp.Body.Close()
		if resp.StatusCode != http.StatusRequestEntityTooLarge && resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("oversized form status = %d, want 413 or 400", resp.StatusCode)
		}
		if writeCalled {
			t.Fatal("handler was called for oversized body")
		}
	})

	t.Run("multipart without csrf header rejected before handler", func(t *testing.T) {
		multipartCalled = false
		resp := postMultipart(t, client, ts.URL+"/protected/multipart", map[string]string{
			"csrf_token": csrf,
			"field":      "value",
		}, nil)
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("multipart without header status = %d, want 403", resp.StatusCode)
		}
		if multipartCalled {
			t.Fatal("multipart handler was called without X-CSRF-Token header")
		}
	})

	t.Run("multipart with wrong csrf header rejected before handler", func(t *testing.T) {
		multipartCalled = false
		resp := postMultipart(t, client, ts.URL+"/protected/multipart", map[string]string{
			"csrf_token": csrf,
			"field":      "value",
		}, map[string]string{CSRFHeaderName: "wrong"})
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("multipart wrong header status = %d, want 403", resp.StatusCode)
		}
		if multipartCalled {
			t.Fatal("multipart handler was called with wrong X-CSRF-Token header")
		}
	})

	t.Run("multipart with valid csrf header allowed", func(t *testing.T) {
		multipartCalled = false
		resp := postMultipart(t, client, ts.URL+"/protected/multipart", map[string]string{
			"field": "value",
		}, map[string]string{CSRFHeaderName: csrf})
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("multipart valid header status = %d, want 200", resp.StatusCode)
		}
		if !multipartCalled {
			t.Fatal("multipart handler was not called with valid X-CSRF-Token header")
		}
	})

	t.Run("multipart without session rejected", func(t *testing.T) {
		anonymous := newBrowser()
		multipartCalled = false
		resp := postMultipart(t, anonymous, ts.URL+"/protected/multipart", map[string]string{"field": "value"}, map[string]string{CSRFHeaderName: csrf})
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("anonymous multipart status = %d, want 403", resp.StatusCode)
		}
		if multipartCalled {
			t.Fatal("multipart handler was called without session")
		}
	})

	t.Run("stale operation token conflicts", func(t *testing.T) {
		resp := postForm(t, client, ts.URL+"/protected/op", url.Values{
			"csrf_token":        {csrf},
			"operation_version": {"4"},
		})
		resp.Body.Close()
		if resp.StatusCode != http.StatusConflict {
			t.Fatalf("stale token status = %d, want 409", resp.StatusCode)
		}
	})

	t.Run("current operation token accepted", func(t *testing.T) {
		resp := postForm(t, client, ts.URL+"/protected/op", url.Values{
			"csrf_token":        {csrf},
			"operation_version": {"5"},
		})
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("current token status = %d, want 200", resp.StatusCode)
		}
	})

	t.Run("current operation token in header accepted", func(t *testing.T) {
		form := url.Values{"csrf_token": {csrf}}
		req, err := http.NewRequest(http.MethodPost, ts.URL+"/protected/op", strings.NewReader(form.Encode()))
		if err != nil {
			t.Fatalf("create request: %v", err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set(OperationVersionHeader, "5")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("POST operation with header: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("header token status = %d, want 200", resp.StatusCode)
		}
	})
}

func TestSessionExpiryRevocationLogoutAndLastSeen(t *testing.T) {
	pool := startWebTestDB(t)
	deps := Deps{DB: pool, PhotoDir: t.TempDir()}
	mux := routesMux(deps)
	mux.Handle("GET /protected/card", RequireRole(ActionReadCard)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})))
	ts := startTestServer(t, withMiddleware(deps, mux))

	t.Run("last_seen updated", func(t *testing.T) {
		client := newBrowser()
		loginClient(t, client, ts.URL, "dispatcher", testDemoPassword)
		if _, err := pool.Exec(context.Background(), `UPDATE sessions SET last_seen_at = NULL`); err != nil {
			t.Fatalf("clear last_seen: %v", err)
		}
		resp, _ := getWithClient(t, client, ts.URL+"/protected/card")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200", resp.StatusCode)
		}
		var seen bool
		if err := pool.QueryRow(context.Background(), `SELECT last_seen_at IS NOT NULL FROM sessions ORDER BY id DESC LIMIT 1`).Scan(&seen); err != nil {
			t.Fatalf("read last_seen: %v", err)
		}
		if !seen {
			t.Fatal("last_seen_at was not updated on authenticated request")
		}
	})

	t.Run("expired session rejected", func(t *testing.T) {
		if _, err := pool.Exec(context.Background(), `DELETE FROM sessions`); err != nil {
			t.Fatalf("delete sessions: %v", err)
		}
		client := newBrowser()
		loginClient(t, client, ts.URL, "dispatcher", testDemoPassword)
		if _, err := pool.Exec(context.Background(), `UPDATE sessions SET created_at = now() - interval '2 hours', expires_at = now() - interval '1 minute'`); err != nil {
			t.Fatalf("expire session: %v", err)
		}
		resp, _ := getWithClient(t, client, ts.URL+"/protected/card")
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("expired session status = %d, want 401", resp.StatusCode)
		}
	})

	t.Run("revoked session rejected", func(t *testing.T) {
		if _, err := pool.Exec(context.Background(), `DELETE FROM sessions`); err != nil {
			t.Fatalf("delete sessions: %v", err)
		}
		client := newBrowser()
		loginClient(t, client, ts.URL, "dispatcher", testDemoPassword)
		if _, err := pool.Exec(context.Background(), `UPDATE sessions SET revoked_at = now()`); err != nil {
			t.Fatalf("revoke session: %v", err)
		}
		resp, _ := getWithClient(t, client, ts.URL+"/protected/card")
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("revoked session status = %d, want 401", resp.StatusCode)
		}
	})

	t.Run("logout requires csrf and revokes session", func(t *testing.T) {
		if _, err := pool.Exec(context.Background(), `DELETE FROM sessions`); err != nil {
			t.Fatalf("delete sessions: %v", err)
		}
		client := newBrowser()
		loginClient(t, client, ts.URL, "dispatcher", testDemoPassword)
		resp, _ := getWithClient(t, client, ts.URL+"/protected/card")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("before logout status = %d, want 200", resp.StatusCode)
		}
		csrf := latestSessionCSRF(t, pool)

		noCSRF := postForm(t, client, ts.URL+"/logout", url.Values{})
		noCSRF.Body.Close()
		if noCSRF.StatusCode != http.StatusForbidden {
			t.Fatalf("logout without csrf status = %d, want 403", noCSRF.StatusCode)
		}
		resp, _ = getWithClient(t, client, ts.URL+"/protected/card")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("after failed logout status = %d, want 200", resp.StatusCode)
		}

		logoutResp := postForm(t, client, ts.URL+"/logout", url.Values{"csrf_token": {csrf}})
		logoutResp.Body.Close()
		if logoutResp.StatusCode != http.StatusSeeOther {
			t.Fatalf("logout status = %d, want 303", logoutResp.StatusCode)
		}
		if loc := logoutResp.Header.Get("Location"); loc != "/login" {
			t.Fatalf("logout Location = %q, want /login", loc)
		}
		cleared := responseCookie(logoutResp, SessionCookieName)
		if cleared == nil || cleared.MaxAge >= 0 && cleared.Value != "" {
			t.Fatalf("session cookie not cleared: %+v", cleared)
		}
		resp, _ = getWithClient(t, client, ts.URL+"/protected/card")
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("after logout status = %d, want 401", resp.StatusCode)
		}
		var revoked bool
		if err := pool.QueryRow(context.Background(), `SELECT revoked_at IS NOT NULL FROM sessions ORDER BY id DESC LIMIT 1`).Scan(&revoked); err != nil {
			t.Fatalf("read revoked_at: %v", err)
		}
		if !revoked {
			t.Fatal("logout did not set revoked_at")
		}
	})
}

func TestPhotoRequiresAuthViewPhotoAndObjectScope(t *testing.T) {
	pool := startWebTestDB(t)
	photoDir := t.TempDir()
	photoBytes := []byte("synthetic-jpeg-bytes-for-t6")
	storedPath := filepath.Join("survey-1", "photo.jpg")
	fullPath := filepath.Join(photoDir, storedPath)
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o700); err != nil {
		t.Fatalf("create photo dir: %v", err)
	}
	if err := os.WriteFile(fullPath, photoBytes, 0o600); err != nil {
		t.Fatalf("write photo file: %v", err)
	}

	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)

	var containerID, authorID, eventID, surveyID, photoID int64
	if err := tx.QueryRow(ctx, `INSERT INTO containers (container_number, size_type_code) VALUES ('CSQU3054383', '42G1') RETURNING id`).Scan(&containerID); err != nil {
		t.Fatalf("insert container: %v", err)
	}
	if err := tx.QueryRow(ctx, `SELECT id FROM users WHERE username = 'dispatcher'`).Scan(&authorID); err != nil {
		t.Fatalf("select author: %v", err)
	}
	if err := tx.QueryRow(ctx, `
		INSERT INTO container_events (container_id, append_seq, event_type, planned_or_actual, fact_date, author_id, source, external_id, payload_hash)
		VALUES ($1, 1, 'LEASE_RETURNED', 'actual', now(), $2, 'form', 'return-t6-1', repeat('a', 64))
		RETURNING id`, containerID, authorID).Scan(&eventID); err != nil {
		t.Fatalf("insert event: %v", err)
	}
	if err := tx.QueryRow(ctx, `
		INSERT INTO surveys (container_id, return_event_id, verdict, author_id)
		VALUES ($1, $2, 'wear', $3) RETURNING id`, containerID, eventID, authorID).Scan(&surveyID); err != nil {
		t.Fatalf("insert survey: %v", err)
	}
	if err := tx.QueryRow(ctx, `
		INSERT INTO photos (survey_id, stored_path, mime, size_bytes, operation_id, payload_hash)
		VALUES ($1, $2, 'image/jpeg', $3, 'op-t6-photo-1', repeat('b', 64))
		RETURNING id`, surveyID, storedPath, len(photoBytes)).Scan(&photoID); err != nil {
		t.Fatalf("insert photo: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit photo fixture: %v", err)
	}

	deps := Deps{DB: pool, PhotoDir: photoDir}
	ts := startTestServer(t, withMiddleware(deps, routesMux(deps)))

	t.Run("anonymous direct photo URL denied", func(t *testing.T) {
		client := newBrowser()
		resp, _ := getWithClient(t, client, fmt.Sprintf("%s/photos/%d", ts.URL, photoID))
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("anonymous photo status = %d, want 403", resp.StatusCode)
		}
	})

	t.Run("terminal views photo with safe headers", func(t *testing.T) {
		client := newBrowser()
		loginClient(t, client, ts.URL, "terminal", testDemoPassword)
		resp, body := getWithClient(t, client, fmt.Sprintf("%s/photos/%d", ts.URL, photoID))
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("terminal photo status = %d, want 200; body=%s", resp.StatusCode, body)
		}
		if body != string(photoBytes) {
			t.Fatalf("photo body = %q, want %q", body, photoBytes)
		}
		if got := resp.Header.Get("Content-Type"); got != "image/jpeg" {
			t.Errorf("Content-Type = %q, want image/jpeg", got)
		}
		if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
		}
		if got := resp.Header.Get("Content-Disposition"); !strings.Contains(got, "inline") {
			t.Errorf("Content-Disposition = %q, want inline", got)
		}
		if got := resp.Header.Get("Cache-Control"); !strings.Contains(got, "no-store") {
			t.Errorf("Cache-Control = %q, want no-store", got)
		}
	})

	t.Run("lease manager role lacks view_photo", func(t *testing.T) {
		client := newBrowser()
		loginClient(t, client, ts.URL, "lease_mgr", testDemoPassword)
		resp, _ := getWithClient(t, client, fmt.Sprintf("%s/photos/%d", ts.URL, photoID))
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("lease_mgr photo status = %d, want 403", resp.StatusCode)
		}
	})

	t.Run("accountant explicit photo permission", func(t *testing.T) {
		client := newBrowser()
		loginClient(t, client, ts.URL, "accountant", testDemoPassword)
		resp, _ := getWithClient(t, client, fmt.Sprintf("%s/photos/%d", ts.URL, photoID))
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("accountant photo status = %d, want 200", resp.StatusCode)
		}
	})

	t.Run("missing photo id returns not found after auth", func(t *testing.T) {
		client := newBrowser()
		loginClient(t, client, ts.URL, "terminal", testDemoPassword)
		resp, _ := getWithClient(t, client, ts.URL+"/photos/999999")
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("missing photo status = %d, want 404", resp.StatusCode)
		}
	})

	t.Run("cross container photo scope denied", func(t *testing.T) {
		err := Authorize(RoleTerminalWorker, ActionViewPhoto, RecordScope{
			ContainerID:       containerID,
			ObjectContainerID: containerID + 1,
			PhotoID:           photoID,
			SurveyID:          surveyID,
		})
		if err == nil {
			t.Fatal("Authorize cross-container photo error = nil, want ErrForbidden")
		}
	})

	t.Run("role change between requests applied to photo route", func(t *testing.T) {
		client := newBrowser()
		loginClient(t, client, ts.URL, "terminal", testDemoPassword)
		resp, _ := getWithClient(t, client, fmt.Sprintf("%s/photos/%d", ts.URL, photoID))
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("terminal before role change status = %d, want 200", resp.StatusCode)
		}
		if _, err := pool.Exec(ctx, `UPDATE users SET role = 'lease_manager' WHERE username = 'terminal'`); err != nil {
			t.Fatalf("change terminal role: %v", err)
		}
		t.Cleanup(func() {
			_, _ = pool.Exec(context.Background(), `UPDATE users SET role = 'terminal_worker' WHERE username = 'terminal'`)
		})
		resp, _ = getWithClient(t, client, fmt.Sprintf("%s/photos/%d", ts.URL, photoID))
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("after role change photo status = %d, want 403", resp.StatusCode)
		}
	})
}
