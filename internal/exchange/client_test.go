package exchange

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestValidateConfigFailClosed(t *testing.T) {
	tests := []struct {
		name    string
		cfg     Config
		wantErr bool
	}{
		{
			name:    "live without settings fails closed",
			cfg:     Config{Mode: ModeLive},
			wantErr: true,
		},
		{
			name: "live missing credentials fails closed",
			cfg: Config{
				Mode:          ModeLive,
				LiveBaseURL:   "https://1cfresh.example/a/demo/odata/standard.odata",
				LiveEntitySet: "Document_СчетНаОплатуПокупателю",
			},
			wantErr: true,
		},
		{
			name: "live missing external field fails closed",
			cfg: Config{
				Mode:          ModeLive,
				LiveBaseURL:   "https://1cfresh.example/a/demo/odata/standard.odata",
				LiveUsername:  "odata-svc",
				LivePassword:  "synthetic-secret",
				LiveEntitySet: "Document_Invoice",
			},
			wantErr: true,
		},
		{
			name: "live complete config passes",
			cfg: Config{
				Mode:          ModeLive,
				LiveBaseURL:   "https://1cfresh.example/a/demo/odata/standard.odata",
				LiveUsername:  "odata-svc",
				LivePassword:  "synthetic-secret",
				LiveEntitySet: "Document_Invoice",
				ExternalField: "KudaboxExternalId",
			},
			wantErr: false,
		},
		{
			name:    "mock without URL fails closed",
			cfg:     Config{Mode: ModeMock},
			wantErr: true,
		},
		{
			name:    "mock with URL passes",
			cfg:     Config{Mode: ModeMock, MockURL: "http://mock-1c:8081"},
			wantErr: false,
		},
		{
			name:    "unknown mode fails closed",
			cfg:     Config{Mode: Mode("auto")},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateConfig(tc.cfg)
			if tc.wantErr && !errors.Is(err, ErrInvalidConfig) {
				t.Fatalf("ValidateConfig() error = %v, want ErrInvalidConfig", err)
			}
			if tc.name == "live missing external field fails closed" && !strings.Contains(err.Error(), "LEGACY_1C_EXTERNAL_FIELD") {
				t.Fatalf("ValidateConfig() error = %v, want mention of LEGACY_1C_EXTERNAL_FIELD", err)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("ValidateConfig() unexpected error: %v", err)
			}
		})
	}
}

func TestApplyObservationMonotonicAndPreservesFirstObserved(t *testing.T) {
	t0 := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Minute)
	t2 := t0.Add(2 * time.Minute)
	t3 := t0.Add(3 * time.Minute)

	rec := Record{
		AccrualID:      1,
		ExternalID:     "accrual-1",
		Mode:           ModeMock,
		CorrelationID:  "corr-1",
		TransportState: TransportPending,
		DocumentState:  DocumentUnknown,
	}

	rec = ApplyObservation(rec, Observation{
		ObservedAt:     t0,
		Source:         "mock1c",
		TransportState: TransportAcceptedByTransport,
		DocumentState:  DocumentPending,
	})
	if rec.TransportState != TransportAcceptedByTransport || rec.DocumentState != DocumentPending {
		t.Fatalf("after send: %+v", rec)
	}

	rec = ApplyObservation(rec, Observation{
		ObservedAt:     t1,
		Source:         "mock1c",
		TransportState: TransportDocumentKnown,
		DocumentState:  DocumentIssued,
		InvoiceNumber:  "DEMO-0001",
		RefKey:         "mock-invoice-0001",
	})
	if rec.FirstObservedInvoiceNumber != "DEMO-0001" || rec.FirstObservedRefKey != "mock-invoice-0001" {
		t.Fatalf("firstObserved not captured: %+v", rec)
	}

	// Stale out-of-order response must NOT regress transport or document state.
	rec = ApplyObservation(rec, Observation{
		ObservedAt:     t2,
		Source:         "stale-poll",
		TransportState: TransportRequestInProgress,
		DocumentState:  DocumentPending,
	})
	if rec.TransportState != TransportDocumentKnown || rec.DocumentState != DocumentIssued {
		t.Fatalf("stale response regressed state: %+v", rec)
	}

	// Invoice number change in 1C preserves firstObserved and appends history.
	rec = ApplyObservation(rec, Observation{
		ObservedAt:     t3,
		Source:         "mock1c",
		TransportState: TransportDocumentKnown,
		DocumentState:  DocumentIssued,
		InvoiceNumber:  "DEMO-0001-RENUMBERED",
		RefKey:         "mock-invoice-0001",
	})
	if rec.FirstObservedInvoiceNumber != "DEMO-0001" {
		t.Fatalf("firstObservedInvoiceNumber overwritten: %q", rec.FirstObservedInvoiceNumber)
	}
	if rec.CurrentInvoiceNumber != "DEMO-0001-RENUMBERED" {
		t.Fatalf("currentInvoiceNumber = %q, want DEMO-0001-RENUMBERED", rec.CurrentInvoiceNumber)
	}
	foundChange := false
	for _, h := range rec.History {
		if h.Field == "invoiceNumber" && h.OldValue == "DEMO-0001" && h.NewValue == "DEMO-0001-RENUMBERED" {
			foundChange = true
		}
	}
	if !foundChange {
		t.Fatalf("expected invoiceNumber change in history: %+v", rec.History)
	}
}

