package web

import (
	"bytes"
	"context"
	"embed"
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
	"kudabox/internal/inspections"
	"kudabox/internal/photos"
)

//go:embed templates/layout.html templates/survey_form.html
var surveyTemplateFiles embed.FS

var surveyFormTemplate = template.Must(template.ParseFS(
	surveyTemplateFiles, "templates/layout.html", "templates/survey_form.html"))

const (
	surveyMultipartOverhead int64 = 1 << 20
	surveyMultipartMemory   int64 = 1 << 20
)

type surveyHandlers struct {
	db          *pgxpool.Pool
	store       *containers.Store
	gateway     *containers.Gateway
	photos      *photos.Store
	inspections *inspections.Store
	cards       *containerHandlers
}

func newSurveyHandlers(deps Deps, cards *containerHandlers) *surveyHandlers {
	db := deps.DB
	cStore := deps.Store
	if cStore == nil && db != nil {
		cStore = containers.NewStore(db)
	}
	gw := deps.Gateway
	if gw == nil && db != nil {
		gw = containers.NewGateway(db, cStore)
	}
	photoStore := photos.NewStore(deps.PhotoDir)
	iStore := inspections.NewStore(db, gw, cStore, photoStore)
	if cards == nil {
		cards = newContainerHandlers(deps)
	}
	return &surveyHandlers{
		db:          db,
		store:       cStore,
		gateway:     gw,
		photos:      photoStore,
		inspections: iStore,
		cards:       cards,
	}
}

func (h *surveyHandlers) available() bool {
	return h != nil && h.db != nil && h.store != nil && h.gateway != nil &&
		h.photos != nil && h.photos.Dir() != "" && h.inspections != nil
}

type surveyFormState struct {
	Submitted     bool
	ReturnEventID int64
	Verdict       string
	DamageType    string
	CedexCode     string
	Description   string
}

type surveyPageData struct {
	Title              string
	Shell              shellData
	Number             string
	RoleLabel          string
	CSRFToken          string
	FormToken          string
	OperationVersion   int64
	ReturnEventID      int64
	ReturnEventDisplay string
	Error              string
	Eligible           bool
	Form               surveyFormState
	PhotoMaxMB         int
}

