package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func sampleAccrualRequest(extID string) AccrualRequest {
	return AccrualRequest{
		ExternalID:      extID,
		Mode:            "mock",
		CustomerRef:     "DEMO-RENTER-01",
		ContainerNumber: "CSQU3054383",
		From:            "2026-12-03",
		ToExclusive:     "2026-12-10",
		FreeDaysApplied: 2,
		BillableDays:    5,
		DailyRateMinor:  120000,
		BaseMinor:       600000,
		TaxMode:         "vat_on_top",
		VatRateBps:      2200,
		VatMinor:        132000,
		TotalMinor:      732000,
		Currency:        "RUB",
		TermsVersion:    "demo-return-day-free-v1",
	}
}

func postAccrual(t *testing.T, url string, req AccrualRequest, idemKey, corrID string, extra map[string]string) *http.Response {
	t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	httpReq, err := http.NewRequest(http.MethodPost, url+"/accruals", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if idemKey != "" {
		httpReq.Header.Set("Idempotency-Key", idemKey)
	}
	if corrID != "" {
		httpReq.Header.Set("X-Correlation-Id", corrID)
	}
	for k, v := range extra {
		httpReq.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		t.Fatalf("POST /accruals: %v", err)
	}
	return resp
}

func TestMock1CIdempotencyMismatchAndRestartPersistence(t *testing.T) {
	dataDir := t.TempDir()

	store1, err := NewStore(dataDir)
	if err != nil {
		t.Fatalf("NewStore(1): %v", err)
	}
	srv1 := httptest.NewServer(NewHandler(store1))

	req := sampleAccrualRequest("demo-kudabox-accrual-0001")
	resp := postAccrual(t, srv1.URL, req, "demo-kudabox-accrual-0001", "demo-exchange-0001", nil)
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("initial POST status = %d, want 202", resp.StatusCode)
	}
	var created AccrualResponse
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	_ = resp.Body.Close()
	if created.Mode != "mock" || created.FirstObservedInvoiceNumber != "DEMO-0001" || created.Replay {
		t.Fatalf("unexpected create response: %+v", created)
	}

	// Same key + same payload -> 200 replay with same invoice.
	replayResp := postAccrual(t, srv1.URL, req, "demo-kudabox-accrual-0001", "demo-exchange-0002", nil)
	if replayResp.StatusCode != http.StatusOK {
		t.Fatalf("replay POST status = %d, want 200", replayResp.StatusCode)
	}
	var replay AccrualResponse
	if err := json.NewDecoder(replayResp.Body).Decode(&replay); err != nil {
		t.Fatalf("decode replay response: %v", err)
	}
	_ = replayResp.Body.Close()
	if !replay.Replay || replay.FirstObservedInvoiceNumber != "DEMO-0001" {
		t.Fatalf("unexpected replay response: %+v", replay)
	}

	// Same key + different payload -> 409 payload_mismatch.
	diff := req
	diff.TotalMinor = 999999
	mismatchResp := postAccrual(t, srv1.URL, diff, "demo-kudabox-accrual-0001", "demo-exchange-0003", nil)
	if mismatchResp.StatusCode != http.StatusConflict {
		t.Fatalf("mismatch POST status = %d, want 409", mismatchResp.StatusCode)
	}
	var errBody errorResponse
	if err := json.NewDecoder(mismatchResp.Body).Decode(&errBody); err != nil {
		t.Fatalf("decode mismatch response: %v", err)
	}
	_ = mismatchResp.Body.Close()
	if errBody.Code != "payload_mismatch" || errBody.TransportStatus != "needs_reconciliation" {
		t.Fatalf("unexpected mismatch body: %+v", errBody)
	}

	// Simulate mock restart with the same data directory.
	srv1.Close()

	store2, err := NewStore(dataDir)
	if err != nil {
		t.Fatalf("NewStore(2): %v", err)
	}
	srv2 := httptest.NewServer(NewHandler(store2))
	defer srv2.Close()

	getResp, err := http.Get(srv2.URL + "/invoices/by-accrual/demo-kudabox-accrual-0001")
	if err != nil {
		t.Fatalf("GET after restart: %v", err)
	}
	defer getResp.Body.Close()
	if getResp.StatusCode != http.StatusOK {
		t.Fatalf("GET after restart status = %d, want 200", getResp.StatusCode)
	}
	var persisted InvoiceRecord
	if err := json.NewDecoder(getResp.Body).Decode(&persisted); err != nil {
		t.Fatalf("decode persisted invoice: %v", err)
	}
	if persisted.FirstObservedInvoiceNumber != "DEMO-0001" || persisted.FirstObservedRefKey != "mock-invoice-0001" {
		t.Fatalf("persisted invoice lost after restart: %+v", persisted)
	}
}

