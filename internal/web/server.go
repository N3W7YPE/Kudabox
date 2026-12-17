// Package web содержит HTTP-обвязку Kudabox: проверки готовности, вход,
// сессии и RBAC.
package web

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"kudabox/internal/ai"
	"kudabox/internal/containers"
	"kudabox/internal/exchange"
	"kudabox/internal/imports"
	"kudabox/internal/leases"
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
	// Store задаёт хранилище журнала и проекции контейнеров.
	Store *containers.Store
	// Gateway задаёт командный шлюз контейнеров.
	Gateway *containers.Gateway
	// Leases задаёт хранилище аренды и начислений.
	Leases *leases.Store
	// Exchange задаёт сервис обмена с 1С (mock или live).
	Exchange *exchange.Service
	// AI задаёт read-only ИИ-сервис объяснений; nil означает режим off.
	AI *ai.Service
	// OCR задаёт опциональный локальный OCR-сервис скана номера; nil означает режим off.
	OCR *ai.OCRService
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
	handlers := newContainerHandlers(deps)
	mux.HandleFunc("GET /healthz", handleHealthz)
	mux.HandleFunc("GET /readyz", handleReadyz(deps.CheckReady))
	mux.HandleFunc("GET /login", handleLoginGet)
	mux.HandleFunc("POST /login", handleLoginPost)
	mux.HandleFunc("POST /logout", handleLogout)
	mux.HandleFunc("GET /photos/{id}", handlePhoto)
	mux.HandleFunc("GET /", handlers.handleRoot)
	mux.Handle("GET /containers", RequireRole(ActionReadCard)(http.HandlerFunc(handlers.handleList)))
	if handlers.scanActive() {
		mux.Handle("POST /containers/scan", RequireRole(ActionReadCard)(http.HandlerFunc(handlers.handleContainerScan)))
	} else {
		mux.HandleFunc("POST /containers/scan", handlers.handleContainerScan)
	}
	mux.Handle("GET /containers/{number}", RequireRole(ActionReadCard)(http.HandlerFunc(handlers.handleCard)))
	mux.Handle("POST /containers/{number}/gate-in", RequireRole(ActionRecordMovement)(http.HandlerFunc(handlers.handleGateIn)))
	mux.Handle("POST /containers/{number}/gate-out", RequireRole(ActionRecordMovement)(http.HandlerFunc(handlers.handleGateOut)))
	mux.Handle("POST /containers/{number}/trip-assigned", RequireRole(ActionAssignTrip)(http.HandlerFunc(handlers.handleTripAssigned)))
	mux.Handle("POST /containers/{number}/trip-released", RequireRole(ActionReleaseTrip)(http.HandlerFunc(handlers.handleTripReleased)))
	mux.Handle("POST /containers/{number}/inventory", RequireRole(ActionOpeningInventory)(http.HandlerFunc(handlers.handleInventoryConfirmed)))
	mux.Handle("POST /containers/{number}/correction", RequireRole(ActionReadCard)(http.HandlerFunc(handlers.handleCorrection)))

	registryHandler, err := NewRegistryImportHandler(imports.NewRegistryImporter(deps.DB), CurrentAuthor)
	if err != nil {
		panic(err)
	}
	eventsHandler, err := NewEventsImportHandler(imports.NewEventsImporter(deps.DB), CurrentAuthor)
	if err != nil {
		panic(err)
	}
	mux.Handle("GET /imports/registry", RequireRole(ActionImportRegistry)(http.HandlerFunc(registryHandler.handleForm)))
	mux.Handle("POST /imports/registry/preview", RequireRole(ActionImportRegistry)(http.HandlerFunc(registryHandler.handlePreview)))
	mux.Handle("POST /imports/registry/confirm", RequireRole(ActionImportRegistry)(http.HandlerFunc(registryHandler.handleConfirm)))
	mux.Handle("GET /imports/events", RequireRole(ActionRecordMovement)(http.HandlerFunc(eventsHandler.handleEventsForm)))
	mux.Handle("POST /imports/events/preview", RequireRole(ActionRecordMovement)(http.HandlerFunc(eventsHandler.handleEventsPreview)))
	mux.Handle("POST /imports/events/confirm", RequireRole(ActionRecordMovement)(http.HandlerFunc(eventsHandler.handleEventsConfirm)))
	mux.Handle("POST /reviews/{id}/accept", RequireRole(ActionReviewOperationalConflict)(http.HandlerFunc(eventsHandler.handleReviewAccept)))
	mux.Handle("POST /reviews/{id}/reject", RequireRole(ActionReviewOperationalConflict)(http.HandlerFunc(eventsHandler.handleReviewReject)))

	leaseHandler := newLeaseHandlers(deps, handlers)
	mux.Handle("POST /containers/{number}/lease/issue", RequireRole(ActionIssueLease)(http.HandlerFunc(leaseHandler.handleIssueLease)))
	mux.Handle("POST /leases/{id}/return", RequireRole(ActionReturnLease)(http.HandlerFunc(leaseHandler.handleReturnLease)))
	mux.Handle("GET /accruals", RequireRole(ActionReadAccrual)(http.HandlerFunc(leaseHandler.handleListAccruals)))

	surveyHandler := newSurveyHandlers(deps, handlers)
	mux.Handle("GET /containers/{number}/survey", RequireRole(ActionCompleteSurvey)(http.HandlerFunc(surveyHandler.handleSurveyForm)))
	mux.Handle("POST /containers/{number}/survey", RequireRole(ActionCompleteSurvey)(http.HandlerFunc(surveyHandler.handleSurveyPost)))

	repairHandler := newRepairHandlers(deps, handlers)
	mux.Handle("POST /containers/{number}/repair/dispatch", RequireRole(ActionDispatchRepair)(http.HandlerFunc(repairHandler.handleDispatchRepair)))
	mux.Handle("POST /repair/{id}/complete", RequireRole(ActionCompleteRepair)(http.HandlerFunc(repairHandler.handleCompleteRepair)))
	mux.Handle("POST /repair/{id}/confirm-share", RequireRole(ActionConfirmRepairShare)(http.HandlerFunc(repairHandler.handleConfirmShare)))

	summaryHandler := newSummaryHandlers(deps, handlers)
	mux.Handle("GET /summary", RequireRole(ActionReadSummary)(http.HandlerFunc(summaryHandler.handleSummary)))

	exchangeHandler := newExchangeHandlers(deps, leaseHandler)
	mux.Handle("POST /accruals/{id}/exchange/send", RequireRole(ActionSendExchange)(http.HandlerFunc(exchangeHandler.handleSendExchange)))
	mux.Handle("POST /accruals/{id}/exchange/refresh", RequireRole(ActionRefreshExchange)(http.HandlerFunc(exchangeHandler.handleRefreshExchange)))

	staticHandler := staticFileServer()
	mux.Handle("GET /static/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/static/scan.js" && !handlers.scanActive() {
			http.NotFound(w, r)
			return
		}
		staticHandler.ServeHTTP(w, r)
	}))
	return mux
}

func withMiddleware(deps Deps, next http.Handler) http.Handler {
	env := newAuthEnv(deps)
	return securityHeaders(withAuthContext(env, withFlash(env, csrfProtect(next))))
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
