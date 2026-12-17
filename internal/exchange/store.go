package exchange

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Service управляет жизненным циклом обмена начислений с 1С:
// - создает durable-запись exchange_records в короткой транзакции ДО HTTP;
// - выполняет сетевой запрос ВНЕ транзакции;
// - фиксирует монотонный результат и историю наблюдений.
type Service struct {
	pool       *pgxpool.Pool
	mode       Mode
	mockClient *MockClient
	liveClient *LiveAdapter
	// BeforeHTTP используется в тестах для проверки порядка durable-записи до HTTP.
	BeforeHTTP func(rec Record)
}

// NewService создает сервис обмена в явном режиме mock или live (fail-closed).
func NewService(pool *pgxpool.Pool, cfg Config) (*Service, error) {
	if err := ValidateConfig(cfg); err != nil {
		return nil, err
	}
	svc := &Service{
		pool: pool,
		mode: cfg.Mode,
	}
	switch cfg.Mode {
	case ModeMock:
		mc, err := NewMockClient(cfg.MockURL, nil)
		if err != nil {
			return nil, err
		}
		svc.mockClient = mc
	case ModeLive:
		la, err := NewLiveAdapter(cfg, nil)
		if err != nil {
			return nil, err
		}
		svc.liveClient = la
	}
	return svc, nil
}

// Mode возвращает активный режим интеграции (mock или live).
func (s *Service) Mode() Mode {
	if s == nil {
		return ""
	}
	return s.mode
}

// CommandCheck выполняет дополнительные проверки (прав, активности пользователя и версии формы)
// внутри транзакции под блокировкой строки accruals.
type CommandCheck func(ctx context.Context, tx pgx.Tx, currentVersion int64) error

// CommandOptions задает дополнительные проверки для команд обмена с 1С.
type CommandOptions struct {
	FormToken   string
	BeforeCheck CommandCheck
}

// Send инирует или повторяет передачу начисления в 1С.
// Вся работа с БД выполняется короткими транзакциями до и после HTTP-вызова.
func (s *Service) Send(ctx context.Context, accrualID int64) (Record, error) {
	return s.SendWithOptions(ctx, accrualID, CommandOptions{})
}

// SendWithOptions инициирует передачу начисления в 1С с проверкой прав и версии формы под блокировкой.
func (s *Service) SendWithOptions(ctx context.Context, accrualID int64, opts CommandOptions) (Record, error) {
	if s == nil || s.pool == nil {
		return Record{}, fmt.Errorf("%w: exchange service is not initialized", ErrInvalidConfig)
	}
	if accrualID <= 0 {
		return Record{}, fmt.Errorf("%w: accrualID must be positive", ErrNotFound)
	}

	rec, payload, err := s.claimOrLoadForSend(ctx, accrualID, opts)
	if err != nil {
		return Record{}, err
	}
	if s.BeforeHTTP != nil {
		s.BeforeHTTP(rec)
	}

	var obs Observation
	var sendErr error
	switch rec.Mode {
	case ModeMock:
		if s.mockClient == nil {
			return rec, fmt.Errorf("%w: mock client unavailable", ErrInvalidConfig)
		}
		obs, sendErr = s.mockClient.Send(ctx, rec.ExternalID, rec.CorrelationID, payload)
	case ModeLive:
		if s.liveClient == nil {
			return rec, fmt.Errorf("%w: live adapter unavailable", ErrInvalidConfig)
		}
		obs, sendErr = s.sendLive(ctx, rec, payload)
	default:
		return rec, fmt.Errorf("%w: unsupported record mode %q", ErrInvalidConfig, rec.Mode)
	}

	updated, persistErr := s.applyAndPersistObservation(ctx, rec.AccrualID, obs, sendErr)
	if persistErr != nil {
		return rec, persistErr
	}
	return updated, sendErr
}