func TestMock1CLostResponseAndNumberChangeHistory(t *testing.T) {
	dataDir := t.TempDir()
	store, err := NewStore(dataDir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	srv := httptest.NewServer(NewHandler(store))
	defer srv.Close()

	req := sampleAccrualRequest("accrual-lost-1")
	resp := postAccrual(t, srv.URL, req, "accrual-lost-1", "corr-lost-1", map[string]string{
		"X-Mock-Fail-After-Persist": "true",
	})
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("fail-after-persist status = %d, want 500", resp.StatusCode)
	}

	// Lookup after lost response finds the persisted invoice.
	getResp, err := http.Get(srv.URL + "/invoices/by-accrual/accrual-lost-1")
	if err != nil {
		t.Fatalf("GET after lost response: %v", err)
	}
	var rec InvoiceRecord
	if err := json.NewDecoder(getResp.Body).Decode(&rec); err != nil {
		t.Fatalf("decode invoice: %v", err)
	}
	_ = getResp.Body.Close()
	if rec.FirstObservedInvoiceNumber != "DEMO-0001" || rec.DocumentStatus != "issued" {
		t.Fatalf("unexpected invoice after lost response: %+v", rec)
	}

	// Mutate invoice number: firstObserved must stay DEMO-0001, history appended.
	mutBody, _ := json.Marshal(mutateRequest{
		CurrentInvoiceNumber: "DEMO-0001-REV",
		Source:               "1c-recount",
	})
	mutResp, err := http.Post(srv.URL+"/admin/invoices/accrual-lost-1/mutate", "application/json", bytes.NewReader(mutBody))
	if err != nil {
		t.Fatalf("POST mutate: %v", err)
	}
	var mutated InvoiceRecord
	if err := json.NewDecoder(mutResp.Body).Decode(&mutated); err != nil {
		t.Fatalf("decode mutated: %v", err)
	}
	_ = mutResp.Body.Close()
	if mutated.FirstObservedInvoiceNumber != "DEMO-0001" {
		t.Fatalf("firstObservedInvoiceNumber overwritten: %q", mutated.FirstObservedInvoiceNumber)
	}
	if mutated.CurrentInvoiceNumber != "DEMO-0001-REV" {
		t.Fatalf("currentInvoiceNumber = %q, want DEMO-0001-REV", mutated.CurrentInvoiceNumber)
	}
	if len(mutated.History) != 1 || mutated.History[0].OldValue != "DEMO-0001" || mutated.History[0].NewValue != "DEMO-0001-REV" {
		t.Fatalf("unexpected history: %+v", mutated.History)
	}
}

func TestMock1CInFlightReplayAndNotFoundMissing(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	srv := httptest.NewServer(NewHandler(store))
	defer srv.Close()

	// Missing invoice -> 404 not_found + documentStatus=missing.
	getMissing, err := http.Get(srv.URL + "/invoices/by-accrual/does-not-exist")
	if err != nil {
		t.Fatalf("GET missing: %v", err)
	}
	var missBody errorResponse
	if err := json.NewDecoder(getMissing.Body).Decode(&missBody); err != nil {
		t.Fatalf("decode missing body: %v", err)
	}
	_ = getMissing.Body.Close()
	if getMissing.StatusCode != http.StatusNotFound || missBody.Code != "not_found" || missBody.DocumentStatus != "missing" {
		t.Fatalf("missing response = HTTP %d %+v, want 404 not_found/missing", getMissing.StatusCode, missBody)
	}

	// In-flight request -> 202 request_in_progress, and replay returns 202 request_in_progress.
	req := sampleAccrualRequest("accrual-inflight-1")
	resp1 := postAccrual(t, srv.URL, req, "accrual-inflight-1", "corr-if-1", map[string]string{
		"X-Mock-In-Flight": "true",
	})
	var body1 AccrualResponse
	if err := json.NewDecoder(resp1.Body).Decode(&body1); err != nil {
		t.Fatalf("decode inflight 1: %v", err)
	}
	_ = resp1.Body.Close()
	if resp1.StatusCode != http.StatusAccepted || body1.Code != "request_in_progress" || body1.TransportStatus != "request_in_progress" {
		t.Fatalf("inflight 1 = HTTP %d %+v, want 202 request_in_progress", resp1.StatusCode, body1)
	}

	resp2 := postAccrual(t, srv.URL, req, "accrual-inflight-1", "corr-if-2", nil)
	var body2 AccrualResponse
	if err := json.NewDecoder(resp2.Body).Decode(&body2); err != nil {
		t.Fatalf("decode inflight replay: %v", err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusAccepted || !body2.Replay || body2.Code != "request_in_progress" {
		t.Fatalf("inflight replay = HTTP %d %+v, want 202 replay request_in_progress", resp2.StatusCode, body2)
	}
}
