package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"kudabox/internal/containers"
	"kudabox/internal/domain"
	"kudabox/internal/inspections"
)

type repairHandlers struct {
	db          *pgxpool.Pool
	store       *containers.Store
	gateway     *containers.Gateway
	inspections *inspections.Store
	cards       *containerHandlers
}

func newRepairHandlers(deps Deps, cards *containerHandlers) *repairHandlers {
	db := deps.DB
	cStore := deps.Store
	if cStore == nil && db != nil {
		cStore = containers.NewStore(db)
	}
	gw := deps.Gateway
	if gw == nil && db != nil {
		gw = containers.NewGateway(db, cStore)
	}
	if cards == nil {
		cards = newContainerHandlers(deps)
	}
	return &repairHandlers{
		db:          db,
		store:       cStore,
		gateway:     gw,
		inspections: inspections.NewStore(db, gw, cStore, nil),
		cards:       cards,
	}
}

func (h *repairHandlers) available() bool {
	return h != nil && h.db != nil && h.store != nil && h.gateway != nil && h.inspections != nil && h.cards != nil
}

func parseRepairDateTimeInput(raw string) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, nil
	}
	if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
		return parsed.UTC(), nil
	}
	loc := operatorTimeLocation()
	for _, layout := range []string{
		"2006-01-02T15:04",
		"2006-01-02 15:04",
		"2006-01-02T15:04:05",
		"2006-01-02",
	} {
		if parsed, err := time.ParseInLocation(layout, raw, loc); err == nil {
			return parsed.UTC(), nil
		}
	}
	return time.Time{}, errors.New("invalid date/time")
}

func (h *repairHandlers) handleDispatchRepair(w http.ResponseWriter, r *http.Request) {
	if !h.available() {
		WriteAuthError(w, ErrAuthUnavailable)
		return
	}
	actorID, role, err := CurrentAuthor(r)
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
		h.renderRepairFormError(w, r, number, role, cardFormSubmission{RepairDispatch: repairDispatchFormState{Submitted: true}}, "repair-dispatch", http.StatusBadRequest, "Некорректная форма")
		return
	}

	form := repairDispatchFormState{
		Submitted:    true,
		DispatchedAt: strings.TrimSpace(r.PostFormValue("dispatched_at")),
	}
	forms := cardFormSubmission{RepairDispatch: form}
	contractorRaw := strings.TrimSpace(r.PostFormValue("contractor_facility_id"))
	contractorID, parseErr := strconv.ParseInt(contractorRaw, 10, 64)
	if parseErr != nil || contractorID <= 0 {
		h.renderRepairFormError(w, r, number, role, forms, "repair-dispatch", http.StatusBadRequest, "Выберите подрядчика")
		return
	}
	form.ContractorFacilityID = contractorID
	forms.RepairDispatch = form

	dispatchedAt, err := parseRepairDateTimeInput(form.DispatchedAt)
	if err != nil {
		h.renderRepairFormError(w, r, number, role, forms, "repair-dispatch", http.StatusBadRequest, "Укажите дату и время передачи в ремонт")
		return
	}
	operationToken, err := normalizedFormToken(strings.TrimSpace(r.PostFormValue("form_token")))
	if err != nil {
		h.renderRepairFormError(w, r, number, role, forms, "repair-dispatch", http.StatusBadRequest, "Некорректный токен формы")
		return
	}

	ctx := r.Context()
	containerID, err := h.cards.lookupContainerID(ctx, number)
	if err != nil {
		h.respondRepairCommandError(w, r, number, role, "repair-dispatch", forms, err)
		return
	}
	if err := AuthorizeRequest(r, ActionDispatchRepair, RecordScope{
		ContainerID:       containerID,
		ObjectContainerID: containerID,
	}); err != nil {
		WriteAuthError(w, err)
		return
	}

	opts := inspections.RepairCommandOptions{
		BeforeWrite: func(ctx context.Context, tx *containers.Tx, locked containers.Container) error {
			if locked.ContainerNumber != number {
				return fmt.Errorf("%w: container number mismatch", containers.ErrInvalid)
			}
			return authorizeCommandActor(ctx, tx, actorID, ActionDispatchRepair, locked.ID, locked.ID)
		},
		CheckFresh: func(ctx context.Context, tx *containers.Tx, locked containers.Container) error {
			return validateRepairFormVersion(ctx, tx, locked.ID, token)
		},
	}
	if _, err := h.inspections.DispatchRepairWithOptions(
		ctx, containerID, form.ContractorFacilityID, dispatchedAt, actorID, operationToken, opts,
	); err != nil {
		h.respondRepairCommandError(w, r, number, role, "repair-dispatch", forms, err)
		return
	}
	setFlash(w, r, "repair_saved")
	redirectToCard(w, r, number)
}

