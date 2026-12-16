package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	modeMock            = "mock"
	defaultListenAddr   = ":8081"
	defaultDataDir      = "./data/mock1c"
	stateFileName       = "state.json"
	retryWindowContract = "24h mock-only contract; durable invoices remain searchable independently"
)

// AccrualRequest описывает канонический запрос на передачу начисления в заглушку 1С.
type AccrualRequest struct {
	ExternalID      string `json:"externalId"`
	Mode            string `json:"mode"`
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

// HistoryEntry фиксирует неизменяемую запись об изменении наблюдаемого состояния счета.
type HistoryEntry struct {
	ObservedAt time.Time `json:"observedAt"`
	Source     string    `json:"source"`
	Field      string    `json:"field"`
	OldValue   string    `json:"oldValue"`
	NewValue   string    `json:"newValue"`
}

// InvoiceRecord хранит состояние счета в постоянной заглушке 1С.
type InvoiceRecord struct {
	Mode                       string         `json:"mode"`
	CorrelationID              string         `json:"correlationId"`
	ExternalID                 string         `json:"externalId"`
	IdempotencyKey             string         `json:"idempotencyKey"`
	PayloadHash                string         `json:"payloadHash"`
	TransportStatus            string         `json:"transportStatus"`
	DocumentStatus             string         `json:"documentStatus"`
	FirstObservedInvoiceNumber string         `json:"firstObservedInvoiceNumber,omitempty"`
	FirstObservedRefKey        string         `json:"firstObservedRefKey,omitempty"`
	FirstObservedAt            *time.Time     `json:"firstObservedAt,omitempty"`
	CurrentInvoiceNumber       string         `json:"currentInvoiceNumber,omitempty"`
	CurrentRefKey              string         `json:"currentRefKey,omitempty"`
	History                    []HistoryEntry `json:"history,omitempty"`
	CreatedAt                  time.Time      `json:"createdAt"`
	RetryWindowNote            string         `json:"retryWindowNote"`
}

// AccrualResponse возвращается на POST /accruals.
type AccrualResponse struct {
	Mode                       string `json:"mode"`
	CorrelationID              string `json:"correlationId"`
	ExternalID                 string `json:"externalId"`
	TransportStatus            string `json:"transportStatus"`
	DocumentStatus             string `json:"documentStatus"`
	Replay                     bool   `json:"replay"`
	Code                       string `json:"code,omitempty"`
	FirstObservedInvoiceNumber string `json:"firstObservedInvoiceNumber,omitempty"`
	FirstObservedRefKey        string `json:"firstObservedRefKey,omitempty"`
	CurrentInvoiceNumber       string `json:"currentInvoiceNumber,omitempty"`
	CurrentRefKey              string `json:"currentRefKey,omitempty"`
	RetryWindowNote            string `json:"retryWindowNote,omitempty"`
}

type errorResponse struct {
	Mode            string `json:"mode"`
	CorrelationID   string `json:"correlationId,omitempty"`
	ExternalID      string `json:"externalId,omitempty"`
	Code            string `json:"code"`
	TransportStatus string `json:"transportStatus,omitempty"`
	DocumentStatus  string `json:"documentStatus,omitempty"`
	Error           string `json:"error"`
}

type mutateRequest struct {
	CurrentInvoiceNumber string `json:"currentInvoiceNumber,omitempty"`
	CurrentRefKey        string `json:"currentRefKey,omitempty"`
	DocumentStatus       string `json:"documentStatus,omitempty"`
	Source               string `json:"source,omitempty"`
}

type persistedState struct {
	Seq       int                       `json:"seq"`
	ByKey     map[string]*InvoiceRecord `json:"byKey"`
	ByAccrual map[string]string         `json:"byAccrual"` // externalId -> idempotencyKey
}

// Store управляет персистентным состоянием заглушки 1С на диске.
type Store struct {
	mu      sync.Mutex
	dataDir string
	state   persistedState
	now     func() time.Time
}

// NewStore загружает или инициализирует постоянное хранилище заглушки.
func NewStore(dataDir string) (*Store, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, fmt.Errorf("create mock1c data dir: %w", err)
	}
	s := &Store{
		dataDir: dataDir,
		state: persistedState{
			ByKey:     make(map[string]*InvoiceRecord),
			ByAccrual: make(map[string]string),
		},
		now: func() time.Time { return time.Now().UTC() },
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) statePath() string {
	return filepath.Join(s.dataDir, stateFileName)
}

func (s *Store) load() error {
	raw, err := os.ReadFile(s.statePath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read mock1c state: %w", err)
	}
	var loaded persistedState
	if err := json.Unmarshal(raw, &loaded); err != nil {
		return fmt.Errorf("decode mock1c state: %w", err)
	}
	if loaded.ByKey == nil {
		loaded.ByKey = make(map[string]*InvoiceRecord)
	}
	if loaded.ByAccrual == nil {
		loaded.ByAccrual = make(map[string]string)
	}
	s.state = loaded
	return nil
}

func (s *Store) persistLocked() error {
	raw, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return fmt.Errorf("encode mock1c state: %w", err)
	}
	tmp, err := os.CreateTemp(s.dataDir, "state-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp state file: %w", err)
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("write temp state file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("sync temp state file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close temp state file: %w", err)
	}
	if err := os.Rename(tmpPath, s.statePath()); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("rename state file: %w", err)
	}
	return nil
}

