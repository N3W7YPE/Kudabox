package web

import (
	"errors"
	"net/http"
	"strconv"

	"kudabox/internal/exchange"
)

type exchangeHandlers struct {
	svc *exchange.Service
}

func newExchangeHandlers(deps Deps) *exchangeHandlers {
	return &exchangeHandlers{svc: deps.Exchange}
}

func (h *exchangeHandlers) handleSendExchange(w http.ResponseWriter, r *http.Request) {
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

	if _, err := h.svc.Send(r.Context(), accrualID); err != nil {
		switch {
		case errors.Is(err, exchange.ErrNotFound):
			http.Error(w, "начисление не найдено", http.StatusNotFound)
			return
		case errors.Is(err, exchange.ErrPayloadMismatch):
			http.Error(w, "конфликт содержимого запроса обмена (требуется сверка)", http.StatusConflict)
			return
		case errors.Is(err, exchange.ErrNeedsReconciliation), errors.Is(err, exchange.ErrBusinessRejected):
			// Состояние уже зафиксировано в exchange_records; возвращаем пользователя к таблице.
		default:
			http.Error(w, "ошибка обмена с 1С", http.StatusBadGateway)
			return
		}
	}
	http.Redirect(w, r, "/accruals", http.StatusSeeOther)
}

func (h *exchangeHandlers) handleRefreshExchange(w http.ResponseWriter, r *http.Request) {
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

	if _, err := h.svc.RefreshStatus(r.Context(), accrualID); err != nil {
		if errors.Is(err, exchange.ErrNotFound) {
			http.Error(w, "запись обмена не найдена", http.StatusNotFound)
			return
		}
	}
	http.Redirect(w, r, "/accruals", http.StatusSeeOther)
}
