// Package exchange реализует режимы обмена с 1С (mock и live),
// монотонные переходы состояний и HTTP-клиенты заглушки и OData.
package exchange

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

// Mode задает явный режим интеграции с 1С на старте приложения.
type Mode string

const (
	// ModeMock - режим локальной постоянной заглушки для демо.
	ModeMock Mode = "mock"
	// ModeLive - режим реального OData-адаптера 1С:Фреш.
	ModeLive Mode = "live"
)

// TransportState описывает транспортное состояние обмена с 1С.
type TransportState string

const (
	TransportPending             TransportState = "pending"
	TransportRequestInProgress   TransportState = "request_in_progress"
	TransportAcceptedByTransport TransportState = "accepted_by_transport"
	TransportDocumentKnown       TransportState = "document_known"
	TransportNeedsReconciliation TransportState = "needs_reconciliation"
	TransportFailed              TransportState = "transport_failed"
)

// DocumentState описывает состояние документа счета в 1С.
type DocumentState string

const (
	DocumentUnknown  DocumentState = "unknown"
	DocumentPending  DocumentState = "pending"
	DocumentMissing  DocumentState = "missing"
	DocumentIssued   DocumentState = "issued"
	DocumentRejected DocumentState = "rejected"
)

var (
	// ErrInvalidConfig возвращается при неполной или некорректной конфигурации режима 1С (fail-closed).
	ErrInvalidConfig = errors.New("invalid 1c integration config")
	// ErrPayloadMismatch возвращается при повторе ключа идемпотентности с другим телом запроса.
	ErrPayloadMismatch = errors.New("idempotency key payload mismatch")
	// ErrNeedsReconciliation означает неоднозначность обмена и требует ручной сверки без авто-повтора.
	ErrNeedsReconciliation = errors.New("exchange needs reconciliation")
	// ErrNotFound означает отсутствие локального начисления или записи обмена.
	ErrNotFound = errors.New("exchange record or accrual not found")
	// ErrRemoteNotFound означает, что документ не найден в 1С при сверке (missing).
	ErrRemoteNotFound = errors.New("remote invoice not found in 1c")
	// ErrZeroAccrual возвращается при попытке передать в 1С нулевое начисление (total_minor == 0).
	ErrZeroAccrual = errors.New("zero total accrual cannot be sent to 1c")
	// ErrBusinessRejected означает бизнес-отказ со стороны 1С.
	ErrBusinessRejected = errors.New("invoice business rejected")
	// ErrInProgress означает, что отправка по данному начислению уже выполняется.
	ErrInProgress = errors.New("exchange request already in progress")
	// ErrAlreadySent означает, что начисление уже принято транспортом или имеет известный документ.
	ErrAlreadySent = errors.New("exchange already accepted or completed")
)

// Config содержит настройки режима обмена с 1С.
type Config struct {
	Mode          Mode
	MockURL       string
	LiveBaseURL   string
	LiveUsername  string
	LivePassword  string
	LiveEntitySet string
	ExternalField string
	Timeout       time.Duration
}

// ValidateConfig проверяет настройки обмена в режиме fail-closed.
func ValidateConfig(cfg Config) error {
	switch cfg.Mode {
	case ModeMock:
		if strings.TrimSpace(cfg.MockURL) == "" {
			return fmt.Errorf("%w: MOCK1C_URL is required in mock mode", ErrInvalidConfig)
		}
		if _, err := url.ParseRequestURI(cfg.MockURL); err != nil {
			return fmt.Errorf("%w: invalid MOCK1C_URL: %v", ErrInvalidConfig, err)
		}
		return nil
	case ModeLive:
		if strings.TrimSpace(cfg.LiveBaseURL) == "" {
			return fmt.Errorf("%w: live base URL is required in live mode", ErrInvalidConfig)
		}
		if _, err := url.ParseRequestURI(cfg.LiveBaseURL); err != nil {
			return fmt.Errorf("%w: invalid live base URL: %v", ErrInvalidConfig, err)
		}
		if strings.TrimSpace(cfg.LiveUsername) == "" || strings.TrimSpace(cfg.LivePassword) == "" {
			return fmt.Errorf("%w: live credentials are required in live mode", ErrInvalidConfig)
		}
		if strings.TrimSpace(cfg.LiveEntitySet) == "" {
			return fmt.Errorf("%w: live OData entity set is required in live mode", ErrInvalidConfig)
		}
		if strings.TrimSpace(cfg.ExternalField) == "" {
			return fmt.Errorf("%w: LEGACY_1C_EXTERNAL_FIELD is required in live mode", ErrInvalidConfig)
		}
		return nil
	default:
		return fmt.Errorf("%w: unsupported INTEGRATION_MODE %q (want mock or live)", ErrInvalidConfig, cfg.Mode)
	}
}

