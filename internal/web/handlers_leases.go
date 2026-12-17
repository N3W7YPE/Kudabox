package web

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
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

var accrualsTemplate = template.Must(template.New("accruals").Funcs(template.FuncMap{
	"prettyJSON":       prettyJSONDocument,
	"transportLabel":   transportStatusRussian,
	"documentLabel":    documentStatusRussian,
	"formatObservedAt": formatObservedAt,
}).ParseFS(leaseTemplateFiles, "templates/layout.html", "templates/accruals.html"))

func prettyJSONDocument(raw []byte) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	var buf bytes.Buffer
	if err := json.Indent(&buf, trimmed, "", "  "); err != nil {
		return string(trimmed)
	}
	return buf.String()
}

func formatObservedAt(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2006-01-02 15:04:05 UTC")
}

type leaseHandlers struct {
	db       *pgxpool.Pool
	leases   *leases.Store
	cards    *containerHandlers
	exchange *exchange.Service
}

func newLeaseHandlers(deps Deps, cards *containerHandlers) *leaseHandlers {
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
	if cards == nil {
		cards = newContainerHandlers(deps)
	}
	return &leaseHandlers{
		db:       db,
		leases:   lStore,
		cards:    cards,
		exchange: deps.Exchange,
	}
}

type accrualRowView struct {
	ID                   int64
	Number               string
	Kind                 string
	KindLabel            string
	ContainerNumber      string
	Lessee               string
	DateFrom             string
	DateToExclusive      string
	PeriodText           string
	PaidDays             int
	FreeDaysApplied      int
	RateText             string
	BaseText             string
	VatText              string
	TotalText            string
	TotalMinor           int64
	CanSendExchange      bool
	OperationVersion     int64
	DayRule              string
	DayRuleLabel         string
	VatMode              string
	VatModeLabel         string
	TermsVersion         string
	IssueEventID         int64
	ReturnEventID        int64
	HasExchange          bool
	ExchangeMode         string
	CorrelationID        string
	TransportStatusLabel string
	DocumentStatusLabel  string
	FirstInvoiceNumber   string
	CurrentInvoiceNumber string
	Details              *exchange.ExchangeDetails
}

type accrualsPageData struct {
	Title           string
	Shell           shellData
	RoleLabel       string
	IntegrationMode string
	CanExchange     bool
	CSRFToken       string
	FormToken       string
	FilterContainer string
	FilterKind      string
	HasFilters      bool
	Accruals        []accrualRowView
	Error           string
}

