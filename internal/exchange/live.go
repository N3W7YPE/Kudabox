package exchange

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ODataDocument представляет ключевые поля документа 1С:Фреш OData.
type ODataDocument struct {
	RefKey string `json:"Ref_Key"`
	Number string `json:"Number"`
	Date   string `json:"Date,omitempty"`
	Posted bool   `json:"Posted"`
}

// LiveAdapter реализует OData 3 клиент 1С:Фреш без скрытого fallback в mock.
//
// Согласно R-01/R-02 (DONE_REVIEW.md):
// - стандартный OData 3 не имеет нативного Idempotency-Key;
// - перед созданием выполняется PreflightByExternalID по согласованному полю;
// - 2xx на CreateDraft не означает issued до явного ReadByRefKey;
// - любая неоднозначность переводит обмен в ErrNeedsReconciliation без авто-повтора.
type LiveAdapter struct {
	cfg  Config
	http *http.Client
}

// NewLiveAdapter валидирует live-конфигурацию (fail-closed) и создает OData-адаптер.
func NewLiveAdapter(cfg Config, httpClient *http.Client) (*LiveAdapter, error) {
	cfg.Mode = ModeLive
	if err := ValidateConfig(cfg); err != nil {
		return nil, err
	}
	if httpClient == nil {
		timeout := cfg.Timeout
		if timeout <= 0 {
			timeout = 15 * time.Second
		}
		httpClient = &http.Client{Timeout: timeout}
	}
	cfg.LiveBaseURL = strings.TrimRight(cfg.LiveBaseURL, "/")
	return &LiveAdapter{
		cfg:  cfg,
		http: httpClient,
	}, nil
}

type odataCollection struct {
	Value []ODataDocument `json:"value"`
}

// ExternalField возвращает настроенное имя поля внешнего ID в OData.
func (a *LiveAdapter) ExternalField() string {
	if a == nil {
		return ""
	}
	return strings.TrimSpace(a.cfg.ExternalField)
}

// PreflightByExternalID ищет существующий документ 1С по внешнему ID перед созданием.
// Если поле внешнего ID не настроено или найдено более одного документа, возвращает ErrNeedsReconciliation.
func (a *LiveAdapter) PreflightByExternalID(ctx context.Context, externalID string) (*ODataDocument, error) {
	field := strings.TrimSpace(a.cfg.ExternalField)
	if field == "" {
		return nil, fmt.Errorf("%w: unique external ID field is not configured for live OData preflight", ErrNeedsReconciliation)
	}
	escaped := strings.ReplaceAll(externalID, "'", "''")
	filter := fmt.Sprintf("%s eq '%s'", field, escaped)
	u := fmt.Sprintf("%s/%s?$format=json&$select=Ref_Key,Number,Date,Posted&$filter=%s",
		a.cfg.LiveBaseURL, url.PathEscape(a.cfg.LiveEntitySet), url.QueryEscape(filter))

	req, err := a.newRequest(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: live OData preflight failed: %v", ErrNeedsReconciliation, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: live OData preflight HTTP %d", ErrNeedsReconciliation, resp.StatusCode)
	}
	var col odataCollection
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&col); err != nil {
		return nil, fmt.Errorf("%w: decode live OData preflight: %v", ErrNeedsReconciliation, err)
	}
	switch len(col.Value) {
	case 0:
		return nil, nil
	case 1:
		doc := col.Value[0]
		return &doc, nil
	default:
		return nil, fmt.Errorf("%w: ambiguous live OData preflight (%d matches for %q)", ErrNeedsReconciliation, len(col.Value), externalID)
	}
}

// CreateDraft создает черновик документа в 1С:Фреш.
// Успешный 2xx возвращает TransportAcceptedByTransport и DocumentPending (не issued до ReadByRefKey).
func (a *LiveAdapter) CreateDraft(ctx context.Context, body map[string]any) (ODataDocument, Observation, error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return ODataDocument{}, Observation{}, err
	}
	u := fmt.Sprintf("%s/%s?$format=json", a.cfg.LiveBaseURL, url.PathEscape(a.cfg.LiveEntitySet))
	req, err := a.newRequest(ctx, http.MethodPost, u, bytes.NewReader(raw))
	if err != nil {
		return ODataDocument{}, Observation{}, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := a.http.Do(req)
	if err != nil {
		return ODataDocument{}, Observation{
			ObservedAt:     time.Now().UTC(),
			Source:         "live-1c",
			TransportState: TransportNeedsReconciliation,
			DocumentState:  DocumentUnknown,
		}, fmt.Errorf("%w: live OData create failed: %v", ErrNeedsReconciliation, err)
	}
	defer resp.Body.Close()

	respRaw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	responsePayload := boundedResponsePayload(respRaw)

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ODataDocument{}, Observation{
			ObservedAt:      time.Now().UTC(),
			Source:          "live-1c",
			TransportState:  TransportNeedsReconciliation,
			DocumentState:   DocumentUnknown,
			ResponsePayload: responsePayload,
		}, fmt.Errorf("%w: live OData create HTTP %d", ErrNeedsReconciliation, resp.StatusCode)
	}

	var doc ODataDocument
	if err := json.Unmarshal(respRaw, &doc); err != nil {
		return ODataDocument{}, Observation{
			ObservedAt:      time.Now().UTC(),
			Source:          "live-1c",
			TransportState:  TransportNeedsReconciliation,
			DocumentState:   DocumentUnknown,
			ResponsePayload: responsePayload,
		}, fmt.Errorf("%w: decode live OData create response: %v", ErrNeedsReconciliation, err)
	}

	// 2xx is transport acceptance only; document stays pending until explicit read-back confirms Number/Posted.
	return doc, Observation{
		ObservedAt:      time.Now().UTC(),
		Source:          "live-1c",
		TransportState:  TransportAcceptedByTransport,
		DocumentState:   DocumentPending,
		RefKey:          doc.RefKey,
		ResponsePayload: responsePayload,
	}, nil
}

