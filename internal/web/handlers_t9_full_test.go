package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/xuri/excelize/v2"

	"kudabox/internal/containers"
	"kudabox/internal/domain"
)

var hiddenInputPattern = regexp.MustCompile(`<input[^>]*name="([^"]+)"[^>]*value="([^"]*)"[^>]*>`)

func hiddenInputValue(t *testing.T, body, name string) string {
	t.Helper()
	for _, match := range hiddenInputPattern.FindAllStringSubmatch(body, -1) {
		if match[1] == name {
			return html.UnescapeString(match[2])
		}
	}
	t.Fatalf("hidden input %q missing in body: %s", name, body)
	return ""
}

func postFileMultipart(t *testing.T, client *http.Client, target, field, filename string, data []byte, fields map[string]string, headers map[string]string) (*http.Response, string) {
	t.Helper()
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	for name, value := range fields {
		if err := writer.WriteField(name, value); err != nil {
			t.Fatalf("write multipart field %s: %v", name, err)
		}
	}
	part, err := writer.CreateFormFile(field, filename)
	if err != nil {
		t.Fatalf("create multipart file %s: %v", field, err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatalf("write multipart file %s: %v", field, err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, target, &buf)
	if err != nil {
		t.Fatalf("create multipart POST %s: %v", target, err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	for name, value := range headers {
		req.Header.Set(name, value)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("multipart POST %s: %v", target, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read multipart response %s: %v", target, err)
	}
	return resp, string(body)
}

func postFormRead(t *testing.T, client *http.Client, target string, values url.Values) (*http.Response, string) {
	t.Helper()
	resp := postForm(t, client, target, values)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read POST %s body: %v", target, err)
	}
	return resp, string(body)
}

func t9CardState(t *testing.T, client *http.Client, baseURL, number string) (string, string, string) {
	t.Helper()
	resp, body := getWithClient(t, client, baseURL+"/containers/"+number)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET card %s status = %d, want 200; body=%s", number, resp.StatusCode, body)
	}
	return body, parseOperationVersion(t, body), hiddenInputValue(t, body, "form_token")
}

func t9Projection(t *testing.T, pool interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, containerID int64) (locationMode string, facilityID *int64, lastFacilityID *int64, loadStatus, tripStatus, tripNumber, techCondition string, locationEventID, loadEventID, tripEventID, techEventID *int64, version int64) {
	t.Helper()
	err := pool.QueryRow(context.Background(), `
		SELECT location_mode, facility_id, last_facility_id,
		       load_status, trip_status, trip_number, tech_condition,
		       location_event_id, load_event_id, trip_event_id, tech_event_id,
		       version
		FROM container_state WHERE container_id = $1`, containerID).Scan(
		&locationMode, &facilityID, &lastFacilityID,
		&loadStatus, &tripStatus, &tripNumber, &techCondition,
		&locationEventID, &loadEventID, &tripEventID, &techEventID,
		&version,
	)
	if err != nil {
		t.Fatalf("load projection for container %d: %v", containerID, err)
	}
	return
}

func TestRemainingContainerFormsSuccessProjectionAndSecurity(t *testing.T) {
	pool := startWebTestDB(t)
	env := seedContainerFixtures(t, pool)
	baseURL := startContainerTestServer(t, pool)

	dispatcher := newBrowser()
	loginClient(t, dispatcher, baseURL, "dispatcher", testDemoPassword)
	accountant := newBrowser()
	loginClient(t, accountant, baseURL, "accountant", testDemoPassword)
	leaseManager := newBrowser()
	loginClient(t, leaseManager, baseURL, "lease_mgr", testDemoPassword)

	dispatcherCSRF := sessionCSRFForUser(t, pool, "dispatcher")
	accountantCSRF := sessionCSRFForUser(t, pool, "accountant")
	leaseCSRF := sessionCSRFForUser(t, pool, "lease_mgr")

	currentVersion := func() string {
		return strconv.FormatInt(currentStateVersion(t, pool, env.firstContainerID), 10)
	}
	eventsBefore := countContainerEvents(t, pool, env.firstContainerID)

	secondEventID := func() int64 {
		var id int64
		if err := pool.QueryRow(context.Background(), `
			SELECT id FROM container_events WHERE container_id = $1 ORDER BY id LIMIT 1`,
			env.secondContainerID).Scan(&id); err != nil {
			t.Fatalf("load second container event id: %v", err)
		}
		return id
	}()

	validFields := func(csrf, version, token string) map[string]url.Values {
		base := func(extra url.Values) url.Values {
			values := url.Values{
				"operation_version": {version},
				"form_token":        {token},
			}
			if csrf != "" {
				values.Set("csrf_token", csrf)
			}
			for key, list := range extra {
				for _, value := range list {
					values.Add(key, value)
				}
			}
			return values
		}
		inventory := url.Values{
			"location_mode":    {"at_facility"},
			"facility_id":      {strconv.FormatInt(env.southID, 10)},
			"last_facility_id": {strconv.FormatInt(env.southID, 10)},
			"load_status":      {"empty"},
			"trip_status":      {"none"},
			"trip_number":      {""},
			"tech_condition":   {"damaged"},
			"fact_date":        {"2026-12-06"},
			"reason":           {"Сверка"},
		}
		return map[string]url.Values{
			"gate-out": base(url.Values{
				"fact_date": {"2026-12-05"},
				"reason":    {"Убытие"},
			}),
			"trip-assigned": base(url.Values{
				"trip_number": {"TRIP-2048"},
				"fact_date":   {"2026-12-03"},
				"reason":      {"Назначение"},
			}),
			"trip-released": base(url.Values{
				"trip_number":       {"TRIP-2048"},
				"planned_or_actual": {"actual"},
				"fact_date":         {"2026-12-04"},
				"reason":            {"Выполнение"},
			}),
			"inventory": base(inventory),
			"correction": base(url.Values{
				"target_event_id":  {strconv.FormatInt(env.firstEventIDs[1], 10)},
				"location_mode":    {"at_facility"},
				"facility_id":      {strconv.FormatInt(env.southID, 10)},
				"last_facility_id": {strconv.FormatInt(env.southID, 10)},
				"load_status":      {"empty"},
				"trip_status":      {"none"},
				"trip_number":      {""},
				"reason":           {"Корректировка"},
			}),
		}
	}

	_, versionBefore, tokenBefore := t9CardState(t, dispatcher, baseURL, "CSQU3054383")
	if versionBefore != currentVersion() {
		t.Fatalf("card version = %s, state version = %s", versionBefore, currentVersion())
	}
	fieldsByForm := validFields(dispatcherCSRF, versionBefore, tokenBefore)

	formCases := []struct {
		name   string
		path   string
		fields url.Values
	}{
		{name: "gate-out", path: "/containers/CSQU3054383/gate-out", fields: fieldsByForm["gate-out"]},
		{name: "trip-assigned", path: "/containers/CSQU3054383/trip-assigned", fields: fieldsByForm["trip-assigned"]},
		{name: "trip-released", path: "/containers/CSQU3054383/trip-released", fields: fieldsByForm["trip-released"]},
		{name: "inventory", path: "/containers/CSQU3054383/inventory", fields: fieldsByForm["inventory"]},
		{name: "correction", path: "/containers/CSQU3054383/correction", fields: fieldsByForm["correction"]},
	}

	for _, tc := range formCases {
		t.Run(tc.name+" rejects missing csrf, wrong role, stale version", func(t *testing.T) {
			noCSRF := url.Values{}
			for key, list := range tc.fields {
				if key != "csrf_token" {
					noCSRF[key] = append([]string(nil), list...)
				}
			}
			resp, body := postFormRead(t, dispatcher, baseURL+tc.path, noCSRF)
			if resp.StatusCode != http.StatusForbidden {
				t.Fatalf("missing csrf status = %d, want 403; body=%s", resp.StatusCode, body)
			}
			if got := countContainerEvents(t, pool, env.firstContainerID); got != eventsBefore {
				t.Fatalf("events after missing csrf = %d, want %d", got, eventsBefore)
			}

			stale := url.Values{}
			for key, list := range tc.fields {
				stale[key] = append([]string(nil), list...)
			}
			stale.Set("operation_version", "0")
			resp, body = postFormRead(t, dispatcher, baseURL+tc.path, stale)
			if resp.StatusCode != http.StatusConflict {
				t.Fatalf("stale version status = %d, want 409; body=%s", resp.StatusCode, body)
			}
			if got := countContainerEvents(t, pool, env.firstContainerID); got != eventsBefore {
				t.Fatalf("events after stale version = %d, want %d", got, eventsBefore)
			}

			var wrongClient *http.Client
			var wrongCSRF string
			if tc.name == "correction" {
				wrongClient, wrongCSRF = leaseManager, leaseCSRF
			} else {
				wrongClient, wrongCSRF = accountant, accountantCSRF
			}
			wrong := url.Values{}
			for key, list := range tc.fields {
				wrong[key] = append([]string(nil), list...)
			}
			wrong.Set("csrf_token", wrongCSRF)
			resp, body = postFormRead(t, wrongClient, baseURL+tc.path, wrong)
			if resp.StatusCode != http.StatusForbidden {
				t.Fatalf("wrong role status = %d, want 403; body=%s", resp.StatusCode, body)
			}
			if got := countContainerEvents(t, pool, env.firstContainerID); got != eventsBefore {
				t.Fatalf("events after wrong role = %d, want %d", got, eventsBefore)
			}
		})
	}

	t.Run("correction cross-container hidden target is denied", func(t *testing.T) {
		cardBody, version, token := t9CardState(t, dispatcher, baseURL, "CSQU3054383")
		_ = cardBody
		fields := validFields(dispatcherCSRF, version, token)["correction"]
		fields.Set("target_event_id", strconv.FormatInt(secondEventID, 10))
		resp, body := postFormRead(t, dispatcher, baseURL+"/containers/CSQU3054383/correction", fields)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("cross-container target status = %d, want 403; body=%s", resp.StatusCode, body)
		}
		if got := countContainerEvents(t, pool, env.firstContainerID); got != eventsBefore {
			t.Fatalf("events after cross-container correction = %d, want %d", got, eventsBefore)
		}
	})

	t.Run("trip assigned, released, gate out and inventory update projection", func(t *testing.T) {
		post := func(path, formKey string, mutate func(url.Values)) url.Values {
			t.Helper()
			_, version, token := t9CardState(t, dispatcher, baseURL, "CSQU3054383")
			fields := validFields(dispatcherCSRF, version, token)[formKey]
			if mutate != nil {
				mutate(fields)
			}
			return fields
		}

		// TRIP_ASSIGNED
		fields := post("/containers/CSQU3054383/trip-assigned", "trip-assigned", nil)
		token := fields.Get("form_token")
		resp, body := postFormRead(t, dispatcher, baseURL+"/containers/CSQU3054383/trip-assigned", fields)
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("TRIP_ASSIGNED status = %d, want 303; body=%s", resp.StatusCode, body)
		}
		_, _, _, _, tripStatus, tripNumber, _, _, _, _, _, version := t9Projection(t, pool, env.firstContainerID)
		if tripStatus != "active" || tripNumber != "TRIP-2048" || version != 3 {
			t.Fatalf("projection after TRIP_ASSIGNED = trip %s/%s version %d", tripStatus, tripNumber, version)
		}
		var externalID string
		if err := pool.QueryRow(context.Background(), `
			SELECT external_id FROM container_events
			WHERE container_id = $1 AND event_type = 'TRIP_ASSIGNED' ORDER BY id DESC LIMIT 1`,
			env.firstContainerID).Scan(&externalID); err != nil {
			t.Fatal(err)
		}
		if externalID != "form-trip-assigned-"+token || strings.TrimSpace(externalID) == "" {
			t.Fatalf("TRIP_ASSIGNED external_id = %q, want stable form external id with token %q", externalID, token)
		}

		// TRIP_RELEASED requires a nonempty reason.
		eventsBeforeRelease := countContainerEvents(t, pool, env.firstContainerID)
		fields = post("/containers/CSQU3054383/trip-released", "trip-released", func(values url.Values) {
			values.Set("reason", "   ")
		})
		resp, body = postFormRead(t, dispatcher, baseURL+"/containers/CSQU3054383/trip-released", fields)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("TRIP_RELEASED empty reason status = %d, want 400; body=%s", resp.StatusCode, body)
		}
		if got := countContainerEvents(t, pool, env.firstContainerID); got != eventsBeforeRelease {
			t.Fatalf("events after empty release reason = %d, want %d", got, eventsBeforeRelease)
		}
		fields = post("/containers/CSQU3054383/trip-released", "trip-released", nil)
		token = fields.Get("form_token")
		resp, body = postFormRead(t, dispatcher, baseURL+"/containers/CSQU3054383/trip-released", fields)
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("TRIP_RELEASED status = %d, want 303; body=%s", resp.StatusCode, body)
		}
		_, _, _, _, tripStatus, tripNumber, _, _, _, _, _, version = t9Projection(t, pool, env.firstContainerID)
		if tripStatus != "none" || tripNumber != "" || version != 4 {
			t.Fatalf("projection after TRIP_RELEASED = trip %s/%q version %d", tripStatus, tripNumber, version)
		}
		if err := pool.QueryRow(context.Background(), `
			SELECT external_id FROM container_events
			WHERE container_id = $1 AND event_type = 'TRIP_RELEASED' ORDER BY id DESC LIMIT 1`,
			env.firstContainerID).Scan(&externalID); err != nil {
			t.Fatal(err)
		}
		if externalID != "form-trip-released-"+token {
			t.Fatalf("TRIP_RELEASED external_id = %q", externalID)
		}

		// GATE_OUT
		fields = post("/containers/CSQU3054383/gate-out", "gate-out", nil)
		token = fields.Get("form_token")
		// Remove fields that are not part of GATE_OUT; extras are rejected defensively.
		resp, body = postFormRead(t, dispatcher, baseURL+"/containers/CSQU3054383/gate-out", fields)
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("GATE_OUT status = %d, want 303; body=%s", resp.StatusCode, body)
		}
		locationMode, facilityID, lastFacilityID, loadStatus, _, _, _, _, _, _, _, version := t9Projection(t, pool, env.firstContainerID)
		if locationMode != "in_transit" || facilityID != nil || lastFacilityID == nil || *lastFacilityID != env.northID || loadStatus != "full" || version != 5 {
			t.Fatalf("projection after GATE_OUT = loc %s facility %v last %v load %s version %d", locationMode, facilityID, lastFacilityID, loadStatus, version)
		}
		if err := pool.QueryRow(context.Background(), `
			SELECT external_id FROM container_events
			WHERE container_id = $1 AND event_type = 'GATE_OUT' ORDER BY id DESC LIMIT 1`,
			env.firstContainerID).Scan(&externalID); err != nil {
			t.Fatal(err)
		}
		if externalID != "form-gate-out-"+token {
			t.Fatalf("GATE_OUT external_id = %q", externalID)
		}

		// INVENTORY_CONFIRMED manual single-container form.
		fields = post("/containers/CSQU3054383/inventory", "inventory", nil)
		token = fields.Get("form_token")
		resp, body = postFormRead(t, dispatcher, baseURL+"/containers/CSQU3054383/inventory", fields)
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("INVENTORY_CONFIRMED status = %d, want 303; body=%s", resp.StatusCode, body)
		}
		locationMode, facilityID, lastFacilityID, loadStatus, tripStatus, tripNumber, techCondition, _, _, _, _, version := t9Projection(t, pool, env.firstContainerID)
		if locationMode != "at_facility" || facilityID == nil || *facilityID != env.southID ||
			lastFacilityID == nil || *lastFacilityID != env.southID ||
			loadStatus != "empty" || tripStatus != "none" || tripNumber != "" ||
			techCondition != "damaged" || version != 6 {
			t.Fatalf("projection after INVENTORY_CONFIRMED = loc %s facility %v last %v load %s trip %s/%q tech %s version %d",
				locationMode, facilityID, lastFacilityID, loadStatus, tripStatus, tripNumber, techCondition, version)
		}
		var source string
		if err := pool.QueryRow(context.Background(), `
			SELECT source, external_id FROM container_events
			WHERE container_id = $1 AND event_type = 'INVENTORY_CONFIRMED' ORDER BY id DESC LIMIT 1`,
			env.firstContainerID).Scan(&source, &externalID); err != nil {
			t.Fatal(err)
		}
		if source != "inventory" || externalID != "form-inventory-"+token {
			t.Fatalf("INVENTORY_CONFIRMED source/external_id = %q/%q", source, externalID)
		}

		cardResp, cardBody := getWithClient(t, dispatcher, baseURL+"/containers/CSQU3054383")
		if cardResp.StatusCode != http.StatusOK {
			t.Fatalf("card after forms status = %d, want 200", cardResp.StatusCode)
		}
		for _, want := range []string{"Терминал Южный", "Порожний", "Повреждён", "Сверка", `data-availability-reason="damaged"`} {
			if !strings.Contains(cardBody, want) {
				t.Errorf("card after forms missing %q", want)
			}
		}
	})
}