func (h *leaseHandlers) handleIssueLease(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.db == nil || h.leases == nil {
		WriteAuthError(w, ErrAuthUnavailable)
		return
	}
	authorID, role, err := CurrentAuthor(r)
	if err != nil {
		WriteAuthError(w, err)
		return
	}
	number := domain.Normalize(r.PathValue("number"))
	if number == "" {
		http.NotFound(w, r)
		return
	}
	token, err := ParseOperationToken(r)
	if err != nil {
		WriteAuthError(w, err)
		return
	}
	if err := r.ParseForm(); err != nil {
		h.renderLeaseFormError(w, r, number, role, cardFormSubmission{LeaseIssue: leaseIssueFormState{Submitted: true}}, "lease-issue", http.StatusBadRequest, "Некорректные данные формы")
		return
	}

	var containerID int64
	if err := h.db.QueryRow(r.Context(), `SELECT id FROM containers WHERE container_number = $1`, number).Scan(&containerID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		WriteAuthError(w, fmt.Errorf("lookup container %s: %w", number, err))
		return
	}
	if err := AuthorizeRequest(r, ActionIssueLease, RecordScope{
		ContainerID:       containerID,
		ObjectContainerID: containerID,
	}); err != nil {
		WriteAuthError(w, err)
		return
	}

	form := leaseIssueFormState{
		Submitted: true,
		Lessee:    strings.TrimSpace(r.PostFormValue("lessee")),
		IssuedOn:  strings.TrimSpace(r.PostFormValue("issued_on")),
		FreeDays:  strings.TrimSpace(r.PostFormValue("free_days")),
		RateMinor: strings.TrimSpace(r.PostFormValue("rate_minor")),
	}
	forms := cardFormSubmission{LeaseIssue: form}

	operationToken, err := normalizedFormToken(strings.TrimSpace(r.PostFormValue("form_token")))
	if err != nil {
		h.renderLeaseFormError(w, r, number, role, forms, "lease-issue", http.StatusBadRequest, "Некорректный токен формы")
		return
	}

	if form.Lessee == "" {
		h.renderLeaseFormError(w, r, number, role, forms, "lease-issue", http.StatusBadRequest, "Укажите арендатора")
		return
	}
	issuedOn, err := parseISODate(form.IssuedOn)
	if err != nil {
		h.renderLeaseFormError(w, r, number, role, forms, "lease-issue", http.StatusBadRequest, "Укажите дату выдачи в формате ГГГГ-ММ-ДД")
		return
	}
	freeDays, err := strconv.Atoi(form.FreeDays)
	if err != nil || freeDays < 0 {
		h.renderLeaseFormError(w, r, number, role, forms, "lease-issue", http.StatusBadRequest, "Укажите неотрицательное число бесплатных дней")
		return
	}
	rateMinor, err := strconv.ParseInt(form.RateMinor, 10, 64)
	if err != nil || rateMinor < 0 {
		h.renderLeaseFormError(w, r, number, role, forms, "lease-issue", http.StatusBadRequest, "Укажите неотрицательную ставку в копейках")
		return
	}

	opts := leases.CommandOptions{
		FormToken: operationToken,
		BeforeWrite: func(ctx context.Context, tx *containers.Tx, locked containers.Container) error {
			if err := verifyContainerCommandLock(ctx, tx, locked, authorID, ActionIssueLease, token); err != nil {
				return err
			}
			if locked.ContainerNumber != number {
				return fmt.Errorf("%w: container number mismatch", containers.ErrInvalid)
			}
			return nil
		},
	}
	if _, err := h.leases.IssueWithOptions(r.Context(), containerID, form.Lessee, issuedOn, freeDays, rateMinor, authorID, opts); err != nil {
		h.respondLeaseCommandError(w, r, number, role, "lease-issue", forms, err)
		return
	}
	setFlash(w, r, "lease_saved")
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, "/containers/"+url.PathEscape(number), http.StatusSeeOther)
}

