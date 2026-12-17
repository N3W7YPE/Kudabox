package web

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"kudabox/internal/containers"
	"kudabox/internal/domain"
	"kudabox/internal/imports"
)

//go:embed templates/layout.html templates/import_events.html
var importEventsTemplateFS embed.FS

const importEventsTemplatePath = "templates/import_events.html"

const (
	// eventsMultipartOverheadAllowance отделяет лимит файла XLSX от общего
	// лимита тела multipart-запроса: границы, заголовки частей и служебные
	// поля формы не должны уменьшать допустимый размер самого файла.
	eventsMultipartOverheadAllowance int64 = 1 << 20
	// eventsMultipartParseMemory ограничивает память, которую
	// ParseMultipartForm держит в RAM; более крупные части идут через файлы.
	eventsMultipartParseMemory int64 = 1 << 20
)

// eventsRequestBodyLimit возвращает предел тела multipart-запроса с запасом
// на служебную оболочку вокруг файла XLSX.
func eventsRequestBodyLimit(fileLimit int64) int64 {
	const maxInt64 = int64(^uint64(0) >> 1)
	if fileLimit <= 0 {
		return eventsMultipartOverheadAllowance
	}
	if fileLimit > maxInt64-eventsMultipartOverheadAllowance {
		return maxInt64
	}
	return fileLimit + eventsMultipartOverheadAllowance
}

// EventsImportHandler реализует загрузку событий v1, подтверждение и разбор конфликтов.
type EventsImportHandler struct {
	// Importer выполняет серверные операции импорта и решений по конфликтам.
	Importer *imports.EventsImporter
	// CurrentAuthor возвращает ID и роль текущего сотрудника для запроса.
	CurrentAuthor func(r *http.Request) (id int64, role string, err error)
	// Limit задает лимиты загрузки.
	Limit imports.RowLimit
	tmpl  *template.Template
}

// NewEventsImportHandler создает обработчик с внедренными зависимостями.
func NewEventsImportHandler(importer *imports.EventsImporter, currentAuthor func(r *http.Request) (int64, string, error)) (*EventsImportHandler, error) {
	if importer == nil {
		return nil, errors.New("web: events import handler requires importer")
	}
	if currentAuthor == nil {
		return nil, errors.New("web: events import handler requires current author resolver")
	}
	tmpl, err := template.New("layout").ParseFS(importEventsTemplateFS, "templates/layout.html", importEventsTemplatePath)
	if err != nil {
		return nil, fmt.Errorf("parse import events template: %w", err)
	}
	return &EventsImportHandler{
		Importer:      importer,
		CurrentAuthor: currentAuthor,
		Limit:         imports.DefaultRowLimit(),
		tmpl:          tmpl,
	}, nil
}

// RegisterRoutes регистрирует маршруты импорта событий и решений по конфликтам.
func (h *EventsImportHandler) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /imports/events", h.handleEventsForm)
	mux.HandleFunc("POST /imports/events/preview", h.handleEventsPreview)
	mux.HandleFunc("POST /imports/events/confirm", h.handleEventsConfirm)
	mux.HandleFunc("POST /reviews/{id}/accept", h.handleReviewAccept)
	mux.HandleFunc("POST /reviews/{id}/reject", h.handleReviewReject)
}

// Handler возвращает http.Handler с зарегистрированными маршрутами.
func (h *EventsImportHandler) Handler() http.Handler {
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	return mux
}

type importEventsRowView struct {
	RowID                     int64
	RowNo                     int
	SourceRowID               string
	ContainerNumberRaw        string
	ContainerNumberNormalized string
	EventType                 string
	PlannedOrActual           string
	FactDate                  string
	Facility                  string
	LoadStatus                string
	TripNumber                string
	Reason                    string
	Status                    string
	StatusLabel               string
	ParseReason               string
	Selected                  bool
}

type importEventsOutcomeView struct {
	RowID             int64
	RowNo             int
	Status            string
	StatusLabel       string
	Reason            string
	ContainerID       *int64
	EventID           *int64
	ReviewID          *int64
	ReviewStatus      string
	ReviewStatusLabel string
	ReviewRejectOnly  bool
}