func TestApplyObservationMissingNotRegressedByStalePending(t *testing.T) {
	t0 := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	rec := Record{
		AccrualID:      2,
		ExternalID:     "accrual-2",
		Mode:           ModeMock,
		TransportState: TransportAcceptedByTransport,
		DocumentState:  DocumentMissing,
	}

	// Stale pending/unknown responses must NOT overwrite missing.
	rec = ApplyObservation(rec, Observation{
		ObservedAt:    t0,
		Source:        "stale-poll",
		DocumentState: DocumentPending,
	})
	if rec.DocumentState != DocumentMissing {
		t.Fatalf("stale pending overwrote missing: %q", rec.DocumentState)
	}
	rec = ApplyObservation(rec, Observation{
		ObservedAt:    t0.Add(time.Minute),
		Source:        "stale-poll",
		DocumentState: DocumentUnknown,
	})
	if rec.DocumentState != DocumentMissing {
		t.Fatalf("stale unknown overwrote missing: %q", rec.DocumentState)
	}

	// Authoritative issued response CAN supersede missing.
	rec = ApplyObservation(rec, Observation{
		ObservedAt:     t0.Add(2 * time.Minute),
		Source:         "mock1c",
		TransportState: TransportDocumentKnown,
		DocumentState:  DocumentIssued,
		InvoiceNumber:  "DEMO-0009",
		RefKey:         "mock-invoice-0009",
	})
	if rec.DocumentState != DocumentIssued || rec.FirstObservedInvoiceNumber != "DEMO-0009" {
		t.Fatalf("issued did not supersede missing: %+v", rec)
	}
}

