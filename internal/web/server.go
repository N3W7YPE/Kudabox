// Package web содержит HTTP-обвязку Kudabox: проверки готовности, вход,
// сессии и RBAC.
package web

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	defaultListenAddr  = ":8080"
	serverReadTimeout  = 30 * time.Second
	serverWriteTimeout = 60 * time.Second
	serverIdleTimeout  = 120 * time.Second
)

// Deps содержит зависимости HTTP-сервера.
type Deps struct {
	// ListenAddr задаёт адрес прослушивания; пустое значение означает ":8080".
	ListenAddr string
	// CheckReady проверяет доступность БД и актуальность миграций; nil означает неготовность.
	CheckReady func(context.Context) error
	// DB задаёт пул PostgreSQL для сессий и чтения пользователей/ролей.
	DB *pgxpool.Pool
	// PhotoDir задаёт закрытый каталог фото (вне web-root).
	PhotoDir string
	// SessionTTL задаёт срок жизни сессии; 0 означает 12 часов.
	SessionTTL time.Duration
	// SecureCookies включает Secure для cookie (TLS-терминация перед приложением).
	SecureCookies bool
}

// New создаёт HTTP-сервер с проверками liveness и readiness, входом и сессиями.
func New(deps Deps) *http.Server {
	listenAddr := deps.ListenAddr
	if listenAddr == "" {
		listenAddr = defaultListenAddr
	}

	return &http.Server{
		Addr:              listenAddr,
		Handler:           newHandler(deps),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       serverReadTimeout,
		WriteTimeout:      serverWriteTimeout,
		IdleTimeout:       serverIdleTimeout,
	}
}

func newHandler(deps Deps) http.Handler {
	return withMiddleware(deps, routesMux(deps))
}

func routesMux(deps Deps) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", handleHealthz)
	mux.HandleFunc("GET /readyz", handleReadyz(deps.CheckReady))
	mux.HandleFunc("GET /login", handleLoginGet)
	mux.HandleFunc("POST /login", handleLoginPost)
	mux.HandleFunc("POST /logout", handleLogout)
	mux.HandleFunc("GET /photos/{id}", handlePhoto)
	return mux
}

func withMiddleware(deps Deps, next http.Handler) http.Handler {
	env := newAuthEnv(deps)
	return securityHeaders(withAuthContext(env, csrfProtect(next)))
}

func handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, `{"status":"ok"}`)
}

func handleReadyz(checkReady func(context.Context) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if checkReady == nil {
			writeJSON(w, http.StatusServiceUnavailable, `{"status":"unavailable"}`)
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := checkReady(ctx); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, `{"status":"unavailable"}`)
			return
		}
		writeJSON(w, http.StatusOK, `{"status":"ok"}`)
	}
}

func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}