type importEventsPage struct {
	Title        string
	Shell        shellData
	Stage        string
	Error        string
	CSRFToken    string
	Message      string
	Producer     string
	MaxBytesMB   int64
	MaxRows      int
	BatchID      int64
	FileName     string
	FileSHA256   string
	Headers      []string
	Rows         []importEventsRowView
	StatusCounts []importStatusCount
	Outcomes     []importEventsOutcomeView
	Facilities   []imports.Facility
	ReturnTo     string
}

func eventsStatusLabel(status string) string {
	switch status {
	case imports.StatusOK, "ready":
		return "Готова"
	case imports.StatusCreated:
		return "Создана"
	case imports.StatusDuplicate:
		return "Дубль"
	case imports.StatusConflict:
		return "Конфликт"
	case imports.StatusError:
		return "Ошибка"
	case imports.StatusInvalid:
		return "Некорректная строка"
	case imports.StatusNotProcessed:
		return "Не обработана"
	default:
		return status
	}
}

func eventsReviewStatusLabel(status string) string {
	switch status {
	case "pending":
		return "Ожидает решения"
	case "":
		return "Статус недоступен"
	case "accepted":
		return "Принято"
	case "rejected":
		return "Отклонено"
	default:
		return status
	}
}

func (h *EventsImportHandler) newPage(r *http.Request, role, stage string) importEventsPage {
	maxMB := (h.Limit.MaxBytes + (1 << 20) - 1) >> 20
	if maxMB < 1 {
		maxMB = 1
	}
	csrf := optionalCSRFToken(r)
	return importEventsPage{
		Title:      "Импорт событий контейнеров",
		Shell:      shellDataFor(role, ruRole(role), csrf, cookieTheme(r), nil),
		Stage:      stage,
		CSRFToken:  csrf,
		Producer:   imports.DefaultEventsProducer,
		MaxBytesMB: maxMB,
		MaxRows:    h.Limit.MaxRows,
		Headers:    append([]string(nil), imports.EventsHeader...),
	}
}

func (h *EventsImportHandler) newErrorPage(r *http.Request, stage string) importEventsPage {
	page := h.newPage(r, "", stage)
	page.Shell.ShowShell = false
	page.Shell.ShowLogout = false
	page.Shell.IncludeSurveyJS = false
	return page
}