func TestLiveAdapterNeverFallsBackAndRequiresReadBackForIssued(t *testing.T) {
	var posted bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "odata-svc" || pass != "synthetic-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/Document_Invoice":
			// Preflight returns empty collection (no duplicate).
			_ = json.NewEncoder(w).Encode(map[string]any{"value": []any{}})
		case r.Method == http.MethodPost && r.URL.Path == "/Document_Invoice":
			// CreateDraft returns 201 with Ref_Key; 2xx alone is NOT issued.
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(ODataDocument{
				RefKey: "11111111-2222-3333-4444-555555555555",
				Number: "",
				Posted: false,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/Document_Invoice(guid'11111111-2222-3333-4444-555555555555')/Post()":
			posted = true
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && r.URL.Path == "/Document_Invoice(guid'11111111-2222-3333-4444-555555555555')":
			_ = json.NewEncoder(w).Encode(ODataDocument{
				RefKey: "11111111-2222-3333-4444-555555555555",
				Number: "0000-000042",
				Posted: posted,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	adapter, err := NewLiveAdapter(Config{
		Mode:          ModeLive,
		LiveBaseURL:   srv.URL,
		LiveUsername:  "odata-svc",
		LivePassword:  "synthetic-secret",
		LiveEntitySet: "Document_Invoice",
		ExternalField: "KudaboxExternalId",
	}, srv.Client())
	if err != nil {
		t.Fatalf("NewLiveAdapter: %v", err)
	}

	ctx := context.Background()
	existing, err := adapter.PreflightByExternalID(ctx, "accrual-42")
	if err != nil || existing != nil {
		t.Fatalf("PreflightByExternalID = (%+v, %v), want (nil, nil)", existing, err)
	}

	doc, createObs, err := adapter.CreateDraft(ctx, map[string]any{"KudaboxExternalId": "accrual-42"})
	if err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	if createObs.DocumentState == DocumentIssued {
		t.Fatalf("CreateDraft 2xx must not be treated as issued before read-back: %+v", createObs)
	}
	if createObs.DocumentState != DocumentPending || createObs.TransportState != TransportAcceptedByTransport {
		t.Fatalf("unexpected CreateDraft observation: %+v", createObs)
	}

	if err := adapter.Post(ctx, doc.RefKey); err != nil {
		t.Fatalf("Post: %v", err)
	}

	readDoc, readObs, err := adapter.ReadByRefKey(ctx, doc.RefKey)
	if err != nil {
		t.Fatalf("ReadByRefKey: %v", err)
	}
	if !readDoc.Posted || readDoc.Number != "0000-000042" {
		t.Fatalf("unexpected readDoc: %+v", readDoc)
	}
	if readObs.DocumentState != DocumentIssued || readObs.TransportState != TransportDocumentKnown {
		t.Fatalf("unexpected ReadByRefKey observation: %+v", readObs)
	}
}

func TestLiveAdapterFailureStaysInLiveHoldWithoutMockFallback(t *testing.T) {
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer failSrv.Close()

	adapter, err := NewLiveAdapter(Config{
		Mode:          ModeLive,
		LiveBaseURL:   failSrv.URL,
		LiveUsername:  "odata-svc",
		LivePassword:  "synthetic-secret",
		LiveEntitySet: "Document_Invoice",
		ExternalField: "KudaboxExternalId",
	}, failSrv.Client())
	if err != nil {
		t.Fatalf("NewLiveAdapter: %v", err)
	}

	_, obs, err := adapter.CreateDraft(context.Background(), map[string]any{"KudaboxExternalId": "accrual-99"})
	if !errors.Is(err, ErrNeedsReconciliation) {
		t.Fatalf("CreateDraft on 500 error = %v, want ErrNeedsReconciliation", err)
	}
	if obs.Source != "live-1c" || obs.TransportState != TransportNeedsReconciliation {
		t.Fatalf("expected live hold observation, got %+v", obs)
	}
}

func TestLiveAdapterPreflightAmbiguityHolds(t *testing.T) {
	ambigSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"value": []ODataDocument{
				{RefKey: "ref-1", Number: "0001", Posted: true},
				{RefKey: "ref-2", Number: "0002", Posted: true},
			},
		})
	}))
	defer ambigSrv.Close()

	adapter, err := NewLiveAdapter(Config{
		Mode:          ModeLive,
		LiveBaseURL:   ambigSrv.URL,
		LiveUsername:  "odata-svc",
		LivePassword:  "synthetic-secret",
		LiveEntitySet: "Document_Invoice",
		ExternalField: "KudaboxExternalId",
	}, ambigSrv.Client())
	if err != nil {
		t.Fatalf("NewLiveAdapter: %v", err)
	}

	if _, err := adapter.PreflightByExternalID(context.Background(), "accrual-dup"); !errors.Is(err, ErrNeedsReconciliation) {
		t.Fatalf("PreflightByExternalID ambiguous error = %v, want ErrNeedsReconciliation", err)
	}
}