func (s *Service) sendLive(ctx context.Context, rec Record, payload AccrualPayload) (Observation, error) {
	field := s.liveClient.ExternalField()
	if field == "" {
		return Observation{
			ObservedAt:     time.Now().UTC(),
			Source:         "live-1c",
			TransportState: TransportNeedsReconciliation,
			DocumentState:  DocumentUnknown,
		}, fmt.Errorf("%w: unique external ID field is not configured for live OData", ErrNeedsReconciliation)
	}

	existing, err := s.liveClient.PreflightByExternalID(ctx, rec.ExternalID)
	if err != nil {
		return Observation{
			ObservedAt:     time.Now().UTC(),
			Source:         "live-1c",
			TransportState: TransportNeedsReconciliation,
			DocumentState:  DocumentUnknown,
		}, err
	}
	if existing != nil {
		_, obs, readErr := s.liveClient.ReadByRefKey(ctx, existing.RefKey)
		if readErr != nil {
			return preserveLiveDocOnFailure(obs, *existing, readErr, DocumentUnknown), readErr
		}
		return obs, nil
	}

	body := map[string]any{
		field:             payload.ExternalID,
		"ContainerNumber": payload.ContainerNumber,
		"TotalMinor":      payload.TotalMinor,
		"Currency":        payload.Currency,
	}
	doc, createObs, err := s.liveClient.CreateDraft(ctx, body)
	if err != nil {
		return createObs, err
	}
	if err := s.liveClient.Post(ctx, doc.RefKey); err != nil {
		return preserveLiveDocOnFailure(Observation{ResponsePayload: createObs.ResponsePayload}, doc, err, DocumentPending), err
	}
	_, readObs, readErr := s.liveClient.ReadByRefKey(ctx, doc.RefKey)
	if readErr != nil {
		return preserveLiveDocOnFailure(readObs, doc, readErr, DocumentPending), readErr
	}
	return readObs, nil
}

func preserveLiveDocOnFailure(obs Observation, doc ODataDocument, err error, fallbackDocState DocumentState) Observation {
	if obs.ObservedAt.IsZero() {
		obs.ObservedAt = time.Now().UTC()
	}
	if obs.Source == "" {
		obs.Source = "live-1c"
	}
	if obs.TransportState == "" {
		obs.TransportState = TransportNeedsReconciliation
	}
	if obs.RefKey == "" && doc.RefKey != "" {
		obs.RefKey = doc.RefKey
	}
	if obs.InvoiceNumber == "" && doc.Number != "" {
		obs.InvoiceNumber = doc.Number
	}
	if errors.Is(err, ErrRemoteNotFound) {
		obs.DocumentState = DocumentMissing
	} else if obs.DocumentState == "" {
		obs.DocumentState = fallbackDocState
	}
	return obs
}

// RefreshStatus запрашивает текущее состояние счета в 1С без повторного создания.
func (s *Service) RefreshStatus(ctx context.Context, accrualID int64) (Record, error) {
	return s.RefreshStatusWithOptions(ctx, accrualID, CommandOptions{})
}