func (h *leaseHandlers) handleReturnLease(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.db == nil || h.leases == nil {
		WriteAuthError(w, ErrAuthUnavailable)
		return
	}
	authorID, role, err := CurrentAuthor(r)
	if err != nil {
		WriteAuthError(w, err)
		return
	}
	leaseID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || leaseID <= 0 {
		http.Error(w, "некорректный идентификатор аренды", http.StatusBadRequest)
		return
	}
	token, err := ParseOperationToken(r)
	if err != nil {
		WriteAuthError(w, err)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "некорректные данные формы", http.StatusBadRequest)
		return
	}

	var (
		containerID  int64
		containerNum string
	)
	if err := h.db.QueryRow(r.Context(), `
SELECT l.container_id, c.container_number
FROM leases l
JOIN containers c ON c.id = l.container_id
WHERE l.id = $1`, leaseID).Scan(&containerID, &containerNum); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		WriteAuthError(w, fmt.Errorf("lookup lease %d container: %w", leaseID, err))
		return
	}
	if err := AuthorizeRequest(r, ActionReturnLease, RecordScope{
		ContainerID:       containerID,
		ObjectContainerID: containerID,
	}); err != nil {
		WriteAuthError(w, err)
		return
	}

	facilityID, facilityErr := strconv.ParseInt(strings.TrimSpace(r.PostFormValue("facility_id")), 10, 64)
	if facilityErr != nil || facilityID < 0 {
		facilityID = 0
	}
	form := leaseReturnFormState{
		Submitted:  true,
		ReturnedOn: strings.TrimSpace(r.PostFormValue("returned_on")),
		FacilityID: facilityID,
		LoadStatus: strings.TrimSpace(r.PostFormValue("load_status")),
	}
	forms := cardFormSubmission{LeaseReturn: form}

	operationToken, err := normalizedFormToken(strings.TrimSpace(r.PostFormValue("form_token")))
	if err != nil {
		h.renderLeaseFormError(w, r, containerNum, role, forms, "lease-return", http.StatusBadRequest, "Некорректный токен формы")
		return
	}

	returnedOn, err := parseISODate(form.ReturnedOn)
	if err != nil {
		h.renderLeaseFormError(w, r, containerNum, role, forms, "lease-return", http.StatusBadRequest, "Укажите дату возврата в формате ГГГГ-ММ-ДД")
		return
	}
	if facilityErr != nil || facilityID <= 0 {
		h.renderLeaseFormError(w, r, containerNum, role, forms, "lease-return", http.StatusBadRequest, "Выберите площадку возврата")
		return
	}
	if form.LoadStatus != "empty" && form.LoadStatus != "full" {
		h.renderLeaseFormError(w, r, containerNum, role, forms, "lease-return", http.StatusBadRequest, "Выберите гружёность контейнера при возврате")
		return
	}

	opts := leases.CommandOptions{
		FormToken: operationToken,
		BeforeWrite: func(ctx context.Context, tx *containers.Tx, locked containers.Container) error {
			return verifyContainerCommandLock(ctx, tx, locked, authorID, ActionReturnLease, token)
		},
	}
	if _, err := h.leases.ReturnWithOptions(r.Context(), leaseID, returnedOn, facilityID, form.LoadStatus, authorID, opts); err != nil {
		h.respondLeaseCommandError(w, r, containerNum, role, "lease-return", forms, err)
		return
	}

	setFlash(w, r, "lease_saved")
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, "/containers/"+url.PathEscape(containerNum), http.StatusSeeOther)
}

func (h *leaseHandlers) handleListAccruals(w http.ResponseWriter, r *http.Request) {
	_, role, err := CurrentAuthor(r)
	if err != nil {
		WriteAuthError(w, err)
		return
	}
	if err := AuthorizeRequest(r, ActionReadAccrual, RecordScope{}); err != nil {
		WriteAuthError(w, err)
		return
	}
	if !FieldVisible(role, FieldMoney) || !FieldVisible(role, FieldTotalMinor) {
		WriteAuthError(w, ErrForbidden)
		return
	}
	if h == nil || h.leases == nil {
		http.Error(w, "сервис начислений недоступен", http.StatusServiceUnavailable)
		return
	}
	h.renderAccrualsPage(w, r, role, http.StatusOK, "")
}