func (h *EventsImportHandler) render(w http.ResponseWriter, status int, page importEventsPage) {
	if status == http.StatusForbidden {
		page.Stage = "error"
	}
	if status == http.StatusForbidden || page.Stage == "error" || page.Error != "" {
		page.Shell.ShowShell = false
		page.Shell.ShowLogout = false
		page.Shell.IncludeSurveyJS = false
	}
	var buf bytes.Buffer
	if err := h.tmpl.ExecuteTemplate(&buf, "layout", page); err != nil {
		http.Error(w, "Не удалось сформировать страницу импорта событий.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

func (h *EventsImportHandler) renderError(w http.ResponseWriter, r *http.Request, status int, stage, message string) {
	h.renderErrorWithReturn(w, r, status, stage, message, "")
}

func (h *EventsImportHandler) renderErrorWithReturn(w http.ResponseWriter, r *http.Request, status int, stage, message, returnTo string) {
	page := h.newErrorPage(r, stage)
	page.Error = message
	page.ReturnTo = returnTo
	h.render(w, status, page)
}

func (h *EventsImportHandler) dispatcherAuthor(w http.ResponseWriter, r *http.Request) (int64, string, bool) {
	id, role, err := h.CurrentAuthor(r)
	if err != nil || id <= 0 {
		http.Error(w, "Требуется вход.", http.StatusUnauthorized)
		return 0, "", false
	}
	if role != "dispatcher" {
		h.renderError(w, r, http.StatusForbidden, "error", "Недостаточно прав: импорт событий и разбор конфликтов доступны только диспетчеру.")
		return 0, "", false
	}
	return id, role, true
}

func (h *EventsImportHandler) renderServiceError(w http.ResponseWriter, r *http.Request, stage string, err error) {
	h.renderServiceErrorWithReturn(w, r, stage, err, "")
}

func (h *EventsImportHandler) renderServiceErrorWithReturn(w http.ResponseWriter, r *http.Request, stage string, err error, returnTo string) {
	status := http.StatusInternalServerError
	message := "Не удалось выполнить операцию импорта событий. Повторите попытку."
	var fieldErr imports.CorrectionFieldError
	var rejectOnlyErr imports.ReviewRejectOnlyError
	switch {
	case errors.As(err, &rejectOnlyErr):
		status = http.StatusBadRequest
		message = "Конфликт external_id между контейнерами можно только отклонить; принятие недоступно."
	case errors.As(err, &fieldErr):
		status = http.StatusBadRequest
		message = fmt.Sprintf("Ошибка валидации коррекции: недопустимое поле %q.", fieldErr.Field)
	case errors.Is(err, imports.ErrForbidden):
		stage = "error"
		status = http.StatusForbidden
		if strings.Contains(err.Error(), "is not an operational event") || strings.Contains(err.Error(), "cannot be rejected operationally") {
			message = "Принятие данной записи через операционную сверку недоступно (разрешено только отклонение)."
		} else {
			message = "Недостаточно прав: импорт событий и разбор конфликтов доступны только диспетчеру."
		}
	case errors.Is(err, containers.ErrNotFound), errors.Is(err, imports.ErrBatchNotFound):
		status = http.StatusNotFound
		message = "Загрузка или запись конфликта не найдена."
	case errors.Is(err, containers.ErrReviewDecided), errors.Is(err, containers.ErrConflict):
		status = http.StatusConflict
		message = "Запись конфликта уже разобрана или конфликтует с текущим состоянием."
	case errors.Is(err, imports.ErrLayout):
		status = http.StatusBadRequest
		message = "Заголовок файла не совпадает с фиксированным шаблоном событий v1."
	case errors.Is(err, imports.ErrLimit):
		status = http.StatusBadRequest
		message = fmt.Sprintf("Превышен лимит импорта: файл до %d МБ, строк до %d, листов до %d.",
			(h.Limit.MaxBytes+(1<<20)-1)>>20, h.Limit.MaxRows, h.Limit.MaxSheets)
	case errors.Is(err, imports.ErrInvalidFileHash), errors.Is(err, imports.ErrInvalidProducer),
		errors.Is(err, imports.ErrBatchKind), errors.Is(err, imports.ErrRowNotInBatch),
		errors.Is(err, containers.ErrInvalid):
		status = http.StatusBadRequest
		message = "Некорректные данные загрузки, строки или решения по конфликту."
	}
	h.renderErrorWithReturn(w, r, status, stage, message, returnTo)
}

func formatEventFactDate(row imports.StagedEventRow) string {
	if row.FactDate.IsZero() {
		return ""
	}
	if row.DateOnly {
		return row.FactDate.UTC().Format("2006-01-02")
	}
	return row.FactDate.UTC().Format("2006-01-02 15:04 UTC")
}

func (h *EventsImportHandler) handleEventsForm(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.tmpl == nil || h.Importer == nil || h.CurrentAuthor == nil {
		http.Error(w, "Импорт событий недоступен.", http.StatusInternalServerError)
		return
	}
	_, role, ok := h.dispatcherAuthor(w, r)
	if !ok {
		return
	}
	h.render(w, http.StatusOK, h.newPage(r, role, "upload"))
}

func (h *EventsImportHandler) handleEventsPreview(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.tmpl == nil || h.Importer == nil || h.CurrentAuthor == nil {
		http.Error(w, "Импорт событий недоступен.", http.StatusInternalServerError)
		return
	}
	authorID, role, ok := h.dispatcherAuthor(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, eventsRequestBodyLimit(h.Limit.MaxBytes))
	if err := r.ParseMultipartForm(eventsMultipartParseMemory); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			h.renderError(w, r, http.StatusRequestEntityTooLarge, "upload", fmt.Sprintf("Файл больше %d МБ.", (h.Limit.MaxBytes+(1<<20)-1)>>20))
		} else {
			h.renderError(w, r, http.StatusBadRequest, "upload", "Форма загрузки повреждена.")
		}
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		h.renderError(w, r, http.StatusBadRequest, "upload", "Выберите файл XLSX.")
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, h.Limit.MaxBytes+1))
	if err != nil {
		h.renderError(w, r, http.StatusBadRequest, "upload", "Не удалось прочитать файл.")
		return
	}
	if int64(len(data)) > h.Limit.MaxBytes {
		h.renderError(w, r, http.StatusRequestEntityTooLarge, "upload", fmt.Sprintf("Файл больше %d МБ.", (h.Limit.MaxBytes+(1<<20)-1)>>20))
		return
	}
	if len(data) == 0 {
		h.renderError(w, r, http.StatusBadRequest, "upload", "Файл пуст.")
		return
	}
	producer := imports.DefaultEventsProducer
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])
	rows, err := imports.ParseEvents(bytes.NewReader(data), h.Limit)
	if err != nil {
		h.renderServiceError(w, r, "upload", err)
		return
	}
	batchID, err := h.Importer.StageEvents(r.Context(), header.Filename, hash, producer, rows, authorID)
	if err != nil {
		h.renderServiceError(w, r, "upload", err)
		return
	}
	staged, err := h.Importer.EventsBatchRows(r.Context(), batchID, authorID)
	if err != nil {
		h.renderServiceError(w, r, "preview", err)
		return
	}
	page := h.newPage(r, role, "preview")
	page.BatchID = batchID
	page.FileName = header.Filename
	page.FileSHA256 = hash
	page.Producer = producer
	statuses := make([]string, 0, len(staged))
	for _, row := range staged {
		statuses = append(statuses, row.Status)
		page.Rows = append(page.Rows, importEventsRowView{
			RowID:                     row.RowID,
			RowNo:                     row.RowNo,
			SourceRowID:               row.SourceRowID,
			ContainerNumberRaw:        row.ContainerNumberRaw,
			ContainerNumberNormalized: row.ContainerNumberNormalized,
			EventType:                 row.EventType,
			PlannedOrActual:           row.PlannedOrActual,
			FactDate:                  formatEventFactDate(row),
			Facility:                  row.Facility,
			LoadStatus:                row.LoadStatus,
			TripNumber:                row.TripNumber,
			Reason:                    row.Reason,
			Status:                    row.Status,
			StatusLabel:               eventsStatusLabel(row.Status),
			ParseReason:               row.ParseReason,
			Selected:                  row.Status == imports.StatusOK,
		})
	}
	page.StatusCounts = importStatusCounts(statuses)
	h.render(w, http.StatusOK, page)
}