func (h *surveyHandlers) handleSurveyForm(w http.ResponseWriter, r *http.Request) {
	if !h.available() {
		WriteAuthError(w, ErrAuthUnavailable)
		return
	}
	_, role, err := CurrentAuthor(r)
	if err != nil {
		WriteAuthError(w, err)
		return
	}
	number := normalizeSurveyContainerNumber(r)
	if number == "" {
		http.NotFound(w, r)
		return
	}
	containerID, err := h.lookupContainerID(r.Context(), number)
	if err != nil {
		if errors.Is(err, containers.ErrNotFound) || errors.Is(err, pgx.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		WriteAuthError(w, fmt.Errorf("lookup container for survey: %w", err))
		return
	}
	if err := authorizeSurveyRead(r, containerID); err != nil {
		WriteAuthError(w, err)
		return
	}

	page, eligible, found, err := h.buildSurveyPage(r.Context(), r, containerID, number, role, surveyFormState{}, "", false)
	if err != nil {
		WriteAuthError(w, fmt.Errorf("load survey form: %w", err))
		return
	}
	if !found {
		http.NotFound(w, r)
		return
	}
	if !eligible {
		page.Eligible = false
		page.Error = "Осмотр недоступен: контейнер не ожидает осмотра или подтверждённый возврат не найден."
		renderSurveyPage(w, http.StatusConflict, page)
		return
	}
	renderSurveyPage(w, http.StatusOK, page)
}

func (h *surveyHandlers) handleSurveyPost(w http.ResponseWriter, r *http.Request) {
	if !h.available() {
		WriteAuthError(w, ErrAuthUnavailable)
		return
	}
	authorID, role, err := CurrentAuthor(r)
	if err != nil {
		WriteAuthError(w, err)
		return
	}
	number := normalizeSurveyContainerNumber(r)
	if number == "" {
		http.NotFound(w, r)
		return
	}
	containerID, err := h.lookupContainerID(r.Context(), number)
	if err != nil {
		if errors.Is(err, containers.ErrNotFound) || errors.Is(err, pgx.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		WriteAuthError(w, fmt.Errorf("lookup container for survey: %w", err))
		return
	}
	if err := authorizeSurveyRead(r, containerID); err != nil {
		WriteAuthError(w, err)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, photos.MaxBytes+surveyMultipartOverhead)
	if err := r.ParseMultipartForm(surveyMultipartMemory); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			h.renderSurveyError(w, r, containerID, number, role, surveyFormState{}, "", http.StatusRequestEntityTooLarge,
				"Фото слишком большое: допустимый размер — до 10 МБ.")
			return
		}
		h.renderSurveyError(w, r, containerID, number, role, surveyFormState{}, "", http.StatusBadRequest,
			"Форма загрузки повреждена. Выберите фото и отправьте форму ещё раз.")
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}

	formTokenRaw := multipartValue(r, "form_token")
	form := surveyFormState{
		Submitted:   true,
		Verdict:     strings.ToLower(multipartValue(r, "verdict")),
		DamageType:  multipartValue(r, "damage_type"),
		CedexCode:   multipartValue(r, "cedex_code"),
		Description: multipartValue(r, "description"),
	}
	renderInputError := func(status int, message string) {
		safeToken := ""
		if raw := strings.TrimSpace(formTokenRaw); raw != "" {
			if normalized, tokenErr := normalizedFormToken(raw); tokenErr == nil {
				safeToken = normalized
			}
		}
		h.renderSurveyError(w, r, containerID, number, role, form, safeToken, status, message)
	}

	if rawReturn := multipartValue(r, "return_event_id"); rawReturn == "" {
		renderInputError(http.StatusBadRequest, "Не указан подтверждённый возврат для осмотра. Обновите форму из карточки.")
		return
	} else if id, err := strconv.ParseInt(rawReturn, 10, 64); err != nil || id <= 0 {
		renderInputError(http.StatusBadRequest, "Некорректный идентификатор возврата. Обновите форму из карточки.")
		return
	} else {
		form.ReturnEventID = id
	}
	if form.Verdict == "" {
		renderInputError(http.StatusBadRequest, "Выберите вердикт осмотра.")
		return
	}
	switch form.Verdict {
	case "wear", "damage", "bad_repair":
	default:
		renderInputError(http.StatusBadRequest, "Выберите вердикт осмотра.")
		return
	}
	if len(form.DamageType) > 256 || len(form.CedexCode) > 256 || len(form.Description) > 4000 {
		renderInputError(http.StatusBadRequest, "Проверьте длину полей осмотра.")
		return
	}

	if formTokenRaw == "" {
		renderInputError(http.StatusBadRequest, "Не указан токен формы. Обновите форму и повторите отправку.")
		return
	}
	operationToken, tokenErr := normalizedFormToken(formTokenRaw)
	if tokenErr != nil {
		renderInputError(http.StatusBadRequest, "Некорректный токен формы. Обновите форму и повторите отправку.")
		return
	}

	versionRaw := strings.TrimSpace(r.Header.Get(OperationVersionHeader))
	if versionRaw == "" {
		versionRaw = multipartValue(r, "operation_version")
	}
	version, err := strconv.ParseInt(versionRaw, 10, 64)
	if err != nil || version < 0 {
		renderInputError(http.StatusBadRequest, "Некорректный токен операции. Обновите форму и повторите отправку.")
		return
	}

	file, _, err := r.FormFile("photo")
	if err != nil {
		renderInputError(http.StatusBadRequest, "Выберите фото осмотра (JPEG или PNG, до 10 МБ).")
		return
	}
	defer file.Close()

	tmpPath, err := h.photos.SaveTemp(file, photos.MaxBytes)
	if err != nil {
		status := http.StatusBadRequest
		message := "Не удалось сохранить фото. Выберите корректное изображение JPEG или PNG."
		switch {
		case errors.Is(err, photos.ErrImageTooLarge):
			status = http.StatusRequestEntityTooLarge
			message = "Фото больше 10 МБ. Выберите файл меньшего размера."
		case errors.Is(err, photos.ErrUnsupportedImage):
			message = err.Error()
		case errors.Is(err, photos.ErrTooManyPixels):
			message = "Изображение слишком большое по числу пикселей. Уменьшите фото и повторите."
		case errors.Is(err, photos.ErrInvalidImage):
			message = "Файл не является корректным изображением JPEG или PNG."
		default:
			status = http.StatusInternalServerError
			message = "Не удалось обработать фото. Повторите попытку."
		}
		renderInputError(status, message)
		return
	}
	defer func() {
		_ = h.photos.DiscardTemp(tmpPath)
	}()

	opts := inspections.SurveyOptions{
		BeforeWrite: func(ctx context.Context, tx *containers.Tx, locked containers.Container) error {
			if locked.ContainerNumber != number {
				return fmt.Errorf("%w: container number mismatch", containers.ErrInvalid)
			}
			if err := authorizeCommandActor(ctx, tx, authorID, ActionCompleteSurvey, locked.ID, locked.ID); err != nil {
				return err
			}
			return authorizeCommandActor(ctx, tx, authorID, ActionUploadPhoto, locked.ID, locked.ID)
		},
		CheckFresh: func(ctx context.Context, tx *containers.Tx, locked containers.Container) error {
			var currentVersion int64
			if err := tx.QueryRow(ctx, `
				SELECT COALESCE((SELECT version FROM container_state WHERE container_id = $1), 0)`,
				locked.ID).Scan(&currentVersion); err != nil {
				return fmt.Errorf("load current operation version: %w", err)
			}
			return ValidateOperationToken(OperationToken{Version: version}, currentVersion)
		},
	}

	_, err = h.inspections.CreateSurveyWithOptions(
		r.Context(), containerID, form.ReturnEventID, form.Verdict,
		form.DamageType, form.CedexCode, form.Description,
		authorID, operationToken, tmpPath, opts,
	)
	if err != nil {
		switch {
		case errors.Is(err, ErrForbidden), errors.Is(err, ErrUnauthenticated), errors.Is(err, ErrAuthUnavailable):
			WriteAuthError(w, err)
		case errors.Is(err, ErrStaleOperation):
			h.renderSurveyError(w, r, containerID, number, role, form, operationToken, http.StatusConflict,
				"Форма устарела: состояние контейнера изменилось. Проверьте данные и отправьте форму снова.")
		case errors.Is(err, ErrInvalidOperationToken):
			h.renderSurveyError(w, r, containerID, number, role, form, operationToken, http.StatusBadRequest,
				"Некорректный токен операции. Обновите форму и повторите отправку.")
		case errors.Is(err, inspections.ErrOperationConflict):
			h.renderSurveyError(w, r, containerID, number, role, form, operationToken, http.StatusConflict,
				"Эта операция осмотра уже выполнена с другими данными. Обновите карточку контейнера.")
		case errors.Is(err, inspections.ErrSurveyConflict):
			h.renderSurveyError(w, r, containerID, number, role, form, operationToken, http.StatusConflict,
				"Осмотр недоступен: контейнер не ожидает осмотра или подтверждённый возврат не совпадает с текущим состоянием.")
		case errors.Is(err, inspections.ErrInvalid), errors.Is(err, containers.ErrInvalid):
			h.renderSurveyError(w, r, containerID, number, role, form, operationToken, http.StatusBadRequest,
				"Проверьте данные осмотра.")
		case errors.Is(err, containers.ErrConflict):
			h.renderSurveyError(w, r, containerID, number, role, form, operationToken, http.StatusConflict,
				"Запись осмотра требует сверки и не изменила состояние контейнера.")
		case errors.Is(err, containers.ErrDuplicate):
			h.renderSurveyError(w, r, containerID, number, role, form, operationToken, http.StatusConflict,
				"Такая запись осмотра уже существует.")
		case errors.Is(err, containers.ErrNotFound):
			http.NotFound(w, r)
		default:
			WriteAuthError(w, fmt.Errorf("survey command: %w", err))
		}
		return
	}

	setFlash(w, r, "survey_saved")
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("HX-Request")), "true") {
		w.Header().Set("HX-Redirect", "/containers/"+url.PathEscape(number))
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, "/containers/"+url.PathEscape(number), http.StatusSeeOther)
}

