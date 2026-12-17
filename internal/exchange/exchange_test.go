package exchange

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"

	"kudabox/internal/containers"
	"kudabox/internal/db"
	"kudabox/internal/leases"
)

type persistentMockState struct {
	Seq       int                            `json:"seq"`
	ByKey     map[string]*persistentMockItem `json:"byKey"`
	ByAccrual map[string]string              `json:"byAccrual"`
}

type persistentMockItem struct {
	Mode                       string `json:"mode"`
	CorrelationID              string `json:"correlationId"`
	ExternalID                 string `json:"externalId"`
	IdempotencyKey             string `json:"idempotencyKey"`
	PayloadHash                string `json:"payloadHash"`
	TransportStatus            string `json:"transportStatus"`
	DocumentStatus             string `json:"documentStatus"`
	FirstObservedInvoiceNumber string `json:"firstObservedInvoiceNumber,omitempty"`
	FirstObservedRefKey        string `json:"firstObservedRefKey,omitempty"`
	CurrentInvoiceNumber       string `json:"currentInvoiceNumber,omitempty"`
	CurrentRefKey              string `json:"currentRefKey,omitempty"`
}

type persistentMock struct {
	mu               sync.Mutex
	dataDir          string
	state            persistentMockState
	failAfterPersist atomic.Bool
	postCalls        atomic.Int64
}

func newPersistentMock(t *testing.T, dataDir string) *persistentMock {
	t.Helper()
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatalf("mkdir mock data dir: %v", err)
	}
	m := &persistentMock{
		dataDir: dataDir,
		state: persistentMockState{
			ByKey:     make(map[string]*persistentMockItem),
			ByAccrual: make(map[string]string),
		},
	}
	m.load(t)
	return m
}

func (m *persistentMock) statePath() string {
	return filepath.Join(m.dataDir, "state.json")
}

func (m *persistentMock) load(t *testing.T) {
	t.Helper()
	raw, err := os.ReadFile(m.statePath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		t.Fatalf("read mock state: %v", err)
	}
	var loaded persistentMockState
	if err := json.Unmarshal(raw, &loaded); err != nil {
		t.Fatalf("decode mock state: %v", err)
	}
	if loaded.ByKey == nil {
		loaded.ByKey = make(map[string]*persistentMockItem)
	}
	if loaded.ByAccrual == nil {
		loaded.ByAccrual = make(map[string]string)
	}
	m.state = loaded
}

func (m *persistentMock) persistLocked() error {
	raw, err := json.MarshalIndent(m.state, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(m.dataDir, "state-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return os.Rename(tmpPath, m.statePath())
}

func (m *persistentMock) invoiceCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state.Seq
}

func (m *persistentMock) mutateInvoiceNumber(t *testing.T, externalID, newNumber string) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	key, ok := m.state.ByAccrual[externalID]
	if !ok {
		t.Fatalf("invoice %q not found for mutation", externalID)
	}
	item := m.state.ByKey[key]
	item.CurrentInvoiceNumber = newNumber
	if err := m.persistLocked(); err != nil {
		t.Fatalf("persist mutated invoice: %v", err)
	}
}