func TestMockAndLiveRemoteNotFoundUseErrRemoteNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":"not_found","documentStatus":"missing","error":"missing"}`))
	}))
	defer srv.Close()

	mc, err := NewMockClient(srv.URL, srv.Client())
	if err != nil {
		t.Fatalf("NewMockClient: %v", err)
	}
	obs, err := mc.RefreshStatus(context.Background(), "accrual-404")
	if !errors.Is(err, ErrRemoteNotFound) || errors.Is(err, ErrNotFound) {
		t.Fatalf("MockClient.RefreshStatus(404) err = %v, want ErrRemoteNotFound (and not ErrNotFound)", err)
	}
	if obs.DocumentState != DocumentMissing {
		t.Fatalf("MockClient.RefreshStatus(404) DocumentState = %q, want missing", obs.DocumentState)
	}

	la, err := NewLiveAdapter(Config{
		Mode:          ModeLive,
		LiveBaseURL:   srv.URL,
		LiveUsername:  "u",
		LivePassword:  "p",
		LiveEntitySet: "Document_Invoice",
		ExternalField: "CustomExtField",
	}, srv.Client())
	if err != nil {
		t.Fatalf("NewLiveAdapter: %v", err)
	}
	_, liveObs, err := la.ReadByRefKey(context.Background(), "ref-missing")
	if !errors.Is(err, ErrRemoteNotFound) || errors.Is(err, ErrNotFound) {
		t.Fatalf("LiveAdapter.ReadByRefKey(404) err = %v, want ErrRemoteNotFound (and not ErrNotFound)", err)
	}
	if liveObs.DocumentState != DocumentMissing {
		t.Fatalf("LiveAdapter.ReadByRefKey(404) DocumentState = %q, want missing", liveObs.DocumentState)
	}
}

