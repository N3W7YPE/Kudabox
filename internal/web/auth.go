package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// SessionCookieName is the opaque cookie session identifier.
	SessionCookieName = "kudabox_session"
	// CSRFCookieName carries the double-submit token for the login form.
	CSRFCookieName = "kudabox_csrf"
	// CSRFHeaderName is accepted in addition to the csrf_token form field.
	CSRFHeaderName = "X-CSRF-Token"
	// OperationVersionField is the optimistic operation version form field.
	OperationVersionField = "operation_version"
	// VersionField is an accepted fallback name for the operation version field.
	VersionField = "version"
	// OperationVersionHeader is an accepted header for the operation version.
	OperationVersionHeader = "X-Operation-Version"

	// DefaultMutatingBodyLimit bounds non-login mutating request bodies parsed
	// by the CSRF middleware. Multipart handlers must apply their own limit.
	DefaultMutatingBodyLimit int64 = 1 << 20

	defaultSessionTTL  = 12 * time.Hour
	loginCSRFCookieTTL = time.Hour
	sessionTokenBytes  = 32
)

var (
	// ErrUnauthenticated means the request has no valid, active session.
	ErrUnauthenticated = errors.New("authentication required")
	// ErrAuthUnavailable means the authentication database is not configured.
	ErrAuthUnavailable = errors.New("authentication store unavailable")
	// ErrInvalidCSRF means the CSRF token is missing or does not match.
	ErrInvalidCSRF = errors.New("invalid csrf token")
	// ErrStaleOperation means an optimistic operation version is stale.
	ErrStaleOperation = errors.New("stale operation token")
	// ErrInvalidOperationToken means the submitted version is missing or malformed.
	ErrInvalidOperationToken = errors.New("invalid operation token")
	// ErrRequestBodyTooLarge means a mutating request exceeded its body limit.
	ErrRequestBodyTooLarge = errors.New("request body too large")
)

type authEnv struct {
	db           *pgxpool.Pool
	photoDir     string
	sessionTTL   time.Duration
	secureCookie bool
}

type authContextKey struct{}

type sessionInfo struct {
	SessionID int64
	UserID    int64
	Role      string
	CSRFToken string
}

func newAuthEnv(deps Deps) *authEnv {
	ttl := deps.SessionTTL
	if ttl <= 0 {
		ttl = defaultSessionTTL
	}
	return &authEnv{
		db:           deps.DB,
		photoDir:     deps.PhotoDir,
		sessionTTL:   ttl,
		secureCookie: deps.SecureCookies,
	}
}