func (m *persistentMock) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /accruals", func(w http.ResponseWriter, r *http.Request) {
		m.postCalls.Add(1)
		var payload AccrualPayload
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		idemKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
		if idemKey == "" {
			idemKey = payload.ExternalID
		}
		corrID := strings.TrimSpace(r.Header.Get("X-Correlation-Id"))
		raw, _ := json.Marshal(payload)
		sum := sha256.Sum256(raw)
		hash := hex.EncodeToString(sum[:])

		m.mu.Lock()
		defer m.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if existing, ok := m.state.ByKey[idemKey]; ok {
			if existing.PayloadHash != hash {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"mode":            "mock",
					"correlationId":   corrID,
					"externalId":      payload.ExternalID,
					"transportStatus": "needs_reconciliation",
					"documentStatus":  existing.DocumentStatus,
					"code":            "payload_mismatch",
					"error":           "payload mismatch",
				})
				return
			}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"mode":                       "mock",
				"correlationId":              existing.CorrelationID,
				"externalId":                 existing.ExternalID,
				"transportStatus":            existing.TransportStatus,
				"documentStatus":             existing.DocumentStatus,
				"replay":                     true,
				"firstObservedInvoiceNumber": existing.FirstObservedInvoiceNumber,
				"firstObservedRefKey":        existing.FirstObservedRefKey,
				"currentInvoiceNumber":       existing.CurrentInvoiceNumber,
				"currentRefKey":              existing.CurrentRefKey,
			})
			return
		}

		m.state.Seq++
		invNum := fmt.Sprintf("DEMO-%04d", m.state.Seq)
		refKey := fmt.Sprintf("mock-invoice-%04d", m.state.Seq)
		item := &persistentMockItem{
			Mode:                       "mock",
			CorrelationID:              corrID,
			ExternalID:                 payload.ExternalID,
			IdempotencyKey:             idemKey,
			PayloadHash:                hash,
			TransportStatus:            "accepted_by_transport",
			DocumentStatus:             "issued",
			FirstObservedInvoiceNumber: invNum,
			FirstObservedRefKey:        refKey,
			CurrentInvoiceNumber:       invNum,
			CurrentRefKey:              refKey,
		}
		m.state.ByKey[idemKey] = item
		m.state.ByAccrual[payload.ExternalID] = idemKey
		if err := m.persistLocked(); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}

		if m.failAfterPersist.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"mode":            "mock",
				"correlationId":   corrID,
				"externalId":      payload.ExternalID,
				"transportStatus": "needs_reconciliation",
				"code":            "reconciliation_required",
				"error":           "simulated failure after persistence",
			})
			return
		}

		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"mode":                       "mock",
			"correlationId":              item.CorrelationID,
			"externalId":                 item.ExternalID,
			"transportStatus":            item.TransportStatus,
			"documentStatus":             item.DocumentStatus,
			"replay":                     false,
			"firstObservedInvoiceNumber": item.FirstObservedInvoiceNumber,
			"firstObservedRefKey":        item.FirstObservedRefKey,
			"currentInvoiceNumber":       item.CurrentInvoiceNumber,
			"currentRefKey":              item.CurrentRefKey,
		})
	})

	mux.HandleFunc("GET /invoices/by-accrual/{external_id}", func(w http.ResponseWriter, r *http.Request) {
		extID := strings.TrimSpace(r.PathValue("external_id"))
		m.mu.Lock()
		defer m.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		key, ok := m.state.ByAccrual[extID]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"mode":           "mock",
				"externalId":     extID,
				"code":           "not_found",
				"documentStatus": "missing",
				"error":          "invoice not found",
			})
			return
		}
		_ = json.NewEncoder(w).Encode(m.state.ByKey[key])
	})

	return mux
}

func openTestPool(t *testing.T) (*pgxpool.Pool, int64, int64) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	pgContainer, err := postgres.Run(ctx,
		"postgres:16-alpine",
		postgres.WithDatabase("kudabox_test"),
		postgres.WithUsername("kudabox"),
		postgres.WithPassword("kudabox"),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).
				WithStartupTimeout(60*time.Second),
		),
	)
	if err != nil {
		t.Skipf("postgres testcontainer unavailable: %v", err)
	}
	t.Cleanup(func() {
		_ = pgContainer.Terminate(context.Background())
	})

	dsn, err := pgContainer.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("connection string: %v", err)
	}
	pool, err := db.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("db.Connect: %v", err)
	}
	t.Cleanup(pool.Close)

	if err := db.Migrate(pool); err != nil {
		t.Fatalf("db.Migrate: %v", err)
	}

	var facilityID int64
	if err := pool.QueryRow(ctx, `SELECT id FROM facilities ORDER BY id LIMIT 1`).Scan(&facilityID); err != nil {
		t.Fatalf("select facility: %v", err)
	}

	var userID int64
	if err := pool.QueryRow(ctx, `SELECT id FROM users WHERE role = 'lease_manager' LIMIT 1`).Scan(&userID); err != nil {
		t.Fatalf("select lease_manager user: %v", err)
	}

	return pool, facilityID, userID
}

func seedTestAccrual(t *testing.T, pool *pgxpool.Pool, facilityID, authorID int64, containerNum string) int64 {
	t.Helper()
	ctx := context.Background()
	owner := containerNum[:4]
	var containerID int64
	if err := pool.QueryRow(ctx, `
INSERT INTO containers (container_number, size_type_code, owner_code)
VALUES ($1, '45G1', $2)
RETURNING id`, containerNum, owner).Scan(&containerID); err != nil {
		t.Fatalf("insert container %s: %v", containerNum, err)
	}

	cStore := containers.NewStore(pool)
	gw := containers.NewGateway(pool, cStore)
	lStore := leases.NewStore(pool, gw, cStore, leases.DefaultTerms())

	issuedOn := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	returnedOn := time.Date(2026, 12, 10, 14, 0, 0, 0, time.UTC)

	leaseID, err := lStore.Issue(ctx, containerID, "OOO Demo Renter", issuedOn, 2, 120000, authorID)
	if err != nil {
		t.Fatalf("Issue(): %v", err)
	}
	res, err := lStore.Return(ctx, leaseID, returnedOn, facilityID, "empty", authorID)
	if err != nil {
		t.Fatalf("Return(): %v", err)
	}
	return res.AccrualID
}