// AccrualPayload представляет каноническое тело запроса передачи начисления в 1С.
type AccrualPayload struct {
	ExternalID      string `json:"externalId"`
	Mode            Mode   `json:"mode"`
	CustomerRef     string `json:"customerRef"`
	ContainerNumber string `json:"containerNumber"`
	From            string `json:"from"`
	ToExclusive     string `json:"toExclusive"`
	FreeDaysApplied int    `json:"freeDaysApplied"`
	BillableDays    int    `json:"billableDays"`
	DailyRateMinor  int64  `json:"dailyRateMinor"`
	BaseMinor       int64  `json:"baseMinor"`
	NetMinor        int64  `json:"netMinor,omitempty"`
	TaxMode         string `json:"taxMode"`
	VatRateBps      int    `json:"vatRateBps"`
	VatMinor        int64  `json:"vatMinor"`
	TotalMinor      int64  `json:"totalMinor"`
	Currency        string `json:"currency"`
	TermsVersion    string `json:"termsVersion"`
}

// CanonicalHash возвращает детерминированный SHA-256 хеш канонического тела запроса.
func (p AccrualPayload) CanonicalHash() (string, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// HistoryEntry фиксирует append-only наблюдение об изменении номера, Ref_Key или статуса документа.
type HistoryEntry struct {
	ObservedAt time.Time `json:"observedAt"`
	Source     string    `json:"source"`
	Field      string    `json:"field"`
	OldValue   string    `json:"oldValue"`
	NewValue   string    `json:"newValue"`
}

// Record отражает локальную запись обмена для одного начисления.
type Record struct {
	AccrualID                  int64
	ExternalID                 string
	Mode                       Mode
	CorrelationID              string
	PayloadHash                string
	TransportState             TransportState
	DocumentState              DocumentState
	FirstObservedInvoiceNumber string
	FirstObservedRefKey        string
	FirstObservedAt            *time.Time
	CurrentInvoiceNumber       string
	CurrentRefKey              string
	OperationVersion           int64
	History                    []HistoryEntry
}

// ExchangeHistoryRow is a view of one append-only exchange history attempt.
// ResponsePayload is only rendered in financial-role HTML, never in JSON APIs.
type ExchangeHistoryRow struct {
	ObservedAt      time.Time
	TransportState  TransportState
	DocumentState   DocumentState
	InvoiceNumber   string
	RefKey          string
	CorrelationID   string
	ResponsePayload []byte `json:"-"`
}

// ExchangeDetails is a batched financial view of an exchange record, request
// payload and sorted history attempts for HTML rendering only.
type ExchangeDetails struct {
	Record         Record
	History        []ExchangeHistoryRow
	RequestPayload []byte `json:"-"`
}

// ResponsePayloadLimit bounds the HTTP response bytes captured for an observation.
const ResponsePayloadLimit = 64 * 1024

// Observation описывает результат одного сетевого запроса или сверки статуса.
type Observation struct {
	ObservedAt      time.Time
	Source          string
	TransportState  TransportState
	DocumentState   DocumentState
	InvoiceNumber   string
	RefKey          string
	MachineCode     string
	Replay          bool
	RetryWindowNote string
	ResponsePayload []byte
}

func boundedResponsePayload(raw []byte) []byte {
	if len(raw) == 0 {
		return nil
	}
	bounded := raw
	if len(bounded) > ResponsePayloadLimit {
		bounded = truncateUTF8Bytes(bounded, ResponsePayloadLimit)
	}
	if !utf8.Valid(bounded) {
		bounded = bytes.ToValidUTF8(bounded, []byte("\uFFFD"))
		if len(bounded) > ResponsePayloadLimit {
			bounded = truncateUTF8Bytes(bounded, ResponsePayloadLimit)
		}
	}
	return append([]byte(nil), bounded...)
}

func transportRank(s TransportState) int {
	switch s {
	case "", TransportPending:
		return 0
	case TransportRequestInProgress:
		return 1
	case TransportAcceptedByTransport:
		return 2
	case TransportDocumentKnown:
		return 3
	case TransportNeedsReconciliation:
		return 2
	case TransportFailed:
		return 1
	default:
		return 0
	}
}

// ApplyObservation применяет новое наблюдение к записи обмена:
// - транспортный статус не откатывается назад из-за устаревшего ответа;
// - firstObserved* записывается один раз и никогда не перезаписывается;
// - изменения номера, Ref_Key или статуса документа добавляются в History.
func ApplyObservation(rec Record, obs Observation) Record {
	out := rec
	out.History = append([]HistoryEntry(nil), rec.History...)

	now := obs.ObservedAt
	if now.IsZero() {
		now = time.Now().UTC()
	}
	src := obs.Source
	if src == "" {
		src = string(rec.Mode)
	}

	if obs.TransportState != "" {
		switch {
		case obs.TransportState == TransportNeedsReconciliation && out.TransportState != TransportDocumentKnown:
			out.TransportState = TransportNeedsReconciliation
		case obs.TransportState == TransportFailed && transportRank(out.TransportState) <= transportRank(TransportRequestInProgress):
			out.TransportState = TransportFailed
		case transportRank(obs.TransportState) > transportRank(out.TransportState):
			out.TransportState = obs.TransportState
		}
	}

	if obs.DocumentState != "" && obs.DocumentState != out.DocumentState {
		// Stale unknown/pending response must not overwrite missing or terminal document status.
		if documentRank(obs.DocumentState) >= documentRank(out.DocumentState) {
			if out.DocumentState != "" {
				out.History = append(out.History, HistoryEntry{
					ObservedAt: now,
					Source:     src,
					Field:      "documentStatus",
					OldValue:   string(out.DocumentState),
					NewValue:   string(obs.DocumentState),
				})
			}
			out.DocumentState = obs.DocumentState
		}
	}

	if obs.InvoiceNumber != "" {
		if out.FirstObservedInvoiceNumber == "" {
			out.FirstObservedInvoiceNumber = obs.InvoiceNumber
			t := now
			out.FirstObservedAt = &t
		}
		if out.CurrentInvoiceNumber != "" && out.CurrentInvoiceNumber != obs.InvoiceNumber {
			out.History = append(out.History, HistoryEntry{
				ObservedAt: now,
				Source:     src,
				Field:      "invoiceNumber",
				OldValue:   out.CurrentInvoiceNumber,
				NewValue:   obs.InvoiceNumber,
			})
		}
		out.CurrentInvoiceNumber = obs.InvoiceNumber
	}

	if obs.RefKey != "" {
		if out.FirstObservedRefKey == "" {
			out.FirstObservedRefKey = obs.RefKey
			if out.FirstObservedAt == nil {
				t := now
				out.FirstObservedAt = &t
			}
		}
		if out.CurrentRefKey != "" && out.CurrentRefKey != obs.RefKey {
			out.History = append(out.History, HistoryEntry{
				ObservedAt: now,
				Source:     src,
				Field:      "refKey",
				OldValue:   out.CurrentRefKey,
				NewValue:   obs.RefKey,
			})
		}
		out.CurrentRefKey = obs.RefKey
	}

	return out
}

func documentRank(s DocumentState) int {
	switch s {
	case "", DocumentUnknown:
		return 0
	case DocumentPending:
		return 1
	case DocumentMissing:
		return 2
	case DocumentIssued, DocumentRejected:
		return 3
	default:
		return 0
	}
}

// MockClient взаимодействует с локальной постоянной заглушкой 1С по HTTP.
type MockClient struct {
	baseURL string
	http    *http.Client
}

// NewMockClient создает клиент постоянной заглушки 1С.
func NewMockClient(baseURL string, httpClient *http.Client) (*MockClient, error) {
	if err := ValidateConfig(Config{Mode: ModeMock, MockURL: baseURL}); err != nil {
		return nil, err
	}
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 10 * time.Second}
	}
	return &MockClient{
		baseURL: strings.TrimRight(baseURL, "/"),
		http:    httpClient,
	}, nil
}