type storedEventSnapshot struct {
	FactDate time.Time
	Reason   string
	Payload  string
	Type     string
}

func equalInt64PtrForTest(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func loadEventSnapshot(t *testing.T, pool interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, eventID int64) storedEventSnapshot {
	t.Helper()
	var snap storedEventSnapshot
	if err := pool.QueryRow(context.Background(), `
		SELECT fact_date, reason, payload::text, event_type
		FROM container_events WHERE id = $1`, eventID).Scan(&snap.FactDate, &snap.Reason, &snap.Payload, &snap.Type); err != nil {
		t.Fatalf("load event %d snapshot: %v", eventID, err)
	}
	return snap
}

func TestContainerCorrectionRoleBoundariesHistoryAndRebuildParity(t *testing.T) {
	pool := startWebTestDB(t)
	baseURL := startContainerTestServer(t, pool)
	ctx := context.Background()

	dispatcherID := lookupUserID(t, pool, "dispatcher")
	accountantID := lookupUserID(t, pool, "accountant")
	terminalID := lookupUserID(t, pool, "terminal")
	northID := lookupFacilityID(t, pool, "terminal-severny")
	southID := lookupFacilityID(t, pool, "terminal-yuzhny")
	contractorID := lookupFacilityID(t, pool, "contractor-severny")
	store := containers.NewStore(pool)
	gateway := containers.NewGateway(pool, store)
	env := &containerFixtureEnv{
		pool:         pool,
		store:        store,
		gateway:      gateway,
		dispatcherID: dispatcherID,
		accountantID: accountantID,
		terminalID:   terminalID,
		northID:      northID,
		southID:      southID,
		contractorID: contractorID,
	}
	containerID := createFixtureContainer(t, pool, "CKQU3054387", "22G1")
	secondContainerID := createFixtureContainer(t, pool, "CSQU3050080", "22G1")

	initialInventory := domain.Event{
		Type:     domain.EventInventoryConfirmed,
		Planned:  domain.Actual,
		FactDate: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
		Reason:   "Начальная сверка",
		Payload: mustJSON(t, domain.InventoryConfirmedPayload{
			LocationMode:   "at_facility",
			FacilityID:     &northID,
			LastFacilityID: &northID,
			LoadStatus:     "full",
			TripStatus:     "none",
			TechCondition:  "awaiting_survey",
		}),
	}
	originalEventID, _ := appendFixtureEvent(t, env, containerID, dispatcherID, "inventory", "seed-inv-correction", "seed-inv-correction", initialInventory)
	surveyEvent := domain.Event{
		Type:     domain.EventSurveyCompleted,
		Planned:  domain.Actual,
		FactDate: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC),
		Reason:   "Синтетический осмотр",
		Payload:  mustJSON(t, domain.SurveyCompletedPayload{SurveyID: 501, Verdict: "wear"}),
	}
	financialEventID, _ := appendFixtureEvent(t, env, containerID, dispatcherID, "form", "seed-survey-correction", "seed-survey-correction", surveyEvent)
	appendFixtureEvent(t, env, secondContainerID, dispatcherID, "inventory", "seed-inv-second", "seed-inv-second", domain.Event{
		Type:     domain.EventInventoryConfirmed,
		Planned:  domain.Actual,
		FactDate: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
		Reason:   "Начальная сверка",
		Payload: mustJSON(t, domain.InventoryConfirmedPayload{
			LocationMode:   "at_facility",
			FacilityID:     &northID,
			LastFacilityID: &northID,
			LoadStatus:     "full",
			TripStatus:     "none",
			TechCondition:  "ok",
		}),
	})
	originalBefore := loadEventSnapshot(t, pool, originalEventID)
	financialBefore := loadEventSnapshot(t, pool, financialEventID)

	dispatcher := newBrowser()
	loginClient(t, dispatcher, baseURL, "dispatcher", testDemoPassword)
	accountant := newBrowser()
	loginClient(t, accountant, baseURL, "accountant", testDemoPassword)
	leaseManager := newBrowser()
	loginClient(t, leaseManager, baseURL, "lease_mgr", testDemoPassword)

	dispatcherCSRF := sessionCSRFForUser(t, pool, "dispatcher")
	accountantCSRF := sessionCSRFForUser(t, pool, "accountant")
	leaseCSRF := sessionCSRFForUser(t, pool, "lease_mgr")

	var secondContainerEventID int64
	if err := pool.QueryRow(ctx, `
		SELECT id FROM container_events WHERE container_id = $1 ORDER BY id LIMIT 1`,
		secondContainerID).Scan(&secondContainerEventID); err != nil {
		t.Fatalf("load second container event: %v", err)
	}

	correctionFields := func(client *http.Client, csrf, token, version string, targetID int64, mutate func(url.Values)) url.Values {
		t.Helper()
		_ = client
		values := url.Values{
			"csrf_token":        {csrf},
			"operation_version": {version},
			"form_token":        {token},
			"target_event_id":   {strconv.FormatInt(targetID, 10)},
			"location_mode":     {"at_facility"},
			"facility_id":       {strconv.FormatInt(southID, 10)},
			"last_facility_id":  {strconv.FormatInt(southID, 10)},
			"load_status":       {"empty"},
			"trip_status":       {"none"},
			"trip_number":       {""},
			"reason":            {"Исправление"},
			"fact_date":         {""},
		}
		if mutate != nil {
			mutate(values)
		}
		return values
	}

	accountantCorrectionFields := func(csrf, token, version string, targetID int64, techCondition, reason string) url.Values {
		t.Helper()
		return url.Values{
			"csrf_token":        {csrf},
			"operation_version": {version},
			"form_token":        {token},
			"target_event_id":   {strconv.FormatInt(targetID, 10)},
			"tech_condition":    {techCondition},
			"reason":            {reason},
			"fact_date":         {""},
		}
	}

	t.Run("role and hidden field boundaries deny without projection change", func(t *testing.T) {
		_, version, token := t9CardState(t, dispatcher, baseURL, "CKQU3054387")
		eventsBefore := countContainerEvents(t, pool, containerID)

		// Operational dispatcher cannot submit technical/financial fields.
		for _, field := range []string{"tech_condition", "cost_minor"} {
			fields := correctionFields(dispatcher, dispatcherCSRF, token, version, originalEventID, func(values url.Values) {
				values.Set(field, "999")
			})
			resp, body := postFormRead(t, dispatcher, baseURL+"/containers/CKQU3054387/correction", fields)
			if resp.StatusCode != http.StatusForbidden {
				t.Fatalf("dispatcher field %s status = %d, want 403; body=%s", field, resp.StatusCode, body)
			}
		}
		if got := countContainerEvents(t, pool, containerID); got != eventsBefore {
			t.Fatalf("events after dispatcher protected fields = %d, want %d", got, eventsBefore)
		}

		// Dispatcher cannot target a financial source event.
		fields := correctionFields(dispatcher, dispatcherCSRF, token, version, financialEventID, nil)
		resp, body := postFormRead(t, dispatcher, baseURL+"/containers/CKQU3054387/correction", fields)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("dispatcher financial target status = %d, want 403; body=%s", resp.StatusCode, body)
		}

		// Cross-container target event is denied by DB-resolved record scope.
		fields = correctionFields(dispatcher, dispatcherCSRF, token, version, secondContainerEventID, nil)
		resp, body = postFormRead(t, dispatcher, baseURL+"/containers/CKQU3054387/correction", fields)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("cross-container correction target status = %d, want 403; body=%s", resp.StatusCode, body)
		}

		// Nonexistent target event is a validation error.
		fields = correctionFields(dispatcher, dispatcherCSRF, token, version, 99999999, nil)
		resp, body = postFormRead(t, dispatcher, baseURL+"/containers/CKQU3054387/correction", fields)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("unknown correction target status = %d, want 400; body=%s", resp.StatusCode, body)
		}

		// Unauthorized role, missing CSRF and stale version.
		fields = correctionFields(leaseManager, leaseCSRF, token, version, originalEventID, nil)
		resp, body = postFormRead(t, leaseManager, baseURL+"/containers/CKQU3054387/correction", fields)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("lease manager correction status = %d, want 403; body=%s", resp.StatusCode, body)
		}

		fields = correctionFields(dispatcher, dispatcherCSRF, token, version, originalEventID, nil)
		fields.Del("csrf_token")
		resp, body = postFormRead(t, dispatcher, baseURL+"/containers/CKQU3054387/correction", fields)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("missing csrf correction status = %d, want 403; body=%s", resp.StatusCode, body)
		}

		fields = correctionFields(dispatcher, dispatcherCSRF, token, "0", originalEventID, nil)
		resp, body = postFormRead(t, dispatcher, baseURL+"/containers/CKQU3054387/correction", fields)
		if resp.StatusCode != http.StatusConflict {
			t.Fatalf("stale correction status = %d, want 409; body=%s", resp.StatusCode, body)
		}

		if got := countContainerEvents(t, pool, containerID); got != eventsBefore {
			t.Fatalf("denied corrections appended events: got %d, want %d", got, eventsBefore)
		}
	})

	var dispatcherCorrectionID int64
	t.Run("dispatcher operational correction preserves history and tech provenance", func(t *testing.T) {
		_, version, token := t9CardState(t, dispatcher, baseURL, "CKQU3054387")
		eventsBefore := countContainerEvents(t, pool, containerID)
		fields := correctionFields(dispatcher, dispatcherCSRF, token, version, originalEventID, func(values url.Values) {
			values.Set("reason", "Исправление места диспетчером")
		})
		resp, body := postFormRead(t, dispatcher, baseURL+"/containers/CKQU3054387/correction", fields)
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("dispatcher correction status = %d, want 303; body=%s", resp.StatusCode, body)
		}
		if got := countContainerEvents(t, pool, containerID); got != eventsBefore+1 {
			t.Fatalf("events after dispatcher correction = %d, want %d", got, eventsBefore+1)
		}
		if err := pool.QueryRow(ctx, `
			SELECT id FROM container_events
			WHERE container_id = $1 AND event_type = 'CORRECTION' ORDER BY id DESC LIMIT 1`,
			containerID).Scan(&dispatcherCorrectionID); err != nil {
			t.Fatal(err)
		}
		locationMode, facilityID, lastFacilityID, loadStatus, tripStatus, tripNumber, techCondition, locationEventID, loadEventID, tripEventID, techEventID, versionNow := t9Projection(t, pool, containerID)
		if locationMode != "at_facility" || facilityID == nil || *facilityID != env.southID ||
			lastFacilityID == nil || *lastFacilityID != env.southID ||
			loadStatus != "empty" || tripStatus != "none" || tripNumber != "" ||
			techCondition != "ok" {
			t.Fatalf("projection after dispatcher correction = loc %s facility %v last %v load %s trip %s/%q tech %s",
				locationMode, facilityID, lastFacilityID, loadStatus, tripStatus, tripNumber, techCondition)
		}
		if locationEventID == nil || *locationEventID != dispatcherCorrectionID ||
			loadEventID == nil || *loadEventID != dispatcherCorrectionID {
			t.Fatalf("changed axis refs not pointing to correction %d: location=%v load=%v", dispatcherCorrectionID, locationEventID, loadEventID)
		}
		if tripEventID == nil || *tripEventID != originalEventID ||
			techEventID == nil || *techEventID != financialEventID {
			t.Fatalf("unchanged axis provenance altered: trip=%v tech=%v, want events %d/%d", tripEventID, techEventID, originalEventID, financialEventID)
		}
		if versionNow != 3 {
			t.Fatalf("version after correction = %d, want 3", versionNow)
		}
		if got := loadEventSnapshot(t, pool, originalEventID); got != originalBefore {
			t.Fatalf("original event changed:\n got=%+v\nwant=%+v", got, originalBefore)
		}
		if got := loadEventSnapshot(t, pool, financialEventID); got != financialBefore {
			t.Fatalf("financial event changed:\n got=%+v\nwant=%+v", got, financialBefore)
		}
		mismatch, err := env.store.RebuildAndCompare(ctx, containerID)
		if err != nil || mismatch {
			t.Fatalf("rebuild after dispatcher correction = mismatch %v err %v, want false/nil", mismatch, err)
		}
		_, cardBody := getWithClient(t, dispatcher, baseURL+"/containers/CKQU3054387")
		for _, want := range []string{"CORRECTION", "Корректировка", "INVENTORY_CONFIRMED", "Начальная сверка"} {
			if !strings.Contains(cardBody, want) {
				t.Errorf("timeline after dispatcher correction missing %q", want)
			}
		}
	})

	t.Run("accountant cannot change operational axes and card hides operational controls", func(t *testing.T) {
		cardResp, cardBody := getWithClient(t, accountant, baseURL+"/containers/CKQU3054387")
		if cardResp.StatusCode != http.StatusOK {
			t.Fatalf("accountant card status = %d, want 200; body=%s", cardResp.StatusCode, cardBody)
		}
		for _, field := range []string{"location_mode", "facility_id", "last_facility_id", "load_status", "trip_status", "trip_number"} {
			if strings.Contains(cardBody, `name="`+field+`"`) {
				t.Errorf("accountant correction card exposes editable operational control %q", field)
			}
		}
		if !strings.Contains(cardBody, `name="tech_condition"`) {
			t.Errorf("accountant correction card must expose the permitted tech_condition control")
		}
		version := parseOperationVersion(t, cardBody)
		token := hiddenInputValue(t, cardBody, "form_token")
		eventsBefore := countContainerEvents(t, pool, containerID)
		locationBefore, facilityBefore, lastBefore, loadBefore, tripBefore, tripNumberBefore, techBefore, locationRefBefore, loadRefBefore, tripRefBefore, techRefBefore, versionBefore := t9Projection(t, pool, containerID)

		noCSRF := accountantCorrectionFields(accountantCSRF, token, version, financialEventID, "damaged", "Без CSRF")
		noCSRF.Del("csrf_token")
		resp, body := postFormRead(t, accountant, baseURL+"/containers/CKQU3054387/correction", noCSRF)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("accountant correction missing csrf status = %d, want 403; body=%s", resp.StatusCode, body)
		}
		stale := accountantCorrectionFields(accountantCSRF, token, "0", financialEventID, "damaged", "Устаревшая версия")
		resp, body = postFormRead(t, accountant, baseURL+"/containers/CKQU3054387/correction", stale)
		if resp.StatusCode != http.StatusConflict {
			t.Fatalf("accountant correction stale version status = %d, want 409; body=%s", resp.StatusCode, body)
		}
		crossTarget := accountantCorrectionFields(accountantCSRF, token, version, secondContainerEventID, "damaged", "Чужой контейнер")
		resp, body = postFormRead(t, accountant, baseURL+"/containers/CKQU3054387/correction", crossTarget)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("accountant correction cross-container target status = %d, want 403; body=%s", resp.StatusCode, body)
		}
		if got := countContainerEvents(t, pool, containerID); got != eventsBefore {
			t.Fatalf("events after denied accountant corrections = %d, want %d", got, eventsBefore)
		}

		fields := correctionFields(accountant, accountantCSRF, token, version, financialEventID, func(values url.Values) {
			values.Set("location_mode", "at_facility")
			values.Set("facility_id", strconv.FormatInt(northID, 10))
			values.Set("last_facility_id", strconv.FormatInt(northID, 10))
			values.Set("load_status", "full")
			values.Set("trip_status", "active")
			values.Set("trip_number", "HACK-TRIP")
			values.Set("tech_condition", "damaged")
			values.Set("reason", "Попытка изменить операционные оси")
		})
		resp, body = postFormRead(t, accountant, baseURL+"/containers/CKQU3054387/correction", fields)
		if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("accountant operational tampering status = %d, want 403 or 400; body=%s", resp.StatusCode, body)
		}
		if got := countContainerEvents(t, pool, containerID); got != eventsBefore {
			t.Fatalf("events after accountant operational tampering = %d, want %d", got, eventsBefore)
		}
		locationAfter, facilityAfter, lastAfter, loadAfter, tripAfter, tripNumberAfter, techAfter, locationRefAfter, loadRefAfter, tripRefAfter, techRefAfter, versionAfter := t9Projection(t, pool, containerID)
		if locationAfter != locationBefore || !equalInt64PtrForTest(facilityAfter, facilityBefore) ||
			!equalInt64PtrForTest(lastAfter, lastBefore) || loadAfter != loadBefore ||
			tripAfter != tripBefore || tripNumberAfter != tripNumberBefore || techAfter != techBefore ||
			!equalInt64PtrForTest(locationRefAfter, locationRefBefore) ||
			!equalInt64PtrForTest(loadRefAfter, loadRefBefore) ||
			!equalInt64PtrForTest(tripRefAfter, tripRefBefore) ||
			!equalInt64PtrForTest(techRefAfter, techRefBefore) || versionAfter != versionBefore {
			t.Fatalf("accountant operational tampering changed projection: loc %s->%s facility %v->%v last %v->%v load %s->%s trip %s/%q->%s/%q tech %s->%s refs %v/%v/%v/%v->%v/%v/%v/%v version %d->%d",
				locationBefore, locationAfter, facilityBefore, facilityAfter, lastBefore, lastAfter,
				loadBefore, loadAfter, tripBefore, tripNumberBefore, tripAfter, tripNumberAfter,
				techBefore, techAfter, locationRefBefore, loadRefBefore, tripRefBefore, techRefBefore,
				locationRefAfter, loadRefAfter, tripRefAfter, techRefAfter, versionBefore, versionAfter)
		}
	})

	t.Run("accountant financial correction updates tech provenance and rebuild matches", func(t *testing.T) {
		cardResp, cardBody := getWithClient(t, accountant, baseURL+"/containers/CKQU3054387")
		if cardResp.StatusCode != http.StatusOK {
			t.Fatalf("accountant card status = %d, want 200; body=%s", cardResp.StatusCode, cardBody)
		}
		version := parseOperationVersion(t, cardBody)
		token := hiddenInputValue(t, cardBody, "form_token")
		eventsBefore := countContainerEvents(t, pool, containerID)
		fields := accountantCorrectionFields(accountantCSRF, token, version, financialEventID, "damaged", "Техническая корректировка бухгалтера")
		resp, body := postFormRead(t, accountant, baseURL+"/containers/CKQU3054387/correction", fields)
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("accountant correction status = %d, want 303; body=%s", resp.StatusCode, body)
		}
		if got := countContainerEvents(t, pool, containerID); got != eventsBefore+1 {
			t.Fatalf("events after accountant correction = %d, want %d", got, eventsBefore+1)
		}
		var accountantCorrectionID int64
		if err := pool.QueryRow(ctx, `
			SELECT id FROM container_events
			WHERE container_id = $1 AND event_type = 'CORRECTION' ORDER BY id DESC LIMIT 1`,
			containerID).Scan(&accountantCorrectionID); err != nil {
			t.Fatal(err)
		}
		_, _, _, _, _, _, techCondition, locationEventID, loadEventID, tripEventID, techEventID, _ := t9Projection(t, pool, containerID)
		if techCondition != "damaged" {
			t.Fatalf("tech condition after accountant correction = %q, want damaged", techCondition)
		}
		if techEventID == nil || *techEventID != accountantCorrectionID {
			t.Fatalf("tech event ref = %v, want %d", techEventID, accountantCorrectionID)
		}
		if locationEventID == nil || *locationEventID != dispatcherCorrectionID ||
			loadEventID == nil || *loadEventID != dispatcherCorrectionID {
			t.Fatalf("unchanged location/load provenance changed: location=%v load=%v", locationEventID, loadEventID)
		}
		if tripEventID == nil || *tripEventID != originalEventID {
			t.Fatalf("unchanged trip provenance changed: %v", tripEventID)
		}
		if got := loadEventSnapshot(t, pool, financialEventID); got != financialBefore {
			t.Fatalf("financial event changed after accountant correction")
		}
		if got := loadEventSnapshot(t, pool, originalEventID); got != originalBefore {
			t.Fatalf("original event changed after accountant correction")
		}
		mismatch, err := env.store.RebuildAndCompare(ctx, containerID)
		if err != nil || mismatch {
			t.Fatalf("rebuild after accountant correction = mismatch %v err %v, want false/nil", mismatch, err)
		}
		_, afterBody := getWithClient(t, accountant, baseURL+"/containers/CKQU3054387")
		for _, want := range []string{"Повреждён", "Техническая корректировка бухгалтера", "CORRECTION"} {
			if !strings.Contains(afterBody, want) {
				t.Errorf("card after accountant correction missing %q", want)
			}
		}
	})
}