func TestExchangeDurableBeforeHTTPAndRefreshLifecycle(t *testing.T) {
	pool, facilityID, authorID := openTestPool(t)
	ctx := context.Background()
	accrualID := seedTestAccrual(t, pool, facilityID, authorID, "CSQU3054383")

	dataDir := t.TempDir()
	mock1 := newPersistentMock(t, dataDir)
	srv1 := httptest.NewServer(mock1.handler())
	defer srv1.Close()

	svc, err := NewService(pool, Config{Mode: ModeMock, MockURL: srv1.URL})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	var (
		beforeHTTPCalled bool
		dbStateBefore    string
		dbDocBefore      string
		postCallsBefore  int64
	)
	svc.BeforeHTTP = func(rec Record) {
		beforeHTTPCalled = true
		postCallsBefore = mock1.postCalls.Load()
		if err := pool.QueryRow(ctx, `
SELECT transport_state, document_state
FROM exchange_records
WHERE accrual_id = $1`, rec.AccrualID).Scan(&dbStateBefore, &dbDocBefore); err != nil {
			t.Fatalf("query exchange_records inside BeforeHTTP: %v", err)
		}
	}

	sent, err := svc.Send(ctx, accrualID)
	if err != nil {
		t.Fatalf("Send(): %v", err)
	}
	if !beforeHTTPCalled {
		t.Fatalf("BeforeHTTP hook was not called")
	}
	if postCallsBefore != 0 {
		t.Fatalf("HTTP POST happened before durable DB persist: postCallsBefore=%d", postCallsBefore)
	}
	if dbStateBefore != string(TransportRequestInProgress) || dbDocBefore != string(DocumentUnknown) {
		t.Fatalf("durable state before HTTP = (%q, %q), want (request_in_progress, unknown)", dbStateBefore, dbDocBefore)
	}
	if sent.DocumentState != DocumentIssued || sent.FirstObservedInvoiceNumber != "DEMO-0001" || sent.FirstObservedRefKey != "mock-invoice-0001" {
		t.Fatalf("unexpected sent record: %+v", sent)
	}

	// Simulate mock1c restart backed by the same data directory between Send and RefreshStatus.
	srv1.Close()
	mock2 := newPersistentMock(t, dataDir)
	srv2 := httptest.NewServer(mock2.handler())
	defer srv2.Close()

	svc2, err := NewService(pool, Config{Mode: ModeMock, MockURL: srv2.URL})
	if err != nil {
		t.Fatalf("NewService(after restart): %v", err)
	}

	refreshed, err := svc2.RefreshStatus(ctx, accrualID)
	if err != nil {
		t.Fatalf("RefreshStatus(after restart): %v", err)
	}
	if refreshed.DocumentState != DocumentIssued ||
		refreshed.TransportState != TransportDocumentKnown ||
		refreshed.FirstObservedInvoiceNumber != "DEMO-0001" ||
		refreshed.FirstObservedRefKey != "mock-invoice-0001" {
		t.Fatalf("unexpected refreshed record after restart: %+v", refreshed)
	}

	// Mutate invoice number in mock: first_invoice_number stays DEMO-0001, current updates, history appends.
	var historyBefore int
	if err := pool.QueryRow(ctx, `
SELECT count(*)
FROM exchange_record_history h
JOIN exchange_records r ON r.id = h.exchange_record_id
WHERE r.accrual_id = $1`, accrualID).Scan(&historyBefore); err != nil {
		t.Fatalf("count history before mutation: %v", err)
	}

	mock2.mutateInvoiceNumber(t, refreshed.ExternalID, "DEMO-0001-RENUM")

	mutated, err := svc2.RefreshStatus(ctx, accrualID)
	if err != nil {
		t.Fatalf("RefreshStatus(after mutation): %v", err)
	}
	if mutated.FirstObservedInvoiceNumber != "DEMO-0001" {
		t.Fatalf("FirstObservedInvoiceNumber = %q, want DEMO-0001", mutated.FirstObservedInvoiceNumber)
	}
	if mutated.CurrentInvoiceNumber != "DEMO-0001-RENUM" {
		t.Fatalf("CurrentInvoiceNumber = %q, want DEMO-0001-RENUM", mutated.CurrentInvoiceNumber)
	}

	var dbFirstInv, dbCurrInv, dbFirstRef string
	var historyAfter int
	if err := pool.QueryRow(ctx, `
SELECT first_invoice_number, current_invoice_number, first_ref_key
FROM exchange_records
WHERE accrual_id = $1`, accrualID).Scan(&dbFirstInv, &dbCurrInv, &dbFirstRef); err != nil {
		t.Fatalf("load mutated exchange_records: %v", err)
	}
	if dbFirstInv != "DEMO-0001" || dbCurrInv != "DEMO-0001-RENUM" || dbFirstRef != "mock-invoice-0001" {
		t.Fatalf("DB exchange_records = (%q, %q, %q), want (DEMO-0001, DEMO-0001-RENUM, mock-invoice-0001)", dbFirstInv, dbCurrInv, dbFirstRef)
	}
	if err := pool.QueryRow(ctx, `
SELECT count(*)
FROM exchange_record_history h
JOIN exchange_records r ON r.id = h.exchange_record_id
WHERE r.accrual_id = $1`, accrualID).Scan(&historyAfter); err != nil {
		t.Fatalf("count history after mutation: %v", err)
	}
	if historyAfter != historyBefore+1 {
		t.Fatalf("history row count = %d, want %d", historyAfter, historyBefore+1)
	}
}