func (h *EventsImportHandler) handleEventsConfirm(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.tmpl == nil || h.Importer == nil || h.CurrentAuthor == nil {
		http.Error(w, "Импорт событий недоступен.", http.StatusInternalServerError)
		return
	}
	authorID, role, ok := h.dispatcherAuthor(w, r)
	if !ok {
		return
	}
	if err := r.ParseForm(); err != nil {
		h.renderError(w, r, http.StatusBadRequest, "upload", "Некорректная форма подтверждения.")
		return
	}
	batchID, err := strconv.ParseInt(strings.TrimSpace(r.FormValue("batch_id")), 10, 64)
	if err != nil || batchID <= 0 {
		h.renderError(w, r, http.StatusBadRequest, "upload", "Не указан номер загрузки.")
		return
	}
	rawIDs := r.Form["row_ids"]
	if len(rawIDs) == 0 {
		rawIDs = r.Form["row_id"]
	}
	rowIDs := make([]int64, 0, len(rawIDs))
	for _, raw := range rawIDs {
		id, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
		if err != nil || id <= 0 {
			h.renderError(w, r, http.StatusBadRequest, "upload", "Некорректный список выбранных строк.")
			return
		}
		rowIDs = append(rowIDs, id)
	}
	outcomes, err := h.Importer.ConfirmEvents(r.Context(), batchID, rowIDs, authorID)
	if err != nil {
		h.renderServiceError(w, r, "upload", err)
		return
	}
	page := h.newPage(r, role, "confirm")
	page.BatchID = batchID
	for _, outcome := range outcomes {
		page.Outcomes = append(page.Outcomes, importEventsOutcomeView{
			RowID:             outcome.RowID,
			RowNo:             outcome.RowNo,
			Status:            outcome.Status,
			StatusLabel:       eventsStatusLabel(outcome.Status),
			Reason:            outcome.Reason,
			ContainerID:       outcome.ContainerID,
			EventID:           outcome.EventID,
			ReviewID:          outcome.ReviewID,
			ReviewStatus:      outcome.ReviewStatus,
			ReviewStatusLabel: eventsReviewStatusLabel(outcome.ReviewStatus),
			ReviewRejectOnly:  outcome.ReviewRejectOnly,
		})
	}
	for _, outcome := range page.Outcomes {
		if outcome.ReviewID != nil && outcome.ReviewStatus == "pending" && !outcome.ReviewRejectOnly {
			facilities, err := h.Importer.Facilities(r.Context())
			if err != nil {
				h.renderServiceError(w, r, "confirm", err)
				return
			}
			page.Facilities = facilities
			break
		}
	}
	h.render(w, http.StatusOK, page)
}