func (h *leaseHandlers) renderAccrualsPage(w http.ResponseWriter, r *http.Request, role string, status int, errorMsg string) {
	rawContainer := strings.TrimSpace(r.URL.Query().Get("container"))
	rawKind := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("kind")))
	if rawKind != "" && rawKind != "ORIGINAL" && rawKind != "ADJUSTMENT" {
		rawKind = ""
	}
	filter := leases.AccrualFilter{
		ContainerNumber: rawContainer,
		Kind:            rawKind,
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
	detailsMap := map[int64]exchange.ExchangeDetails{}
	financial := Can(role, ActionReadAccrual) &&
		FieldVisible(role, FieldMoney) && FieldVisible(role, FieldTotalMinor)
	if financial && h.exchange != nil && len(ids) > 0 {
		if loaded, err := h.exchange.DetailsByAccrualIDs(r.Context(), ids); err == nil {
			detailsMap = loaded
		}
	}

	csrfToken, _ := CSRFToken(r)
	formToken, err := randomToken()
	if err != nil {
		http.Error(w, "ошибка генерации токена формы", http.StatusInternalServerError)
		return
	}
	canExchange := Can(role, ActionSendExchange)
	modeLabel := ""
	if h.exchange != nil {
		modeLabel = string(h.exchange.Mode())
	}

	rows := make([]accrualRowView, 0, len(list))
	for _, a := range list {
		var issueID, returnID int64
		if a.IssueEventID != nil {
			issueID = *a.IssueEventID
		}
		if a.ReturnEventID != nil {
			returnID = *a.ReturnEventID
		}
		row := accrualRowView{
			ID:              a.ID,
			Number:          a.Number,
			Kind:            a.Kind,
			KindLabel:       accrualKindLabel(a.Kind),
			ContainerNumber: a.ContainerNumber,
			Lessee:          a.Lessee,
			DateFrom:        a.DateFrom.Format("2006-01-02"),
			DateToExclusive: a.DateToExclusive.Format("2006-01-02"),
			PeriodText:      formatAccrualPeriod(a.DateFrom, a.DateToExclusive, a.PeriodDays, a.DayRule),
			PaidDays:        a.PaidDays,
			FreeDaysApplied: a.FreeDaysApplied,
			RateText:        formatMinorRUB(a.RateMinor),
			BaseText:        formatMinorRUB(a.BaseMinor),
			VatText:         formatMinorRUB(a.VatMinor),
			TotalText:       formatMinorRUB(a.TotalMinor),
			TotalMinor:      a.TotalMinor,
			CanSendExchange: a.TotalMinor != 0,
			DayRule:         string(a.DayRule),
			DayRuleLabel:    dayRuleLabel(a.DayRule),
			VatMode:         string(a.VatMode),
			VatModeLabel:    vatModeLabel(a.VatMode),
			TermsVersion:    a.TermsVersion,
			IssueEventID:    issueID,
			ReturnEventID:   returnID,
		}
		if details, ok := detailsMap[a.ID]; ok {
			ex := details.Record
			row.HasExchange = true
			row.ExchangeMode = string(ex.Mode)
			row.CorrelationID = ex.CorrelationID
			row.TransportStatusLabel = transportStatusRussian(ex.TransportState)
			row.DocumentStatusLabel = documentStatusRussian(ex.DocumentState)
			row.FirstInvoiceNumber = ex.FirstObservedInvoiceNumber
			row.CurrentInvoiceNumber = ex.CurrentInvoiceNumber
			row.OperationVersion = ex.OperationVersion
			detailsCopy := details
			row.Details = &detailsCopy
		}
		rows = append(rows, row)
	}

	var buf bytes.Buffer
	if err := accrualsTemplate.ExecuteTemplate(&buf, "layout", accrualsPageData{
		Title:           "Начисления — Kudabox",
		Shell:           newShellData(r),
		RoleLabel:       ruRole(role),
		IntegrationMode: modeLabel,
		CanExchange:     canExchange,
		CSRFToken:       csrfToken,
		FormToken:       formToken,
		FilterContainer: rawContainer,
		FilterKind:      rawKind,
		HasFilters:      rawContainer != "" || rawKind != "" || filter.LeaseID > 0,
		Accruals:        rows,
		Error:           errorMsg,
	}); err != nil {
		http.Error(w, "ошибка шаблона начислений", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}

func (h *leaseHandlers) renderLeaseFormError(w http.ResponseWriter, r *http.Request, number, role string, forms cardFormSubmission, formKey string, status int, message string) {
	if h.cards != nil && h.cards.available() && number != "" {
		h.cards.renderCardFormError(w, r, number, role, forms, formKey, status, message)
		return
	}
	http.Error(w, message, status)
}

func (h *leaseHandlers) respondLeaseCommandError(w http.ResponseWriter, r *http.Request, number, role, formKey string, forms cardFormSubmission, err error) {
	switch {
	case errors.Is(err, ErrStaleOperation), errors.Is(err, ErrInvalidOperationToken),
		errors.Is(err, ErrForbidden), errors.Is(err, ErrUnauthenticated):
		WriteAuthError(w, err)
	case errors.Is(err, leases.ErrNotFound), errors.Is(err, containers.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, leases.ErrAlreadyLeased):
		h.renderLeaseFormError(w, r, number, role, forms, formKey, http.StatusConflict, "У контейнера уже есть активная аренда")
	case errors.Is(err, leases.ErrLeaseOverlap):
		h.renderLeaseFormError(w, r, number, role, forms, formKey, http.StatusConflict, "Период аренды пересекается с существующей арендой")
	case errors.Is(err, leases.ErrContainerUnavailable):
		h.renderLeaseFormError(w, r, number, role, forms, formKey, http.StatusConflict, "Контейнер недоступен для выдачи в аренду (активное назначение, ремонт или ожидание осмотра)")
	case errors.Is(err, leases.ErrReturnConflict):
		h.renderLeaseFormError(w, r, number, role, forms, formKey, http.StatusConflict, "Аренда уже закрыта с другими параметрами возврата")
	case errors.Is(err, containers.ErrConflict):
		h.renderLeaseFormError(w, r, number, role, forms, formKey, http.StatusConflict, "Событие отправлено на сверку и не изменило состояние аренды")
	case errors.Is(err, containers.ErrDuplicate):
		h.renderLeaseFormError(w, r, number, role, forms, formKey, http.StatusConflict, "Такая запись уже существует")
	case errors.Is(err, domain.ErrBadPeriod):
		h.renderLeaseFormError(w, r, number, role, forms, formKey, http.StatusBadRequest, "Дата возврата не может быть раньше даты выдачи")
	case errors.Is(err, leases.ErrInvalid), errors.Is(err, domain.ErrInvalidTerms), errors.Is(err, containers.ErrInvalid):
		h.renderLeaseFormError(w, r, number, role, forms, formKey, http.StatusBadRequest, "Проверьте данные формы аренды")
	default:
		WriteAuthError(w, fmt.Errorf("lease command: %w", err))
	}
}

func parseISODate(raw string) (time.Time, error) {
	d, err := time.Parse("2006-01-02", strings.TrimSpace(raw))
	if err != nil {
		return time.Time{}, err
	}
	return time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC), nil
}

func accrualKindLabel(kind string) string {
	switch kind {
	case "ORIGINAL":
		return "Исходное"
	case "ADJUSTMENT":
		return "Корректировка"
	default:
		return kind
	}
}

func dayRuleLabel(rule domain.DayRule) string {
	switch rule {
	case domain.DayRuleReturnDayFree:
		return "День возврата не оплачивается"
	case domain.DayRuleBothEdgeDays:
		return "Оба граничных дня"
	default:
		return string(rule)
	}
}

func vatModeLabel(mode domain.TaxMode) string {
	switch mode {
	case domain.TaxModeVATOnTop:
		return "НДС сверху"
	case domain.TaxModeVATIncluded:
		return "НДС включён"
	default:
		return string(mode)
	}
}

func formatAccrualPeriod(dateFrom, dateToExclusive time.Time, periodDays int, rule domain.DayRule) string {
	from := dateFrom.Format("2006-01-02")
	if periodDays == 0 {
		return fmt.Sprintf("%s (0 дн.)", from)
	}
	if rule == domain.DayRuleBothEdgeDays {
		lastInc := dateToExclusive.AddDate(0, 0, -1).Format("2006-01-02")
		if lastInc == from {
			return fmt.Sprintf("%s (1 дн., вкл.)", from)
		}
		return fmt.Sprintf("%s — %s (вкл.)", from, lastInc)
	}
	return fmt.Sprintf("%s — %s (до возврата)", from, dateToExclusive.Format("2006-01-02"))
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