func TestExchangeLostResponseReconcilesViaRefreshWithoutDuplicate(t *testing.T) {
	pool, facilityID, authorID := openTestPool(t)
	ctx := context.Background()
	accrualID := seedTestAccrual(t, pool, facilityID, authorID, "MSCU1234567")

	dataDir := t.TempDir()
	mock := newPersistentMock(t, dataDir)
	mock.failAfterPersist.Store(true)
	srv := httptest.NewServer(mock.handler())
	defer srv.Close()

	svc, err := NewService(pool, Config{Mode: ModeMock, MockURL: srv.URL})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	rec, err := svc.Send(ctx, accrualID)
	if !errors.Is(err, ErrNeedsReconciliation) {
		t.Fatalf("Send(lost response) error = %v, want ErrNeedsReconciliation", err)
	}
	if rec.TransportState != TransportNeedsReconciliation {
		t.Fatalf("TransportState after lost response = %q, want needs_reconciliation", rec.TransportState)
	}
	if mock.invoiceCount() != 1 {
		t.Fatalf("mock invoiceCount after Send = %d, want 1", mock.invoiceCount())
	}

	refreshed, err := svc.RefreshStatus(ctx, accrualID)
	if err != nil {
		t.Fatalf("RefreshStatus(): %v", err)
	}
	if refreshed.DocumentState != DocumentIssued ||
		refreshed.TransportState != TransportDocumentKnown ||
		refreshed.FirstObservedInvoiceNumber != "DEMO-0001" ||
		refreshed.FirstObservedRefKey != "mock-invoice-0001" {
		t.Fatalf("unexpected refreshed record after lost response: %+v", refreshed)
	}
	if mock.invoiceCount() != 1 {
		t.Fatalf("mock invoiceCount after RefreshStatus = %d, want 1 (no duplicate invoice)", mock.invoiceCount())
	}
}