func parseEventReviewID(r *http.Request) (int64, bool) {
	raw := strings.TrimSpace(r.PathValue("id"))
	id, err := strconv.ParseInt(raw, 10, 64)
	return id, err == nil && id > 0
}

type structuredCorrectionFormError struct {
	Field  string
	Reason string
}

func (e structuredCorrectionFormError) Error() string {
	return fmt.Sprintf("Некорректное поле %q: %s", e.Field, e.Reason)
}

func parseOptionalCorrectionFacilityID(raw string) (*int64, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	id, err := strconv.ParseInt(trimmed, 10, 64)
	if err != nil || id <= 0 {
		return nil, errors.New("ожидается положительный целочисленный ID")
	}
	return &id, nil
}

func buildStructuredCorrectionPayload(r *http.Request) (json.RawMessage, error) {
	targetID, err := strconv.ParseInt(strings.TrimSpace(r.FormValue("target_event_id")), 10, 64)
	if err != nil || targetID <= 0 {
		return nil, structuredCorrectionFormError{Field: "target_event_id", Reason: "ожидается положительное целое число"}
	}
	locationMode := strings.TrimSpace(r.FormValue("location_mode"))
	switch locationMode {
	case "unknown", "at_facility", "in_transit":
	default:
		return nil, structuredCorrectionFormError{Field: "location_mode", Reason: "ожидается unknown, at_facility или in_transit"}
	}
	facilityID, err := parseOptionalCorrectionFacilityID(r.FormValue("facility_id"))
	if err != nil {
		return nil, structuredCorrectionFormError{Field: "facility_id", Reason: err.Error()}
	}
	if locationMode == "at_facility" {
		if facilityID == nil {
			return nil, structuredCorrectionFormError{Field: "facility_id", Reason: "обязательно при location_mode=at_facility"}
		}
	} else if facilityID != nil {
		return nil, structuredCorrectionFormError{Field: "facility_id", Reason: "должно быть пустым при location_mode != at_facility"}
	}
	lastFacilityID, err := parseOptionalCorrectionFacilityID(r.FormValue("last_facility_id"))
	if err != nil {
		return nil, structuredCorrectionFormError{Field: "last_facility_id", Reason: err.Error()}
	}
	loadStatus := strings.TrimSpace(r.FormValue("load_status"))
	switch loadStatus {
	case "full", "empty", "unknown":
	default:
		return nil, structuredCorrectionFormError{Field: "load_status", Reason: "ожидается full, empty или unknown"}
	}
	tripStatus := strings.TrimSpace(r.FormValue("trip_status"))
	switch tripStatus {
	case "none", "active":
	default:
		return nil, structuredCorrectionFormError{Field: "trip_status", Reason: "ожидается none или active"}
	}
	tripNumber := strings.TrimSpace(r.FormValue("trip_number"))
	if tripStatus == "active" {
		if tripNumber == "" {
			return nil, structuredCorrectionFormError{Field: "trip_number", Reason: "обязателен при trip_status=active"}
		}
	} else if tripNumber != "" {
		return nil, structuredCorrectionFormError{Field: "trip_number", Reason: "должно быть пустым при trip_status != active"}
	}
	payload, err := json.Marshal(map[string]any{
		"target_event_id":  targetID,
		"location_mode":    locationMode,
		"facility_id":      facilityID,
		"last_facility_id": lastFacilityID,
		"load_status":      loadStatus,
		"trip_status":      tripStatus,
		"trip_number":      tripNumber,
	})
	if err != nil {
		return nil, fmt.Errorf("encode structured correction payload: %w", err)
	}
	return payload, nil
}