// RefreshStatusWithOptions сверяет состояние счета в 1С с проверкой прав и версии формы под блокировкой.
func (s *Service) RefreshStatusWithOptions(ctx context.Context, accrualID int64, opts CommandOptions) (Record, error) {
	if s == nil || s.pool == nil {
		return Record{}, fmt.Errorf("%w: exchange service is not initialized", ErrInvalidConfig)
	}
	if accrualID <= 0 {
		return Record{}, fmt.Errorf("%w: accrualID must be positive", ErrNotFound)
	}
	rec, err := s.loadForRefresh(ctx, accrualID, opts)
	if err != nil {
		return Record{}, err
	}

	var obs Observation
	var refreshErr error
	switch rec.Mode {
	case ModeMock:
		if s.mockClient == nil {
			return rec, fmt.Errorf("%w: mock client unavailable", ErrInvalidConfig)
		}
		obs, refreshErr = s.mockClient.RefreshStatus(ctx, rec.ExternalID)
	case ModeLive:
		if s.liveClient == nil {
			return rec, fmt.Errorf("%w: live adapter unavailable", ErrInvalidConfig)
		}
		if rec.CurrentRefKey != "" {
			_, obs, refreshErr = s.liveClient.ReadByRefKey(ctx, rec.CurrentRefKey)
		} else {
			doc, err := s.liveClient.PreflightByExternalID(ctx, rec.ExternalID)
			if err != nil {
				obs = Observation{
					ObservedAt:     time.Now().UTC(),
					Source:         "live-1c",
					TransportState: TransportNeedsReconciliation,
				}
				refreshErr = err
			} else if doc == nil {
				obs = Observation{
					ObservedAt:     time.Now().UTC(),
					Source:         "live-1c",
					TransportState: TransportNeedsReconciliation,
					DocumentState:  DocumentMissing,
				}
				refreshErr = ErrRemoteNotFound
			} else {
				_, obs, refreshErr = s.liveClient.ReadByRefKey(ctx, doc.RefKey)
			}
		}
	default:
		return rec, fmt.Errorf("%w: unsupported record mode %q", ErrInvalidConfig, rec.Mode)
	}

	updated, persistErr := s.applyAndPersistObservation(ctx, accrualID, obs, refreshErr)
	if persistErr != nil {
		return rec, persistErr
	}
	return updated, refreshErr
}