// Post вызывает отдельное проведение документа 1С:Фреш по Ref_Key.
func (a *LiveAdapter) Post(ctx context.Context, refKey string) error {
	if strings.TrimSpace(refKey) == "" {
		return fmt.Errorf("%w: empty Ref_Key for Post()", ErrNeedsReconciliation)
	}
	u := fmt.Sprintf("%s/%s(guid'%s')/Post()", a.cfg.LiveBaseURL, url.PathEscape(a.cfg.LiveEntitySet), url.PathEscape(refKey))
	req, err := a.newRequest(ctx, http.MethodPost, u, nil)
	if err != nil {
		return err
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return fmt.Errorf("%w: live OData Post() failed: %v", ErrNeedsReconciliation, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("%w: live OData Post() HTTP %d", ErrNeedsReconciliation, resp.StatusCode)
	}
	return nil
}

// ReadByRefKey выполняет чтение документа по Ref_Key для подтверждения Number и Posted.
func (a *LiveAdapter) ReadByRefKey(ctx context.Context, refKey string) (ODataDocument, Observation, error) {
	if strings.TrimSpace(refKey) == "" {
		return ODataDocument{}, Observation{}, fmt.Errorf("%w: empty Ref_Key for ReadByRefKey", ErrNeedsReconciliation)
	}
	u := fmt.Sprintf("%s/%s(guid'%s')?$format=json&$select=Ref_Key,Number,Date,Posted",
		a.cfg.LiveBaseURL, url.PathEscape(a.cfg.LiveEntitySet), url.PathEscape(refKey))
	req, err := a.newRequest(ctx, http.MethodGet, u, nil)
	if err != nil {
		return ODataDocument{}, Observation{}, err
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return ODataDocument{}, Observation{
			ObservedAt:     time.Now().UTC(),
			Source:         "live-1c",
			TransportState: TransportNeedsReconciliation,
		}, fmt.Errorf("%w: live OData ReadByRefKey failed: %v", ErrNeedsReconciliation, err)
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	responsePayload := boundedResponsePayload(raw)

	if resp.StatusCode == http.StatusNotFound {
		return ODataDocument{}, Observation{
			ObservedAt:      time.Now().UTC(),
			Source:          "live-1c",
			TransportState:  TransportNeedsReconciliation,
			DocumentState:   DocumentMissing,
			ResponsePayload: responsePayload,
		}, ErrRemoteNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return ODataDocument{}, Observation{
			ObservedAt:      time.Now().UTC(),
			Source:          "live-1c",
			TransportState:  TransportNeedsReconciliation,
			ResponsePayload: responsePayload,
		}, fmt.Errorf("%w: live OData ReadByRefKey HTTP %d", ErrNeedsReconciliation, resp.StatusCode)
	}

	var doc ODataDocument
	if err := json.Unmarshal(raw, &doc); err != nil {
		return ODataDocument{}, Observation{
			ObservedAt:      time.Now().UTC(),
			Source:          "live-1c",
			TransportState:  TransportNeedsReconciliation,
			ResponsePayload: responsePayload,
		}, fmt.Errorf("%w: decode live OData document: %v", ErrNeedsReconciliation, err)
	}

	docState := DocumentPending
	transState := TransportAcceptedByTransport
	if doc.Posted && strings.TrimSpace(doc.Number) != "" {
		docState = DocumentIssued
		transState = TransportDocumentKnown
	}
	return doc, Observation{
		ObservedAt:      time.Now().UTC(),
		Source:          "live-1c",
		TransportState:  transState,
		DocumentState:   docState,
		InvoiceNumber:   doc.Number,
		RefKey:          doc.RefKey,
		ResponsePayload: responsePayload,
	}, nil
}

func (a *LiveAdapter) newRequest(ctx context.Context, method, rawURL string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(a.cfg.LiveUsername, a.cfg.LivePassword)
	req.Header.Set("Accept", "application/json")
	return req, nil
}