type mockResponseBody struct {
	Mode                       string `json:"mode"`
	CorrelationID              string `json:"correlationId"`
	ExternalID                 string `json:"externalId"`
	TransportStatus            string `json:"transportStatus"`
	DocumentStatus             string `json:"documentStatus"`
	Replay                     bool   `json:"replay"`
	Code                       string `json:"code"`
	Error                      string `json:"error"`
	FirstObservedInvoiceNumber string `json:"firstObservedInvoiceNumber"`
	FirstObservedRefKey        string `json:"firstObservedRefKey"`
	CurrentInvoiceNumber       string `json:"currentInvoiceNumber"`
	CurrentRefKey              string `json:"currentRefKey"`
	RetryWindowNote            string `json:"retryWindowNote"`
}

// Send отправляет начисление в заглушку 1С с Idempotency-Key и X-Correlation-Id.
func (c *MockClient) Send(ctx context.Context, idemKey, corrID string, payload AccrualPayload) (Observation, error) {
	payload.Mode = ModeMock
	body, err := json.Marshal(payload)
	if err != nil {
		return Observation{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/accruals", bytes.NewReader(body))
	if err != nil {
		return Observation{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", idemKey)
	if corrID != "" {
		req.Header.Set("X-Correlation-Id", corrID)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return Observation{
			ObservedAt:     time.Now().UTC(),
			Source:         "mock1c",
			TransportState: TransportNeedsReconciliation,
			DocumentState:  DocumentUnknown,
			MachineCode:    "reconciliation_required",
		}, fmt.Errorf("%w: %v", ErrNeedsReconciliation, err)
	}
	defer resp.Body.Close()

	var decoded mockResponseBody
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	_ = json.Unmarshal(raw, &decoded)

	obs := Observation{
		ObservedAt:      time.Now().UTC(),
		Source:          "mock1c",
		TransportState:  TransportState(decoded.TransportStatus),
		DocumentState:   DocumentState(decoded.DocumentStatus),
		InvoiceNumber:   firstNonEmpty(decoded.CurrentInvoiceNumber, decoded.FirstObservedInvoiceNumber),
		RefKey:          firstNonEmpty(decoded.CurrentRefKey, decoded.FirstObservedRefKey),
		MachineCode:     decoded.Code,
		Replay:          decoded.Replay,
		RetryWindowNote: decoded.RetryWindowNote,
		ResponsePayload: boundedResponsePayload(raw),
	}

	switch resp.StatusCode {
	case http.StatusOK, http.StatusAccepted:
		if obs.DocumentState == DocumentIssued || obs.DocumentState == DocumentRejected {
			obs.TransportState = TransportDocumentKnown
		} else if obs.TransportState == "" {
			obs.TransportState = TransportAcceptedByTransport
		}
		return obs, nil
	case http.StatusConflict:
		obs.TransportState = TransportNeedsReconciliation
		return obs, fmt.Errorf("%w: %s", ErrPayloadMismatch, decoded.Error)
	case http.StatusUnprocessableEntity:
		obs.TransportState = TransportDocumentKnown
		obs.DocumentState = DocumentRejected
		return obs, fmt.Errorf("%w: %s", ErrBusinessRejected, decoded.Error)
	default:
		obs.TransportState = TransportNeedsReconciliation
		return obs, fmt.Errorf("%w: mock1c HTTP %d: %s", ErrNeedsReconciliation, resp.StatusCode, decoded.Error)
	}
}

// RefreshStatus запрашивает текущее состояние счета в заглушке 1С по externalId.
func (c *MockClient) RefreshStatus(ctx context.Context, externalID string) (Observation, error) {
	endpoint := c.baseURL + "/invoices/by-accrual/" + url.PathEscape(externalID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return Observation{}, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return Observation{
			ObservedAt:     time.Now().UTC(),
			Source:         "mock1c",
			TransportState: TransportNeedsReconciliation,
		}, fmt.Errorf("%w: %v", ErrNeedsReconciliation, err)
	}
	defer resp.Body.Close()

	var decoded mockResponseBody
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	_ = json.Unmarshal(raw, &decoded)

	if resp.StatusCode == http.StatusNotFound {
		return Observation{
			ObservedAt:      time.Now().UTC(),
			Source:          "mock1c",
			TransportState:  TransportNeedsReconciliation,
			DocumentState:   DocumentMissing,
			MachineCode:     "not_found",
			ResponsePayload: boundedResponsePayload(raw),
		}, ErrRemoteNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return Observation{
			ObservedAt:      time.Now().UTC(),
			Source:          "mock1c",
			TransportState:  TransportNeedsReconciliation,
			MachineCode:     decoded.Code,
			ResponsePayload: boundedResponsePayload(raw),
		}, fmt.Errorf("%w: mock1c refresh HTTP %d", ErrNeedsReconciliation, resp.StatusCode)
	}

	ts := TransportState(decoded.TransportStatus)
	if decoded.DocumentStatus == string(DocumentIssued) || decoded.DocumentStatus == string(DocumentRejected) {
		ts = TransportDocumentKnown
	}
	return Observation{
		ObservedAt:      time.Now().UTC(),
		Source:          "mock1c",
		TransportState:  ts,
		DocumentState:   DocumentState(decoded.DocumentStatus),
		InvoiceNumber:   firstNonEmpty(decoded.CurrentInvoiceNumber, decoded.FirstObservedInvoiceNumber),
		RefKey:          firstNonEmpty(decoded.CurrentRefKey, decoded.FirstObservedRefKey),
		MachineCode:     decoded.Code,
		RetryWindowNote: decoded.RetryWindowNote,
		ResponsePayload: boundedResponsePayload(raw),
	}, nil
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