func TestExchangeZeroAccrualRejectedAndRemoteMissingDistinctFromLocalNotFound(t *testing.T) {
	pool, facilityID, authorID := openTestPool(t)
	ctx := context.Background()

	// Seed a zero-total accrual (same-day return with return_day_free -> 0 days, 0 total_minor).
	var zeroContainerID int64
	if err := pool.QueryRow(ctx, `
INSERT INTO containers (container_number, size_type_code, owner_code)
VALUES ('TEMU1234560', '45G1', 'TEMU')
RETURNING id`).Scan(&zeroContainerID); err != nil {
		t.Fatalf("insert container: %v", err)
	}
	cStore := containers.NewStore(pool)
	gw := containers.NewGateway(pool, cStore)
	lStore := leases.NewStore(pool, gw, cStore, leases.DefaultTerms())
	issued := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	returned := time.Date(2026, 12, 3, 15, 0, 0, 0, time.UTC)
	leaseID, err := lStore.Issue(ctx, zeroContainerID, "OOO Zero", issued, 0, 120000, authorID)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	retRes, err := lStore.Return(ctx, leaseID, returned, facilityID, "empty", authorID)
	if err != nil {
		t.Fatalf("Return: %v", err)
	}

	nonZeroID := seedTestAccrual(t, pool, facilityID, authorID, "CSQU3054383")

	dataDir := t.TempDir()
	mock := newPersistentMock(t, dataDir)
	srv := httptest.NewServer(mock.handler())
	defer srv.Close()

	svc, err := NewService(pool, Config{Mode: ModeMock, MockURL: srv.URL})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	// Zero-total accrual must be rejected with ErrZeroAccrual without calling 1C.
	if _, err := svc.Send(ctx, retRes.AccrualID); !errors.Is(err, ErrZeroAccrual) {
		t.Fatalf("Send(zero accrual) = %v, want ErrZeroAccrual", err)
	}
	if mock.postCalls.Load() != 0 {
		t.Fatalf("zero accrual triggered %d HTTP calls, want 0", mock.postCalls.Load())
	}

	// Missing local exchange record -> ErrNotFound (and NOT ErrRemoteNotFound).
	if _, err := svc.RefreshStatus(ctx, nonZeroID); !errors.Is(err, ErrNotFound) || errors.Is(err, ErrRemoteNotFound) {
		t.Fatalf("RefreshStatus(missing local record) = %v, want ErrNotFound", err)
	}

	// Create local exchange record via lost/failed HTTP (document_state remains unknown),
	// then refresh against empty mock -> ErrRemoteNotFound and DocumentMissing.
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer failSrv.Close()
	svcFail, err := NewService(pool, Config{Mode: ModeMock, MockURL: failSrv.URL})
	if err != nil {
		t.Fatalf("NewService(fail): %v", err)
	}
	if _, err := svcFail.Send(ctx, nonZeroID); !errors.Is(err, ErrNeedsReconciliation) {
		t.Fatalf("Send(nonZeroID to failing mock) = %v, want ErrNeedsReconciliation", err)
	}
	emptyDir := t.TempDir()
	emptyMock := newPersistentMock(t, emptyDir)
	emptySrv := httptest.NewServer(emptyMock.handler())
	defer emptySrv.Close()
	svcEmpty, err := NewService(pool, Config{Mode: ModeMock, MockURL: emptySrv.URL})
	if err != nil {
		t.Fatalf("NewService(empty): %v", err)
	}
	refreshed, err := svcEmpty.RefreshStatus(ctx, nonZeroID)
	if !errors.Is(err, ErrRemoteNotFound) || errors.Is(err, ErrNotFound) {
		t.Fatalf("RefreshStatus(remote 404) = %v, want ErrRemoteNotFound", err)
	}
	if refreshed.DocumentState != DocumentMissing {
		t.Fatalf("DocumentState after remote 404 = %q, want missing", refreshed.DocumentState)
	}
}

func TestExchangeStoresBoundedObjectOrRawResponsePayload(t *testing.T) {
	pool, facilityID, authorID := openTestPool(t)
	ctx := context.Background()

	bodies := []string{
		`{"mode":"mock","transportStatus":"accepted_by_transport","documentStatus":"issued","marker":"object-marker"}`,
		"plain text response",
		`[1,2,3]`,
		`"scalar string"`,
		`{"mode":"mock","transportStatus":"accepted_by_transport","documentStatus":"issued","blob":"` + strings.Repeat("z", 80*1024) + `"}`,
	}
	var mu sync.Mutex
	next := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		body := bodies[next]
		next++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	svc, err := NewService(pool, Config{Mode: ModeMock, MockURL: srv.URL})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	accrualIDs := make([]int64, 0, len(bodies))
	for i := range bodies {
		num := fmt.Sprintf("CSQU305%04d", 4383+i)
		id := seedTestAccrual(t, pool, facilityID, authorID, num)
		if _, err := svc.Send(ctx, id); err != nil {
			t.Fatalf("Send(case %d, %s): %v", i, num, err)
		}
		accrualIDs = append(accrualIDs, id)
	}

	var nonObject int
	if err := pool.QueryRow(ctx, `
SELECT count(*)
FROM exchange_record_history
WHERE response_payload IS NOT NULL
  AND jsonb_typeof(response_payload) <> 'object'`).Scan(&nonObject); err != nil {
		t.Fatalf("count non-object response_payload rows: %v", err)
	}
	if nonObject != 0 {
		t.Fatalf("non-object response_payload rows = %d, want 0", nonObject)
	}

	for i, id := range accrualIDs {
		var responseType, rawValue string
		if err := pool.QueryRow(ctx, `
SELECT COALESCE(jsonb_typeof(h.response_payload), 'NULL'),
       COALESCE(h.response_payload->>'raw', '')
FROM exchange_record_history h
JOIN exchange_records r ON r.id = h.exchange_record_id
WHERE r.accrual_id = $1
ORDER BY h.id DESC
LIMIT 1`, id).Scan(&responseType, &rawValue); err != nil {
			t.Fatalf("load latest history payload for case %d: %v", i, err)
		}
		if responseType != "object" {
			t.Fatalf("case %d response_payload type = %q, want object", i, responseType)
		}

		var nullRows int
		if err := pool.QueryRow(ctx, `
SELECT count(*)
FROM exchange_record_history h
JOIN exchange_records r ON r.id = h.exchange_record_id
WHERE r.accrual_id = $1 AND h.response_payload IS NULL`, id).Scan(&nullRows); err != nil {
			t.Fatalf("count NULL response_payload for case %d: %v", i, err)
		}
		if nullRows != 1 {
			t.Fatalf("case %d NULL response_payload rows = %d, want 1 initial claim", i, nullRows)
		}

		switch i {
		case 0:
			var marker string
			if err := pool.QueryRow(ctx, `
SELECT h.response_payload->>'marker'
FROM exchange_record_history h
JOIN exchange_records r ON r.id = h.exchange_record_id
WHERE r.accrual_id = $1
ORDER BY h.id DESC
LIMIT 1`, id).Scan(&marker); err != nil {
				t.Fatalf("load object marker: %v", err)
			}
			if marker != "object-marker" {
				t.Fatalf("JSON object payload marker = %q, want object-marker", marker)
			}
		case 1:
			if rawValue != "plain text response" {
				t.Fatalf("plain text raw payload = %q, want plain text response", rawValue)
			}
		case 2:
			if rawValue != "[1,2,3]" {
				t.Fatalf("array raw payload = %q, want [1,2,3]", rawValue)
			}
		case 3:
			if rawValue != `"scalar string"` {
				t.Fatalf("scalar raw payload = %q, want %q", rawValue, `"scalar string"`)
			}
		case 4:
			if len(rawValue) == 0 || len(rawValue) > 64*1024 {
				t.Fatalf("bounded raw payload length = %d, want 1..%d", len(rawValue), 64*1024)
			}
		}
	}
}

