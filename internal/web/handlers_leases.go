package web

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"kudabox/internal/containers"
	"kudabox/internal/domain"
	"kudabox/internal/exchange"
	"kudabox/internal/leases"
)

//go:embed templates/layout.html templates/accruals.html
var leaseTemplateFiles embed.FS

var accrualsTemplate = template.Must(template.ParseFS(
	leaseTemplateFiles, "templates/layout.html", "templates/accruals.html"))

type leaseHandlers struct {
	db       *pgxpool.Pool
	leases   *leases.Store
	exchange *exchange.Service
}

func newLeaseHandlers(deps Deps) *leaseHandlers {
	db := deps.DB
	cStore := deps.Store
	if cStore == nil && db != nil {
		cStore = containers.NewStore(db)
	}
	gw := deps.Gateway
	if gw == nil && db != nil {
		gw = containers.NewGateway(db, cStore)
	}
	lStore := deps.Leases
	if lStore == nil && db != nil {
		lStore = leases.NewStore(db, gw, cStore, leases.DefaultTerms())
	}
	return &leaseHandlers{db: db, leases: lStore, exchange: deps.Exchange}
}

type accrualRowView struct {
	ID                   int64
	Number               string
	Kind                 string
	ContainerNumber      string
	Lessee               string
	DateFrom             string
	DateToExclusive      string
	PaidDays             int
	FreeDaysApplied      int
	RateText             string
	BaseText             string
	VatText              string
	TotalText            string
	DayRule              string
	VatMode              string
	TermsVersion         string
	HasExchange          bool
	ExchangeMode         string
	CorrelationID        string
	TransportStatusLabel string
	DocumentStatusLabel  string
	FirstInvoiceNumber   string
	CurrentInvoiceNumber string
}

type accrualsPageData struct {
	Title           string
	IntegrationMode string
	CanExchange     bool
	CSRFToken       string
	Accruals        []accrualRowView
	Error           string
}

func (h *leaseHandlers) handleIssueLease(w http.ResponseWriter, r *http.Request) {
	authorID, role, err := CurrentAuthor(r)
	if err != nil {
		http.Error(w, "требуется вход", http.StatusUnauthorized)
		return
	}
	if err := Authorize(role, ActionIssueLease, RecordScope{}); err != nil {
		http.Error(w, "нет прав для выдачи в аренду", http.StatusForbidden)
		return
	}
	if h == nil || h.db == nil || h.leases == nil {
		http.Error(w, "сервис аренды недоступен", http.StatusServiceUnavailable)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "некорректные данные формы", http.StatusBadRequest)
		return
	}

	rawNum := r.PathValue("number")
	normNum := domain.Normalize(rawNum)
	var containerID int64
	if err := h.db.QueryRow(r.Context(), `SELECT id FROM containers WHERE container_number = $1`, normNum).Scan(&containerID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "контейнер не найден", http.StatusNotFound)
			return
		}
		http.Error(w, "ошибка поиска контейнера", http.StatusInternalServerError)
		return
	}

	lessee := strings.TrimSpace(r.FormValue("lessee"))
	issuedOn, err := parseISODate(r.FormValue("issued_on"))
	if err != nil {
		http.Error(w, "некорректная дата выдачи (ожидается YYYY-MM-DD)", http.StatusBadRequest)
		return
	}
	freeDays, err := strconv.Atoi(strings.TrimSpace(r.FormValue("free_days")))
	if err != nil || freeDays < 0 {
		http.Error(w, "некорректное число бесплатных дней", http.StatusBadRequest)
		return
	}
	rateMinor, err := strconv.ParseInt(strings.TrimSpace(r.FormValue("rate_minor")), 10, 64)
	if err != nil || rateMinor < 0 {
		http.Error(w, "некорректная ставка в копейках", http.StatusBadRequest)
		return
	}

	if _, err := h.leases.Issue(r.Context(), containerID, lessee, issuedOn, freeDays, rateMinor, authorID); err != nil {
		writeLeaseError(w, err)
		return
	}
	http.Redirect(w, r, "/containers/"+normNum, http.StatusSeeOther)
}