func (h *surveyHandlers) renderSurveyError(w http.ResponseWriter, r *http.Request, containerID int64, number, role string, form surveyFormState, formToken string, status int, message string) {
	page, _, found, err := h.buildSurveyPage(r.Context(), r, containerID, number, role, form, formToken, true)
	if err != nil {
		WriteAuthError(w, fmt.Errorf("load survey form for error: %w", err))
		return
	}
	if !found {
		http.NotFound(w, r)
		return
	}
	page.Error = message
	renderSurveyPage(w, status, page)
}

func (h *surveyHandlers) buildSurveyPage(ctx context.Context, r *http.Request, containerID int64, number, role string, form surveyFormState, formToken string, submitted bool) (surveyPageData, bool, bool, error) {
	var (
		numberOut     string
		techCondition string
		techEventID   *int64
		version       int64
	)
	err := h.db.QueryRow(ctx, `
		SELECT c.container_number, COALESCE(cs.tech_condition, 'unknown'),
		       cs.tech_event_id, COALESCE(cs.version, 0)
		FROM containers c
		LEFT JOIN container_state cs ON cs.container_id = c.id
		WHERE c.id = $1`, containerID).
		Scan(&numberOut, &techCondition, &techEventID, &version)
	if errors.Is(err, pgx.ErrNoRows) {
		return surveyPageData{}, false, false, nil
	}
	if err != nil {
		return surveyPageData{}, false, false, fmt.Errorf("load container for survey: %w", err)
	}

	eligible := false
	returnEventID := int64(0)
	returnEventDisplay := ""
	// The form's returnEventID comes from the current projection tech_event_id.
	// CreateSurvey re-validates it against the locked projection for new
	// surveys; exact operation_id replay is compared by payload hash before
	// projection checks.
	if techCondition == "awaiting_survey" && techEventID != nil {
		var confirmed bool
		if err := h.db.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM container_events
				WHERE id = $1 AND container_id = $2 AND event_type = 'LEASE_RETURNED'
			)`, *techEventID, containerID).Scan(&confirmed); err != nil {
			return surveyPageData{}, false, false, fmt.Errorf("check confirmed return for survey: %w", err)
		}
		if confirmed {
			eligible = true
			returnEventID = *techEventID
			var factDate time.Time
			var dateOnly bool
			if err := h.db.QueryRow(ctx, `
				SELECT fact_date, date_only FROM container_events WHERE id = $1`, *techEventID).
				Scan(&factDate, &dateOnly); err != nil {
				return surveyPageData{}, false, false, fmt.Errorf("load return event for survey: %w", err)
			}
			display, _ := formatFactTime(factDate, dateOnly)
			returnEventDisplay = display
		}
	}
	// Hidden return_event_id and operation_version always reflect the current
	// projection, including on 409 error pages, so resubmitting a corrected
	// form works. Only user-visible fields are preserved from the submission.
	form.ReturnEventID = returnEventID
	if !submitted {
		form.Verdict = ""
	}
	csrfToken, err := CSRFToken(r)
	if err != nil {
		return surveyPageData{}, false, false, err
	}
	if strings.TrimSpace(formToken) == "" {
		formToken, err = randomToken()
		if err != nil {
			return surveyPageData{}, false, false, fmt.Errorf("generate survey form token: %w", err)
		}
	}
	shell := newShellData(r)
	shell.IncludeSurveyJS = true
	page := surveyPageData{
		Title:              "Осмотр " + numberOut + " - Kudabox",
		Shell:              shell,
		Number:             numberOut,
		RoleLabel:          ruRole(role),
		CSRFToken:          csrfToken,
		FormToken:          formToken,
		OperationVersion:   version,
		ReturnEventID:      form.ReturnEventID,
		ReturnEventDisplay: returnEventDisplay,
		Eligible:           eligible,
		Form:               form,
		PhotoMaxMB:         10,
	}
	return page, eligible, true, nil
}

func (h *surveyHandlers) lookupContainerID(ctx context.Context, number string) (int64, error) {
	if h.cards != nil {
		return h.cards.lookupContainerID(ctx, number)
	}
	var containerID int64
	err := h.db.QueryRow(ctx, `SELECT id FROM containers WHERE container_number = $1`, number).Scan(&containerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("%w: container %s", containers.ErrNotFound, number)
	}
	return containerID, err
}

func normalizeSurveyContainerNumber(r *http.Request) string {
	return domain.Normalize(r.PathValue("number"))
}

func authorizeSurveyRead(r *http.Request, containerID int64) error {
	scope := RecordScope{ContainerID: containerID, ObjectContainerID: containerID}
	if err := AuthorizeRequest(r, ActionCompleteSurvey, scope); err != nil {
		return err
	}
	return AuthorizeRequest(r, ActionUploadPhoto, scope)
}

func ruSurveyVerdict(verdict string) string {
	switch verdict {
	case "wear":
		return "Нормальный износ"
	case "damage":
		return "Повреждение"
	case "bad_repair":
		return "Некачественный ремонт"
	default:
		return verdict
	}
}

func multipartValue(r *http.Request, name string) string {
	if r.MultipartForm != nil {
		if values, ok := r.MultipartForm.Value[name]; ok && len(values) > 0 {
			return strings.TrimSpace(values[len(values)-1])
		}
	}
	return strings.TrimSpace(r.PostFormValue(name))
}

func renderSurveyPage(w http.ResponseWriter, status int, data surveyPageData) {
	var buf bytes.Buffer
	if err := surveyFormTemplate.ExecuteTemplate(&buf, "layout", data); err != nil {
		http.Error(w, "Не удалось сформировать страницу осмотра.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}