func TestProductionImportPagesUseExternalStylesheetAndStrictCSP(t *testing.T) {
	pool := startWebTestDB(t)
	baseURL := startContainerTestServer(t, pool)
	dispatcher := newBrowser()
	loginClient(t, dispatcher, baseURL, "dispatcher", testDemoPassword)

	styleTag := regexp.MustCompile(`(?i)<style`)
	styleAttr := regexp.MustCompile(`(?i)\sstyle\s*=`)
	dispatcherCSRF := sessionCSRFForUser(t, pool, "dispatcher")
	importPages := []struct {
		path       string
		title      string
		formAction string
	}{
		{"/imports/registry", "Импорт реестра контейнеров", "/imports/registry/preview"},
		{"/imports/events", "Импорт событий контейнеров", "/imports/events/preview"},
	}
	for _, page := range importPages {
		path := page.path
		resp, body := getWithClient(t, dispatcher, baseURL+path)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200; body=%s", path, resp.StatusCode, body)
		}
		csp := resp.Header.Get("Content-Security-Policy")
		if !strings.Contains(csp, "default-src 'self'") || strings.Contains(csp, "unsafe-inline") {
			t.Fatalf("GET %s CSP = %q, want strict self-only CSP without unsafe-inline", path, csp)
		}
		if !strings.Contains(body, `<link rel="stylesheet" href="/static/styles.css">`) {
			t.Errorf("GET %s page missing external stylesheet link", path)
		}
		if styleTag.MatchString(body) {
			t.Errorf("GET %s page contains inline <style> block", path)
		}
		if styleAttr.MatchString(body) {
			t.Errorf("GET %s page contains inline style attribute", path)
		}
		if !strings.Contains(body, "/static/htmx.min.js") {
			t.Errorf("GET %s page missing htmx script reference", path)
		}
		if !strings.Contains(body, `href="/containers"`) || !strings.Contains(body, "← К парку контейнеров") {
			t.Errorf("GET %s page missing back link to /containers", path)
		}
		if !strings.Contains(body, `<title>`+page.title+`</title>`) {
			t.Errorf("GET %s page missing title %q", path, page.title)
		}
		assertImportShell(t, body, "Диспетчер")
		inner := importMainContent(t, body)
		assertImportSubnav(t, inner, path)
		for _, want := range []string{
			`<div class="import-page">`,
			`<form method="post" action="` + page.formAction + `"`,
			`hx-target="main"`,
			`hx-select="main"`,
			`name="csrf_token" value="` + dispatcherCSRF + `"`,
		} {
			if !strings.Contains(inner, want) {
				t.Errorf("GET %s layout main missing %q", path, want)
			}
		}
		for _, banned := range []string{
			`<script src="/static/survey.js"`,
			`<script src="/static/scan.js"`,
		} {
			if strings.Contains(body, banned) {
				t.Errorf("GET %s page must not include %s", path, banned)
			}
		}
	}

	anonymous := newBrowser()
	resp, css := getWithClient(t, anonymous, baseURL+"/static/styles.css")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /static/styles.css status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "text/css") {
		t.Errorf("GET /static/styles.css Content-Type = %q, want text/css", ct)
	}
	for _, want := range []string{".review", ".scroll", `[data-status="conflict"]`, ".error", ".ok"} {
		if !strings.Contains(css, want) {
			t.Errorf("GET /static/styles.css missing import style %q", want)
		}
	}
	resp, htmx := getWithClient(t, anonymous, baseURL+"/static/htmx.min.js")
	if resp.StatusCode != http.StatusOK || strings.TrimSpace(htmx) == "" {
		t.Fatalf("GET /static/htmx.min.js status = %d, empty=%v", resp.StatusCode, strings.TrimSpace(htmx) == "")
	}
}

