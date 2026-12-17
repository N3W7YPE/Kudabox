package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"kudabox/internal/containers"
	"kudabox/internal/exchange"
)

type exchangeHandlers struct {
	svc    *exchange.Service
	leases *leaseHandlers
}

func newExchangeHandlers(deps Deps, leases *leaseHandlers) *exchangeHandlers {
	return &exchangeHandlers{
		svc:    deps.Exchange,
		leases: leases,
	}
}

func requireExchangeFormToken(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("%w: missing form token", containers.ErrInvalid)
	}
	return normalizedFormToken(trimmed)
}

func authorizeExchangeLock(actorID int64, action string, opToken OperationToken) exchange.CommandCheck {
	return func(ctx context.Context, tx pgx.Tx, currentVersion int64) error {
		var currentRole string
		err := tx.QueryRow(ctx, `SELECT role FROM users WHERE id = $1 AND is_active = TRUE`, actorID).Scan(&currentRole)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("%w: actor is inactive or unknown", ErrForbidden)
		}
		if err != nil {
			return fmt.Errorf("load current actor role: %w", err)
		}
		if err := Authorize(currentRole, action, RecordScope{}); err != nil {
			return err
		}
		return ValidateOperationToken(opToken, currentVersion)
	}
}

func (h *exchangeHandlers) handleSendExchange(w http.ResponseWriter, r *http.Request) {
	authorID, role, err := CurrentAuthor(r)
	if err != nil {
		WriteAuthError(w, err)
		return
	}
	if err := AuthorizeRequest(r, ActionSendExchange, RecordScope{}); err != nil {
		WriteAuthError(w, err)
		return
	}
	if h == nil || h.svc == nil {
		http.Error(w, "сервис обмена с 1С не настроен", http.StatusServiceUnavailable)
		return
	}

	accrualID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || accrualID <= 0 {
		http.Error(w, "некорректный идентификатор начисления", http.StatusBadRequest)
		return
	}

	opToken, err := ParseOperationToken(r)
	if err != nil {
		WriteAuthError(w, err)
		return
	}
	formToken, err := requireExchangeFormToken(r.PostFormValue("form_token"))
	if err != nil {
		http.Error(w, "некорректный или отсутствующий токен формы", http.StatusBadRequest)
		return
	}

	opts := exchange.CommandOptions{
		FormToken:   formToken,
		BeforeCheck: authorizeExchangeLock(authorID, ActionSendExchange, opToken),
	}
	_, sendErr := h.svc.SendWithOptions(r.Context(), accrualID, opts)
	if sendErr != nil {
		switch {
		case errors.Is(sendErr, ErrStaleOperation), errors.Is(sendErr, ErrInvalidOperationToken),
			errors.Is(sendErr, ErrForbidden), errors.Is(sendErr, ErrUnauthenticated):
			WriteAuthError(w, sendErr)
			return
		case errors.Is(sendErr, exchange.ErrZeroAccrual):
			const msg = "Нулевое начисление (0,00 ₽) не передаётся в 1С"
			if h.leases != nil && h.leases.leases != nil {
				h.leases.renderAccrualsPage(w, r, role, http.StatusBadRequest, msg)
				return
			}
			http.Error(w, msg, http.StatusBadRequest)
			return
		case errors.Is(sendErr, exchange.ErrNotFound):
			http.Error(w, "начисление не найдено", http.StatusNotFound)
			return
		case errors.Is(sendErr, exchange.ErrInProgress):
			http.Error(w, "отправка начисления в 1С уже выполняется", http.StatusConflict)
			return
		case errors.Is(sendErr, exchange.ErrAlreadySent):
			http.Error(w, "начисление уже отправлено в 1С — используйте обновление статуса", http.StatusConflict)
			return
		case errors.Is(sendErr, exchange.ErrPayloadMismatch):
			http.Error(w, "конфликт содержимого запроса обмена (требуется сверка)", http.StatusConflict)
			return
		case errors.Is(sendErr, exchange.ErrRemoteNotFound),
			errors.Is(sendErr, exchange.ErrNeedsReconciliation),
			errors.Is(sendErr, exchange.ErrBusinessRejected):
			// Состояние уже зафиксировано в exchange_records; возвращаем пользователя к таблице.
		default:
			http.Error(w, "ошибка обмена с 1С", http.StatusBadGateway)
			return
		}
	}
	if sendErr == nil {
		setFlash(w, r, "exchange_sent")
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, "/accruals", http.StatusSeeOther)
}

func (h *exchangeHandlers) handleRefreshExchange(w http.ResponseWriter, r *http.Request) {
	authorID, _, err := CurrentAuthor(r)
	if err != nil {
		WriteAuthError(w, err)
		return
	}
	if err := AuthorizeRequest(r, ActionRefreshExchange, RecordScope{}); err != nil {
		WriteAuthError(w, err)
		return
	}
	if h == nil || h.svc == nil {
		http.Error(w, "сервис обмена с 1С не настроен", http.StatusServiceUnavailable)
		return
	}

	accrualID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || accrualID <= 0 {
		http.Error(w, "некорректный идентификатор начисления", http.StatusBadRequest)
		return
	}

	opToken, err := ParseOperationToken(r)
	if err != nil {
		WriteAuthError(w, err)
		return
	}
	formToken, err := requireExchangeFormToken(r.PostFormValue("form_token"))
	if err != nil {
		http.Error(w, "некорректный или отсутствующий токен формы", http.StatusBadRequest)
		return
	}

	opts := exchange.CommandOptions{
		FormToken:   formToken,
		BeforeCheck: authorizeExchangeLock(authorID, ActionRefreshExchange, opToken),
	}
	_, refreshErr := h.svc.RefreshStatusWithOptions(r.Context(), accrualID, opts)
	if refreshErr != nil {
		switch {
		case errors.Is(refreshErr, ErrStaleOperation), errors.Is(refreshErr, ErrInvalidOperationToken),
			errors.Is(refreshErr, ErrForbidden), errors.Is(refreshErr, ErrUnauthenticated):
			WriteAuthError(w, refreshErr)
			return
		case errors.Is(refreshErr, exchange.ErrNotFound):
			http.Error(w, "запись обмена не найдена", http.StatusNotFound)
			return
		case errors.Is(refreshErr, exchange.ErrRemoteNotFound),
			errors.Is(refreshErr, exchange.ErrNeedsReconciliation),
			errors.Is(refreshErr, exchange.ErrBusinessRejected):
			// Состояние ('missing' / 'needs_reconciliation' / 'rejected') уже зафиксировано в exchange_records.
		default:
			http.Error(w, "ошибка сверки статуса с 1С", http.StatusBadGateway)
			return
		}
	}
	if refreshErr == nil {
		setFlash(w, r, "exchange_refreshed")
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, "/accruals", http.StatusSeeOther)
}