func withAuthContext(env *authEnv, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		// Keep any session loaded by an earlier wrapper for the same request.
		ctx = contextWithAuth(ctx, env)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func contextWithAuth(ctx context.Context, env *authEnv) context.Context {
	return context.WithValue(ctx, authContextKey{}, env)
}

func authEnvFrom(r *http.Request) *authEnv {
	env, _ := r.Context().Value(authContextKey{}).(*authEnv)
	return env
}

func randomToken() (string, error) {
	buf := make([]byte, sessionTokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func hashSessionToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// loadSession re-reads the session, user and role from PostgreSQL on every
// call. It also updates last_seen_at for a valid session.
func loadSession(r *http.Request) (sessionInfo, error) {
	env := authEnvFrom(r)
	if env == nil || env.db == nil {
		return sessionInfo{}, ErrAuthUnavailable
	}
	cookie, err := r.Cookie(SessionCookieName)
	if err != nil || strings.TrimSpace(cookie.Value) == "" {
		return sessionInfo{}, ErrUnauthenticated
	}
	tokenHash := hashSessionToken(cookie.Value)

	var info sessionInfo
	var active, notExpired, notRevoked bool
	err = env.db.QueryRow(r.Context(), `
		SELECT s.id, s.user_id, s.csrf_token, u.role, u.is_active,
		       s.expires_at > now(), s.revoked_at IS NULL
		FROM sessions s
		JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = $1`, tokenHash).
		Scan(&info.SessionID, &info.UserID, &info.CSRFToken, &info.Role, &active, &notExpired, &notRevoked)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return sessionInfo{}, ErrUnauthenticated
		}
		return sessionInfo{}, fmt.Errorf("load session: %w", err)
	}
	if !active || !notExpired || !notRevoked {
		return sessionInfo{}, ErrUnauthenticated
	}
	if _, err := env.db.Exec(r.Context(), `UPDATE sessions SET last_seen_at = now() WHERE id = $1`, info.SessionID); err != nil {
		return sessionInfo{}, fmt.Errorf("update session last_seen_at: %w", err)
	}
	return info, nil
}

// CurrentAuthor returns the authenticated user id and current database role.
// Session validity and the user's role are re-read from PostgreSQL on every
// request; changing a role in the database affects the next request without
// re-login.
func CurrentAuthor(r *http.Request) (int64, string, error) {
	info, err := loadSession(r)
	if err != nil {
		return 0, "", err
	}
	return info.UserID, info.Role, nil
}

// CSRFToken returns the CSRF token bound to the current database session.
func CSRFToken(r *http.Request) (string, error) {
	info, err := loadSession(r)
	if err != nil {
		return "", err
	}
	return info.CSRFToken, nil
}

// AuthorizeRequest resolves the current role from the database and applies
// Authorize for the supplied record scope.
func AuthorizeRequest(r *http.Request, action string, rec RecordScope) error {
	_, role, err := CurrentAuthor(r)
	if err != nil {
		return err
	}
	return Authorize(role, action, rec)
}

// RequireRole rejects unauthenticated requests and roles not allowed to perform
// action. Handlers still call Authorize or AuthorizeRequest with the resolved
// record scope for object-level checks.
func RequireRole(action string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, role, err := CurrentAuthor(r)
			if err != nil {
				WriteAuthError(w, err)
				return
			}
			if err := Authorize(role, action, RecordScope{}); err != nil {
				WriteAuthError(w, err)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// ValidateCSRF checks the submitted token against the current database
// session and bounds non-multipart form parsing. Multipart requests must carry
// the token in X-CSRF-Token and are validated without parsing the body here.
func ValidateCSRF(r *http.Request) error {
	return protectMutatingRequest(nil, r, DefaultMutatingBodyLimit)
}

// protectMutatingRequest validates CSRF before a handler runs. Multipart
// requests are fail-closed: they require X-CSRF-Token because middleware must
// not parse upload bodies itself; handlers still apply their own byte limit.
// T11 uploads must send X-CSRF-Token (for example via htmx hx-headers) and
// apply http.MaxBytesReader with the 10 MiB photo limit before multipart parse.
// Other mutating bodies are bounded before ParseForm.
func protectMutatingRequest(w http.ResponseWriter, r *http.Request, limit int64) error {
	contentType := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.HasPrefix(contentType, "multipart/form-data") {
		token := strings.TrimSpace(r.Header.Get(CSRFHeaderName))
		if token == "" {
			return ErrInvalidCSRF
		}
		return validateCSRFToken(r, token)
	}
	if limit > 0 && r.Form == nil && r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, limit)
	}
	token := strings.TrimSpace(r.Header.Get(CSRFHeaderName))
	parseForm := contentType == "" || strings.HasPrefix(contentType, "application/x-www-form-urlencoded")
	if r.Form == nil && (parseForm || token == "") {
		if err := r.ParseForm(); err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				return fmt.Errorf("%w: %w", ErrRequestBodyTooLarge, maxErr)
			}
			return fmt.Errorf("%w: parse form", ErrInvalidCSRF)
		}
	}
	if token == "" {
		token = r.PostFormValue("csrf_token")
	}
	return validateCSRFToken(r, token)
}

func validateCSRFToken(r *http.Request, token string) error {
	if strings.TrimSpace(token) == "" {
		return ErrInvalidCSRF
	}
	info, err := loadSession(r)
	if err != nil {
		if errors.Is(err, ErrAuthUnavailable) {
			return err
		}
		return fmt.Errorf("%w: no valid session", ErrInvalidCSRF)
	}
	if subtle.ConstantTimeCompare([]byte(token), []byte(info.CSRFToken)) != 1 {
		return ErrInvalidCSRF
	}
	return nil
}

func isSafeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return true
	default:
		return false
	}
}

// csrfProtect requires a CSRF token on mutating requests. Login POST validates
// the double-submit cookie in its handler after bounding the body. Multipart
// requests require X-CSRF-Token before the handler runs and are never skipped.
func csrfProtect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isSafeMethod(r.Method) || r.URL.Path == "/login" || r.URL.Path == "/healthz" || r.URL.Path == "/readyz" {
			next.ServeHTTP(w, r)
			return
		}
		if err := protectMutatingRequest(w, r, DefaultMutatingBodyLimit); err != nil {
			WriteAuthError(w, err)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// OperationToken is the optimistic version/sequence token submitted by a form.
type OperationToken struct {
	Version int64
}

// ParseOperationToken reads the optimistic token from the header or form.
func ParseOperationToken(r *http.Request) (OperationToken, error) {
	raw := strings.TrimSpace(r.Header.Get(OperationVersionHeader))
	if raw == "" {
		if err := r.ParseForm(); err != nil {
			return OperationToken{}, fmt.Errorf("%w: parse form", ErrInvalidOperationToken)
		}
		raw = strings.TrimSpace(r.PostFormValue(OperationVersionField))
		if raw == "" {
			raw = strings.TrimSpace(r.PostFormValue(VersionField))
		}
	}
	if raw == "" {
		return OperationToken{}, fmt.Errorf("%w: missing version", ErrInvalidOperationToken)
	}
	version, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || version < 0 {
		return OperationToken{}, fmt.Errorf("%w: malformed version %q", ErrInvalidOperationToken, raw)
	}
	return OperationToken{Version: version}, nil
}

// ValidateOperationToken rejects a stale optimistic token with ErrStaleOperation.
func ValidateOperationToken(token OperationToken, currentVersion int64) error {
	if token.Version != currentVersion {
		return fmt.Errorf("%w: submitted %d, current %d", ErrStaleOperation, token.Version, currentVersion)
	}
	return nil
}

// RequireOperationToken rejects a stale form with HTTP 409. Handlers that read
// the current version inside a transaction should call ValidateOperationToken
// directly and map ErrStaleOperation to 409.
func RequireOperationToken(current func(*http.Request) (int64, error)) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token, err := ParseOperationToken(r)
			if err != nil {
				WriteAuthError(w, err)
				return
			}
			currentVersion, err := current(r)
			if err != nil {
				WriteAuthError(w, err)
				return
			}
			if err := ValidateOperationToken(token, currentVersion); err != nil {
				WriteAuthError(w, err)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// WriteAuthError maps authentication, authorization and token errors to HTTP
// statuses without leaking internal details.
func WriteAuthError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	message := "Внутренняя ошибка"
	switch {
	case errors.Is(err, ErrUnauthenticated):
		status = http.StatusUnauthorized
		message = "Требуется вход"
	case errors.Is(err, ErrForbidden):
		status = http.StatusForbidden
		message = "Доступ запрещён"
	case errors.Is(err, ErrInvalidCSRF):
		status = http.StatusForbidden
		message = "Недействительный CSRF-токен"
	case errors.Is(err, ErrStaleOperation):
		status = http.StatusConflict
		message = "Операция устарела, обновите форму"
	case errors.Is(err, ErrInvalidOperationToken):
		status = http.StatusBadRequest
		message = "Некорректный токен операции"
	case errors.Is(err, ErrRequestBodyTooLarge):
		status = http.StatusRequestEntityTooLarge
		message = "Слишком большой запрос"
	case errors.Is(err, ErrAuthUnavailable):
		status = http.StatusServiceUnavailable
		message = "Аутентификация недоступна"
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = fmt.Fprintln(w, message)
}

func secureRequest(r *http.Request, env *authEnv) bool {
	return (env != nil && env.secureCookie) || r.TLS != nil
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'self'; frame-ancestors 'none'")
		next.ServeHTTP(w, r)
	})
}