func TestAllMainPagesHaveStrictCSPAndNoInlineStyles(t *testing.T) {
	env := setupSurveyEnv(t)

	anonymous := newBrowser()
	dispatcher := newBrowser()
	loginClient(t, dispatcher, env.baseURL, "dispatcher", testDemoPassword)
	accountant := newBrowser()
	loginClient(t, accountant, env.baseURL, "accountant", testDemoPassword)
	terminal := newBrowser()
	loginClient(t, terminal, env.baseURL, "terminal", testDemoPassword)

	styleTag := regexp.MustCompile(`(?i)<style`)
	styleAttr := regexp.MustCompile(`(?i)\sstyle\s*=`)
	const htmxConfigMeta = `<meta name="htmx-config" content='{"includeIndicatorStyles":false}'>`

	cases := []struct {
		name   string
		path   string
		client *http.Client
		want   []string
	}{
		{name: "login", path: "/login", client: anonymous, want: []string{`action="/login"`}},
		{name: "containers", path: "/containers", client: dispatcher, want: []string{"Парк контейнеров"}},
		{name: "container card", path: "/containers/CSQU3054383", client: dispatcher, want: []string{"CSQU3054383"}},
		{name: "summary", path: "/summary", client: dispatcher, want: []string{"Сводка"}},
		{name: "accruals", path: "/accruals", client: accountant, want: []string{`action="/accruals/`, "Передать в 1С"}},
		{name: "survey", path: "/containers/CSQU3054383/survey", client: terminal, want: []string{`action="/containers/CSQU3054383/survey"`, `name="verdict"`, `name="photo"`}},
		{name: "import registry", path: "/imports/registry", client: dispatcher, want: []string{`action="/imports/registry/preview"`}},
		{name: "import events", path: "/imports/events", client: dispatcher, want: []string{`action="/imports/events/preview"`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := getWithClient(t, tc.client, env.baseURL+tc.path)
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("GET %s status = %d, want 200; body=%s", tc.path, resp.StatusCode, body)
			}
			csp := resp.Header.Get("Content-Security-Policy")
			if !strings.Contains(csp, "default-src 'self'") || strings.Contains(csp, "unsafe-inline") {
				t.Fatalf("GET %s CSP = %q, want strict self-only CSP without unsafe-inline", tc.path, csp)
			}
			if styleTag.MatchString(body) {
				t.Errorf("GET %s page contains inline <style> block", tc.path)
			}
			if styleAttr.MatchString(body) {
				t.Errorf("GET %s page contains inline style attribute", tc.path)
			}
			if !strings.Contains(body, htmxConfigMeta) {
				t.Errorf("GET %s page missing htmx config meta %s", tc.path, htmxConfigMeta)
			}
			for _, want := range tc.want {
				if !strings.Contains(body, want) {
					t.Errorf("GET %s page missing %q", tc.path, want)
				}
			}
		})
	}

	resp, css := getWithClient(t, anonymous, env.baseURL+"/static/styles.css")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /static/styles.css status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(css, ".inline-form") {
		t.Errorf("styles.css missing .inline-form class used by accrual exchange forms")
	}

	// Both send and refresh forms in accruals.html must keep their action and
	// hidden fields while moving their display rule to the stylesheet.
	var buf bytes.Buffer
	if err := accrualsTemplate.ExecuteTemplate(&buf, "layout", accrualsPageData{
		Title:           "Начисления — Kudabox",
		RoleLabel:       "Бухгалтер",
		IntegrationMode: "mock",
		CanExchange:     true,
		CSRFToken:       "csrf-tok",
		FormToken:       "form-tok",
		Accruals: []accrualRowView{
			{
				ID:               1,
				Number:           "A-0001",
				Kind:             "ORIGINAL",
				KindLabel:        "Исходное",
				ContainerNumber:  "CSQU3054383",
				Lessee:           "ООО Альфа",
				PeriodText:       "2026-12-03 — 2026-12-10",
				TotalText:        "7 320,00 ₽",
				TotalMinor:       732000,
				CanSendExchange:  true,
				OperationVersion: 0,
			},
			{
				ID:                   2,
				Number:               "A-0002",
				Kind:                 "ORIGINAL",
				KindLabel:            "Исходное",
				ContainerNumber:      "MSCU1234567",
				Lessee:               "ООО Нулевая",
				PeriodText:           "2026-12-03 (0 дн.)",
				TotalText:            "0,00 ₽",
				TotalMinor:           0,
				CanSendExchange:      false,
				HasExchange:          true,
				ExchangeMode:         "mock",
				CorrelationID:        "corr-zero",
				TransportStatusLabel: "Требует сверки",
				DocumentStatusLabel:  "Не найден",
				OperationVersion:     3,
			},
		},
	}); err != nil {
		t.Fatalf("render accruals template: %v", err)
	}
	accrualsBody := buf.String()
	if styleTag.MatchString(accrualsBody) {
		t.Errorf("accruals template contains inline <style> block")
	}
	if styleAttr.MatchString(accrualsBody) {
		t.Errorf("accruals template contains inline style attribute")
	}
	formCases := []struct {
		action string
		want   []string
	}{
		{
			action: "/accruals/1/exchange/send",
			want: []string{
				`name="csrf_token" value="csrf-tok"`,
				`name="operation_version" value="0"`,
				`name="form_token" value="form-tok"`,
				`Передать в 1С`,
			},
		},
		{
			action: "/accruals/2/exchange/refresh",
			want: []string{
				`name="csrf_token" value="csrf-tok"`,
				`name="operation_version" value="3"`,
				`name="form_token" value="form-tok"`,
				`Обновить статус`,
			},
		},
	}
	for _, fc := range formCases {
		formRe := regexp.MustCompile(`(?s)<form[^>]*action="` + regexp.QuoteMeta(fc.action) + `"[^>]*>(.*?)</form>`)
		match := formRe.FindStringSubmatch(accrualsBody)
		if len(match) != 2 {
			t.Fatalf("accruals template missing form action %q", fc.action)
		}
		openingTag := strings.SplitN(match[0], ">", 2)[0]
		if !strings.Contains(openingTag, `class="inline-form"`) {
			t.Errorf("accruals form %q opening tag missing class inline-form: %s", fc.action, openingTag)
		}
		for _, want := range fc.want {
			if !strings.Contains(match[0], want) {
				t.Errorf("accruals form %q missing %q", fc.action, want)
			}
		}
	}
}

