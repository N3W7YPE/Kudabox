package exchange

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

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

// Send инициирует или повторяет передачу начисления в 1С.
// Вся работа с БД выполняется короткими транзакциями до и после HTTP-вызова.
func (s *Service) Send(ctx context.Context, accrualID int64) (Record, error) {
	if s == nil || s.pool == nil {
		return Record{}, fmt.Errorf("%w: exchange service is not initialized", ErrInvalidConfig)
	}
	if accrualID <= 0 {
		return Record{}, fmt.Errorf("%w: accrualID must be positive", ErrNotFound)
	}

	rec, payload, err := s.claimOrLoadForSend(ctx, accrualID)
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
		return obs, readErr
	}

	body := map[string]any{
		"KudaboxExternalId": payload.ExternalID,
		"ContainerNumber":   payload.ContainerNumber,
		"TotalMinor":        payload.TotalMinor,
		"Currency":          payload.Currency,
	}
	doc, createObs, err := s.liveClient.CreateDraft(ctx, body)
	if err != nil {
		return createObs, err
	}
	if err := s.liveClient.Post(ctx, doc.RefKey); err != nil {
		return Observation{
			ObservedAt:     time.Now().UTC(),
			Source:         "live-1c",
			TransportState: TransportNeedsReconciliation,
			DocumentState:  DocumentPending,
			RefKey:         doc.RefKey,
		}, err
	}
	_, readObs, readErr := s.liveClient.ReadByRefKey(ctx, doc.RefKey)
	return readObs, readErr
}

// RefreshStatus запрашивает текущее состояние счета в 1С без повторного создания.
func (s *Service) RefreshStatus(ctx context.Context, accrualID int64) (Record, error) {
	if s == nil || s.pool == nil {
		return Record{}, fmt.Errorf("%w: exchange service is not initialized", ErrInvalidConfig)
	}
	rec, err := s.GetByAccrualID(ctx, accrualID)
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
					ObservedAt:    time.Now().UTC(),
					Source:        "live-1c",
					DocumentState: DocumentMissing,
				}
				refreshErr = ErrNotFound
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
    COALESCE(current_invoice_number, ''), COALESCE(current_ref_key, '')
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

func (s *Service) claimOrLoadForSend(ctx context.Context, accrualID int64) (Record, AccrualPayload, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Record{}, AccrualPayload{}, fmt.Errorf("begin exchange claim tx: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	// If an exchange record already exists, reuse its frozen payload and identity.
	var rawPayload []byte
	var existing Record
	var modeStr, tsStr, dsStr string
	err = tx.QueryRow(ctx, `
SELECT
    accrual_id, external_id, mode, correlation_id, request_hash,
    transport_state, document_state,
    COALESCE(first_invoice_number, ''), COALESCE(first_ref_key, ''), first_observed_at,
    COALESCE(current_invoice_number, ''), COALESCE(current_ref_key, ''),
    request_payload
FROM exchange_records
WHERE accrual_id = $1
FOR UPDATE`, accrualID).Scan(
		&existing.AccrualID, &existing.ExternalID, &modeStr, &existing.CorrelationID, &existing.PayloadHash,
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
    exchange_record_id, transport_state, document_state, correlation_id
) VALUES ($1, 'request_in_progress', 'unknown', $2)`,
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

	if _, err := tx.Exec(ctx, `
INSERT INTO exchange_record_history (
    exchange_record_id, transport_state, document_state,
    invoice_number, ref_key, correlation_id
) VALUES ($1, $2, $3, NULLIF($4, ''), NULLIF($5, ''), $6)`,
		exchangeID,
		string(next.TransportState),
		string(next.DocumentState),
		next.CurrentInvoiceNumber,
		next.CurrentRefKey,
		next.CorrelationID,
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
    COALESCE(current_invoice_number, ''), COALESCE(current_ref_key, '')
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