func TestNormalizeResponsePayloadWrapsInvalidUTF8JSONObject(t *testing.T) {
	raw := []byte("{\"a\":\"\xff\"}")
	got := normalizeResponsePayload(raw)
	if len(got) == 0 {
		t.Fatal("normalized payload is empty, want raw wrapper object")
	}
	if len(got) > ResponsePayloadLimit {
		t.Fatalf("normalized payload length = %d, want <= %d", len(got), ResponsePayloadLimit)
	}
	if !utf8.Valid(got) {
		t.Fatalf("normalized payload is not valid UTF-8: % x", got)
	}
	if !json.Valid(got) {
		t.Fatalf("normalized payload is not valid JSON: % x", got)
	}
	var obj map[string]any
	if err := json.Unmarshal(got, &obj); err != nil {
		t.Fatalf("unmarshal normalized payload: %v", err)
	}
	if _, preserved := obj["a"]; preserved {
		t.Fatalf("invalid UTF-8 JSON object was preserved verbatim: %s", got)
	}
	rawText, ok := obj["raw"].(string)
	if !ok {
		t.Fatalf("normalized payload missing raw wrapper string: %s", got)
	}
	if !utf8.ValidString(rawText) {
		t.Fatalf("raw wrapper string is not valid UTF-8: % x", rawText)
	}
	if !strings.Contains(rawText, `"a"`) {
		t.Fatalf("raw wrapper lost JSON-looking body content: %q", rawText)
	}
}

func TestExchangeStoresJSONLookingInvalidUTF8ResponsePayloadSafely(t *testing.T) {
	pool, facilityID, authorID := openTestPool(t)
	ctx := context.Background()
	accrualID := seedTestAccrual(t, pool, facilityID, authorID, "CSQU3054383")
	invalidBody := []byte("{\"a\":\"\xff\"}")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"mode":"mock","transportStatus":"accepted_by_transport","documentStatus":"issued","currentInvoiceNumber":"DEMO-0001"}`))
	}))
	defer srv.Close()

	svc, err := NewService(pool, Config{Mode: ModeMock, MockURL: srv.URL})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	if _, err := svc.Send(ctx, accrualID); err != nil {
		t.Fatalf("Send initial exchange: %v", err)
	}
	if _, err := svc.applyAndPersistObservation(ctx, accrualID, Observation{
		ObservedAt:      time.Now().UTC(),
		Source:          "mock1c",
		TransportState:  TransportAcceptedByTransport,
		DocumentState:   DocumentIssued,
		ResponsePayload: invalidBody,
	}, nil); err != nil {
		t.Fatalf("persist invalid UTF-8 response payload: %v", err)
	}

	var stored []byte
	if err := pool.QueryRow(ctx, `