func TestSendLiveUsesConfiguredExternalFieldInPreflightAndCreateBody(t *testing.T) {
	var (
		gotFilter   string
		gotPostBody map[string]any
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/Document_Invoice":
			gotFilter = r.URL.Query().Get("$filter")
			_ = json.NewEncoder(w).Encode(map[string]any{"value": []any{}})
		case r.Method == http.MethodPost && r.URL.Path == "/Document_Invoice":
			_ = json.NewDecoder(r.Body).Decode(&gotPostBody)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(ODataDocument{RefKey: "11111111-2222-3333-4444-555555555555"})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/Post()"):
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "guid'"):
			_ = json.NewEncoder(w).Encode(ODataDocument{
				RefKey: "11111111-2222-3333-4444-555555555555",
				Number: "0000-000007",
				Posted: true,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	la, err := NewLiveAdapter(Config{
		Mode:          ModeLive,
		LiveBaseURL:   srv.URL,
		LiveUsername:  "u",
		LivePassword:  "p",
		LiveEntitySet: "Document_Invoice",
		ExternalField: "KudaboxCustomExtKey",
	}, srv.Client())
	if err != nil {
		t.Fatalf("NewLiveAdapter: %v", err)
	}
	svc := &Service{mode: ModeLive, liveClient: la}
	obs, err := svc.sendLive(context.Background(), Record{ExternalID: "accrual-77"}, AccrualPayload{
		ExternalID:      "accrual-77",
		ContainerNumber: "CSQU3054383",
		TotalMinor:      732000,
		Currency:        "RUB",
	})
	if err != nil {
		t.Fatalf("sendLive() unexpected error: %v", err)
	}
	if !strings.Contains(gotFilter, "KudaboxCustomExtKey eq 'accrual-77'") {
		t.Fatalf("preflight $filter = %q, want configured ExternalField", gotFilter)
	}
	if gotPostBody["KudaboxCustomExtKey"] != "accrual-77" {
		t.Fatalf("CreateDraft body = %+v, want KudaboxCustomExtKey=accrual-77", gotPostBody)
	}
	if _, legacy := gotPostBody["KudaboxExternalId"]; legacy {
		t.Fatalf("CreateDraft body unexpectedly contained hardcoded KudaboxExternalId: %+v", gotPostBody)
	}
	if obs.DocumentState != DocumentIssued || obs.InvoiceNumber != "0000-000007" {
		t.Fatalf("unexpected sendLive obs: %+v", obs)
	}
}

func TestMockClientCapturesBoundedResponsePayload(t *testing.T) {
	smallBody := `{"mode":"mock","transportStatus":"accepted_by_transport","documentStatus":"issued","currentInvoiceNumber":"DEMO-0001"}`
	hugeBody := `{"mode":"mock","transportStatus":"accepted_by_transport","documentStatus":"issued","blob":"` + strings.Repeat("x", 70*1024) + `"}`
	plainBody := "plain text response"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/accruals":
			_, _ = w.Write([]byte(smallBody))
		case r.Method == http.MethodGet && r.URL.Path == "/invoices/by-accrual/accrual-huge":
			_, _ = w.Write([]byte(hugeBody))
		case r.Method == http.MethodGet && r.URL.Path == "/invoices/by-accrual/accrual-plain":
			_, _ = w.Write([]byte(plainBody))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/invoices/by-accrual/"):
			_, _ = w.Write([]byte(smallBody))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	mc, err := NewMockClient(srv.URL, srv.Client())
	if err != nil {
		t.Fatalf("NewMockClient: %v", err)
	}
	ctx := context.Background()

	sendObs, err := mc.Send(ctx, "idem-1", "corr-1", AccrualPayload{ExternalID: "accrual-1", TotalMinor: 100})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if string(sendObs.ResponsePayload) != smallBody {
		t.Fatalf("Send ResponsePayload = %q, want %q", sendObs.ResponsePayload, smallBody)
	}

	hugeObs, err := mc.RefreshStatus(ctx, "accrual-huge")
	if err != nil {
		t.Fatalf("RefreshStatus(huge): %v", err)
	}
	if len(hugeObs.ResponsePayload) != 64*1024 {
		t.Fatalf("huge ResponsePayload length = %d, want bounded %d", len(hugeObs.ResponsePayload), 64*1024)
	}

	plainObs, err := mc.RefreshStatus(ctx, "accrual-plain")
	if err != nil {
		t.Fatalf("RefreshStatus(plain): %v", err)
	}
	if string(plainObs.ResponsePayload) != plainBody {
		t.Fatalf("plain ResponsePayload = %q, want %q", plainObs.ResponsePayload, plainBody)
	}
}

func assertBoundedUTF8Payload(t *testing.T, got []byte, wantPrefix string) {
	t.Helper()
	if len(got) > ResponsePayloadLimit {
		t.Fatalf("ResponsePayload length = %d, want <= %d", len(got), ResponsePayloadLimit)
	}
	if !utf8.Valid(got) {
		t.Fatalf("ResponsePayload is not valid UTF-8 (len=%d, tail=% x)", len(got), got[max(0, len(got)-4):])
	}
	if strings.ContainsRune(string(got), utf8.RuneError) {
		t.Fatalf("ResponsePayload contains U+FFFD replacement corruption")
	}
	if string(got) != wantPrefix {
		t.Fatalf("ResponsePayload = len %d prefix %q, want len %d prefix %q", len(got), got[:min(len(got), 32)], len(wantPrefix), wantPrefix[:min(len(wantPrefix), 32)])
	}
}

func TestMockClientBoundedResponsePayloadKeepsUTF8Boundary(t *testing.T) {
	cyrillicPrefix := "Кириллица-"
	cases := []struct {
		name     string
		body     string
		wantTail string
	}{
		{
			name:     "two-byte acute straddles limit",
			body:     strings.Repeat("a", ResponsePayloadLimit-1) + "é" + "tail",
			wantTail: strings.Repeat("a", ResponsePayloadLimit-1),
		},
		{
			name:     "cyrillic repeat straddles limit",
			body:     cyrillicPrefix + strings.Repeat("a", ResponsePayloadLimit-1-len(cyrillicPrefix)) + strings.Repeat("я", 16) + "хвост",
			wantTail: cyrillicPrefix + strings.Repeat("a", ResponsePayloadLimit-1-len(cyrillicPrefix)),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			mc, err := NewMockClient(srv.URL, srv.Client())
			if err != nil {
				t.Fatalf("NewMockClient: %v", err)
			}
			ctx := context.Background()

			sendObs, err := mc.Send(ctx, "idem-boundary", "corr-boundary", AccrualPayload{ExternalID: "accrual-boundary", TotalMinor: 100})
			if err != nil {
				t.Fatalf("Send: %v", err)
			}
			assertBoundedUTF8Payload(t, sendObs.ResponsePayload, tc.wantTail)

			refreshObs, err := mc.RefreshStatus(ctx, "accrual-boundary")
			if err != nil {
				t.Fatalf("RefreshStatus: %v", err)
			}
			assertBoundedUTF8Payload(t, refreshObs.ResponsePayload, tc.wantTail)
		})
	}
}

func TestLiveAdapterBoundedResponsePayloadKeepsUTF8Boundary(t *testing.T) {
	const refKey = "11111111-2222-3333-4444-555555555555"
	prefix := `{"Ref_Key":"` + refKey + `","Number":"0000-000042","Posted":true,"note":"`
	pad := ResponsePayloadLimit - 1 - len(prefix)
	if pad <= 0 {
		t.Fatalf("JSON prefix length %d too large for boundary fixture", len(prefix))
	}
	wantPrefix := prefix + strings.Repeat("a", pad)
	cases := []struct {
		name  string
		multi string
	}{
		{name: "two-byte acute straddles limit", multi: "é"},
		{name: "cyrillic repeat straddles limit", multi: strings.Repeat("я", 16)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := wantPrefix + tc.multi + `"}`
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodPost {
					w.WriteHeader(http.StatusCreated)
				}
				_, _ = w.Write([]byte(body))
			}))
			defer srv.Close()

			la, err := NewLiveAdapter(Config{
				Mode:          ModeLive,
				LiveBaseURL:   srv.URL,
				LiveUsername:  "u",
				LivePassword:  "p",
				LiveEntitySet: "Document_Invoice",
				ExternalField: "KudaboxExternalId",
			}, srv.Client())
			if err != nil {
				t.Fatalf("NewLiveAdapter: %v", err)
			}
			ctx := context.Background()

			_, createObs, err := la.CreateDraft(ctx, map[string]any{"KudaboxExternalId": "accrual-boundary"})
			if err != nil {
				t.Fatalf("CreateDraft: %v", err)
			}
			assertBoundedUTF8Payload(t, createObs.ResponsePayload, wantPrefix)

			_, readObs, err := la.ReadByRefKey(ctx, refKey)
			if err != nil {
				t.Fatalf("ReadByRefKey: %v", err)
			}
			assertBoundedUTF8Payload(t, readObs.ResponsePayload, wantPrefix)
		})
	}
}