func t9RegistryWorkbook(t *testing.T, rows [][2]string) []byte {
	t.Helper()
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()
	const sheet = "БПК Репозиция"
	if err := f.SetSheetName("Sheet1", sheet); err != nil {
		t.Fatalf("rename sheet: %v", err)
	}
	for cell, value := range map[string]string{
		"A1": "№",
		"B1": "Тип",
		"C1": "Номер контейнера",
	} {
		if err := f.SetCellValue(sheet, cell, value); err != nil {
			t.Fatalf("set %s: %v", cell, err)
		}
	}
	for i, row := range rows {
		if err := f.SetCellValue(sheet, fmt.Sprintf("B%d", i+2), row[0]); err != nil {
			t.Fatalf("set type row %d: %v", i+2, err)
		}
		if err := f.SetCellValue(sheet, fmt.Sprintf("C%d", i+2), row[1]); err != nil {
			t.Fatalf("set number row %d: %v", i+2, err)
		}
	}
	buf, err := f.WriteToBuffer()
	if err != nil {
		t.Fatalf("write registry workbook: %v", err)
	}
	return buf.Bytes()
}

func TestProductionRegistryImportRoutesWithSessionRBACAndCSRF(t *testing.T) {
	ctx := context.Background()
	pool := startWebTestDB(t)
	baseURL := startContainerTestServer(t, pool)

	dispatcher := newBrowser()
	loginClient(t, dispatcher, baseURL, "dispatcher", testDemoPassword)
	accountant := newBrowser()
	loginClient(t, accountant, baseURL, "accountant", testDemoPassword)
	anonymous := newBrowser()

	resp, body := getWithClient(t, anonymous, baseURL+"/imports/registry")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous GET /imports/registry status = %d, want 401", resp.StatusCode)
	}
	if strings.Contains(body, "<form") {
		t.Errorf("anonymous GET /imports/registry body must not render a form: %s", body)
	}
	resp, forbiddenBody := getWithClient(t, accountant, baseURL+"/imports/registry")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("accountant GET /imports/registry status = %d, want 403", resp.StatusCode)
	}
	for _, banned := range []string{"<form", `action="/logout"`, `id="shell_q"`, `class="app-shell"`, `survey.js`, `scan.js`} {
		if strings.Contains(forbiddenBody, banned) {
			t.Errorf("accountant GET /imports/registry forbidden body must not contain %q", banned)
		}
	}
	resp, page := getWithClient(t, dispatcher, baseURL+"/imports/registry")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dispatcher GET /imports/registry status = %d, want 200; body=%s", resp.StatusCode, page)
	}
	for _, want := range []string{`action="/imports/registry/preview"`, CSRFHeaderName, `name="csrf_token"`, "/static/htmx.min.js"} {
		if !strings.Contains(page, want) {
			t.Errorf("registry upload page missing %q", want)
		}
	}
	csrf := hiddenInputValue(t, page, "csrf_token")
	if csrf != sessionCSRFForUser(t, pool, "dispatcher") {
		t.Fatalf("registry page csrf = %q, want session csrf", csrf)
	}

	data := t9RegistryWorkbook(t, [][2]string{{"22G1", "CKQU3054387"}, {"42G1", "CSQU3050080"}})

	// Multipart without X-CSRF-Token is fail-closed even when body has csrf_token field.
	resp, body = postFileMultipart(t, dispatcher, baseURL+"/imports/registry/preview", "file", "registry.xlsx", data,
		map[string]string{"csrf_token": csrf}, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("multipart without csrf header status = %d, want 403; body=%s", resp.StatusCode, body)
	}

	resp, previewBody := postFileMultipart(t, dispatcher, baseURL+"/imports/registry/preview", "file", "registry.xlsx", data,
		nil, map[string]string{CSRFHeaderName: csrf})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("registry preview status = %d, want 200; body=%s", resp.StatusCode, previewBody)
	}
	for _, want := range []string{
		"CKQU3054387",
		"CSQU3050080",
		`action="/imports/registry/confirm"`,
		`name="csrf_token"`,
		"data-import-summary",
		`<div class="scroll">`,
		`href="/containers"`,
		"Готова: 2",
	} {
		if !strings.Contains(previewBody, want) {
			t.Errorf("registry preview missing %q", want)
		}
	}
	previewCSRF := hiddenInputValue(t, previewBody, "csrf_token")
	if previewCSRF != csrf {
		t.Fatalf("registry preview hidden csrf = %q, want %q", previewCSRF, csrf)
	}
	assertImportShell(t, previewBody, "Диспетчер")
	previewMain := importMainContent(t, previewBody)
	assertImportSubnav(t, previewMain, "/imports/registry")
	for _, want := range []string{`action="/imports/registry/confirm"`, "data-import-summary", `<div class="scroll">`} {
		if !strings.Contains(previewMain, want) {
			t.Errorf("registry preview layout main missing %q", want)
		}
	}

	var batchID int64
	if err := pool.QueryRow(ctx, `
		SELECT id FROM import_batches WHERE kind = 'registry' ORDER BY id DESC LIMIT 1`).Scan(&batchID); err != nil {
		t.Fatal(err)
	}
	rowRows, err := pool.Query(ctx, `SELECT id FROM import_rows WHERE batch_id = $1 ORDER BY row_no, id`, batchID)
	if err != nil {
		t.Fatal(err)
	}
	defer rowRows.Close()
	var rowIDs []int64
	for rowRows.Next() {
		var id int64
		if err := rowRows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		rowIDs = append(rowIDs, id)
	}
	if err := rowRows.Err(); err != nil {
		t.Fatal(err)
	}
	rowRows.Close()
	if len(rowIDs) != 2 {
		t.Fatalf("staged registry rows = %d, want 2", len(rowIDs))
	}

	confirmForm := func(csrfValue string) url.Values {
		values := url.Values{
			"batch_id": {strconv.FormatInt(batchID, 10)},
		}
		if csrfValue != "" {
			values.Set("csrf_token", csrfValue)
		}
		for _, id := range rowIDs {
			values.Add("row_id", strconv.FormatInt(id, 10))
		}
		return values
	}

	resp, body = postFormRead(t, dispatcher, baseURL+"/imports/registry/confirm", confirmForm(""))
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("registry confirm missing csrf status = %d, want 403; body=%s", resp.StatusCode, body)
	}
	accountantCSRF := sessionCSRFForUser(t, pool, "accountant")
	resp, body = postFormRead(t, accountant, baseURL+"/imports/registry/confirm", confirmForm(accountantCSRF))
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("accountant registry confirm status = %d, want 403; body=%s", resp.StatusCode, body)
	}
	var containerCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM containers`).Scan(&containerCount); err != nil {
		t.Fatal(err)
	}
	if containerCount != 0 {
		t.Fatalf("containers after denied confirms = %d, want 0", containerCount)
	}

	resp, body = postFormRead(t, dispatcher, baseURL+"/imports/registry/confirm", confirmForm(previewCSRF))
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `data-status="created"`) ||
		!strings.Contains(body, `href="/containers"`) || !strings.Contains(body, `<div class="scroll">`) {
		t.Fatalf("registry confirm status = %d, want 200 created with back link and scroll wrapper; body=%s", resp.StatusCode, body)
	}
	assertImportShell(t, body, "Диспетчер")
	confirmMain := importMainContent(t, body)
	assertImportSubnav(t, confirmMain, "/imports/registry")
	for _, want := range []string{`data-status="created"`, `<div class="scroll">`, `href="/imports/registry"`} {
		if !strings.Contains(confirmMain, want) {
			t.Errorf("registry confirm layout main missing %q", want)
		}
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM containers`).Scan(&containerCount); err != nil {
		t.Fatal(err)
	}
	if containerCount != 2 {
		t.Fatalf("containers after registry confirm = %d, want 2", containerCount)
	}
	for number, sizeType := range map[string]string{"CKQU3054387": "22G1", "CSQU3050080": "42G1"} {
		var gotType string
		if err := pool.QueryRow(ctx, `SELECT size_type_code FROM containers WHERE container_number = $1`, number).Scan(&gotType); err != nil {
			t.Fatalf("lookup imported container %s: %v", number, err)
		}
		if gotType != sizeType {
			t.Fatalf("container %s type = %q, want %q", number, gotType, sizeType)
		}
	}
	resp, body = postFormRead(t, dispatcher, baseURL+"/imports/registry/confirm", confirmForm(previewCSRF))
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `data-status="created"`) {
		t.Fatalf("repeat registry confirm status = %d, want 200; body=%s", resp.StatusCode, body)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM containers`).Scan(&containerCount); err != nil {
		t.Fatal(err)
	}
	if containerCount != 2 {
		t.Fatalf("containers after repeat registry confirm = %d, want 2", containerCount)
	}
}

func TestProductionEventsImportReviewRoutesAndAvailabilityIntegration(t *testing.T) {
	ctx := context.Background()
	pool := startWebTestDB(t)
	dispatcherID := lookupUserID(t, pool, "dispatcher")
	northID := lookupFacilityID(t, pool, "terminal-severny")
	southID := lookupFacilityID(t, pool, "terminal-yuzhny")
	env := &containerFixtureEnv{
		pool:         pool,
		store:        containers.NewStore(pool),
		gateway:      containers.NewGateway(pool, containers.NewStore(pool)),
		dispatcherID: dispatcherID,
		northID:      northID,
		southID:      southID,
	}
	containerAID := createFixtureContainer(t, pool, "CKQU3054387", "22G1")
	containerBID := createFixtureContainer(t, pool, "CSQU3050080", "22G1")
	inventory := domain.Event{
		Type:     domain.EventInventoryConfirmed,
		Planned:  domain.Actual,
		FactDate: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC),
		Reason:   "Начальная сверка",
		Payload: mustJSON(t, domain.InventoryConfirmedPayload{
			LocationMode:   "at_facility",
			FacilityID:     &northID,
			LastFacilityID: &northID,
			LoadStatus:     "full",
			TripStatus:     "none",
			TechCondition:  "ok",
		}),
	}
	appendFixtureEvent(t, env, containerAID, dispatcherID, "inventory", "seed-inv-a", "seed-inv-a", inventory)
	appendFixtureEvent(t, env, containerBID, dispatcherID, "inventory", "seed-inv-b", "seed-inv-b", inventory)

	baseURL := startContainerTestServer(t, pool)
	dispatcher := newBrowser()
	loginClient(t, dispatcher, baseURL, "dispatcher", testDemoPassword)
	accountant := newBrowser()
	loginClient(t, accountant, baseURL, "accountant", testDemoPassword)
	anonymous := newBrowser()

	resp, anonymousBody := getWithClient(t, anonymous, baseURL+"/imports/events")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous GET /imports/events status = %d, want 401", resp.StatusCode)
	}
	if strings.Contains(anonymousBody, "<form") {
		t.Errorf("anonymous GET /imports/events body must not render a form: %s", anonymousBody)
	}
	resp, forbiddenBody := getWithClient(t, accountant, baseURL+"/imports/events")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("accountant GET /imports/events status = %d, want 403", resp.StatusCode)
	}
	for _, banned := range []string{"<form", `action="/logout"`, `id="shell_q"`, `class="app-shell"`, `survey.js`, `scan.js`} {
		if strings.Contains(forbiddenBody, banned) {
			t.Errorf("accountant GET /imports/events forbidden body must not contain %q", banned)
		}
	}
	resp, eventsPage := getWithClient(t, dispatcher, baseURL+"/imports/events")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("dispatcher GET /imports/events status = %d, want 200; body=%s", resp.StatusCode, eventsPage)
	}
	assertImportShell(t, eventsPage, "Диспетчер")
	eventsMain := importMainContent(t, eventsPage)
	assertImportSubnav(t, eventsMain, "/imports/events")
	for _, want := range []string{`action="/imports/events/preview"`, `hx-target="main"`, `hx-select="main"`, CSRFHeaderName, `name="csrf_token"`, "/static/htmx.min.js"} {
		if !strings.Contains(eventsMain, want) && want != "/static/htmx.min.js" {
			t.Errorf("events upload layout main missing %q", want)
		}
		if !strings.Contains(eventsPage, want) {
			t.Errorf("events upload page missing %q", want)
		}
	}
	csrf := hiddenInputValue(t, eventsPage, "csrf_token")
	if csrf != sessionCSRFForUser(t, pool, "dispatcher") {
		t.Fatalf("events page csrf = %q, want session csrf", csrf)
	}
	accountantCSRF := sessionCSRFForUser(t, pool, "accountant")

	previewEvents := func(client *http.Client, headerCSRF string, rows ...[]string) (int, string, int64, []int64) {
		t.Helper()
		data := eventsHandlerWorkbook(t, rows...)
		resp, body := postFileMultipart(t, client, baseURL+"/imports/events/preview", "file", "events.xlsx", data,
			nil, map[string]string{CSRFHeaderName: headerCSRF})
		if resp.StatusCode != http.StatusOK {
			return resp.StatusCode, body, 0, nil
		}
		var batchID int64
		if err := pool.QueryRow(ctx, `
			SELECT id FROM import_batches WHERE kind = 'events' ORDER BY id DESC LIMIT 1`).Scan(&batchID); err != nil {
			t.Fatal(err)
		}
		rowsOut, err := pool.Query(ctx, `SELECT id FROM import_rows WHERE batch_id = $1 ORDER BY row_no, id`, batchID)
		if err != nil {
			t.Fatal(err)
		}
		var ids []int64
		for rowsOut.Next() {
			var id int64
			if err := rowsOut.Scan(&id); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
		}
		if err := rowsOut.Err(); err != nil {
			t.Fatal(err)
		}
		rowsOut.Close()
		return resp.StatusCode, body, batchID, ids
	}
	confirmEvents := func(client *http.Client, csrfValue string, batchID int64, rowIDs []int64) (*http.Response, string) {
		t.Helper()
		form := url.Values{
			"batch_id": {strconv.FormatInt(batchID, 10)},
		}
		if csrfValue != "" {
			form.Set("csrf_token", csrfValue)
		}
		for _, id := range rowIDs {
			form.Add("row_ids", strconv.FormatInt(id, 10))
		}
		return postFormRead(t, client, baseURL+"/imports/events/confirm", form)
	}
	availabilityReason := func(containerID int64) string {
		t.Helper()
		var reason string
		if err := pool.QueryRow(ctx, `
			SELECT availability_reason FROM container_availability WHERE container_id = $1`,
			containerID).Scan(&reason); err != nil {
			t.Fatalf("load container_availability for %d: %v", containerID, err)
		}
		return reason
	}
	cardReason := func(number string) string {
		t.Helper()
		resp, body := getWithClient(t, dispatcher, baseURL+"/containers/"+number)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET card %s status = %d, want 200", number, resp.StatusCode)
		}
		match := regexp.MustCompile(`data-availability-reason="([^"]*)"`).FindStringSubmatch(body)
		if len(match) != 2 {
			t.Fatalf("card %s availability reason marker missing: %s", number, body)
		}
		return match[1]
	}
	reviewIDForImportRow := func(rowID int64) int64 {
		t.Helper()
		var reviewID int64
		if err := pool.QueryRow(ctx, `SELECT event_review_id FROM import_rows WHERE id = $1`, rowID).Scan(&reviewID); err != nil {
			t.Fatalf("load review id for import row %d: %v", rowID, err)
		}
		return reviewID
	}

	// Multipart preview requires X-CSRF-Token header even when session is valid.
	resp, body := postFileMultipart(t, dispatcher, baseURL+"/imports/events/preview", "file", "events.xlsx",
		eventsHandlerWorkbook(t, []string{"CKQU3054387", "GATE_IN", "actual", "2026-12-02", "", "Терминал Северный", "full", "", "", "t9-no-csrf"}),
		map[string]string{"csrf_token": csrf}, nil)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("events multipart without header status = %d, want 403; body=%s", resp.StatusCode, body)
	}

	// A: first imported GATE_IN created.
	status, previewBody, batchA1, rowA1 := previewEvents(dispatcher, csrf,
		[]string{"CKQU3054387", "GATE_IN", "actual", "2026-12-02", "", "Терминал Северный", "full", "", "", "t9-route-1"})
	if status != http.StatusOK {
		t.Fatalf("events preview A1 status = %d; body=%s", status, previewBody)
	}
	if !strings.Contains(previewBody, `action="/imports/events/confirm"`) || !strings.Contains(previewBody, `name="csrf_token"`) ||
		!strings.Contains(previewBody, "data-import-summary") || !strings.Contains(previewBody, `href="/containers"`) {
		t.Fatalf("events preview missing confirm form with csrf, summary, or back link: %s", previewBody)
	}
	if hiddenInputValue(t, previewBody, "csrf_token") != csrf {
		t.Fatalf("events preview hidden csrf mismatch")
	}
	assertImportShell(t, previewBody, "Диспетчер")
	previewMain := importMainContent(t, previewBody)
	assertImportSubnav(t, previewMain, "/imports/events")
	for _, want := range []string{`action="/imports/events/confirm"`, "data-import-summary", `<div class="scroll">`} {
		if !strings.Contains(previewMain, want) {
			t.Errorf("events preview layout main missing %q", want)
		}
	}
	resp, body = confirmEvents(dispatcher, "", batchA1, rowA1)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("events confirm missing csrf status = %d, want 403", resp.StatusCode)
	}
	resp, body = confirmEvents(dispatcher, hiddenInputValue(t, previewBody, "csrf_token"), batchA1, rowA1)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `data-status="created"`) ||
		!strings.Contains(body, `href="/containers"`) {
		t.Fatalf("events confirm A1 status = %d, want 200 created with back link; body=%s", resp.StatusCode, body)
	}
	assertImportShell(t, body, "Диспетчер")
	confirmMain := importMainContent(t, body)
	assertImportSubnav(t, confirmMain, "/imports/events")
	for _, want := range []string{`data-status="created"`, `<div class="scroll">`, `href="/imports/events"`} {
		if !strings.Contains(confirmMain, want) {
			t.Errorf("events confirm layout main missing %q", want)
		}
	}
	var createdEventAID int64
	if err := pool.QueryRow(ctx, `SELECT created_event_id FROM import_rows WHERE id = $1`, rowA1[0]).Scan(&createdEventAID); err != nil {
		t.Fatal(err)
	}

	// A: same external id with different payload becomes pending review.
	status, previewBody, batchA2, rowA2 := previewEvents(dispatcher, csrf,
		[]string{"CKQU3054387", "GATE_IN", "actual", "2026-12-03", "", "Терминал Южный", "empty", "", "", "t9-route-1"})
	if status != http.StatusOK {
		t.Fatalf("events preview A2 status = %d; body=%s", status, previewBody)
	}
	resp, confirmBodyA2 := confirmEvents(dispatcher, csrf, batchA2, rowA2)
	if resp.StatusCode != http.StatusOK || !strings.Contains(confirmBodyA2, `data-status="conflict"`) {
		t.Fatalf("events confirm A2 status = %d, want 200 conflict; body=%s", resp.StatusCode, confirmBodyA2)
	}
	reviewA := reviewIDForImportRow(rowA2[0])
	for _, want := range []string{
		`data-review-status="pending"`,
		`data-review-reject-only="true"`,
		`name="csrf_token"`,
	} {
		// Same-container identity conflict must not be reject-only.
		if want == `data-review-reject-only="true"` {
			if strings.Contains(confirmBodyA2, want) {
				t.Fatalf("same-container conflict unexpectedly marked reject-only: %s", confirmBodyA2)
			}
			continue
		}
		if !strings.Contains(confirmBodyA2, want) {
			t.Errorf("pending confirm missing %q: %s", want, confirmBodyA2)
		}
	}
	if !strings.Contains(confirmBodyA2, fmt.Sprintf(`action="/reviews/%d/accept"`, reviewA)) ||
		!strings.Contains(confirmBodyA2, fmt.Sprintf(`action="/reviews/%d/reject"`, reviewA)) {
		t.Fatalf("pending confirm missing review forms: %s", confirmBodyA2)
	}
	if got := availabilityReason(containerAID); got != "needs_review" {
		t.Fatalf("container_availability during pending A review = %q, want needs_review", got)
	}
	if got := cardReason("CKQU3054387"); got != "needs_review" {
		t.Fatalf("card effective reason during pending A review = %q, want needs_review", got)
	}
	resp, boardBody := getWithClient(t, dispatcher, baseURL+"/containers?availability=on_review")
	if resp.StatusCode != http.StatusOK || !hasContainerRow(boardBody, "CKQU3054387") ||
		!strings.Contains(boardBody, `data-reason="needs_review"`) {
		t.Fatalf("board on_review missing A during pending review: status=%d body=%s", resp.StatusCode, boardBody)
	}
	// Projection remained unchanged while review pending.
	locationMode, facilityID, _, loadStatus, _, _, _, _, _, _, _, _ := t9Projection(t, pool, containerAID)
	if locationMode != "at_facility" || facilityID == nil || *facilityID != northID || loadStatus != "full" {
		t.Fatalf("projection changed by pending review: loc=%s facility=%v load=%s", locationMode, facilityID, loadStatus)
	}

	// Pending accept: missing CSRF and wrong role denied.
	acceptPayload, err := json.Marshal(map[string]any{
		"target_event_id":  createdEventAID,
		"location_mode":    "at_facility",
		"facility_id":      southID,
		"last_facility_id": southID,
		"load_status":      "empty",
		"trip_status":      "none",
		"trip_number":      "",
	})
	if err != nil {
		t.Fatal(err)
	}
	acceptValues := url.Values{
		"reason":             {"Исправление из импорта"},
		"correction_payload": {string(acceptPayload)},
	}
	resp, _ = postFormRead(t, dispatcher, baseURL+fmt.Sprintf("/reviews/%d/accept", reviewA), acceptValues)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("review accept missing csrf status = %d, want 403", resp.StatusCode)
	}
	wrongAccept := url.Values{
		"csrf_token":         {accountantCSRF},
		"reason":             {"Чужая роль"},
		"correction_payload": {string(acceptPayload)},
	}
	resp, _ = postFormRead(t, accountant, baseURL+fmt.Sprintf("/reviews/%d/accept", reviewA), wrongAccept)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("review accept wrong role status = %d, want 403", resp.StatusCode)
	}
	var pendingStatus string
	if err := pool.QueryRow(ctx, `SELECT status FROM event_reviews WHERE id = $1`, reviewA).Scan(&pendingStatus); err != nil {
		t.Fatal(err)
	}
	if pendingStatus != "pending" {
		t.Fatalf("review A status after denied accepts = %q, want pending", pendingStatus)
	}

	// Dispatcher accept updates projection and releases effective availability.
	acceptValues.Set("csrf_token", csrf)
	resp, body = postFormRead(t, dispatcher, baseURL+fmt.Sprintf("/reviews/%d/accept", reviewA), acceptValues)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("review accept status = %d, want 200; body=%s", resp.StatusCode, body)
	}
	var reviewAStatus string
	var reviewAAcceptedEventID *int64
	if err := pool.QueryRow(ctx, `SELECT status, accepted_event_id FROM event_reviews WHERE id = $1`, reviewA).Scan(&reviewAStatus, &reviewAAcceptedEventID); err != nil {
		t.Fatal(err)
	}
	if reviewAStatus != "accepted" || reviewAAcceptedEventID == nil {
		t.Fatalf("review A after accept = status %q accepted %v", reviewAStatus, reviewAAcceptedEventID)
	}
	locationMode, facilityID, lastFacilityID, loadStatus, _, _, techCondition, _, _, _, _, _ := t9Projection(t, pool, containerAID)
	if locationMode != "at_facility" || facilityID == nil || *facilityID != southID ||
		lastFacilityID == nil || *lastFacilityID != southID || loadStatus != "empty" || techCondition != "ok" {
		t.Fatalf("projection after review accept = loc %s facility %v last %v load %s tech %s",
			locationMode, facilityID, lastFacilityID, loadStatus, techCondition)
	}
	if got := availabilityReason(containerAID); got != "" {
		t.Fatalf("container_availability after accept = %q, want empty", got)
	}
	if got := cardReason("CKQU3054387"); got != "" {
		t.Fatalf("card effective reason after accept = %q, want empty", got)
	}
	resp, idleBody := getWithClient(t, dispatcher, baseURL+"/containers?availability=idle")
	if resp.StatusCode != http.StatusOK || !hasContainerRow(idleBody, "CKQU3054387") {
		t.Fatalf("board idle missing A after accept: status=%d body=%s", resp.StatusCode, idleBody)
	}
	_, cardA := getWithClient(t, dispatcher, baseURL+"/containers/CKQU3054387")
	for _, want := range []string{"Терминал Южный", "Порожний", "CORRECTION"} {
		if !strings.Contains(cardA, want) {
			t.Errorf("card A after accept missing %q", want)
		}
	}
	// Resolved review shows final status without forms on re-confirm.
	resp, resolvedA := confirmEvents(dispatcher, csrf, batchA2, rowA2)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("re-confirm resolved A status = %d, want 200; body=%s", resp.StatusCode, resolvedA)
	}
	if strings.Contains(resolvedA, fmt.Sprintf("/reviews/%d/accept", reviewA)) ||
		strings.Contains(resolvedA, fmt.Sprintf("/reviews/%d/reject", reviewA)) {
		t.Fatalf("resolved accepted review still renders forms: %s", resolvedA)
	}
	if !strings.Contains(resolvedA, `data-review-status="accepted"`) || !strings.Contains(resolvedA, "Принято") {
		t.Fatalf("resolved accepted review missing final status: %s", resolvedA)
	}

	// B: reject flow.
	status, previewBody, batchB1, rowB1 := previewEvents(dispatcher, csrf,
		[]string{"CSQU3050080", "GATE_IN", "actual", "2026-12-02", "", "Терминал Северный", "full", "", "", "t9-reject-1"})
	if status != http.StatusOK {
		t.Fatalf("events preview B1 status = %d; body=%s", status, previewBody)
	}
	resp, body = confirmEvents(dispatcher, csrf, batchB1, rowB1)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `data-status="created"`) {
		t.Fatalf("events confirm B1 status = %d, want 200 created; body=%s", resp.StatusCode, body)
	}
	status, previewBody, batchB2, rowB2 := previewEvents(dispatcher, csrf,
		[]string{"CSQU3050080", "GATE_IN", "actual", "2026-12-03", "", "Терминал Южный", "empty", "", "", "t9-reject-1"})
	if status != http.StatusOK {
		t.Fatalf("events preview B2 status = %d; body=%s", status, previewBody)
	}
	resp, body = confirmEvents(dispatcher, csrf, batchB2, rowB2)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `data-status="conflict"`) {
		t.Fatalf("events confirm B2 status = %d, want 200 conflict; body=%s", resp.StatusCode, body)
	}
	reviewB := reviewIDForImportRow(rowB2[0])
	if got := availabilityReason(containerBID); got != "needs_review" {
		t.Fatalf("container_availability during pending B review = %q, want needs_review", got)
	}
	if got := cardReason("CSQU3050080"); got != "needs_review" {
		t.Fatalf("card effective reason during pending B review = %q, want needs_review", got)
	}
	resp, _ = postFormRead(t, dispatcher, baseURL+fmt.Sprintf("/reviews/%d/reject", reviewB), url.Values{
		"reason": {"Неверные данные"},
	})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("review reject missing csrf status = %d, want 403", resp.StatusCode)
	}
	resp, body = postFormRead(t, dispatcher, baseURL+fmt.Sprintf("/reviews/%d/reject", reviewB), url.Values{
		"csrf_token": {csrf},
		"reason":     {"Отклонено диспетчером"},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("review reject status = %d, want 200; body=%s", resp.StatusCode, body)
	}
	var reviewBStatus string
	var reviewBAccepted *int64
	if err := pool.QueryRow(ctx, `SELECT status, accepted_event_id FROM event_reviews WHERE id = $1`, reviewB).Scan(&reviewBStatus, &reviewBAccepted); err != nil {
		t.Fatal(err)
	}
	if reviewBStatus != "rejected" || reviewBAccepted != nil {
		t.Fatalf("review B after reject = status %q accepted %v", reviewBStatus, reviewBAccepted)
	}
	locationMode, facilityID, _, loadStatus, _, _, _, _, _, _, _, _ = t9Projection(t, pool, containerBID)
	if locationMode != "at_facility" || facilityID == nil || *facilityID != northID || loadStatus != "full" {
		t.Fatalf("projection changed by reject: loc=%s facility=%v load=%s", locationMode, facilityID, loadStatus)
	}
	if got := availabilityReason(containerBID); got != "" {
		t.Fatalf("container_availability after reject = %q, want empty", got)
	}
	if got := cardReason("CSQU3050080"); got != "" {
		t.Fatalf("card effective reason after reject = %q, want empty", got)
	}
	resp, resolvedB := confirmEvents(dispatcher, csrf, batchB2, rowB2)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("re-confirm resolved B status = %d, want 200; body=%s", resp.StatusCode, resolvedB)
	}
	if strings.Contains(resolvedB, fmt.Sprintf("/reviews/%d/accept", reviewB)) ||
		strings.Contains(resolvedB, fmt.Sprintf("/reviews/%d/reject", reviewB)) {
		t.Fatalf("resolved rejected review still renders forms: %s", resolvedB)
	}
	if !strings.Contains(resolvedB, `data-review-status="rejected"`) || !strings.Contains(resolvedB, "Отклонено") {
		t.Fatalf("resolved rejected review missing final status: %s", resolvedB)
	}

	// B: cross-container external_id conflict with A's t9-route-1 is reject-only.
	status, previewBody, batchB3, rowB3 := previewEvents(dispatcher, csrf,
		[]string{"CSQU3050080", "GATE_IN", "actual", "2026-12-04", "", "Терминал Южный", "empty", "", "", "t9-route-1"})
	if status != http.StatusOK {
		t.Fatalf("events preview B3 status = %d; body=%s", status, previewBody)
	}
	resp, confirmBodyB3 := confirmEvents(dispatcher, csrf, batchB3, rowB3)
	if resp.StatusCode != http.StatusOK || !strings.Contains(confirmBodyB3, `data-status="conflict"`) {
		t.Fatalf("events confirm B3 status = %d, want 200 conflict; body=%s", resp.StatusCode, confirmBodyB3)
	}
	reviewB3 := reviewIDForImportRow(rowB3[0])
	for _, want := range []string{
		`data-review-reject-only="true"`,
		"только отклонить",
		fmt.Sprintf(`action="/reviews/%d/reject"`, reviewB3),
	} {
		if !strings.Contains(confirmBodyB3, want) {
			t.Errorf("cross-container reject-only body missing %q", want)
		}
	}
	if strings.Contains(confirmBodyB3, fmt.Sprintf(`action="/reviews/%d/accept"`, reviewB3)) {
		t.Fatalf("cross-container reject-only body must hide accept form: %s", confirmBodyB3)
	}
	if got := availabilityReason(containerBID); got != "needs_review" {
		t.Fatalf("container_availability during cross pending = %q, want needs_review", got)
	}
	if got := cardReason("CSQU3050080"); got != "needs_review" {
		t.Fatalf("card effective reason during cross pending = %q, want needs_review", got)
	}
	crossAcceptPayload, err := json.Marshal(map[string]any{
		"target_event_id":  createdEventAID,
		"location_mode":    "at_facility",
		"facility_id":      southID,
		"last_facility_id": southID,
		"load_status":      "empty",
		"trip_status":      "none",
		"trip_number":      "",
	})
	if err != nil {
		t.Fatal(err)
	}
	resp, body = postFormRead(t, dispatcher, baseURL+fmt.Sprintf("/reviews/%d/accept", reviewB3), url.Values{
		"csrf_token":         {csrf},
		"reason":             {"Попытка принять cross"},
		"correction_payload": {string(crossAcceptPayload)},
	})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "только отклонить") {
		t.Fatalf("cross-container accept status = %d, want 400 reject-only; body=%s", resp.StatusCode, body)
	}
	var crossStatus string
	if err := pool.QueryRow(ctx, `SELECT status FROM event_reviews WHERE id = $1`, reviewB3).Scan(&crossStatus); err != nil {
		t.Fatal(err)
	}
	if crossStatus != "pending" {
		t.Fatalf("cross review after denied accept = %q, want pending", crossStatus)
	}
	resp, body = postFormRead(t, dispatcher, baseURL+fmt.Sprintf("/reviews/%d/reject", reviewB3), url.Values{
		"csrf_token": {csrf},
		"reason":     {"Отклонён cross-conflict"},
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("cross reject status = %d, want 200; body=%s", resp.StatusCode, body)
	}
	if err := pool.QueryRow(ctx, `SELECT status FROM event_reviews WHERE id = $1`, reviewB3).Scan(&crossStatus); err != nil {
		t.Fatal(err)
	}
	if crossStatus != "rejected" {
		t.Fatalf("cross review after reject = %q, want rejected", crossStatus)
	}
	if got := availabilityReason(containerBID); got != "" {
		t.Fatalf("container_availability after cross reject = %q, want empty", got)
	}
	if got := cardReason("CSQU3050080"); got != "" {
		t.Fatalf("card effective reason after cross reject = %q, want empty", got)
	}
	var bEvents int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM container_events WHERE container_id = $1`, containerBID).Scan(&bEvents); err != nil {
		t.Fatal(err)
	}
	if bEvents != 2 {
		t.Fatalf("container B events after cross reject = %d, want 2 (seed inventory + imported GATE_IN)", bEvents)
	}
}

func TestContainerCardErrorPanelsOpenAndKeepFormsInDOM(t *testing.T) {
	pool := startWebTestDB(t)
	_ = seedContainerFixtures(t, pool)
	baseURL := startContainerTestServer(t, pool)

	dispatcher := newBrowser()
	loginClient(t, dispatcher, baseURL, "dispatcher", testDemoPassword)
	dispatcherCSRF := sessionCSRFForUser(t, pool, "dispatcher")
	_, version, token := t9CardState(t, dispatcher, baseURL, "CSQU3054383")
	baseFields := func() url.Values {
		return url.Values{
			"csrf_token":        {dispatcherCSRF},
			"operation_version": {version},
			"form_token":        {token},
		}
	}

	cases := []struct {
		name        string
		path        string
		headingID   string
		formAction  string
		errorText   string
		extraFields url.Values
	}{
		{
			name:        "gate-in",
			path:        "/containers/CSQU3054383/gate-in",
			headingID:   "gate-in-heading",
			formAction:  `action="/containers/CSQU3054383/gate-in"`,
			errorText:   "Выберите площадку прибытия",
			extraFields: url.Values{"load_status": {"full"}},
		},
		{
			name:        "gate-out",
			path:        "/containers/CSQU3054383/gate-out",
			headingID:   "gate-out-heading",
			formAction:  `action="/containers/CSQU3054383/gate-out"`,
			errorText:   "Укажите дату факта в формате ГГГГ-ММ-ДД",
			extraFields: url.Values{"fact_date": {"not-a-date"}},
		},
		{
			name:        "trip-assigned",
			path:        "/containers/CSQU3054383/trip-assigned",
			headingID:   "trip-assigned-heading",
			formAction:  `action="/containers/CSQU3054383/trip-assigned"`,
			errorText:   "Укажите номер перевозки",
			extraFields: url.Values{"trip_number": {""}},
		},
		{
			name:        "trip-released",
			path:        "/containers/CSQU3054383/trip-released",
			headingID:   "trip-released-heading",
			formAction:  `action="/containers/CSQU3054383/trip-released"`,
			errorText:   "Укажите причину снятия перевозки",
			extraFields: url.Values{"trip_number": {"TRIP-2048"}, "reason": {"   "}},
		},
		{
			name:        "inventory",
			path:        "/containers/CSQU3054383/inventory",
			headingID:   "inventory-heading",
			formAction:  `action="/containers/CSQU3054383/inventory"`,
			errorText:   "Укажите дату факта в формате ГГГГ-ММ-ДД",
			extraFields: url.Values{"fact_date": {"not-a-date"}},
		},
		{
			name:        "correction",
			path:        "/containers/CSQU3054383/correction",
			headingID:   "correction-heading",
			formAction:  `action="/containers/CSQU3054383/correction"`,
			errorText:   "Выберите исходное событие",
			extraFields: url.Values{"target_event_id": {""}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name+" error opens panel and keeps form in DOM", func(t *testing.T) {
			fields := baseFields()
			for key, values := range tc.extraFields {
				fields[key] = values
			}
			resp, body := postFormRead(t, dispatcher, baseURL+tc.path, fields)
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("%s error status = %d, want 400; body=%s", tc.name, resp.StatusCode, body)
			}
			openAttrs, content := cardActionPanelByMarker(t, body, fmt.Sprintf(`id="%s"`, tc.headingID))
			if !strings.Contains(openAttrs, "open") {
				t.Errorf("%s error panel must be open, attrs=%q", tc.name, openAttrs)
			}
			if !strings.Contains(content, tc.formAction) || !strings.Contains(content, "<form") {
				t.Errorf("%s error panel must keep form %s in DOM", tc.name, tc.formAction)
			}
			if !strings.Contains(content, tc.errorText) {
				t.Errorf("%s error panel must show error %q inside open panel", tc.name, tc.errorText)
			}
			if !strings.Contains(body, `name="csrf_token" value="`+dispatcherCSRF+`"`) {
				t.Errorf("%s error response lost csrf hidden field", tc.name)
			}
			if got := strings.Count(body, `<details class="action-panel"`); got != 6 {
				t.Errorf("%s error response action panel count = %d, want 6", tc.name, got)
			}
		})
	}

	t.Run("lease-issue error opens panel and keeps form in DOM", func(t *testing.T) {
		leaseManager := newBrowser()
		loginClient(t, leaseManager, baseURL, "lease_mgr", testDemoPassword)
		leaseCSRF := sessionCSRFForUser(t, pool, "lease_mgr")
		_, leaseVersion, leaseToken := t9CardState(t, leaseManager, baseURL, "CSQU3054383")
		resp, body := postFormRead(t, leaseManager, baseURL+"/containers/CSQU3054383/lease/issue", url.Values{
			"csrf_token":        {leaseCSRF},
			"operation_version": {leaseVersion},
			"form_token":        {leaseToken},
			"lessee":            {""},
			"issued_on":         {"2026-12-03"},
			"free_days":         {"0"},
			"rate_minor":        {"120000"},
		})
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("lease-issue error status = %d, want 400; body=%s", resp.StatusCode, body)
		}
		openAttrs, content := cardActionPanelByMarker(t, body, `id="lease-issue-heading"`)
		if !strings.Contains(openAttrs, "open") {
			t.Errorf("lease-issue error panel must be open, attrs=%q", openAttrs)
		}
		for _, want := range []string{
			`action="/containers/CSQU3054383/lease/issue"`,
			"Укажите арендатора",
			`name="lessee"`,
			`name="issued_on"`,
			`name="free_days"`,
			`name="rate_rub"`,
			`name="rate_minor"`,
			`name="rate_minor" value=""`,
		} {
			if !strings.Contains(content, want) {
				t.Errorf("lease-issue error panel missing %q", want)
			}
		}
		if strings.Contains(content, `value="120000"`) {
			t.Errorf("lease-issue error panel prefilled hidden legacy value: %s", content)
		}
	})
}