func (h *leaseHandlers) handleReturnLease(w http.ResponseWriter, r *http.Request) {
	authorID, role, err := CurrentAuthor(r)
	if err != nil {
		http.Error(w, "требуется вход", http.StatusUnauthorized)
		return
	}
	if err := Authorize(role, ActionReturnLease, RecordScope{}); err != nil {
		http.Error(w, "нет прав для оформления возврата", http.StatusForbidden)
		return
	}
	if h == nil || h.db == nil || h.leases == nil {
		http.Error(w, "сервис аренды недоступен", http.StatusServiceUnavailable)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "некорректные данные формы", http.StatusBadRequest)
		return
	}

	leaseID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || leaseID <= 0 {
		http.Error(w, "некорректный идентификатор аренды", http.StatusBadRequest)
		return
	}
	returnedOn, err := parseISODate(r.FormValue("returned_on"))
	if err != nil {
		http.Error(w, "некорректная дата возврата (ожидается YYYY-MM-DD)", http.StatusBadRequest)
		return
	}
	facilityID, err := strconv.ParseInt(strings.TrimSpace(r.FormValue("facility_id")), 10, 64)
	if err != nil || facilityID <= 0 {
		http.Error(w, "некорректная площадка возврата", http.StatusBadRequest)
		return
	}
	loadStatus := strings.TrimSpace(r.FormValue("load_status"))

	if _, err := h.leases.Return(r.Context(), leaseID, returnedOn, facilityID, loadStatus, authorID); err != nil {
		writeLeaseError(w, err)
		return
	}

	var containerNum string
	if err := h.db.QueryRow(r.Context(), `
SELECT c.container_number
FROM leases l
JOIN containers c ON c.id = l.container_id
WHERE l.id = $1`, leaseID).Scan(&containerNum); err == nil && containerNum != "" {
		http.Redirect(w, r, "/containers/"+containerNum, http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/containers", http.StatusSeeOther)
}

func (h *leaseHandlers) handleListAccruals(w http.ResponseWriter, r *http.Request) {
	_, role, err := CurrentAuthor(r)
	if err != nil {
		http.Error(w, "требуется вход", http.StatusUnauthorized)
		return
	}
	if err := Authorize(role, ActionReadAccrual, RecordScope{}); err != nil || !FieldVisible(role, FieldMoney) {
		http.Error(w, "нет прав для просмотра начислений", http.StatusForbidden)
		return
	}
	if h == nil || h.leases == nil {
		http.Error(w, "сервис начислений недоступен", http.StatusServiceUnavailable)
		return
	}

	filter := leases.AccrualFilter{
		ContainerNumber: strings.TrimSpace(r.URL.Query().Get("container")),
		Kind:            strings.TrimSpace(r.URL.Query().Get("kind")),
	}
	if rawLease := strings.TrimSpace(r.URL.Query().Get("lease_id")); rawLease != "" {
		if id, err := strconv.ParseInt(rawLease, 10, 64); err == nil && id > 0 {
			filter.LeaseID = id
		}
	}

	list, err := h.leases.ListAccruals(r.Context(), filter)
	if err != nil {
		http.Error(w, "ошибка загрузки начислений", http.StatusInternalServerError)
		return
	}

	ids := make([]int64, 0, len(list))
	for _, a := range list {
		ids = append(ids, a.ID)
	}
	exMap := map[int64]exchange.Record{}
	if h.exchange != nil && len(ids) > 0 {
		if loaded, err := h.exchange.ListByAccrualIDs(r.Context(), ids); err == nil {
			exMap = loaded
		}
	}

	csrfToken, _ := CSRFToken(r)
	canExchange := Can(role, ActionSendExchange)
	modeLabel := ""
	if h.exchange != nil {
		modeLabel = string(h.exchange.Mode())
	}

	rows := make([]accrualRowView, 0, len(list))
	for _, a := range list {
		row := accrualRowView{
			ID:              a.ID,
			Number:          a.Number,
			Kind:            a.Kind,
			ContainerNumber: a.ContainerNumber,
			Lessee:          a.Lessee,
			DateFrom:        a.DateFrom.Format("2006-01-02"),
			DateToExclusive: a.DateToExclusive.Format("2006-01-02"),
			PaidDays:        a.PaidDays,
			FreeDaysApplied: a.FreeDaysApplied,
			RateText:        formatMinorRUB(a.RateMinor),
			BaseText:        formatMinorRUB(a.BaseMinor),
			VatText:         formatMinorRUB(a.VatMinor),
			TotalText:       formatMinorRUB(a.TotalMinor),
			DayRule:         string(a.DayRule),
			VatMode:         string(a.VatMode),
			TermsVersion:    a.TermsVersion,
		}
		if ex, ok := exMap[a.ID]; ok {
			row.HasExchange = true
			row.ExchangeMode = string(ex.Mode)
			row.CorrelationID = ex.CorrelationID
			row.TransportStatusLabel = transportStatusRussian(ex.TransportState)
			row.DocumentStatusLabel = documentStatusRussian(ex.DocumentState)
			row.FirstInvoiceNumber = ex.FirstObservedInvoiceNumber
			row.CurrentInvoiceNumber = ex.CurrentInvoiceNumber
		}
		rows = append(rows, row)
	}

	var buf bytes.Buffer
	if err := accrualsTemplate.ExecuteTemplate(&buf, "layout", accrualsPageData{
		Title:           "Начисления — Kudabox",
		IntegrationMode: modeLabel,
		CanExchange:     canExchange,
		CSRFToken:       csrfToken,
		Accruals:        rows,
	}); err != nil {
		http.Error(w, "ошибка шаблона начислений", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = buf.WriteTo(w)
}

func parseISODate(raw string) (time.Time, error) {
	return time.Parse("2006-01-02", strings.TrimSpace(raw))
}

func formatMinorRUB(minor int64) string {
	sign := ""
	if minor < 0 {
		sign = "-"
		minor = -minor
	}
	return fmt.Sprintf("%s%d,%02d ₽", sign, minor/100, minor%100)
}

func transportStatusRussian(s exchange.TransportState) string {
	switch s {
	case exchange.TransportPending:
		return "Ожидает отправки"
	case exchange.TransportRequestInProgress:
		return "Отправка в процессе"
	case exchange.TransportAcceptedByTransport:
		return "Принят транспортом"
	case exchange.TransportDocumentKnown:
		return "Документ получен"
	case exchange.TransportNeedsReconciliation:
		return "Требует сверки"
	case exchange.TransportFailed:
		return "Ошибка транспорта"
	default:
		return string(s)
	}
}

func documentStatusRussian(s exchange.DocumentState) string {
	switch s {
	case exchange.DocumentUnknown:
		return "Неизвестно"
	case exchange.DocumentPending:
		return "В обработке"
	case exchange.DocumentMissing:
		return "Не найден"
	case exchange.DocumentIssued:
		return "Выставлен"
	case exchange.DocumentRejected:
		return "Отклонён 1С"
	default:
		return string(s)
	}
}

func writeLeaseError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, leases.ErrNotFound), errors.Is(err, containers.ErrNotFound):
		http.Error(w, err.Error(), http.StatusNotFound)
	case errors.Is(err, leases.ErrAlreadyLeased),
		errors.Is(err, leases.ErrLeaseOverlap),
		errors.Is(err, leases.ErrContainerUnavailable),
		errors.Is(err, leases.ErrReturnConflict),
		errors.Is(err, containers.ErrConflict):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.Is(err, leases.ErrInvalid), errors.Is(err, domain.ErrBadPeriod), errors.Is(err, domain.ErrInvalidTerms):
		http.Error(w, err.Error(), http.StatusBadRequest)
	default:
		http.Error(w, "внутренняя ошибка операции аренды", http.StatusInternalServerError)
	}
}