func TestLiveAdapterCapturesBoundedResponsePayload(t *testing.T) {
	const refKey = "11111111-2222-3333-4444-555555555555"
	createBody := `{"Ref_Key":"11111111-2222-3333-4444-555555555555","Posted":false}`
	readBody := `{"Ref_Key":"11111111-2222-3333-4444-555555555555","Number":"0000-000042","Posted":true}`
	hugeBody := `{"Ref_Key":"11111111-2222-3333-4444-555555555555","Number":"0000-000042","Posted":true,"blob":"` + strings.Repeat("y", 70*1024) + `"}`
	errorBody := `{"error":{"message":"boom"}}`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/Document_Invoice":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(createBody))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "huge-ref"):
			_, _ = w.Write([]byte(hugeBody))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "fail-ref"):
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(errorBody))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "guid'"):
			_, _ = w.Write([]byte(readBody))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	la, err := NewLiveAdapter(Config{
		Mode:          ModeLive,
		LiveBaseURL:   srv.URL,
		LiveUsername:  "u",
		LivePassword:  "p",
		LiveEntitySet: "Document_Invoice",
		ExternalField: "KudaboxExternalId",
	}, srv.Client())
	if err != nil {
		t.Fatalf("NewLiveAdapter: %v", err)
	}
	ctx := context.Background()

	_, createObs, err := la.CreateDraft(ctx, map[string]any{"KudaboxExternalId": "accrual-1"})
	if err != nil {
		t.Fatalf("CreateDraft: %v", err)
	}
	if string(createObs.ResponsePayload) != createBody {
		t.Fatalf("CreateDraft ResponsePayload = %q, want %q", createObs.ResponsePayload, createBody)
	}

	_, readObs, err := la.ReadByRefKey(ctx, refKey)
	if err != nil {
		t.Fatalf("ReadByRefKey: %v", err)
	}
	if string(readObs.ResponsePayload) != readBody {
		t.Fatalf("ReadByRefKey ResponsePayload = %q, want %q", readObs.ResponsePayload, readBody)
	}

	_, hugeObs, err := la.ReadByRefKey(ctx, "huge-ref")
	if err != nil {
		t.Fatalf("ReadByRefKey(huge): %v", err)
	}
	if len(hugeObs.ResponsePayload) != 64*1024 {
		t.Fatalf("huge live ResponsePayload length = %d, want bounded %d", len(hugeObs.ResponsePayload), 64*1024)
	}

	_, failObs, err := la.ReadByRefKey(ctx, "fail-ref")
	if !errors.Is(err, ErrNeedsReconciliation) {
		t.Fatalf("ReadByRefKey(fail) error = %v, want ErrNeedsReconciliation", err)
	}
	if string(failObs.ResponsePayload) != errorBody {
		t.Fatalf("fail ResponsePayload = %q, want %q", failObs.ResponsePayload, errorBody)
	}
}