func canonicalHash(req AccrualRequest) (string, error) {
	raw, err := json.Marshal(req)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// NewHandler создает HTTP-обработчик постоянной заглушки 1С.
func NewHandler(store *Store) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{
			"status": "ok",
			"mode":   modeMock,
		})
	})

	mux.HandleFunc("POST /accruals", func(w http.ResponseWriter, r *http.Request) {
		var req AccrualRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, errorResponse{
				Mode:  modeMock,
				Code:  "invalid_json",
				Error: "invalid JSON body",
			})
			return
		}

		idemKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
		if idemKey == "" {
			idemKey = strings.TrimSpace(req.ExternalID)
		}
		if idemKey == "" || strings.TrimSpace(req.ExternalID) == "" {
			writeJSON(w, http.StatusBadRequest, errorResponse{
				Mode:  modeMock,
				Code:  "missing_key",
				Error: "externalId and Idempotency-Key are required",
			})
			return
		}
		corrID := strings.TrimSpace(r.Header.Get("X-Correlation-Id"))
		if corrID == "" {
			corrID = "mock-corr-" + idemKey
		}

		hash, err := canonicalHash(req)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, errorResponse{
				Mode:          modeMock,
				CorrelationID: corrID,
				ExternalID:    req.ExternalID,
				Code:          "hash_error",
				Error:         err.Error(),
			})
			return
		}

		failAfterPersist := strings.EqualFold(r.Header.Get("X-Mock-Fail-After-Persist"), "true")
		inFlight := strings.EqualFold(r.Header.Get("X-Mock-In-Flight"), "true")
		businessReject := strings.TrimSpace(r.Header.Get("X-Mock-Business-Reject"))

		store.mu.Lock()
		defer store.mu.Unlock()

		if existing, ok := store.state.ByKey[idemKey]; ok {
			if existing.PayloadHash != hash {
				writeJSON(w, http.StatusConflict, errorResponse{
					Mode:            modeMock,
					CorrelationID:   corrID,
					ExternalID:      req.ExternalID,
					Code:            "payload_mismatch",
					TransportStatus: "needs_reconciliation",
					DocumentStatus:  existing.DocumentStatus,
					Error:           "idempotency key reused with different payload",
				})
				return
			}
			status := http.StatusOK
			code := ""
			if existing.TransportStatus == "request_in_progress" {
				status = http.StatusAccepted
				code = "request_in_progress"
			}
			writeJSON(w, status, AccrualResponse{
				Mode:                       modeMock,
				CorrelationID:              existing.CorrelationID,
				ExternalID:                 existing.ExternalID,
				TransportStatus:            existing.TransportStatus,
				DocumentStatus:             existing.DocumentStatus,
				Replay:                     true,
				Code:                       code,
				FirstObservedInvoiceNumber: existing.FirstObservedInvoiceNumber,
				FirstObservedRefKey:        existing.FirstObservedRefKey,
				CurrentInvoiceNumber:       existing.CurrentInvoiceNumber,
				CurrentRefKey:              existing.CurrentRefKey,
				RetryWindowNote:            retryWindowContract,
			})
			return
		}

		now := store.now()
		rec := &InvoiceRecord{
			Mode:            modeMock,
			CorrelationID:   corrID,
			ExternalID:      req.ExternalID,
			IdempotencyKey:  idemKey,
			PayloadHash:     hash,
			CreatedAt:       now,
			RetryWindowNote: retryWindowContract,
		}

		switch {
		case businessReject != "":
			rec.TransportStatus = "document_known"
			rec.DocumentStatus = "rejected"
			rec.History = append(rec.History, HistoryEntry{
				ObservedAt: now,
				Source:     "mock1c",
				Field:      "documentStatus",
				OldValue:   "unknown",
				NewValue:   "rejected:" + businessReject,
			})
		case inFlight:
			rec.TransportStatus = "request_in_progress"
			rec.DocumentStatus = "pending"
		default:
			store.state.Seq++
			invNum := fmt.Sprintf("DEMO-%04d", store.state.Seq)
			refKey := fmt.Sprintf("mock-invoice-%04d", store.state.Seq)
			observed := now
			rec.TransportStatus = "accepted_by_transport"
			rec.DocumentStatus = "issued"
			rec.FirstObservedInvoiceNumber = invNum
			rec.FirstObservedRefKey = refKey
			rec.FirstObservedAt = &observed
			rec.CurrentInvoiceNumber = invNum
			rec.CurrentRefKey = refKey
		}

		store.state.ByKey[idemKey] = rec
		store.state.ByAccrual[req.ExternalID] = idemKey
		if err := store.persistLocked(); err != nil {
			writeJSON(w, http.StatusInternalServerError, errorResponse{
				Mode:          modeMock,
				CorrelationID: corrID,
				ExternalID:    req.ExternalID,
				Code:          "persist_failed",
				Error:         err.Error(),
			})
			return
		}

		if failAfterPersist {
			writeJSON(w, http.StatusInternalServerError, errorResponse{
				Mode:            modeMock,
				CorrelationID:   corrID,
				ExternalID:      req.ExternalID,
				Code:            "reconciliation_required",
				TransportStatus: "needs_reconciliation",
				Error:           "simulated failure after persistence",
			})
			return
		}

		if businessReject != "" {
			writeJSON(w, http.StatusUnprocessableEntity, errorResponse{
				Mode:            modeMock,
				CorrelationID:   corrID,
				ExternalID:      req.ExternalID,
				Code:            "business_rejected",
				TransportStatus: rec.TransportStatus,
				DocumentStatus:  rec.DocumentStatus,
				Error:           businessReject,
			})
			return
		}

		respCode := ""
		if inFlight {
			respCode = "request_in_progress"
		}
		writeJSON(w, http.StatusAccepted, AccrualResponse{
			Mode:                       modeMock,
			CorrelationID:              rec.CorrelationID,
			ExternalID:                 rec.ExternalID,
			TransportStatus:            rec.TransportStatus,
			DocumentStatus:             rec.DocumentStatus,
			Replay:                     false,
			Code:                       respCode,
			FirstObservedInvoiceNumber: rec.FirstObservedInvoiceNumber,
			FirstObservedRefKey:        rec.FirstObservedRefKey,
			CurrentInvoiceNumber:       rec.CurrentInvoiceNumber,
			CurrentRefKey:              rec.CurrentRefKey,
			RetryWindowNote:            retryWindowContract,
		})
	})

	mux.HandleFunc("GET /invoices/by-accrual/{external_id}", func(w http.ResponseWriter, r *http.Request) {
		extID := strings.TrimSpace(r.PathValue("external_id"))
		store.mu.Lock()
		defer store.mu.Unlock()

		key, ok := store.state.ByAccrual[extID]
		if !ok {
			writeJSON(w, http.StatusNotFound, errorResponse{
				Mode:           modeMock,
				ExternalID:     extID,
				Code:           "not_found",
				DocumentStatus: "missing",
				Error:          "invoice not found for externalId",
			})
			return
		}
		rec := store.state.ByKey[key]
		writeJSON(w, http.StatusOK, rec)
	})

	// Mock-only endpoint for tests to simulate external invoice number or status change in 1C.
	mux.HandleFunc("POST /admin/invoices/{external_id}/mutate", func(w http.ResponseWriter, r *http.Request) {
		extID := strings.TrimSpace(r.PathValue("external_id"))
		var req mutateRequest
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, errorResponse{
				Mode:  modeMock,
				Code:  "invalid_json",
				Error: "invalid JSON body",
			})
			return
		}

		store.mu.Lock()
		defer store.mu.Unlock()

		key, ok := store.state.ByAccrual[extID]
		if !ok {
			writeJSON(w, http.StatusNotFound, errorResponse{
				Mode:       modeMock,
				ExternalID: extID,
				Code:       "not_found",
				Error:      "invoice not found",
			})
			return
		}
		rec := store.state.ByKey[key]
		now := store.now()
		src := req.Source
		if src == "" {
			src = "mock1c-admin"
		}
		if req.CurrentInvoiceNumber != "" && req.CurrentInvoiceNumber != rec.CurrentInvoiceNumber {
			rec.History = append(rec.History, HistoryEntry{
				ObservedAt: now,
				Source:     src,
				Field:      "invoiceNumber",
				OldValue:   rec.CurrentInvoiceNumber,
				NewValue:   req.CurrentInvoiceNumber,
			})
			rec.CurrentInvoiceNumber = req.CurrentInvoiceNumber
		}
		if req.CurrentRefKey != "" && req.CurrentRefKey != rec.CurrentRefKey {
			rec.History = append(rec.History, HistoryEntry{
				ObservedAt: now,
				Source:     src,
				Field:      "refKey",
				OldValue:   rec.CurrentRefKey,
				NewValue:   req.CurrentRefKey,
			})
			rec.CurrentRefKey = req.CurrentRefKey
		}
		if req.DocumentStatus != "" && req.DocumentStatus != rec.DocumentStatus {
			rec.History = append(rec.History, HistoryEntry{
				ObservedAt: now,
				Source:     src,
				Field:      "documentStatus",
				OldValue:   rec.DocumentStatus,
				NewValue:   req.DocumentStatus,
			})
			rec.DocumentStatus = req.DocumentStatus
		}
		if err := store.persistLocked(); err != nil {
			writeJSON(w, http.StatusInternalServerError, errorResponse{
				Mode:  modeMock,
				Code:  "persist_failed",
				Error: err.Error(),
			})
			return
		}
		writeJSON(w, http.StatusOK, rec)
	})

	return mux
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func main() {
	addr := os.Getenv("MOCK1C_LISTEN_ADDR")
	if addr == "" {
		addr = defaultListenAddr
	}
	dataDir := os.Getenv("MOCK1C_DATA_DIR")
	if dataDir == "" {
		dataDir = defaultDataDir
	}

	store, err := NewStore(dataDir)
	if err != nil {
		log.Fatalf("init mock1c store: %v", err)
	}
	srv := &http.Server{
		Addr:              addr,
		Handler:           NewHandler(store),
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Printf("mock1c listening on %s (data dir: %s)", addr, dataDir)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("mock1c server error: %v", err)
	}
}