SELECT h.response_payload
FROM exchange_record_history h
JOIN exchange_records r ON r.id = h.exchange_record_id
WHERE r.accrual_id = $1
ORDER BY h.id DESC
LIMIT 1`, accrualID).Scan(&stored); err != nil {
		t.Fatalf("load stored response_payload: %v", err)
	}
	if !utf8.Valid(stored) {
		t.Fatalf("stored response_payload is not valid UTF-8: % x", stored)
	}
	if !json.Valid(stored) {
		t.Fatalf("stored response_payload is not valid JSON: % x", stored)
	}
	var obj map[string]any
	if err := json.Unmarshal(stored, &obj); err != nil {
		t.Fatalf("unmarshal stored response_payload: %v", err)
	}
	if _, preserved := obj["a"]; preserved {
		t.Fatalf("stored response_payload preserved invalid UTF-8 object: %s", stored)
	}
	rawText, ok := obj["raw"].(string)
	if !ok || rawText == "" {
		t.Fatalf("stored response_payload missing raw wrapper: %s", stored)
	}
	if !utf8.ValidString(rawText) {
		t.Fatalf("stored raw wrapper is not valid UTF-8: % x", rawText)
	}
}

func TestDetailsByAccrualIDsBatchesSortedHistoryAndHidesPayloadsInJSON(t *testing.T) {
	pool, facilityID, authorID := openTestPool(t)
	ctx := context.Background()
	accrual1 := seedTestAccrual(t, pool, facilityID, authorID, "CSQU3054383")
	accrual2 := seedTestAccrual(t, pool, facilityID, authorID, "MSCU1234567")

	var mu sync.Mutex
	seq := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seq++
		current := seq
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"mode":                       "mock",
			"transportStatus":            "accepted_by_transport",
			"documentStatus":             "issued",
			"firstObservedInvoiceNumber": fmt.Sprintf("DEMO-%04d", current),
			"firstObservedRefKey":        fmt.Sprintf("mock-invoice-%04d", current),
			"currentInvoiceNumber":       fmt.Sprintf("DEMO-%04d", current),
			"currentRefKey":              fmt.Sprintf("mock-invoice-%04d", current),
			"marker":                     fmt.Sprintf("response-marker-%d", current),
		})
	}))
	defer srv.Close()

	svc, err := NewService(pool, Config{Mode: ModeMock, MockURL: srv.URL})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	if _, err := svc.Send(ctx, accrual1); err != nil {
		t.Fatalf("Send(accrual1): %v", err)
	}
	if _, err := svc.Send(ctx, accrual2); err != nil {
		t.Fatalf("Send(accrual2): %v", err)
	}

	var recordID int64
	if err := pool.QueryRow(ctx, `SELECT id FROM exchange_records WHERE accrual_id = $1`, accrual1).Scan(&recordID); err != nil {
		t.Fatalf("load exchange record id: %v", err)
	}
	tLater := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	insertHistory := func(observed time.Time, marker string, payload string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `
INSERT INTO exchange_record_history (
    exchange_record_id, observed_at, transport_state, document_state,
    invoice_number, ref_key, correlation_id, response_payload
) VALUES ($1, $2, 'document_known', 'issued', $3, NULL, 'corr-order', $4::jsonb)`,
			recordID, observed, marker, payload); err != nil {
			t.Fatalf("insert history %s: %v", marker, err)
		}
	}
	// Insert A (later observed_at) first, then B/C (earlier observed_at with higher ids).
	insertHistory(tLater, "ORDER-A", `{"order":"A"}`)
	insertHistory(tLater.Add(-time.Hour), "ORDER-B", `{"order":"B"}`)
	insertHistory(tLater.Add(-time.Hour), "ORDER-C", `{"order":"C"}`)

	details, err := svc.DetailsByAccrualIDs(ctx, []int64{accrual1, accrual2, 999999})
	if err != nil {
		t.Fatalf("DetailsByAccrualIDs: %v", err)
	}
	if len(details) != 2 {
		t.Fatalf("DetailsByAccrualIDs returned %d records, want 2", len(details))
	}
	if _, ok := details[999999]; ok {
		t.Fatalf("DetailsByAccrualIDs returned details for missing accrual")
	}

	d1, ok := details[accrual1]
	if !ok {
		t.Fatalf("DetailsByAccrualIDs missing accrual1")
	}
	if d1.Record.AccrualID != accrual1 || d1.Record.CorrelationID == "" {
		t.Fatalf("unexpected details record: %+v", d1.Record)
	}
	var requestPayload map[string]any
	if err := json.Unmarshal(d1.RequestPayload, &requestPayload); err != nil {
		t.Fatalf("request payload is not valid JSON: %v (%s)", err, d1.RequestPayload)
	}
	if requestPayload["externalId"] != fmt.Sprintf("accrual-%d", accrual1) {
		t.Fatalf("request payload externalId = %v, want accrual-%d", requestPayload["externalId"], accrual1)
	}
	if len(d1.History) == 0 {
		t.Fatalf("details history is empty")
	}
	for i := 1; i < len(d1.History); i++ {
		if d1.History[i].ObservedAt.Before(d1.History[i-1].ObservedAt) {
			t.Fatalf("history not sorted by observed_at: %v before %v", d1.History[i].ObservedAt, d1.History[i-1].ObservedAt)
		}
	}
	var orderMarkers []string
	for _, h := range d1.History {
		if strings.HasPrefix(h.InvoiceNumber, "ORDER-") {
			orderMarkers = append(orderMarkers, h.InvoiceNumber)
		}
	}
	if want := []string{"ORDER-B", "ORDER-C", "ORDER-A"}; !reflect.DeepEqual(orderMarkers, want) {
		t.Fatalf("history order markers = %v, want %v (ORDER BY observed_at, id)", orderMarkers, want)
	}
	hasNullResponse, hasResponseMarker := false, false
	for _, h := range d1.History {
		if h.ResponsePayload == nil {
			hasNullResponse = true
		}
		if strings.Contains(string(h.ResponsePayload), "response-marker-") {
			hasResponseMarker = true
		}
	}
	if !hasNullResponse || !hasResponseMarker {
		t.Fatalf("history payloads missing: null=%v marker=%v", hasNullResponse, hasResponseMarker)
	}
	if len(d1.Record.History) != 0 {
		t.Fatalf("DetailsByAccrualIDs mixed exchange.HistoryEntry into Record.History: %+v", d1.Record.History)
	}

	d2, ok := details[accrual2]
	if !ok || d2.Record.AccrualID != accrual2 || len(d2.History) == 0 {
		t.Fatalf("unexpected details for accrual2: %+v", d2)
	}

	rawJSON, err := json.Marshal(d1)
	if err != nil {
		t.Fatalf("marshal ExchangeDetails: %v", err)
	}
	for _, forbidden := range []string{"response-marker-", `"externalId"`, `"order"`} {
		if strings.Contains(string(rawJSON), forbidden) {
			t.Fatalf("ExchangeDetails JSON leaked payload content %q: %s", forbidden, rawJSON)
		}
	}
}

func TestExchangeConcurrentSendClaimsOnceAndHoldsReconciliation(t *testing.T) {
	pool, facilityID, authorID := openTestPool(t)
	accrualID := seedTestAccrual(t, pool, facilityID, authorID, "CSQU3054383")
	ctx := context.Background()

	var httpCalls int
	gate := make(chan struct{})
	started := make(chan struct{}, 2)
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		httpCalls++
		mu.Unlock()
		started <- struct{}{}
		<-gate
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"mode":                       "mock",
			"externalId":                 "accrual-1",
			"transportStatus":            "accepted_by_transport",
			"documentStatus":             "issued",
			"firstObservedInvoiceNumber": "DEMO-0001",
			"firstObservedRefKey":        "mock-invoice-0001",
			"currentInvoiceNumber":       "DEMO-0001",
			"currentRefKey":              "mock-invoice-0001",
		})
	}))
	defer srv.Close()

	svc, err := NewService(pool, Config{Mode: ModeMock, MockURL: srv.URL})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	errCh := make(chan error, 1)
	go func() {
		_, err := svc.Send(ctx, accrualID)
		errCh <- err
	}()

	// Wait until first Send has claimed request_in_progress and entered HTTP.
	<-started

	// Second concurrent Send while first is in-flight must get ErrInProgress without hitting HTTP.
	if _, err := svc.Send(ctx, accrualID); !errors.Is(err, ErrInProgress) {
		close(gate)
		t.Fatalf("concurrent Send error = %v, want ErrInProgress", err)
	}

	close(gate)
	if err := <-errCh; err != nil {
		t.Fatalf("first Send error: %v", err)
	}

	mu.Lock()
	callsAfterConcurrent := httpCalls
	mu.Unlock()
	if callsAfterConcurrent != 1 {
		t.Fatalf("HTTP calls = %d, want 1", callsAfterConcurrent)
	}

	// Repeating Send on accepted/known record must return ErrAlreadySent without calling HTTP.
	if _, err := svc.Send(ctx, accrualID); !errors.Is(err, ErrAlreadySent) {
		t.Fatalf("repeat Send on accepted record error = %v, want ErrAlreadySent", err)
	}

	// Force needs_reconciliation and verify Send holds without automatic HTTP retry.
	if _, err := pool.Exec(ctx, `UPDATE exchange_records SET transport_state = 'needs_reconciliation' WHERE accrual_id = $1`, accrualID); err != nil {
		t.Fatalf("force needs_reconciliation: %v", err)
	}
	if _, err := svc.Send(ctx, accrualID); !errors.Is(err, ErrNeedsReconciliation) {
		t.Fatalf("Send on needs_reconciliation error = %v, want ErrNeedsReconciliation", err)
	}
	mu.Lock()
	callsAfterHold := httpCalls
	mu.Unlock()
	if callsAfterHold != 1 {
		t.Fatalf("HTTP calls after hold = %d, want 1", callsAfterHold)
	}
}