func (h *repairHandlers) handleCompleteRepair(w http.ResponseWriter, r *http.Request) {
	if !h.available() {
		WriteAuthError(w, ErrAuthUnavailable)
		return
	}
	actorID, role, err := CurrentAuthor(r)
	if err != nil {
		WriteAuthError(w, err)
		return
	}
	jobID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || jobID <= 0 {
		http.Error(w, "некорректный идентификатор ремонта", http.StatusBadRequest)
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

	job, err := h.inspections.GetRepairJob(r.Context(), jobID)
	if err != nil {
		if errors.Is(err, inspections.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		WriteAuthError(w, fmt.Errorf("lookup repair job %d: %w", jobID, err))
		return
	}
	number := job.ContainerNumber
	form := repairCompleteFormState{
		Submitted:         true,
		ResultCondition:   strings.ToLower(strings.TrimSpace(r.PostFormValue("result_condition"))),
		CompletedAt:       strings.TrimSpace(r.PostFormValue("completed_at")),
		CostMinor:         strings.TrimSpace(r.PostFormValue("cost_minor")),
		CostRub:           strings.TrimSpace(r.PostFormValue("cost_rub")),
		Payer:             strings.TrimSpace(r.PostFormValue("payer")),
		CompanyShareMinor: strings.TrimSpace(r.PostFormValue("company_share_minor")),
		CompanyShareRub:   strings.TrimSpace(r.PostFormValue("company_share_rub")),
	}
	_, costRubPresent := r.PostForm["cost_rub"]
	_, shareRubPresent := r.PostForm["company_share_rub"]
	forms := cardFormSubmission{RepairComplete: form}
	if err := AuthorizeRequest(r, ActionCompleteRepair, RecordScope{
		ContainerID:       job.ContainerID,
		ObjectContainerID: job.ContainerID,
	}); err != nil {
		WriteAuthError(w, err)
		return
	}
	if form.ResultCondition != "ok" && form.ResultCondition != "damaged" {
		h.renderRepairFormError(w, r, number, role, forms, "repair-complete", http.StatusBadRequest, "Выберите результат ремонта")
		return
	}
	completedAt, err := parseRepairDateTimeInput(form.CompletedAt)
	if err != nil {
		h.renderRepairFormError(w, r, number, role, forms, "repair-complete", http.StatusBadRequest, "Укажите дату и время завершения ремонта")
		return
	}
	costMinor, err := parseMoneyInput(form.CostRub, costRubPresent, form.CostMinor, true)
	if err != nil {
		h.renderRepairFormError(w, r, number, role, forms, "repair-complete", http.StatusBadRequest, "Укажите неотрицательную стоимость ремонта в рублях")
		return
	}
	if form.Payer == "" {
		h.renderRepairFormError(w, r, number, role, forms, "repair-complete", http.StatusBadRequest, "Укажите плательщика")
		return
	}
	shareValue, shareErr := parseMoneyInput(form.CompanyShareRub, shareRubPresent, form.CompanyShareMinor, false)
	if shareErr != nil {
		h.renderRepairFormError(w, r, number, role, forms, "repair-complete", http.StatusBadRequest, "Укажите неотрицательную предлагаемую долю компании в рублях")
		return
	}
	shareProvided := false
	if shareRubPresent {
		shareProvided = strings.TrimSpace(form.CompanyShareRub) != ""
	} else {
		shareProvided = strings.TrimSpace(form.CompanyShareMinor) != ""
	}
	var companyShare *int64
	if shareProvided {
		if shareValue > costMinor {
			h.renderRepairFormError(w, r, number, role, forms, "repair-complete", http.StatusBadRequest, "Доля компании не может превышать стоимость ремонта")
			return
		}
		value := shareValue
		companyShare = &value
	}
	operationToken, err := normalizedFormToken(strings.TrimSpace(r.PostFormValue("form_token")))
	if err != nil {
		h.renderRepairFormError(w, r, number, role, forms, "repair-complete", http.StatusBadRequest, "Некорректный токен формы")
		return
	}

	opts := inspections.RepairCommandOptions{
		BeforeWrite: func(ctx context.Context, tx *containers.Tx, locked containers.Container) error {
			if locked.ContainerNumber != number {
				return fmt.Errorf("%w: container number mismatch", containers.ErrInvalid)
			}
			return authorizeCommandActor(ctx, tx, actorID, ActionCompleteRepair, locked.ID, locked.ID)
		},
		CheckFresh: func(ctx context.Context, tx *containers.Tx, locked containers.Container) error {
			return validateRepairFormVersion(ctx, tx, locked.ID, token)
		},
	}
	if err := h.inspections.CompleteRepairWithOptions(
		r.Context(), jobID, completedAt, form.ResultCondition, costMinor, form.Payer, companyShare, actorID, operationToken, opts,
	); err != nil {
		h.respondRepairCommandError(w, r, number, role, "repair-complete", forms, err)
		return
	}
	setFlash(w, r, "repair_saved")
	redirectToCard(w, r, number)
}

func (h *repairHandlers) handleConfirmShare(w http.ResponseWriter, r *http.Request) {
	if !h.available() {
		WriteAuthError(w, ErrAuthUnavailable)
		return
	}
	accountantID, role, err := CurrentAuthor(r)
	if err != nil {
		WriteAuthError(w, err)
		return
	}
	jobID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || jobID <= 0 {
		http.Error(w, "некорректный идентификатор ремонта", http.StatusBadRequest)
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

	job, err := h.inspections.GetRepairJob(r.Context(), jobID)
	if err != nil {
		if errors.Is(err, inspections.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		WriteAuthError(w, fmt.Errorf("lookup repair job %d: %w", jobID, err))
		return
	}
	number := job.ContainerNumber
	form := repairConfirmShareFormState{
		Submitted:         true,
		JobID:             jobID,
		Payer:             strings.TrimSpace(r.PostFormValue("payer")),
		CompanyShareMinor: strings.TrimSpace(r.PostFormValue("company_share_minor")),
		CompanyShareRub:   strings.TrimSpace(r.PostFormValue("company_share_rub")),
	}
	_, shareRubPresent := r.PostForm["company_share_rub"]
	forms := cardFormSubmission{RepairConfirm: form}
	if err := AuthorizeRequest(r, ActionConfirmRepairShare, RecordScope{
		ContainerID:       job.ContainerID,
		ObjectContainerID: job.ContainerID,
	}); err != nil {
		WriteAuthError(w, err)
		return
	}
	if form.Payer == "" {
		h.renderRepairFormError(w, r, number, role, forms, "repair-confirm-share", http.StatusBadRequest, "Укажите плательщика")
		return
	}
	shareMinor, err := parseMoneyInput(form.CompanyShareRub, shareRubPresent, form.CompanyShareMinor, true)
	if err != nil {
		h.renderRepairFormError(w, r, number, role, forms, "repair-confirm-share", http.StatusBadRequest, "Укажите неотрицательную долю компании в рублях (0 допускается)")
		return
	}
	if job.CostMinor != nil && shareMinor > *job.CostMinor {
		h.renderRepairFormError(w, r, number, role, forms, "repair-confirm-share", http.StatusBadRequest, "Доля компании не может превышать стоимость ремонта")
		return
	}
	if _, err := normalizedFormToken(strings.TrimSpace(r.PostFormValue("form_token"))); err != nil {
		h.renderRepairFormError(w, r, number, role, forms, "repair-confirm-share", http.StatusBadRequest, "Некорректный токен формы")
		return
	}

	opts := inspections.RepairCommandOptions{
		BeforeWrite: func(ctx context.Context, tx *containers.Tx, locked containers.Container) error {
			if locked.ContainerNumber != number {
				return fmt.Errorf("%w: container number mismatch", containers.ErrInvalid)
			}
			return authorizeCommandActor(ctx, tx, accountantID, ActionConfirmRepairShare, locked.ID, locked.ID)
		},
		CheckFresh: func(ctx context.Context, tx *containers.Tx, locked containers.Container) error {
			return validateRepairFormVersion(ctx, tx, locked.ID, token)
		},
	}
	if err := h.inspections.ConfirmRepairShareWithOptions(
		r.Context(), jobID, form.Payer, shareMinor, accountantID, opts,
	); err != nil {
		h.respondRepairCommandError(w, r, number, role, "repair-confirm-share", forms, err)
		return
	}
	setFlash(w, r, "share_saved")
	redirectToCard(w, r, number)
}

func validateRepairFormVersion(ctx context.Context, tx *containers.Tx, containerID int64, token OperationToken) error {
	var currentVersion int64
	if err := tx.QueryRow(ctx, `
		SELECT COALESCE((SELECT version FROM container_state WHERE container_id = $1), 0)`,
		containerID).Scan(&currentVersion); err != nil {
		return fmt.Errorf("load current operation version: %w", err)
	}
	return ValidateOperationToken(token, currentVersion)
}

func (h *repairHandlers) renderRepairFormError(w http.ResponseWriter, r *http.Request, number, role string, forms cardFormSubmission, formKey string, status int, message string) {
	if h.cards != nil && h.cards.available() && number != "" {
		h.cards.renderCardFormError(w, r, number, role, forms, formKey, status, message)
		return
	}
	http.Error(w, message, status)
}

func (h *repairHandlers) respondRepairCommandError(w http.ResponseWriter, r *http.Request, number, role, formKey string, forms cardFormSubmission, err error) {
	switch {
	case errors.Is(err, ErrStaleOperation), errors.Is(err, ErrInvalidOperationToken),
		errors.Is(err, ErrForbidden), errors.Is(err, ErrUnauthenticated):
		WriteAuthError(w, err)
	case errors.Is(err, containers.ErrNotFound), errors.Is(err, inspections.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, containers.ErrConflict):
		message := "Запись передана на сверку: активная заявка в ремонт не создана, состояние контейнера не изменено"
		switch formKey {
		case "repair-complete":
			message = "Завершение ремонта передано на сверку: активная заявка не завершена и не изменена, состояние контейнера не применено до решения по сверке"
		case "repair-confirm-share":
			message = "Подтверждение доли компании передано на сверку: изменения плательщика и доли не применены до решения по сверке"
		}
		h.renderRepairFormError(w, r, number, role, forms, formKey, http.StatusConflict, message)
	case errors.Is(err, containers.ErrDuplicate):
		h.renderRepairFormError(w, r, number, role, forms, formKey, http.StatusConflict, "Такая запись уже существует")
	case errors.Is(err, inspections.ErrRepairConflict):
		h.renderRepairFormError(w, r, number, role, forms, formKey, http.StatusConflict,
			"Операция ремонта уже выполнена с другими данными. Обновите карточку контейнера")
	case errors.Is(err, inspections.ErrRepairNotAllowed):
		h.renderRepairFormError(w, r, number, role, forms, formKey, http.StatusConflict,
			"Действие с ремонтом недоступно в текущем состоянии контейнера")
	case errors.Is(err, inspections.ErrInvalid), errors.Is(err, containers.ErrInvalid):
		h.renderRepairFormError(w, r, number, role, forms, formKey, http.StatusBadRequest, "Проверьте данные формы ремонта")
	default:
		WriteAuthError(w, fmt.Errorf("repair command: %w", err))
	}
}
