// Package web содержит HTTP-обвязку Kudabox и проверки готовности сервиса.
package web

import (
	"context"
	"net/http"
	"time"
)

const defaultListenAddr = ":8080"

// Deps содержит зависимости HTTP-сервера.
type Deps struct {
	// ListenAddr задаёт адрес прослушивания; пустое значение означает ":8080".
	ListenAddr string
	// CheckReady проверяет доступность БД и актуальность миграций; nil означает неготовность.
	CheckReady func(context.Context) error
}

// New создаёт HTTP-сервер с проверками liveness и readiness.
func New(deps Deps) *http.Server {
	listenAddr := deps.ListenAddr
	if listenAddr == "" {
		listenAddr = defaultListenAddr
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", handleHealthz)
	mux.HandleFunc("GET /readyz", handleReadyz(deps.CheckReady))

	return &http.Server{
		Addr:              listenAddr,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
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