// GetByAccrualID возвращает запись обмена для начисления.
func (s *Service) GetByAccrualID(ctx context.Context, accrualID int64) (Record, error) {
	if s == nil || s.pool == nil {
		return Record{}, fmt.Errorf("%w: exchange service is not initialized", ErrInvalidConfig)
	}
	rec, err := scanExchangeRecord(s.pool.QueryRow(ctx, selectExchangeByAccrualSQL, accrualID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Record{}, fmt.Errorf("%w: exchange record for accrual %d", ErrNotFound, accrualID)
	}
	if err != nil {
		return Record{}, fmt.Errorf("load exchange record %d: %w", accrualID, err)
	}
	return rec, nil
}

// ListByAccrualIDs загружает записи обмена для списка начислений.
func (s *Service) ListByAccrualIDs(ctx context.Context, accrualIDs []int64) (map[int64]Record, error) {
	res := make(map[int64]Record, len(accrualIDs))
	if s == nil || s.pool == nil || len(accrualIDs) == 0 {
		return res, nil
	}
	rows, err := s.pool.Query(ctx, `
SELECT
    accrual_id, external_id, mode, correlation_id, request_hash,
    transport_state, document_state,
    COALESCE(first_invoice_number, ''), COALESCE(first_ref_key, ''), first_observed_at,
    COALESCE(current_invoice_number, ''), COALESCE(current_ref_key, ''),
    (SELECT count(*) FROM exchange_record_history h WHERE h.exchange_record_id = exchange_records.id) AS operation_version
FROM exchange_records
WHERE accrual_id = ANY($1)`, accrualIDs)
	if err != nil {
		return nil, fmt.Errorf("list exchange records: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		rec, err := scanExchangeRecord(rows)
		if err != nil {
			return nil, err
		}
		res[rec.AccrualID] = rec
	}
	return res, rows.Err()
}

// DetailsByAccrualIDs loads exchange records, request payloads and history
// attempts for the given accruals in a constant number of batched queries.
// History rows are ordered by observed_at, id; payloads are for financial-role
// HTML rendering and are excluded from JSON encoding.
func (s *Service) DetailsByAccrualIDs(ctx context.Context, accrualIDs []int64) (map[int64]ExchangeDetails, error) {
	res := make(map[int64]ExchangeDetails, len(accrualIDs))
	if s == nil || s.pool == nil || len(accrualIDs) == 0 {
		return res, nil
	}

	rows, err := s.pool.Query(ctx, `
SELECT
    r.accrual_id, r.id, r.external_id, r.mode, r.correlation_id, r.request_hash,
    r.transport_state, r.document_state,
    COALESCE(r.first_invoice_number, ''), COALESCE(r.first_ref_key, ''), r.first_observed_at,
    COALESCE(r.current_invoice_number, ''), COALESCE(r.current_ref_key, ''),
    (SELECT count(*) FROM exchange_record_history h WHERE h.exchange_record_id = r.id),
    r.request_payload
FROM exchange_records r
WHERE r.accrual_id = ANY($1)`, accrualIDs)
	if err != nil {
		return nil, fmt.Errorf("list exchange details: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			accrualID int64
			recordID  int64
			rec       Record
			modeStr   string
			tsStr     string
			dsStr     string
			request   []byte
		)
		if err := rows.Scan(
			&accrualID, &recordID, &rec.ExternalID, &modeStr, &rec.CorrelationID, &rec.PayloadHash,
			&tsStr, &dsStr,
			&rec.FirstObservedInvoiceNumber, &rec.FirstObservedRefKey, &rec.FirstObservedAt,
			&rec.CurrentInvoiceNumber, &rec.CurrentRefKey,
			&rec.OperationVersion,
			&request,
		); err != nil {
			return nil, fmt.Errorf("scan exchange details: %w", err)
		}
		rec.AccrualID = accrualID
		rec.Mode = Mode(modeStr)
		rec.TransportState = TransportState(tsStr)
		rec.DocumentState = DocumentState(dsStr)
		res[accrualID] = ExchangeDetails{
			Record:         rec,
			RequestPayload: append([]byte(nil), request...),
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()

	historyRows, err := s.pool.Query(ctx, `
SELECT
    r.accrual_id, h.observed_at, h.transport_state, h.document_state,
    COALESCE(h.invoice_number, ''), COALESCE(h.ref_key, ''), COALESCE(h.correlation_id, ''),
    COALESCE(h.response_payload::text, '')
FROM exchange_record_history h
JOIN exchange_records r ON r.id = h.exchange_record_id
WHERE r.accrual_id = ANY($1)
ORDER BY h.observed_at, h.id`, accrualIDs)
	if err != nil {
		return nil, fmt.Errorf("list exchange history details: %w", err)
	}
	defer historyRows.Close()

	for historyRows.Next() {
		var (
			accrualID   int64
			row         ExchangeHistoryRow
			tsStr       string
			dsStr       string
			payloadText string
		)
		if err := historyRows.Scan(
			&accrualID, &row.ObservedAt, &tsStr, &dsStr,
			&row.InvoiceNumber, &row.RefKey, &row.CorrelationID,
			&payloadText,
		); err != nil {
			return nil, fmt.Errorf("scan exchange history details: %w", err)
		}
		row.TransportState = TransportState(tsStr)
		row.DocumentState = DocumentState(dsStr)
		if payloadText != "" {
			row.ResponsePayload = []byte(payloadText)
		}
		details, ok := res[accrualID]
		if !ok {
			continue
		}
		details.History = append(details.History, row)
		res[accrualID] = details
	}
	if err := historyRows.Err(); err != nil {
		return nil, err
	}
	return res, nil
}

func currentExchangeVersionTx(ctx context.Context, tx pgx.Tx, accrualID int64) (int64, error) {
	var version int64
	if err := tx.QueryRow(ctx, `
SELECT COALESCE((
    SELECT count(*)
    FROM exchange_record_history h
    JOIN exchange_records r ON r.id = h.exchange_record_id
    WHERE r.accrual_id = $1
), 0)`, accrualID).Scan(&version); err != nil {
		return 0, fmt.Errorf("load exchange operation version %d: %w", accrualID, err)
	}
	return version, nil
}

func (s *Service) loadForRefresh(ctx context.Context, accrualID int64, opts CommandOptions) (Record, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Record{}, fmt.Errorf("begin exchange refresh tx: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	var lockedID int64
	if err := tx.QueryRow(ctx, `SELECT id FROM accruals WHERE id = $1 FOR UPDATE`, accrualID).Scan(&lockedID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Record{}, fmt.Errorf("%w: accrual %d", ErrNotFound, accrualID)
		}
		return Record{}, fmt.Errorf("lock accrual %d: %w", accrualID, err)
	}

	if opts.BeforeCheck != nil {
		version, err := currentExchangeVersionTx(ctx, tx, accrualID)
		if err != nil {
			return Record{}, err
		}
		if err := opts.BeforeCheck(ctx, tx, version); err != nil {
			return Record{}, err
		}
	}

	rec, err := scanExchangeRecord(tx.QueryRow(ctx, selectExchangeByAccrualSQL, accrualID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Record{}, fmt.Errorf("%w: exchange record for accrual %d", ErrNotFound, accrualID)
	}
	if err != nil {
		return Record{}, fmt.Errorf("load exchange record %d: %w", accrualID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Record{}, fmt.Errorf("commit exchange refresh tx: %w", err)
	}
	return rec, nil
}

func (s *Service) claimOrLoadForSend(ctx context.Context, accrualID int64, opts CommandOptions) (Record, AccrualPayload, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Record{}, AccrualPayload{}, fmt.Errorf("begin exchange claim tx: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	var lockedTotalMinor int64
	if err := tx.QueryRow(ctx, `SELECT total_minor FROM accruals WHERE id = $1 FOR UPDATE`, accrualID).Scan(&lockedTotalMinor); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Record{}, AccrualPayload{}, fmt.Errorf("%w: accrual %d", ErrNotFound, accrualID)
		}
		return Record{}, AccrualPayload{}, fmt.Errorf("lock accrual %d: %w", accrualID, err)
	}
	if opts.BeforeCheck != nil {
		version, err := currentExchangeVersionTx(ctx, tx, accrualID)
		if err != nil {
			return Record{}, AccrualPayload{}, err
		}
		if err := opts.BeforeCheck(ctx, tx, version); err != nil {
			return Record{}, AccrualPayload{}, err
		}
	}
	if lockedTotalMinor == 0 {
		return Record{}, AccrualPayload{}, fmt.Errorf("%w: accrual %d has zero total_minor", ErrZeroAccrual, accrualID)
	}

	// If an exchange record already exists, reuse its frozen payload and identity.
	var rawPayload []byte
	var existingID int64
	var existing Record
	var modeStr, tsStr, dsStr string
	err = tx.QueryRow(ctx, `
SELECT
    id, accrual_id, external_id, mode, correlation_id, request_hash,
    transport_state, document_state,
    COALESCE(first_invoice_number, ''), COALESCE(first_ref_key, ''), first_observed_at,
    COALESCE(current_invoice_number, ''), COALESCE(current_ref_key, ''),
    request_payload
FROM exchange_records
WHERE accrual_id = $1
FOR UPDATE`, accrualID).Scan(
		&existingID, &existing.AccrualID, &existing.ExternalID, &modeStr, &existing.CorrelationID, &existing.PayloadHash,
		&tsStr, &dsStr,
		&existing.FirstObservedInvoiceNumber, &existing.FirstObservedRefKey, &existing.FirstObservedAt,
		&existing.CurrentInvoiceNumber, &existing.CurrentRefKey,
		&rawPayload,
	)
	if err == nil {
		existing.Mode = Mode(modeStr)
		existing.TransportState = TransportState(tsStr)
		existing.DocumentState = DocumentState(dsStr)
		var payload AccrualPayload
		if err := json.Unmarshal(rawPayload, &payload); err != nil {
			return Record{}, AccrualPayload{}, fmt.Errorf("decode frozen request_payload: %w", err)
		}
		if payload.TotalMinor == 0 {
			return Record{}, AccrualPayload{}, fmt.Errorf("%w: accrual %d has zero total_minor", ErrZeroAccrual, accrualID)
		}
		switch existing.TransportState {
		case TransportRequestInProgress:
			return existing, AccrualPayload{}, fmt.Errorf("%w: accrual %d", ErrInProgress, accrualID)
		case TransportNeedsReconciliation:
			return existing, AccrualPayload{}, fmt.Errorf("%w: accrual %d requires reconciliation before retry", ErrNeedsReconciliation, accrualID)
		case TransportAcceptedByTransport, TransportDocumentKnown:
			return existing, AccrualPayload{}, fmt.Errorf("%w: accrual %d", ErrAlreadySent, accrualID)
		}
		claimTS := TransportRequestInProgress
		if _, err := tx.Exec(ctx, `
UPDATE exchange_records
SET transport_state = $1, updated_at = now()
WHERE id = $2`, string(claimTS), existingID); err != nil {
			return Record{}, AccrualPayload{}, fmt.Errorf("claim existing exchange_records: %w", err)
		}
		existing.TransportState = claimTS
		if _, err := tx.Exec(ctx, `
INSERT INTO exchange_record_history (
    exchange_record_id, transport_state, document_state,
    invoice_number, ref_key, correlation_id, response_payload
) VALUES ($1, $2, $3, NULLIF($4, ''), NULLIF($5, ''), $6, NULL)`,
			existingID,
			string(claimTS),
			string(existing.DocumentState),
			existing.CurrentInvoiceNumber,
			existing.CurrentRefKey,
			existing.CorrelationID,
		); err != nil {
			return Record{}, AccrualPayload{}, fmt.Errorf("append exchange claim history: %w", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return Record{}, AccrualPayload{}, fmt.Errorf("commit exchange reuse tx: %w", err)
		}
		return existing, payload, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Record{}, AccrualPayload{}, fmt.Errorf("query existing exchange record: %w", err)
	}

	// Build canonical payload from the accrual row.
	var (
		lessee, containerNum, taxMode, currency, termsVersion string
		dateFrom, dateToExcl                                  time.Time
		freeApplied, paidDays, vatRateBps                     int
		rateMinor, baseMinor, vatMinor, totalMinor            int64
	)
	err = tx.QueryRow(ctx, `
SELECT
    l.lessee, c.container_number, a.date_from, a.date_to_exclusive,
    a.free_days_applied, a.paid_days, a.rate_minor, a.base_minor,
    a.vat_mode, a.vat_rate_bps, a.vat_minor, a.total_minor,
    a.currency, a.terms_version
FROM accruals a
JOIN leases l ON l.id = a.lease_id
JOIN containers c ON c.id = l.container_id
WHERE a.id = $1`, accrualID).Scan(
		&lessee, &containerNum, &dateFrom, &dateToExcl,
		&freeApplied, &paidDays, &rateMinor, &baseMinor,
		&taxMode, &vatRateBps, &vatMinor, &totalMinor,
		&currency, &termsVersion,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return Record{}, AccrualPayload{}, fmt.Errorf("%w: accrual %d", ErrNotFound, accrualID)
	}
	if err != nil {
		return Record{}, AccrualPayload{}, fmt.Errorf("load accrual %d for exchange: %w", accrualID, err)
	}

	extID := fmt.Sprintf("accrual-%d", accrualID)
	corrID := newCorrelationID(accrualID)
	payload := AccrualPayload{
		ExternalID:      extID,
		Mode:            s.mode,
		CustomerRef:     lessee,
		ContainerNumber: containerNum,
		From:            dateFrom.Format("2006-01-02"),
		ToExclusive:     dateToExcl.Format("2006-01-02"),
		FreeDaysApplied: freeApplied,
		BillableDays:    paidDays,
		DailyRateMinor:  rateMinor,
		BaseMinor:       baseMinor,
		TaxMode:         taxMode,
		VatRateBps:      vatRateBps,
		VatMinor:        vatMinor,
		TotalMinor:      totalMinor,
		Currency:        currency,
		TermsVersion:    termsVersion,
	}
	if taxMode == "vat_included" {
		payload.NetMinor = baseMinor
	}
	hash, err := payload.CanonicalHash()
	if err != nil {
		return Record{}, AccrualPayload{}, fmt.Errorf("hash accrual payload: %w", err)
	}
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return Record{}, AccrualPayload{}, fmt.Errorf("marshal accrual payload: %w", err)
	}

	var exchangeID int64
	if err := tx.QueryRow(ctx, `
INSERT INTO exchange_records (
    accrual_id, external_id, mode, correlation_id,
    transport_state, document_state,
    request_payload, request_hash
) VALUES ($1, $2, $3, $4, 'request_in_progress', 'unknown', $5, $6)
RETURNING id`,
		accrualID, extID, string(s.mode), corrID, payloadBytes, hash,
	).Scan(&exchangeID); err != nil {
		return Record{}, AccrualPayload{}, fmt.Errorf("insert exchange_records: %w", err)
	}

	if _, err := tx.Exec(ctx, `
INSERT INTO exchange_record_history (
    exchange_record_id, transport_state, document_state, correlation_id, response_payload
) VALUES ($1, 'request_in_progress', 'unknown', $2, NULL)`,
		exchangeID, corrID,
	); err != nil {
		return Record{}, AccrualPayload{}, fmt.Errorf("insert initial exchange history: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return Record{}, AccrualPayload{}, fmt.Errorf("commit exchange claim tx: %w", err)
	}

	return Record{
		AccrualID:      accrualID,
		ExternalID:     extID,
		Mode:           s.mode,
		CorrelationID:  corrID,
		PayloadHash:    hash,
		TransportState: TransportRequestInProgress,
		DocumentState:  DocumentUnknown,
	}, payload, nil
}

func (s *Service) applyAndPersistObservation(ctx context.Context, accrualID int64, obs Observation, callErr error) (Record, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Record{}, fmt.Errorf("begin exchange update tx: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	var exchangeID int64
	var rec Record
	var modeStr, tsStr, dsStr string
	if err := tx.QueryRow(ctx, `
SELECT
    id, accrual_id, external_id, mode, correlation_id, request_hash,
    transport_state, document_state,
    COALESCE(first_invoice_number, ''), COALESCE(first_ref_key, ''), first_observed_at,
    COALESCE(current_invoice_number, ''), COALESCE(current_ref_key, '')
FROM exchange_records
WHERE accrual_id = $1
FOR UPDATE`, accrualID).Scan(
		&exchangeID, &rec.AccrualID, &rec.ExternalID, &modeStr, &rec.CorrelationID, &rec.PayloadHash,
		&tsStr, &dsStr,
		&rec.FirstObservedInvoiceNumber, &rec.FirstObservedRefKey, &rec.FirstObservedAt,
		&rec.CurrentInvoiceNumber, &rec.CurrentRefKey,
	); err != nil {
		return Record{}, fmt.Errorf("lock exchange record %d: %w", accrualID, err)
	}
	rec.Mode = Mode(modeStr)
	rec.TransportState = TransportState(tsStr)
	rec.DocumentState = DocumentState(dsStr)

	next := ApplyObservation(rec, obs)
	lastErr := ""
	if callErr != nil {
		lastErr = callErr.Error()
	}

	if _, err := tx.Exec(ctx, `
UPDATE exchange_records
SET
    transport_state = $1,
    document_state = $2,
    first_invoice_number = NULLIF($3, ''),
    first_ref_key = NULLIF($4, ''),
    first_observed_at = $5,
    current_invoice_number = NULLIF($6, ''),
    current_ref_key = NULLIF($7, ''),
    last_error = $8,
    updated_at = now()
WHERE id = $9`,
		string(next.TransportState),
		string(next.DocumentState),
		next.FirstObservedInvoiceNumber,
		next.FirstObservedRefKey,
		next.FirstObservedAt,
		next.CurrentInvoiceNumber,
		next.CurrentRefKey,
		lastErr,
		exchangeID,
	); err != nil {
		return Record{}, fmt.Errorf("update exchange_records: %w", err)
	}

	var responsePayloadArg any
	if normalized := normalizeResponsePayload(obs.ResponsePayload); normalized != nil {
		responsePayloadArg = normalized
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO exchange_record_history (
    exchange_record_id, transport_state, document_state,
    invoice_number, ref_key, correlation_id, response_payload
) VALUES ($1, $2, $3, NULLIF($4, ''), NULLIF($5, ''), $6, $7)`,
		exchangeID,
		string(next.TransportState),
		string(next.DocumentState),
		next.CurrentInvoiceNumber,
		next.CurrentRefKey,
		next.CorrelationID,
		responsePayloadArg,
	); err != nil {
		return Record{}, fmt.Errorf("append exchange_record_history: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return Record{}, fmt.Errorf("commit exchange update tx: %w", err)
	}
	return next, nil
}

const selectExchangeByAccrualSQL = `
SELECT
    accrual_id, external_id, mode, correlation_id, request_hash,
    transport_state, document_state,
    COALESCE(first_invoice_number, ''), COALESCE(first_ref_key, ''), first_observed_at,
    COALESCE(current_invoice_number, ''), COALESCE(current_ref_key, ''),
    (SELECT count(*) FROM exchange_record_history h WHERE h.exchange_record_id = exchange_records.id) AS operation_version
FROM exchange_records
WHERE accrual_id = $1`

type exchangeScanner interface {
	Scan(dest ...any) error
}

func scanExchangeRecord(s exchangeScanner) (Record, error) {
	var rec Record
	var modeStr, tsStr, dsStr string
	err := s.Scan(
		&rec.AccrualID, &rec.ExternalID, &modeStr, &rec.CorrelationID, &rec.PayloadHash,
		&tsStr, &dsStr,
		&rec.FirstObservedInvoiceNumber, &rec.FirstObservedRefKey, &rec.FirstObservedAt,
		&rec.CurrentInvoiceNumber, &rec.CurrentRefKey,
		&rec.OperationVersion,
	)
	if err != nil {
		return Record{}, err
	}
	rec.Mode = Mode(modeStr)
	rec.TransportState = TransportState(tsStr)
	rec.DocumentState = DocumentState(dsStr)
	return rec, nil
}

func newCorrelationID(accrualID int64) string {
	var buf [6]byte
	_, _ = rand.Read(buf[:])
	return fmt.Sprintf("exch-%d-%s", accrualID, strings.ToLower(hex.EncodeToString(buf[:])))
}

// normalizeResponsePayload keeps a JSON object body verbatim and wraps any
// non-JSON, array or scalar body into {"raw":"<bounded>"} so the history CHECK
// (jsonb_typeof = object OR NULL) always holds. Empty bodies are stored as NULL.
func normalizeResponsePayload(raw []byte) []byte {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	if len(trimmed) > ResponsePayloadLimit {
		trimmed = truncateUTF8Bytes(trimmed, ResponsePayloadLimit)
	}
	if len(trimmed) > 0 && trimmed[0] == '{' && utf8.Valid(trimmed) && json.Valid(trimmed) {
		return append([]byte(nil), trimmed...)
	}
	return wrapRawResponsePayload(trimmed)
}

func wrapRawResponsePayload(raw []byte) []byte {
	raw = truncateUTF8Bytes(raw, ResponsePayloadLimit)
	marshal := func(b []byte) []byte {
		out, _ := json.Marshal(map[string]string{"raw": string(b)})
		return out
	}
	out := marshal(raw)
	if len(out) <= ResponsePayloadLimit {
		return out
	}
	lo, hi := 0, len(raw)
	var best []byte
	for lo <= hi {
		mid := (lo + hi) / 2
		candidate := marshal(truncateUTF8Bytes(raw, mid))
		if len(candidate) <= ResponsePayloadLimit {
			best = candidate
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	if best == nil {
		best = marshal(nil)
	}
	return best
}

func truncateUTF8Bytes(raw []byte, limit int) []byte {
	if limit <= 0 {
		return nil
	}
	if len(raw) <= limit {
		return raw
	}
	cut := limit
	for i := 0; i < 3 && cut > 0 && cut < len(raw) && !utf8.RuneStart(raw[cut]); i++ {
		cut--
	}
	return raw[:cut]
}