func (h *EventsImportHandler) handleReviewAccept(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.tmpl == nil || h.Importer == nil || h.CurrentAuthor == nil {
		http.Error(w, "Разбор конфликтов недоступен.", http.StatusInternalServerError)
		return
	}
	authorID, role, ok := h.dispatcherAuthor(w, r)
	if !ok {
		return
	}
	reviewID, ok := parseEventReviewID(r)
	if !ok {
		h.renderError(w, r, http.StatusBadRequest, "review", "Некорректный номер записи конфликта.")
		return
	}
	if err := r.ParseForm(); err != nil {
		h.renderError(w, r, http.StatusBadRequest, "review", "Некорректная форма решения.")
		return
	}
	if _, present := r.Form["tech_condition"]; present {
		h.renderServiceError(w, r, "review", imports.CorrectionFieldError{Field: "tech_condition"})
		return
	}
	reason := r.FormValue("reason")
	correction := strings.TrimSpace(r.FormValue("correction_payload"))
	var correctionPayload json.RawMessage
	if correction != "" {
		correctionPayload = json.RawMessage(correction)
	} else {
		payload, err := buildStructuredCorrectionPayload(r)
		if err != nil {
			var fieldErr structuredCorrectionFormError
			if errors.As(err, &fieldErr) {
				h.renderError(w, r, http.StatusBadRequest, "review", fieldErr.Error())
			} else {
				h.renderServiceError(w, r, "review", err)
			}
			return
		}
		correctionPayload = payload
	}
	if err := h.Importer.AcceptReview(r.Context(), reviewID, authorID, role, reason, correctionPayload); err != nil {
		h.renderServiceError(w, r, "review", err)
		return
	}
	setFlash(w, r, "review_saved")
	page := h.newPage(r, role, "review")
	page.Message = fmt.Sprintf("Решение по записи конфликта №%d сохранено.", reviewID)
	h.render(w, http.StatusOK, page)
}

func (h *EventsImportHandler) handleReviewReject(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.tmpl == nil || h.Importer == nil || h.CurrentAuthor == nil {
		http.Error(w, "Разбор конфликтов недоступен.", http.StatusInternalServerError)
		return
	}
	authorID, role, ok := h.dispatcherAuthor(w, r)
	if !ok {
		return
	}
	reviewID, ok := parseEventReviewID(r)
	if !ok {
		h.renderError(w, r, http.StatusBadRequest, "review", "Некорректный номер записи конфликта.")
		return
	}
	if err := r.ParseForm(); err != nil {
		h.renderError(w, r, http.StatusBadRequest, "review", "Некорректная форма решения.")
		return
	}
	returnTo := safeContainerCardReturnPath(r.PostFormValue("return_to"))
	reason := r.FormValue("reason")
	if err := h.Importer.RejectReview(r.Context(), reviewID, authorID, role, reason); err != nil {
		h.renderServiceErrorWithReturn(w, r, "review", err, returnTo)
		return
	}
	setFlash(w, r, "review_saved")
	if returnTo != "" {
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, returnTo, http.StatusSeeOther)
		return
	}
	page := h.newPage(r, role, "review")
	page.Message = fmt.Sprintf("Запись конфликта №%d отклонена.", reviewID)
	h.render(w, http.StatusOK, page)
}

func safeContainerCardReturnPath(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "/containers/") {
		return ""
	}
	rest := strings.TrimPrefix(trimmed, "/containers/")
	if rest == "" || strings.ContainsAny(rest, "/\\?#") {
		return ""
	}
	decoded, err := url.PathUnescape(rest)
	if err != nil || strings.ContainsAny(decoded, "/\\?#") {
		return ""
	}
	num := domain.Normalize(decoded)
	if num == "" {
		return ""
	}
	for _, r := range num {
		if !((r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')) {
			return ""
		}
	}
	return "/containers/" + url.PathEscape(num)
}