func TestLiveAdapterCapturesResponsePayloadFor404AndDecodeErrors(t *testing.T) {
	const refKey = "11111111-2222-3333-4444-555555555555"
	missingBody := `{"error":{"message":"not found"}}`
	badJSONBody := `{"Ref_Key":`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/Document_Invoice":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(badJSONBody))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "missing-ref"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(missingBody))
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "bad-json-ref"):
			_, _ = w.Write([]byte(badJSONBody))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	la, err := NewLiveAdapter(Config{
		Mode:          ModeLive,
		LiveBaseURL:   srv.URL,
		LiveUsername:  "u",
		LivePassword:  "p",
		LiveEntitySet: "Document_Invoice",
		ExternalField: "KudaboxExternalId",
	}, srv.Client())
	if err != nil {
		t.Fatalf("NewLiveAdapter: %v", err)
	}
	ctx := context.Background()

	_, createObs, err := la.CreateDraft(ctx, map[string]any{"KudaboxExternalId": "accrual-1"})
	if !errors.Is(err, ErrNeedsReconciliation) {
		t.Fatalf("CreateDraft decode error = %v, want ErrNeedsReconciliation", err)
	}
	if string(createObs.ResponsePayload) != badJSONBody {
		t.Fatalf("CreateDraft decode-error ResponsePayload = %q, want %q", createObs.ResponsePayload, badJSONBody)
	}

	_, missingObs, err := la.ReadByRefKey(ctx, "missing-ref")
	if !errors.Is(err, ErrRemoteNotFound) {
		t.Fatalf("ReadByRefKey(404) error = %v, want ErrRemoteNotFound", err)
	}
	if string(missingObs.ResponsePayload) != missingBody {
		t.Fatalf("ReadByRefKey(404) ResponsePayload = %q, want %q", missingObs.ResponsePayload, missingBody)
	}
	if missingObs.DocumentState != DocumentMissing {
		t.Fatalf("ReadByRefKey(404) DocumentState = %q, want %q", missingObs.DocumentState, DocumentMissing)
	}

	_, badObs, err := la.ReadByRefKey(ctx, "bad-json-ref")
	if !errors.Is(err, ErrNeedsReconciliation) {
		t.Fatalf("ReadByRefKey(decode error) = %v, want ErrNeedsReconciliation", err)
	}
	if string(badObs.ResponsePayload) != badJSONBody {
		t.Fatalf("ReadByRefKey(decode-error) ResponsePayload = %q, want %q", badObs.ResponsePayload, badJSONBody)
	}
}

func TestSendLivePreservesRefKeyOnPostAndReadBackFailures(t *testing.T) {
	tests := []struct {
		name           string
		preflightDocs  []ODataDocument
		postStatus     int
		readStatus     int
		wantErr        error
		wantRefKey     string
		wantInvoiceNum string
		wantDocState   DocumentState
	}{
		{
			name:         "create and post succeed then read-back 500 preserves created RefKey",
			postStatus:   http.StatusOK,
			readStatus:   http.StatusInternalServerError,
			wantErr:      ErrNeedsReconciliation,
			wantRefKey:   "11111111-2222-3333-4444-555555555555",
			wantDocState: DocumentPending,
		},
		{
			name:         "create and post succeed then read-back 404 preserves created RefKey as missing",
			postStatus:   http.StatusOK,
			readStatus:   http.StatusNotFound,
			wantErr:      ErrRemoteNotFound,
			wantRefKey:   "11111111-2222-3333-4444-555555555555",
			wantDocState: DocumentMissing,
		},
		{
			name:         "create succeeds then post 500 preserves created RefKey",
			postStatus:   http.StatusInternalServerError,
			readStatus:   http.StatusOK,
			wantErr:      ErrNeedsReconciliation,
			wantRefKey:   "11111111-2222-3333-4444-555555555555",
			wantDocState: DocumentPending,
		},
		{
			name: "preflight found then read-back 500 preserves existing RefKey and Number",
			preflightDocs: []ODataDocument{
				{RefKey: "22222222-3333-4444-5555-666666666666", Number: "0000-000099", Posted: true},
			},
			readStatus:     http.StatusInternalServerError,
			wantErr:        ErrNeedsReconciliation,
			wantRefKey:     "22222222-3333-4444-5555-666666666666",
			wantInvoiceNum: "0000-000099",
			wantDocState:   DocumentUnknown,
		},
		{
			name: "preflight found then read-back 404 preserves existing RefKey as missing",
			preflightDocs: []ODataDocument{
				{RefKey: "22222222-3333-4444-5555-666666666666", Number: "0000-000099", Posted: true},
			},
			readStatus:     http.StatusNotFound,
			wantErr:        ErrRemoteNotFound,
			wantRefKey:     "22222222-3333-4444-5555-666666666666",
			wantInvoiceNum: "0000-000099",
			wantDocState:   DocumentMissing,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/Document_Invoice":
					docs := tc.preflightDocs
					if docs == nil {
						docs = []ODataDocument{}
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"value": docs})
				case r.Method == http.MethodPost && r.URL.Path == "/Document_Invoice":
					w.WriteHeader(http.StatusCreated)
					_ = json.NewEncoder(w).Encode(ODataDocument{
						RefKey: "11111111-2222-3333-4444-555555555555",
					})
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/Post()"):
					w.WriteHeader(tc.postStatus)
				case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "guid'"):
					w.WriteHeader(tc.readStatus)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			la, err := NewLiveAdapter(Config{
				Mode:          ModeLive,
				LiveBaseURL:   srv.URL,
				LiveUsername:  "u",
				LivePassword:  "p",
				LiveEntitySet: "Document_Invoice",
				ExternalField: "KudaboxExternalId",
			}, srv.Client())
			if err != nil {
				t.Fatalf("NewLiveAdapter: %v", err)
			}

			svc := &Service{mode: ModeLive, liveClient: la}
			obs, err := svc.sendLive(context.Background(), Record{ExternalID: "accrual-88"}, AccrualPayload{
				ExternalID:      "accrual-88",
				ContainerNumber: "CSQU3054383",
				TotalMinor:      732000,
				Currency:        "RUB",
			})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("sendLive() error = %v, want %v", err, tc.wantErr)
			}
			if obs.RefKey != tc.wantRefKey {
				t.Fatalf("obs.RefKey = %q, want %q", obs.RefKey, tc.wantRefKey)
			}
			if obs.InvoiceNumber != tc.wantInvoiceNum {
				t.Fatalf("obs.InvoiceNumber = %q, want %q", obs.InvoiceNumber, tc.wantInvoiceNum)
			}
			if obs.TransportState != TransportNeedsReconciliation {
				t.Fatalf("obs.TransportState = %q, want %q", obs.TransportState, TransportNeedsReconciliation)
			}
			if obs.DocumentState != tc.wantDocState {
				t.Fatalf("obs.DocumentState = %q, want %q", obs.DocumentState, tc.wantDocState)
			}

			persisted := ApplyObservation(Record{
				AccrualID:      88,
				ExternalID:     "accrual-88",
				Mode:           ModeLive,
				TransportState: TransportRequestInProgress,
				DocumentState:  DocumentUnknown,
			}, obs)
			if persisted.CurrentRefKey != tc.wantRefKey || persisted.FirstObservedRefKey != tc.wantRefKey {
				t.Fatalf("persisted RefKeys = (%q, %q), want %q", persisted.CurrentRefKey, persisted.FirstObservedRefKey, tc.wantRefKey)
			}
		})
	}
}
