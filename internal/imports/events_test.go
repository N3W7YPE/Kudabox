package imports

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/xuri/excelize/v2"

	"kudabox/internal/containers"
	"kudabox/internal/domain"
)

type eventsTestEnv struct {
	*importTestEnv
	events          *EventsImporter
	store           *containers.Store
	facilityNorthID int64
	facilitySouthID int64
}

func newEventsTestEnv(t *testing.T) *eventsTestEnv {
	t.Helper()
	base := newImportTestEnv(t)
	env := &eventsTestEnv{
		importTestEnv: base,
		events:        NewEventsImporter(testPool),
		store:         containers.NewStore(testPool),
	}
	env.facilityNorthID = env.eventFacilityID("terminal-severny")
	env.facilitySouthID = env.eventFacilityID("terminal-yuzhny")
	return env
}

func (e *eventsTestEnv) eventFacilityID(normalized string) int64 {
	e.t.Helper()
	var id int64
	if err := e.pool.QueryRow(context.Background(), `SELECT id FROM facilities WHERE name_normalized = $1`, normalized).Scan(&id); err != nil {
		e.t.Fatalf("lookup facility %s: %v", normalized, err)
	}
	return id
}

func (e *eventsTestEnv) createContainer(number string) int64 {
	e.t.Helper()
	var id int64
	err := e.pool.QueryRow(context.Background(), `INSERT INTO containers (container_number, size_type_code) VALUES ($1, '22G1') RETURNING id`, number).Scan(&id)
	if err != nil {
		e.t.Fatalf("create container %s: %v", number, err)
	}
	return id
}

func (e *eventsTestEnv) countRows(query string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		e.t.Fatalf("count query %q: %v", query, err)
	}
	return n
}

func (e *eventsTestEnv) batchImportRowIDs(batchID int64) []int64 {
	e.t.Helper()
	rows, err := e.pool.Query(context.Background(), `SELECT id FROM import_rows WHERE batch_id = $1 ORDER BY row_no, id`, batchID)
	if err != nil {
		e.t.Fatalf("query import rows: %v", err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			e.t.Fatalf("scan import row id: %v", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		e.t.Fatalf("iterate import rows: %v", err)
	}
	return ids
}

type eventsProjection struct {
	LocationMode    string
	FacilityID      *int64
	LastFacilityID  *int64
	LocationEventID *int64
	LoadStatus      string
	LoadEventID     *int64
	TripStatus      string
	TripNumber      string
	TripEventID     *int64
	TechCondition   string
	TechEventID     *int64
	TechAt          *time.Time
	Version         int64
}

func (e *eventsTestEnv) projection(containerID int64) (eventsProjection, bool) {
	e.t.Helper()
	var p eventsProjection
	err := e.pool.QueryRow(context.Background(), `
SELECT location_mode, facility_id, last_facility_id, location_event_id,
       load_status, load_event_id, trip_status, trip_number, trip_event_id,
       tech_condition, tech_event_id, tech_at, version
FROM container_state WHERE container_id = $1`, containerID).Scan(
		&p.LocationMode, &p.FacilityID, &p.LastFacilityID, &p.LocationEventID,
		&p.LoadStatus, &p.LoadEventID, &p.TripStatus, &p.TripNumber, &p.TripEventID,
		&p.TechCondition, &p.TechEventID, &p.TechAt, &p.Version,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, false
	}
	if err != nil {
		e.t.Fatalf("load projection: %v", err)
	}
	return p, true
}

func eventsInt64PtrEqual(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func eventsTimePtrEqual(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

func (e *eventsTestEnv) assertProjection(containerID int64, want eventsProjection) {
	e.t.Helper()
	got, ok := e.projection(containerID)
	if !ok {
		e.t.Fatalf("projection for container %d is missing", containerID)
	}
	if got.LocationMode != want.LocationMode || got.LoadStatus != want.LoadStatus ||
		got.TripStatus != want.TripStatus || got.TripNumber != want.TripNumber ||
		got.TechCondition != want.TechCondition || got.Version != want.Version ||
		!eventsInt64PtrEqual(got.FacilityID, want.FacilityID) ||
		!eventsInt64PtrEqual(got.LastFacilityID, want.LastFacilityID) ||
		!eventsInt64PtrEqual(got.LocationEventID, want.LocationEventID) ||
		!eventsInt64PtrEqual(got.LoadEventID, want.LoadEventID) ||
		!eventsInt64PtrEqual(got.TripEventID, want.TripEventID) ||
		!eventsInt64PtrEqual(got.TechEventID, want.TechEventID) ||
		!eventsTimePtrEqual(got.TechAt, want.TechAt) {
		e.t.Fatalf("projection mismatch:\n got=%+v\nwant=%+v", got, want)
	}
}

type eventTestRow struct {
	containerName string
	eventType     string
	planned       string
	factDate      string
	factTime      string
	facility      string
	load          string
	trip          string
	reason        string
	rowID         string
}

func (r eventTestRow) cells() []string {
	return []string{
		r.containerName, r.eventType, r.planned, r.factDate, r.factTime,
		r.facility, r.load, r.trip, r.reason, r.rowID,
	}
}

func eventColumnName(col int) string {
	col++
	name := ""
	for col > 0 {
		rem := (col - 1) % 26
		name = string(rune('A'+rem)) + name
		col = (col - 1) / 26
	}
	return name
}

func buildEventsWorkbook(t *testing.T, sheetName string, rows [][]string) []byte {
	t.Helper()
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()
	if sheetName == "" {
		sheetName = "Sheet1"
	}
	if sheetName != "Sheet1" {
		if err := f.SetSheetName("Sheet1", sheetName); err != nil {
			t.Fatalf("rename sheet: %v", err)
		}
	}
	for i, cells := range rows {
		rowNo := i + 1
		for j, value := range cells {
			if value == "" {
				continue
			}
			cell := fmt.Sprintf("%s%d", eventColumnName(j), rowNo)
			if err := f.SetCellValue(sheetName, cell, value); err != nil {
				t.Fatalf("set cell %s: %v", cell, err)
			}
		}
	}
	buf, err := f.WriteToBuffer()
	if err != nil {
		t.Fatalf("write workbook: %v", err)
	}
	return buf.Bytes()
}

// buildEventsWorkbookWithCells собирает книгу событий с базовым заголовком и
// одной валидной строкой, дополняя её указанными ячейками и пустыми строками.
func buildEventsWorkbookWithCells(t *testing.T, headerCells, dataCells map[string]string, emptyRows ...int) []byte {
	t.Helper()
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()
	const sheet = "События"
	if err := f.SetSheetName("Sheet1", sheet); err != nil {
		t.Fatalf("rename sheet: %v", err)
	}
	base := make(map[string]string)
	for i, header := range EventsHeader {
		base[fmt.Sprintf("%s1", eventColumnName(i))] = header
	}
	for i, value := range []string{"CSQU3054383", "GATE_OUT", "actual", "2026-12-01", "", "", "", "", "", "limit-1"} {
		if value != "" {
			base[fmt.Sprintf("%s2", eventColumnName(i))] = value
		}
	}
	for cell, value := range base {
		if err := f.SetCellValue(sheet, cell, value); err != nil {
			t.Fatalf("set %s: %v", cell, err)
		}
	}
	for cell, value := range headerCells {
		if err := f.SetCellValue(sheet, cell, value); err != nil {
			t.Fatalf("set header cell %s: %v", cell, err)
		}
	}
	for cell, value := range dataCells {
		if err := f.SetCellValue(sheet, cell, value); err != nil {
			t.Fatalf("set data cell %s: %v", cell, err)
		}
	}
	for _, row := range emptyRows {
		if err := f.SetRowHeight(sheet, row, 20); err != nil {
			t.Fatalf("style empty row %d: %v", row, err)
		}
	}
	buf, err := f.WriteToBuffer()
	if err != nil {
		t.Fatalf("write workbook: %v", err)
	}
	return buf.Bytes()
}

func buildPaddedEventsWorkbook(t *testing.T, payloadSize int) []byte {
	t.Helper()
	base := buildEventsWorkbookWithCells(t, nil, nil)
	zr, err := zip.NewReader(bytes.NewReader(base), int64(len(base)))
	if err != nil {
		t.Fatalf("open workbook zip: %v", err)
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, entry := range zr.File {
		w, err := zw.Create(entry.Name)
		if err != nil {
			t.Fatalf("copy zip entry %s: %v", entry.Name, err)
		}
		rc, err := entry.Open()
		if err != nil {
			t.Fatalf("open zip entry %s: %v", entry.Name, err)
		}
		if _, err := io.Copy(w, rc); err != nil {
			_ = rc.Close()
			t.Fatalf("read zip entry %s: %v", entry.Name, err)
		}
		if err := rc.Close(); err != nil {
			t.Fatalf("close zip entry %s: %v", entry.Name, err)
		}
	}
	pad, err := zw.Create("xl/media/pad.bin")
	if err != nil {
		t.Fatalf("create pad entry: %v", err)
	}
	if _, err := pad.Write(make([]byte, payloadSize)); err != nil {
		t.Fatalf("write pad entry: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close padded workbook zip: %v", err)
	}
	return buf.Bytes()
}

func eventWorkbookRows(rows ...eventTestRow) [][]string {
	out := [][]string{append([]string(nil), EventsHeader...)}
	for _, row := range rows {
		out = append(out, row.cells())
	}
	return out
}

func parseEventsWorkbook(t *testing.T, data []byte) []EventRow {
	t.Helper()
	rows, err := ParseEvents(bytes.NewReader(data), DefaultRowLimit())
	if err != nil {
		t.Fatalf("ParseEvents: %v", err)
	}
	return rows
}

func (e *eventsTestEnv) stageEventsRows(ctx context.Context, fileName, producer string, rows []eventTestRow) (int64, []EventRow, []byte) {
	e.t.Helper()
	data := buildEventsWorkbook(e.t, "События", eventWorkbookRows(rows...))
	parsed := parseEventsWorkbook(e.t, data)
	batchID, err := e.events.StageEvents(ctx, fileName, sha256Hex(data), producer, parsed, e.dispatcherID)
	if err != nil {
		e.t.Fatalf("StageEvents %s: %v", fileName, err)
	}
	return batchID, parsed, data
}

func (e *eventsTestEnv) stageAndConfirm(ctx context.Context, fileName, producer string, rows []eventTestRow) (int64, []EventOutcome) {
	e.t.Helper()
	batchID, _, _ := e.stageEventsRows(ctx, fileName, producer, rows)
	ids := e.batchImportRowIDs(batchID)
	outcomes, err := e.events.ConfirmEvents(ctx, batchID, ids, e.dispatcherID)
	if err != nil {
		e.t.Fatalf("ConfirmEvents %s: %v", fileName, err)
	}
	return batchID, outcomes
}

func TestEventsHeaderAndParseValidRows(t *testing.T) {
	wantHeader := []string{
		"container_number", "event_type", "planned_or_actual", "fact_date",
		"fact_time", "facility", "load_status", "trip_number", "reason", "row_id",
	}
	if len(EventsHeader) != len(wantHeader) {
		t.Fatalf("EventsHeader len = %d, want %d", len(EventsHeader), len(wantHeader))
	}
	for i := range wantHeader {
		if EventsHeader[i] != wantHeader[i] {
			t.Fatalf("EventsHeader[%d] = %q, want %q", i, EventsHeader[i], wantHeader[i])
		}
	}

	rows := [][]string{
		append([]string(nil), EventsHeader...),
		{
			"csqu 3054383", " GATE_IN ", "actual", "2026-12-01", "",
			" Терминал Северный ", "full", "", "", "r-1",
		},
		nil,
		{
			"CSQU3054383", "GATE_OUT", "actual", "2026-12-02", "10:30",
			"", "", "", "", "r-2",
		},
		{
			"CSQU3054383", "TRIP_ASSIGNED", "planned", "2026-12-03", "",
			"", "", "TRIP-2048", "", "r-3",
		},
		{
			"CSQU3054383", "TRIP_RELEASED", "actual", "2026-12-04", "23:15:30",
			"", "", "TRIP-2048", "Перевозка отменена", "r-4",
		},
	}
	data := buildEventsWorkbook(t, "События", rows)
	parsed := parseEventsWorkbook(t, data)
	if len(parsed) != 4 {
		t.Fatalf("ParseEvents len = %d, want 4", len(parsed))
	}
	first := parsed[0]
	if first.RowNo != 2 || first.Sheet != "События" || first.ContainerNumberRaw != "csqu 3054383" ||
		first.ContainerNumberNormalized != "CSQU3054383" || first.EventType != domain.EventGateIn ||
		first.PlannedOrActual != domain.Actual || first.DateOnly != true ||
		!first.FactDate.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) ||
		first.Facility != "Терминал Северный" || first.LoadStatus != "full" ||
		first.TripNumber != "" || first.Reason != "" || first.RowID != "r-1" ||
		first.Status != StatusOK || first.ParseReason != "" {
		t.Fatalf("row0 = %+v", first)
	}
	second := parsed[1]
	if second.RowNo != 4 || second.EventType != domain.EventGateOut || second.DateOnly != false ||
		!second.FactDate.Equal(time.Date(2026, 12, 2, 8, 30, 0, 0, time.UTC)) ||
		second.Status != StatusOK || second.RowID != "r-2" {
		t.Fatalf("row1 = %+v", second)
	}
	third := parsed[2]
	if third.RowNo != 5 || third.EventType != domain.EventTripAssigned || third.PlannedOrActual != domain.Planned ||
		third.TripNumber != "TRIP-2048" || third.DateOnly != true ||
		!third.FactDate.Equal(time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)) || third.Status != StatusOK {
		t.Fatalf("row2 = %+v", third)
	}
	fourth := parsed[3]
	if fourth.RowNo != 6 || fourth.EventType != domain.EventTripReleased ||
		!fourth.FactDate.Equal(time.Date(2026, 12, 4, 21, 15, 30, 0, time.UTC)) ||
		fourth.DateOnly != false || fourth.TripNumber != "TRIP-2048" ||
		fourth.Reason != "Перевозка отменена" || fourth.Status != StatusOK {
		t.Fatalf("row3 = %+v", fourth)
	}

	variantHeader := make([]string, len(EventsHeader))
	for i, name := range EventsHeader {
		variantHeader[i] = " " + strings.ToUpper(name) + " "
	}
	variantRows := [][]string{
		variantHeader,
		{"CSQU3054383", "GATE_OUT", "actual", "2026-12-05", "", "", "", "", "", "v-1"},
	}
	variant := parseEventsWorkbook(t, buildEventsWorkbook(t, "Произвольный лист", variantRows))
	if len(variant) != 1 || variant[0].Sheet != "Произвольный лист" || variant[0].Status != StatusOK || variant[0].RowNo != 2 {
		t.Fatalf("variant parse = %+v", variant)
	}

	swapped := append([]string(nil), EventsHeader...)
	swapped[0], swapped[1] = swapped[1], swapped[0]
	renamed := append([]string(nil), EventsHeader...)
	renamed[9] = "id"
	extra := append(append([]string(nil), EventsHeader...), "extra")
	invalidHeaders := []struct {
		name   string
		header []string
	}{
		{"swapped", swapped},
		{"short", EventsHeader[:9]},
		{"renamed", renamed},
		{"extra", extra},
	}
	for _, tc := range invalidHeaders {
		t.Run(tc.name, func(t *testing.T) {
			data := buildEventsWorkbook(t, "События", [][]string{
				tc.header,
				{"CSQU3054383", "GATE_OUT", "actual", "2026-12-01", "", "", "", "", "", "h-1"},
			})
			parsed, err := ParseEvents(bytes.NewReader(data), DefaultRowLimit())
			if !errors.Is(err, ErrLayout) {
				t.Fatalf("ParseEvents error = %v, want ErrLayout", err)
			}
			if len(parsed) != 0 {
				t.Fatalf("ParseEvents rows = %+v, want none", parsed)
			}
		})
	}
}

func TestParseEventsValidationErrors(t *testing.T) {
	base := eventTestRow{
		containerName: "CSQU3054383",
		eventType:     "GATE_OUT",
		planned:       "actual",
		factDate:      "2026-12-01",
		rowID:         "base",
	}
	with := func(change func(*eventTestRow)) eventTestRow {
		r := base
		change(&r)
		return r
	}
	cases := []struct {
		name       string
		row        eventTestRow
		wantStatus string
		wantReason string
	}{
		{"unknown event type", with(func(r *eventTestRow) { r.eventType = "BAD_EVENT"; r.rowID = "e1" }), StatusError, "тип"},
		{"empty event type", with(func(r *eventTestRow) { r.eventType = ""; r.rowID = "e2" }), StatusError, "тип"},
		{"lease issued", with(func(r *eventTestRow) { r.eventType = "LEASE_ISSUED"; r.rowID = "e3" }), StatusInvalid, ""},
		{"correction unsupported", with(func(r *eventTestRow) { r.eventType = "CORRECTION"; r.rowID = "e4" }), StatusInvalid, ""},
		{"bad checksum", with(func(r *eventTestRow) { r.containerName = "CSQU3054384"; r.rowID = "e5" }), StatusError, "контрольная"},
		{"bad category", with(func(r *eventTestRow) { r.containerName = "CSQJ3054386"; r.rowID = "e6" }), StatusError, "категори"},
		{"empty container", with(func(r *eventTestRow) { r.containerName = ""; r.rowID = "e7" }), StatusInvalid, "номер"},
		{"missing row id", with(func(r *eventTestRow) { r.rowID = "" }), StatusInvalid, "row_id"},
		{"missing fact date", with(func(r *eventTestRow) { r.factDate = ""; r.rowID = "e9" }), StatusError, "дата"},
		{"bad fact date", with(func(r *eventTestRow) { r.factDate = "2026-12-99"; r.rowID = "e10" }), StatusError, "дата"},
		{"bad fact time", with(func(r *eventTestRow) { r.factTime = "25:00"; r.rowID = "e11" }), StatusError, "время"},
		{"bad planned actual", with(func(r *eventTestRow) { r.planned = "maybe"; r.rowID = "e12" }), StatusError, "planned"},
		{"trip assigned actual invalid", with(func(r *eventTestRow) {
			r.eventType = "TRIP_ASSIGNED"
			r.planned = "actual"
			r.trip = "T-1"
			r.rowID = "e21"
		}), StatusInvalid, "planned"},
		{"trip released planned valid", with(func(r *eventTestRow) {
			r.eventType = "TRIP_RELEASED"
			r.planned = "planned"
			r.trip = "T-1"
			r.reason = "отмена"
			r.rowID = "e22"
		}), StatusOK, ""},
		{"gate in missing facility", with(func(r *eventTestRow) {
			r.eventType = "GATE_IN"
			r.load = "full"
			r.facility = ""
			r.rowID = "e13"
		}), StatusInvalid, "площад"},
		{"gate in missing load", with(func(r *eventTestRow) {
			r.eventType = "GATE_IN"
			r.facility = "Терминал Северный"
			r.load = ""
			r.rowID = "e14"
		}), StatusInvalid, "груж"},
		{"gate in bad load", with(func(r *eventTestRow) {
			r.eventType = "GATE_IN"
			r.facility = "Терминал Северный"
			r.load = "half"
			r.rowID = "e15"
		}), StatusInvalid, "груж"},
		{"trip assigned missing trip", with(func(r *eventTestRow) {
			r.eventType = "TRIP_ASSIGNED"
			r.planned = "planned"
			r.trip = ""
			r.rowID = "e16"
		}), StatusInvalid, "рейс"},
		{"trip released missing trip", with(func(r *eventTestRow) {
			r.eventType = "TRIP_RELEASED"
			r.trip = ""
			r.reason = "done"
			r.rowID = "e17"
		}), StatusInvalid, "рейс"},
		{"trip released missing reason", with(func(r *eventTestRow) {
			r.eventType = "TRIP_RELEASED"
			r.trip = "T-1"
			r.reason = ""
			r.rowID = "e18"
		}), StatusInvalid, "причин"},
		{"gate out minimal ok", with(func(r *eventTestRow) { r.rowID = "e19" }), StatusOK, ""},
		{"trimmed lowercase valid", with(func(r *eventTestRow) {
			r.eventType = " gate_out "
			r.planned = " actual "
			r.factDate = " 2026-12-02 "
			r.rowID = "e20"
		}), StatusOK, ""},
	}
	rows := make([]eventTestRow, 0, len(cases))
	for _, tc := range cases {
		rows = append(rows, tc.row)
	}
	data := buildEventsWorkbook(t, "События", eventWorkbookRows(rows...))
	parsed := parseEventsWorkbook(t, data)
	if len(parsed) != len(cases) {
		t.Fatalf("ParseEvents len = %d, want %d", len(parsed), len(cases))
	}
	for i, tc := range cases {
		row := parsed[i]
		if row.RowNo != i+2 {
			t.Fatalf("row %d RowNo = %d, want %d", i, row.RowNo, i+2)
		}
		if row.Status != tc.wantStatus {
			t.Fatalf("%s: Status = %q (%+v), want %q", tc.name, row.Status, row, tc.wantStatus)
		}
		if tc.wantReason != "" && !strings.Contains(row.ParseReason, tc.wantReason) {
			t.Fatalf("%s: ParseReason = %q, want substring %q", tc.name, row.ParseReason, tc.wantReason)
		}
		if row.Status != StatusOK && row.ParseReason == "" {
			t.Fatalf("%s: error/invalid row has empty ParseReason", tc.name)
		}
		if row.Status == StatusOK && row.ParseReason != "" {
			t.Fatalf("%s: ok row has ParseReason %q", tc.name, row.ParseReason)
		}
	}
}

func TestParseEventsLimits(t *testing.T) {
	rows := [][]string{
		append([]string(nil), EventsHeader...),
		{"CSQU3054383", "GATE_OUT", "actual", "2026-12-01", "", "", "", "", "", "l-1"},
		{"CSQU3054383", "GATE_OUT", "actual", "2026-12-02", "", "", "", "", "", "l-2"},
	}
	data := buildEventsWorkbook(t, "События", rows)

	limit := DefaultRowLimit()
	limit.MaxRows = 1
	parsed, err := ParseEvents(bytes.NewReader(data), limit)
	if !errors.Is(err, ErrLimit) || len(parsed) != 0 {
		t.Fatalf("MaxRows: rows=%d err=%v, want ErrLimit and nil", len(parsed), err)
	}

	limit = DefaultRowLimit()
	limit.MaxBytes = int64(len(data)) - 1
	parsed, err = ParseEvents(bytes.NewReader(data), limit)
	if !errors.Is(err, ErrLimit) || len(parsed) != 0 {
		t.Fatalf("MaxBytes: rows=%d err=%v, want ErrLimit and nil", len(parsed), err)
	}

	f, err := excelize.OpenReader(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("open built workbook: %v", err)
	}
	if _, err := f.NewSheet("Дополнительно"); err != nil {
		_ = f.Close()
		t.Fatalf("new sheet: %v", err)
	}
	buf, err := f.WriteToBuffer()
	_ = f.Close()
	if err != nil {
		t.Fatalf("write two-sheet workbook: %v", err)
	}
	limit = DefaultRowLimit()
	limit.MaxSheets = 1
	parsed, err = ParseEvents(bytes.NewReader(buf.Bytes()), limit)
	if !errors.Is(err, ErrLimit) || len(parsed) != 0 {
		t.Fatalf("MaxSheets: rows=%d err=%v, want ErrLimit and nil", len(parsed), err)
	}
}

func TestParseEventsColumnLimit(t *testing.T) {
	limit := DefaultRowLimit()
	limit.MaxColumns = len(EventsHeader)

	exact := buildEventsWorkbookWithCells(t, nil, nil)
	rows, err := ParseEvents(bytes.NewReader(exact), limit)
	if err != nil {
		t.Fatalf("ParseEvents(header width %d) error = %v, want nil", limit.MaxColumns, err)
	}
	if len(rows) != 1 {
		t.Fatalf("ParseEvents(header width %d) rows = %d, want 1", limit.MaxColumns, len(rows))
	}

	overHeader := buildEventsWorkbookWithCells(t, map[string]string{"K1": "Лишнее"}, nil)
	rows, err = ParseEvents(bytes.NewReader(overHeader), limit)
	if !errors.Is(err, ErrLimit) || rows != nil {
		t.Fatalf("ParseEvents(header width %d) rows=%d err=%v, want ErrLimit and nil", limit.MaxColumns+1, len(rows), err)
	}

	overRow := buildEventsWorkbookWithCells(t, nil, map[string]string{"K2": "x"})
	rows, err = ParseEvents(bytes.NewReader(overRow), limit)
	if !errors.Is(err, ErrLimit) || rows != nil {
		t.Fatalf("ParseEvents(row width %d) rows=%d err=%v, want ErrLimit and nil", limit.MaxColumns+1, len(rows), err)
	}
}

func TestParseEventsCellLimit(t *testing.T) {
	limit := DefaultRowLimit()
	limit.MaxCells = int64(2 * len(EventsHeader))

	exact := buildEventsWorkbookWithCells(t, nil, nil)
	rows, err := ParseEvents(bytes.NewReader(exact), limit)
	if err != nil {
		t.Fatalf("ParseEvents(%d cells) error = %v, want nil", limit.MaxCells, err)
	}
	if len(rows) != 1 {
		t.Fatalf("ParseEvents(%d cells) rows = %d, want 1", limit.MaxCells, len(rows))
	}

	over := buildEventsWorkbookWithCells(t, nil, map[string]string{"K2": "x"})
	rows, err = ParseEvents(bytes.NewReader(over), limit)
	if !errors.Is(err, ErrLimit) || rows != nil {
		t.Fatalf("ParseEvents(%d cells) rows=%d err=%v, want ErrLimit and nil", limit.MaxCells+1, len(rows), err)
	}

	emptyRowCells := buildEventsWorkbookWithCells(t, nil, map[string]string{"A3": "   "})
	rows, err = ParseEvents(bytes.NewReader(emptyRowCells), limit)
	if !errors.Is(err, ErrLimit) || rows != nil {
		t.Fatalf("ParseEvents(empty row cells) rows=%d err=%v, want ErrLimit and nil", len(rows), err)
	}
}

func TestParseEventsScannedRowLimit(t *testing.T) {
	limit := DefaultRowLimit()
	limit.MaxScannedRows = 2

	exact := buildEventsWorkbookWithCells(t, nil, nil)
	rows, err := ParseEvents(bytes.NewReader(exact), limit)
	if err != nil {
		t.Fatalf("ParseEvents(%d scanned rows) error = %v, want nil", limit.MaxScannedRows, err)
	}
	if len(rows) != 1 {
		t.Fatalf("ParseEvents(%d scanned rows) rows = %d, want 1", limit.MaxScannedRows, len(rows))
	}

	over := buildEventsWorkbookWithCells(t, nil, nil, 3)
	rows, err = ParseEvents(bytes.NewReader(over), limit)
	if !errors.Is(err, ErrLimit) || rows != nil {
		t.Fatalf("ParseEvents(%d scanned rows) rows=%d err=%v, want ErrLimit and nil", limit.MaxScannedRows+1, len(rows), err)
	}
}

func TestParseEventsUnpackedSizeLimit(t *testing.T) {
	padded := buildPaddedEventsWorkbook(t, 1<<20)
	limit := DefaultRowLimit()
	limit.MaxBytes = int64(len(padded))

	rows, err := ParseEvents(bytes.NewReader(padded), limit)
	if !errors.Is(err, ErrLimit) {
		t.Fatalf("ParseEvents(unpacked size) error = %v, want ErrLimit", err)
	}
	if rows != nil {
		t.Fatalf("ParseEvents(unpacked size) rows = %d, want nil", len(rows))
	}
	if !strings.Contains(err.Error(), "unpacked") {
		t.Fatalf("ParseEvents(unpacked size) error = %v, want clear unpacked size message", err)
	}
}

func TestConfirmEventsStageCreateGateInAndReplay(t *testing.T) {
	env := newEventsTestEnv(t)
	ctx := context.Background()
	cid := env.createContainer("CSQU3054383")
	data := buildEventsWorkbook(t, "События", eventWorkbookRows(eventTestRow{
		containerName: "csqu 3054383",
		eventType:     "GATE_IN",
		planned:       "actual",
		factDate:      "2026-12-01",
		facility:      "Терминал Северный",
		load:          "full",
		rowID:         "r-1",
	}))
	rows := parseEventsWorkbook(t, data)
	hash := sha256Hex(data)
	batchID, err := env.events.StageEvents(ctx, "events.xlsx", strings.ToUpper(hash), DefaultEventsProducer, rows, env.dispatcherID)
	if err != nil {
		t.Fatalf("StageEvents: %v", err)
	}
	if batchID <= 0 {
		t.Fatalf("batchID = %d", batchID)
	}

	var kind, fileName, storedHash, sheetName, profileText string
	var uploadedBy int64
	var confirmedBy *int64
	var confirmedAt *time.Time
	if err := env.pool.QueryRow(ctx, `
SELECT kind, file_name, file_sha256, sheet_name, profile::text, uploaded_by, confirmed_by, confirmed_at
FROM import_batches WHERE id = $1`, batchID).Scan(&kind, &fileName, &storedHash, &sheetName, &profileText, &uploadedBy, &confirmedBy, &confirmedAt); err != nil {
		t.Fatalf("query batch: %v", err)
	}
	if kind != "events" || fileName != "events.xlsx" || storedHash != hash || sheetName != "События" ||
		uploadedBy != env.dispatcherID || confirmedBy != nil || confirmedAt != nil {
		t.Fatalf("batch = kind=%q fileName=%q hash=%q sheet=%q uploaded=%d confirmedBy=%v confirmedAt=%v",
			kind, fileName, storedHash, sheetName, uploadedBy, confirmedBy, confirmedAt)
	}
	var profile map[string]string
	if err := json.Unmarshal([]byte(profileText), &profile); err != nil {
		t.Fatalf("decode profile %q: %v", profileText, err)
	}
	if profile["producer"] != DefaultEventsProducer || profile["template"] != "v1" {
		t.Fatalf("profile = %v", profile)
	}

	ids := env.batchImportRowIDs(batchID)
	if len(ids) != 1 {
		t.Fatalf("batch row ids = %v, want 1 row", ids)
	}
	row := rows[0]
	var rowNo int
	var rowSheet string
	var rawBytes []byte
	var normalized *string
	var externalID, status, reason string
	var processedBy *int64
	var processedAt *time.Time
	if err := env.pool.QueryRow(ctx, `
SELECT row_no, sheet_name, raw_payload, container_number_normalized, external_id, status, reason, processed_by, processed_at
FROM import_rows WHERE id = $1`, ids[0]).Scan(
		&rowNo, &rowSheet, &rawBytes, &normalized, &externalID, &status, &reason, &processedBy, &processedAt); err != nil {
		t.Fatalf("query import row: %v", err)
	}
	if rowNo != 2 || rowSheet != "События" || externalID != "excel-v1:r-1" || status != StatusOK || reason != "" ||
		normalized == nil || *normalized != "CSQU3054383" || processedBy != nil || processedAt != nil {
		t.Fatalf("staged row = rowNo=%d sheet=%q ext=%q status=%q reason=%q normalized=%v processedBy=%v processedAt=%v",
			rowNo, rowSheet, externalID, status, reason, normalized, processedBy, processedAt)
	}
	var raw map[string]any
	if err := json.Unmarshal(rawBytes, &raw); err != nil {
		t.Fatalf("decode raw_payload: %v", err)
	}
	if raw["container_number_raw"] != "csqu 3054383" || raw["container_number_normalized"] != "CSQU3054383" ||
		raw["event_type"] != "GATE_IN" || raw["planned_or_actual"] != "actual" ||
		raw["facility"] != "Терминал Северный" || raw["load_status"] != "full" ||
		raw["row_id"] != "r-1" || raw["status"] != StatusOK || raw["parse_reason"] != "" ||
		raw["date_only"] != true || raw["fact_date"] == "" {
		t.Fatalf("raw_payload = %v", raw)
	}
	_ = row

	outcomes, err := env.events.ConfirmEvents(ctx, batchID, ids, env.dispatcherID)
	if err != nil {
		t.Fatalf("ConfirmEvents: %v", err)
	}
	if len(outcomes) != 1 {
		t.Fatalf("outcomes len = %d, want 1", len(outcomes))
	}
	out := outcomes[0]
	if out.RowID != ids[0] || out.RowNo != 2 || out.Status != StatusCreated || out.Reason != "" ||
		out.ContainerID == nil || *out.ContainerID != cid || out.EventID == nil || *out.EventID <= 0 || out.ReviewID != nil {
		t.Fatalf("created outcome = %+v", out)
	}
	eventID := *out.EventID

	var seq int
	var eventType, planned, source, sourceRef, eventExternal, eventReason string
	var factDate time.Time
	var dateOnly bool
	var payloadBytes []byte
	if err := env.pool.QueryRow(ctx, `
SELECT append_seq, event_type, planned_or_actual, fact_date, date_only, source,
       COALESCE(source_ref, ''), external_id, reason, payload
FROM container_events WHERE id = $1`, eventID).Scan(
		&seq, &eventType, &planned, &factDate, &dateOnly, &source,
		&sourceRef, &eventExternal, &eventReason, &payloadBytes); err != nil {
		t.Fatalf("query event: %v", err)
	}
	if seq != 1 || eventType != "GATE_IN" || planned != "actual" || dateOnly != true ||
		!factDate.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)) ||
		source != "import" || sourceRef != fmt.Sprintf("batch:%d:row:2", batchID) ||
		eventExternal != "excel-v1:r-1" || eventReason != "" {
		t.Fatalf("stored event = seq=%d type=%q planned=%q fact=%v dateOnly=%v source=%q ref=%q ext=%q reason=%q",
			seq, eventType, planned, factDate, dateOnly, source, sourceRef, eventExternal, eventReason)
	}
	var payload map[string]any
	if err := json.Unmarshal(payloadBytes, &payload); err != nil {
		t.Fatalf("decode event payload: %v", err)
	}
	if payload["facility_id"] != float64(env.facilityNorthID) || payload["load_status"] != "full" {
		t.Fatalf("event payload = %v", payload)
	}
	env.assertProjection(cid, eventsProjection{
		LocationMode: "at_facility", FacilityID: &env.facilityNorthID, LastFacilityID: &env.facilityNorthID,
		LocationEventID: &eventID, LoadStatus: "full", LoadEventID: &eventID,
		TripStatus: "none", TripNumber: "", TechCondition: "unknown", Version: 1,
	})
	var rowStatus, rowReason string
	var rowContainer, rowEvent, rowReview *int64
	var processedByRow *int64
	var processedAtRow *time.Time
	if err := env.pool.QueryRow(ctx, `
SELECT status, reason, container_id, created_event_id, event_review_id, processed_by, processed_at
FROM import_rows WHERE id = $1`, ids[0]).Scan(
		&rowStatus, &rowReason, &rowContainer, &rowEvent, &rowReview, &processedByRow, &processedAtRow); err != nil {
		t.Fatalf("query processed row: %v", err)
	}
	if rowStatus != StatusCreated || rowReason != "" || rowContainer == nil || *rowContainer != cid ||
		rowEvent == nil || *rowEvent != eventID || rowReview != nil ||
		processedByRow == nil || *processedByRow != env.dispatcherID || processedAtRow == nil {
		t.Fatalf("processed import_row = status=%q reason=%q container=%v event=%v review=%v by=%v at=%v",
			rowStatus, rowReason, rowContainer, rowEvent, rowReview, processedByRow, processedAtRow)
	}
	firstProcessedAt := *processedAtRow
	if err := env.pool.QueryRow(ctx, `SELECT confirmed_by, confirmed_at FROM import_batches WHERE id = $1`, batchID).Scan(&confirmedBy, &confirmedAt); err != nil {
		t.Fatalf("query confirmed batch: %v", err)
	}
	if confirmedBy == nil || *confirmedBy != env.dispatcherID || confirmedAt == nil {
		t.Fatalf("batch confirmation = by=%v at=%v, want dispatcher/timestamp", confirmedBy, confirmedAt)
	}

	repeat, err := env.events.ConfirmEvents(ctx, batchID, ids, env.dispatcherID)
	if err != nil {
		t.Fatalf("repeat ConfirmEvents: %v", err)
	}
	if len(repeat) != 1 || repeat[0].Status != StatusCreated || repeat[0].EventID == nil || *repeat[0].EventID != eventID ||
		repeat[0].ContainerID == nil || *repeat[0].ContainerID != cid {
		t.Fatalf("repeat outcome = %+v, want stored created event %d", repeat, eventID)
	}
	if n := env.countRows(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 1 {
		t.Fatalf("events after repeat = %d, want 1", n)
	}
	if err := env.pool.QueryRow(ctx, `SELECT processed_at FROM import_rows WHERE id = $1`, ids[0]).Scan(&processedAtRow); err != nil {
		t.Fatalf("query repeat processed_at: %v", err)
	}
	if processedAtRow == nil || !processedAtRow.Equal(firstProcessedAt) {
		t.Fatalf("processed_at changed on repeat: %v -> %v", firstProcessedAt, processedAtRow)
	}
	env.assertProjection(cid, eventsProjection{
		LocationMode: "at_facility", FacilityID: &env.facilityNorthID, LastFacilityID: &env.facilityNorthID,
		LocationEventID: &eventID, LoadStatus: "full", LoadEventID: &eventID,
		TripStatus: "none", TripNumber: "", TechCondition: "unknown", Version: 1,
	})

	batch2, err := env.events.StageEvents(ctx, "events.xlsx", hash, DefaultEventsProducer, rows, env.dispatcherID)
	if err != nil {
		t.Fatalf("StageEvents batch2: %v", err)
	}
	ids2 := env.batchImportRowIDs(batch2)
	outcomes2, err := env.events.ConfirmEvents(ctx, batch2, ids2, env.dispatcherID)
	if err != nil {
		t.Fatalf("ConfirmEvents batch2: %v", err)
	}
	if len(outcomes2) != 1 || outcomes2[0].Status != StatusDuplicate || outcomes2[0].Reason == "" ||
		outcomes2[0].EventID != nil || outcomes2[0].ReviewID != nil ||
		outcomes2[0].ContainerID == nil || *outcomes2[0].ContainerID != cid {
		t.Fatalf("duplicate outcome = %+v", outcomes2)
	}
	if n := env.countRows(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 1 {
		t.Fatalf("events after duplicate = %d, want 1", n)
	}
	if n := env.countRows(`SELECT COALESCE(MAX(append_seq), 0) FROM container_events WHERE container_id = $1`, cid); n != 1 {
		t.Fatalf("max append_seq after duplicate = %d, want 1", n)
	}
	if n := env.countRows(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 0 {
		t.Fatalf("reviews after duplicate = %d, want 0", n)
	}
	env.assertProjection(cid, eventsProjection{
		LocationMode: "at_facility", FacilityID: &env.facilityNorthID, LastFacilityID: &env.facilityNorthID,
		LocationEventID: &eventID, LoadStatus: "full", LoadEventID: &eventID,
		TripStatus: "none", TripNumber: "", TechCondition: "unknown", Version: 1,
	})
}

func TestConfirmEventsConflictAndReviewDecisions(t *testing.T) {
	env := newEventsTestEnv(t)
	ctx := context.Background()
	cid := env.createContainer("CSQU3054383")
	_, created := env.stageAndConfirm(ctx, "events-1.xlsx", DefaultEventsProducer, []eventTestRow{{
		containerName: "CSQU3054383", eventType: "GATE_IN", planned: "actual",
		factDate: "2026-12-01", facility: "Терминал Северный", load: "full", rowID: "r-1",
	}})
	if len(created) != 1 || created[0].Status != StatusCreated || created[0].EventID == nil {
		t.Fatalf("initial create outcome = %+v", created)
	}
	origEventID := *created[0].EventID
	beforeConflict := eventsProjection{
		LocationMode: "at_facility", FacilityID: &env.facilityNorthID, LastFacilityID: &env.facilityNorthID,
		LocationEventID: &origEventID, LoadStatus: "full", LoadEventID: &origEventID,
		TripStatus: "none", TripNumber: "", TechCondition: "unknown", Version: 1,
	}
	env.assertProjection(cid, beforeConflict)

	conflictBatchID, conflicts := env.stageAndConfirm(ctx, "events-2.xlsx", DefaultEventsProducer, []eventTestRow{{
		containerName: "csqu 3054383", eventType: "GATE_IN", planned: "actual",
		factDate: "2026-12-01", facility: "Терминал Южный", load: "empty", rowID: "r-1",
	}})
	if len(conflicts) != 1 || conflicts[0].Status != StatusConflict || conflicts[0].ReviewID == nil ||
		conflicts[0].EventID != nil || conflicts[0].ContainerID == nil || *conflicts[0].ContainerID != cid ||
		conflicts[0].Reason == "" || conflicts[0].ReviewStatus != "pending" || conflicts[0].ReviewRejectOnly {
		t.Fatalf("conflict outcome = %+v", conflicts)
	}
	review1 := *conflicts[0].ReviewID
	if n := env.countRows(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 1 {
		t.Fatalf("events after conflict = %d, want 1", n)
	}
	if n := env.countRows(`SELECT COALESCE(MAX(append_seq), 0) FROM container_events WHERE container_id = $1`, cid); n != 1 {
		t.Fatalf("max seq after conflict = %d, want 1", n)
	}
	env.assertProjection(cid, beforeConflict)

	var reviewStatus, reviewSource, reviewExternal, reviewReason string
	var reviewBy *int64
	var reviewAt *time.Time
	var acceptedEvent *int64
	var candidateBytes []byte
	if err := env.pool.QueryRow(ctx, `
SELECT status, source, external_id, reason, reviewed_by, reviewed_at, accepted_event_id, candidate_payload
FROM event_reviews WHERE id = $1`, review1).Scan(
		&reviewStatus, &reviewSource, &reviewExternal, &reviewReason, &reviewBy, &reviewAt, &acceptedEvent, &candidateBytes); err != nil {
		t.Fatalf("query review: %v", err)
	}
	if reviewStatus != "pending" || reviewSource != "import" || reviewExternal != "excel-v1:r-1" ||
		reviewBy != nil || reviewAt != nil || acceptedEvent != nil {
		t.Fatalf("pending review = status=%q source=%q ext=%q by=%v at=%v accepted=%v",
			reviewStatus, reviewSource, reviewExternal, reviewBy, reviewAt, acceptedEvent)
	}
	var candidate map[string]any
	if err := json.Unmarshal(candidateBytes, &candidate); err != nil {
		t.Fatalf("decode candidate_payload: %v", err)
	}
	if candidate["event_type"] != "GATE_IN" || candidate["source"] != "import" ||
		candidate["external_id"] != "excel-v1:r-1" || candidate["pending_reason"] != "external_id_conflict" {
		t.Fatalf("candidate_payload = %v", candidate)
	}
	candidatePayload, _ := candidate["payload"].(map[string]any)
	if candidatePayload["facility_id"] != float64(env.facilitySouthID) || candidatePayload["load_status"] != "empty" {
		t.Fatalf("candidate payload = %v", candidatePayload)
	}

	correction := map[string]any{
		"target_event_id":  origEventID,
		"location_mode":    "at_facility",
		"facility_id":      env.facilitySouthID,
		"last_facility_id": env.facilitySouthID,
		"load_status":      "empty",
		"trip_status":      "none",
		"trip_number":      "",
	}
	correctionBytes, err := json.Marshal(correction)
	if err != nil {
		t.Fatalf("marshal correction: %v", err)
	}

	if err := env.events.AcceptReview(ctx, review1, env.leaseManagerID, "lease_manager", "reason", correctionBytes); !errors.Is(err, ErrForbidden) {
		t.Fatalf("accept non-dispatcher error = %v, want ErrForbidden", err)
	}
	if err := env.events.RejectReview(ctx, review1, env.leaseManagerID, "lease_manager", "reason"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("reject non-dispatcher error = %v, want ErrForbidden", err)
	}
	if err := env.events.AcceptReview(ctx, review1, env.dispatcherID, "accountant", "reason", correctionBytes); !errors.Is(err, ErrForbidden) {
		t.Fatalf("accept wrong actor role error = %v, want ErrForbidden", err)
	}
	if err := env.events.RejectReview(ctx, review1, env.dispatcherID, "accountant", "reason"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("reject wrong actor role error = %v, want ErrForbidden", err)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE users SET is_active = FALSE WHERE id = $1`, env.dispatcherID); err != nil {
		t.Fatalf("deactivate dispatcher: %v", err)
	}
	inactiveAcceptErr := env.events.AcceptReview(ctx, review1, env.dispatcherID, "dispatcher", "reason", correctionBytes)
	inactiveRejectErr := env.events.RejectReview(ctx, review1, env.dispatcherID, "dispatcher", "reason")
	if _, err := env.pool.Exec(ctx, `UPDATE users SET is_active = TRUE WHERE id = $1`, env.dispatcherID); err != nil {
		t.Fatalf("reactivate dispatcher: %v", err)
	}
	if !errors.Is(inactiveAcceptErr, ErrForbidden) || !errors.Is(inactiveRejectErr, ErrForbidden) {
		t.Fatalf("inactive dispatcher review errors = accept %v reject %v, want ErrForbidden", inactiveAcceptErr, inactiveRejectErr)
	}
	if err := env.events.AcceptReview(ctx, review1, env.dispatcherID, "dispatcher", "   ", correctionBytes); !errors.Is(err, containers.ErrInvalid) {
		t.Fatalf("accept blank reason error = %v, want containers.ErrInvalid", err)
	}
	if err := env.events.AcceptReview(ctx, review1, env.dispatcherID, "dispatcher", "reason", nil); !errors.Is(err, containers.ErrInvalid) {
		t.Fatalf("accept nil correction error = %v, want containers.ErrInvalid", err)
	}
	if err := env.events.AcceptReview(ctx, review1, env.dispatcherID, "dispatcher", "reason", json.RawMessage(`{}`)); !errors.Is(err, containers.ErrInvalid) {
		t.Fatalf("accept empty object correction error = %v, want containers.ErrInvalid", err)
	}
	for _, forbidden := range []struct {
		field string
		value any
	}{
		{"tech_condition", "ok"},
		{"company_share_minor", int64(0)},
		{"payer", "company"},
		{"cost_minor", int64(0)},
		{"survey_id", int64(1)},
		{"repair_job_id", int64(1)},
		{"result_condition", "ok"},
	} {
		payloadMap := make(map[string]any, len(correction)+1)
		for k, v := range correction {
			payloadMap[k] = v
		}
		payloadMap[forbidden.field] = forbidden.value
		payloadBytes, marshalErr := json.Marshal(payloadMap)
		if marshalErr != nil {
			t.Fatalf("marshal forbidden correction %s: %v", forbidden.field, marshalErr)
		}
		if err := env.events.AcceptReview(ctx, review1, env.dispatcherID, "dispatcher", "reason", payloadBytes); !errors.Is(err, containers.ErrInvalid) || !strings.Contains(err.Error(), forbidden.field) {
			t.Errorf("accept correction with forbidden field %q error = %v, want invalid naming field", forbidden.field, err)
		}
	}
	if err := env.pool.QueryRow(ctx, `SELECT status, reviewed_by, reviewed_at, accepted_event_id FROM event_reviews WHERE id = $1`, review1).Scan(&reviewStatus, &reviewBy, &reviewAt, &acceptedEvent); err != nil {
		t.Fatalf("reload pending review: %v", err)
	}
	if reviewStatus != "pending" || reviewBy != nil || reviewAt != nil || acceptedEvent != nil {
		t.Fatalf("review changed after rejected attempts: %+v", reviewStatus)
	}
	if n := env.countRows(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 1 {
		t.Fatalf("events after forbidden correction attempts = %d, want 1", n)
	}

	reason := "подтверждено диспетчером"
	if err := env.events.AcceptReview(ctx, review1, env.dispatcherID, "dispatcher", reason, correctionBytes); err != nil {
		t.Fatalf("accept review: %v", err)
	}
	var corrID int64
	var corrSeq int
	var corrType, corrSource, corrRef, corrExternal, corrReason string
	var corrPayload []byte
	if err := env.pool.QueryRow(ctx, `
SELECT id, append_seq, event_type, source, COALESCE(source_ref, ''), external_id, reason, payload
FROM container_events WHERE container_id = $1 AND event_type = 'CORRECTION'`, cid).Scan(
		&corrID, &corrSeq, &corrType, &corrSource, &corrRef, &corrExternal, &corrReason, &corrPayload); err != nil {
		t.Fatalf("query correction event: %v", err)
	}
	if corrSeq != 2 || corrType != "CORRECTION" || corrSource != "form" ||
		corrRef != fmt.Sprintf("review:%d", review1) || corrExternal != fmt.Sprintf("review:%d", review1) || corrReason != reason {
		t.Fatalf("correction event = seq=%d type=%q source=%q ref=%q ext=%q reason=%q",
			corrSeq, corrType, corrSource, corrRef, corrExternal, corrReason)
	}
	var corrPayloadObj map[string]any
	if err := json.Unmarshal(corrPayload, &corrPayloadObj); err != nil {
		t.Fatalf("decode correction payload: %v", err)
	}
	if corrPayloadObj["target_event_id"] != float64(origEventID) || corrPayloadObj["load_status"] != "empty" ||
		corrPayloadObj["tech_condition"] != "unknown" {
		t.Fatalf("correction payload = %v", corrPayloadObj)
	}
	if err := env.pool.QueryRow(ctx, `SELECT status, reviewed_by, reviewed_at, reason, accepted_event_id FROM event_reviews WHERE id = $1`, review1).Scan(&reviewStatus, &reviewBy, &reviewAt, &reviewReason, &acceptedEvent); err != nil {
		t.Fatalf("query accepted review: %v", err)
	}
	if reviewStatus != "accepted" || reviewBy == nil || *reviewBy != env.dispatcherID || reviewAt == nil ||
		reviewReason != reason || acceptedEvent == nil || *acceptedEvent != corrID {
		t.Fatalf("accepted review = status=%q by=%v at=%v reason=%q accepted=%v",
			reviewStatus, reviewBy, reviewAt, reviewReason, acceptedEvent)
	}
	acceptedAt := *reviewAt
	afterAccept := eventsProjection{
		LocationMode: "at_facility", FacilityID: &env.facilitySouthID, LastFacilityID: &env.facilitySouthID,
		LocationEventID: &corrID, LoadStatus: "empty", LoadEventID: &corrID,
		TripStatus: "none", TripNumber: "", TripEventID: nil,
		TechCondition: "unknown", Version: 2,
	}
	env.assertProjection(cid, afterAccept)
	if n := env.countRows(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 2 {
		t.Fatalf("events after accept = %d, want 2", n)
	}

	if err := env.events.AcceptReview(ctx, review1, env.dispatcherID, "dispatcher", "changed reason", correctionBytes); err != nil {
		t.Errorf("replay accept with same payload: %v", err)
	}
	for _, payload := range []json.RawMessage{
		nil,
		json.RawMessage(`null`),
		json.RawMessage(`{"load_status":"empty","target_event_id":` + strconv.FormatInt(origEventID, 10) + `,"trip_status":"none","trip_number":"","location_mode":"at_facility","last_facility_id":` + strconv.FormatInt(env.facilitySouthID, 10) + `,"facility_id":` + strconv.FormatInt(env.facilitySouthID, 10) + `}`),
	} {
		if err := env.events.AcceptReview(ctx, review1, env.dispatcherID, "dispatcher", "changed reason", payload); err != nil {
			t.Errorf("replay accept with blank/equivalent payload %s: %v", payload, err)
		}
	}
	for _, payload := range []json.RawMessage{
		json.RawMessage(`{}`),
		json.RawMessage(`{"target_event_id":999999,"load_status":"full"}`),
		json.RawMessage(`{"target_event_id":1,"location_mode":"at_facility","facility_id":1,"last_facility_id":1,"load_status":"empty","trip_status":"none","trip_number":"","tech_condition":"ok"}`),
		json.RawMessage(`{`),
	} {
		if err := env.events.AcceptReview(ctx, review1, env.dispatcherID, "dispatcher", "changed reason", payload); !errors.Is(err, containers.ErrReviewDecided) {
			t.Errorf("replay accept with different payload %s error = %v, want containers.ErrReviewDecided", payload, err)
		}
	}
	if err := env.pool.QueryRow(ctx, `SELECT status, reviewed_by, reviewed_at, reason, accepted_event_id FROM event_reviews WHERE id = $1`, review1).Scan(&reviewStatus, &reviewBy, &reviewAt, &reviewReason, &acceptedEvent); err != nil {
		t.Fatalf("reload accepted review: %v", err)
	}
	if reviewStatus != "accepted" || reviewBy == nil || *reviewBy != env.dispatcherID || reviewAt == nil ||
		!reviewAt.Equal(acceptedAt) || reviewReason != reason || acceptedEvent == nil || *acceptedEvent != corrID {
		t.Fatalf("review changed on replay accept: status=%q by=%v at=%v accepted=%v", reviewStatus, reviewBy, reviewAt, acceptedEvent)
	}
	if n := env.countRows(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 2 {
		t.Fatalf("events after replay accept = %d, want 2", n)
	}
	if n := env.countRows(`SELECT COALESCE(MAX(append_seq), 0) FROM container_events WHERE container_id = $1`, cid); n != 2 {
		t.Fatalf("max seq after replay accept = %d, want 2", n)
	}
	env.assertProjection(cid, afterAccept)
	conflictIDs := env.batchImportRowIDs(conflictBatchID)
	repeatAccepted, err := env.events.ConfirmEvents(ctx, conflictBatchID, conflictIDs, env.dispatcherID)
	if err != nil {
		t.Fatalf("repeat ConfirmEvents after accept: %v", err)
	}
	if len(repeatAccepted) != 1 || repeatAccepted[0].Status != StatusConflict || repeatAccepted[0].ReviewID == nil ||
		*repeatAccepted[0].ReviewID != review1 || repeatAccepted[0].ReviewStatus != "accepted" {
		t.Fatalf("repeat ConfirmEvents after accept = %+v, want review %d accepted", repeatAccepted, review1)
	}
	if n := env.countRows(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 2 {
		t.Fatalf("events after repeat confirm accept = %d, want 2", n)
	}
	if n := env.countRows(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 1 {
		t.Fatalf("reviews after repeat confirm accept = %d, want 1", n)
	}
	env.assertProjection(cid, afterAccept)
	if err := env.events.RejectReview(ctx, review1, env.dispatcherID, "dispatcher", "reject after accept"); !errors.Is(err, containers.ErrReviewDecided) {
		t.Fatalf("reject after accept error = %v, want containers.ErrReviewDecided", err)
	}
	env.assertProjection(cid, afterAccept)

	conflict2BatchID, conflicts2 := env.stageAndConfirm(ctx, "events-3.xlsx", DefaultEventsProducer, []eventTestRow{{
		containerName: "CSQU3054383", eventType: "GATE_IN", planned: "actual",
		factDate: "2026-12-01", facility: "Терминал Северный", load: "empty", rowID: "r-1",
	}})
	if len(conflicts2) != 1 || conflicts2[0].Status != StatusConflict || conflicts2[0].ReviewID == nil ||
		*conflicts2[0].ReviewID == review1 || conflicts2[0].ReviewStatus != "pending" {
		t.Fatalf("second conflict outcome = %+v", conflicts2)
	}
	review2 := *conflicts2[0].ReviewID
	env.assertProjection(cid, afterAccept)

	if _, err := env.pool.Exec(ctx, `UPDATE users SET is_active = FALSE WHERE id = $1`, env.dispatcherID); err != nil {
		t.Fatalf("deactivate dispatcher 2: %v", err)
	}
	inactiveReject2 := env.events.RejectReview(ctx, review2, env.dispatcherID, "dispatcher", "reason")
	if _, err := env.pool.Exec(ctx, `UPDATE users SET is_active = TRUE WHERE id = $1`, env.dispatcherID); err != nil {
		t.Fatalf("reactivate dispatcher 2: %v", err)
	}
	if !errors.Is(inactiveReject2, ErrForbidden) {
		t.Fatalf("inactive reject error = %v, want ErrForbidden", inactiveReject2)
	}
	if err := env.events.RejectReview(ctx, review2, env.dispatcherID, "dispatcher", "   "); !errors.Is(err, containers.ErrInvalid) {
		t.Fatalf("reject blank reason error = %v, want containers.ErrInvalid", err)
	}
	rejectReason := "дубль отклонён"
	if err := env.events.RejectReview(ctx, review2, env.dispatcherID, "dispatcher", rejectReason); err != nil {
		t.Fatalf("reject review2: %v", err)
	}
	var rejectedAt time.Time
	if err := env.pool.QueryRow(ctx, `SELECT status, reviewed_by, reviewed_at, reason, accepted_event_id FROM event_reviews WHERE id = $1`, review2).Scan(&reviewStatus, &reviewBy, &reviewAt, &reviewReason, &acceptedEvent); err != nil {
		t.Fatalf("query rejected review: %v", err)
	}
	if reviewStatus != "rejected" || reviewBy == nil || *reviewBy != env.dispatcherID || reviewAt == nil ||
		reviewReason != rejectReason || acceptedEvent != nil {
		t.Fatalf("rejected review = status=%q by=%v at=%v reason=%q accepted=%v",
			reviewStatus, reviewBy, reviewAt, reviewReason, acceptedEvent)
	}
	rejectedAt = *reviewAt
	env.assertProjection(cid, afterAccept)
	if n := env.countRows(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 2 {
		t.Fatalf("events after reject = %d, want 2", n)
	}
	for _, reason := range []string{rejectReason, "changed rejection", ""} {
		if err := env.events.RejectReview(ctx, review2, env.dispatcherID, "dispatcher", reason); err != nil {
			t.Errorf("replay reject with reason %q: %v", reason, err)
		}
	}
	if err := env.pool.QueryRow(ctx, `SELECT status, reviewed_at, reason FROM event_reviews WHERE id = $1`, review2).Scan(&reviewStatus, &reviewAt, &reviewReason); err != nil {
		t.Fatalf("reload rejected review: %v", err)
	}
	if reviewStatus != "rejected" || reviewAt == nil || !reviewAt.Equal(rejectedAt) || reviewReason != rejectReason {
		t.Fatalf("review changed on replay reject: status=%q at=%v reason=%q", reviewStatus, reviewAt, reviewReason)
	}
	conflict2IDs := env.batchImportRowIDs(conflict2BatchID)
	repeatRejected, err := env.events.ConfirmEvents(ctx, conflict2BatchID, conflict2IDs, env.dispatcherID)
	if err != nil {
		t.Fatalf("repeat ConfirmEvents after reject: %v", err)
	}
	if len(repeatRejected) != 1 || repeatRejected[0].Status != StatusConflict || repeatRejected[0].ReviewID == nil ||
		*repeatRejected[0].ReviewID != review2 || repeatRejected[0].ReviewStatus != "rejected" {
		t.Fatalf("repeat ConfirmEvents after reject = %+v, want review %d rejected", repeatRejected, review2)
	}
	if n := env.countRows(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 2 {
		t.Fatalf("events after repeat confirm reject = %d, want 2", n)
	}
	if n := env.countRows(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 2 {
		t.Fatalf("reviews after repeat confirm reject = %d, want 2", n)
	}
	env.assertProjection(cid, afterAccept)
	for _, payload := range []json.RawMessage{correctionBytes, nil, json.RawMessage(`{"target_event_id":999999}`)} {
		if err := env.events.AcceptReview(ctx, review2, env.dispatcherID, "dispatcher", "accept after reject", payload); !errors.Is(err, containers.ErrReviewDecided) {
			t.Errorf("accept after reject with %s: %v, want ErrReviewDecided", payload, err)
		}
	}
	env.assertProjection(cid, afterAccept)
	if n := env.countRows(`SELECT COALESCE(MAX(append_seq), 0) FROM container_events WHERE container_id = $1`, cid); n != 2 {
		t.Fatalf("max seq after reject flow = %d, want 2", n)
	}
}

func TestConfirmEventsDispatcherCorrectionFieldsAndTechPreservation(t *testing.T) {
	env := newEventsTestEnv(t)
	ctx := context.Background()
	cid := env.createContainer("CSQU3054383")
	_, created := env.stageAndConfirm(ctx, "fields-1.xlsx", DefaultEventsProducer, []eventTestRow{{
		containerName: "CSQU3054383", eventType: "GATE_IN", planned: "actual",
		factDate: "2026-12-01", facility: "Терминал Северный", load: "full", rowID: "fields-1",
	}})
	if len(created) != 1 || created[0].EventID == nil {
		t.Fatalf("initial created outcome = %+v", created)
	}
	origEventID := *created[0].EventID
	_, extraEvents := env.stageAndConfirm(ctx, "fields-extra.xlsx", DefaultEventsProducer, []eventTestRow{{
		containerName: "CSQU3054383", eventType: "GATE_OUT", planned: "actual",
		factDate: "2026-12-02", reason: "выезд перед коррекцией", rowID: "fields-extra",
	}})
	if len(extraEvents) != 1 || extraEvents[0].Status != StatusCreated || extraEvents[0].EventID == nil {
		t.Fatalf("extra same-container event outcome = %+v", extraEvents)
	}
	extraEventID := *extraEvents[0].EventID
	techPayload, err := json.Marshal(domain.InventoryConfirmedPayload{
		LocationMode:   "at_facility",
		FacilityID:     &env.facilityNorthID,
		LastFacilityID: &env.facilityNorthID,
		LoadStatus:     "full",
		TripStatus:     "none",
		TripNumber:     "",
		TechCondition:  "damaged",
	})
	if err != nil {
		t.Fatalf("marshal tech fixture payload: %v", err)
	}
	techFact := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	var techEventID int64
	gateway := containers.NewGateway(env.pool, env.store)
	if err := gateway.WithCommand(ctx, cid, containers.Actor{ID: env.dispatcherID, Role: "dispatcher"}, func(tx *containers.Tx, locked containers.Container) error {
		id, _, appendErr := env.store.AppendEvent(ctx, tx, locked.ID, env.dispatcherID, "form", "form:tech", "form:tech-damage", domain.Event{
			Type:     domain.EventInventoryConfirmed,
			Planned:  domain.Actual,
			FactDate: techFact,
			DateOnly: true,
			Reason:   "tech damage fixture",
			Payload:  techPayload,
		})
		techEventID = id
		return appendErr
	}); err != nil {
		t.Fatalf("append tech fixture event: %v", err)
	}
	before, ok := env.projection(cid)
	if !ok {
		t.Fatal("projection missing after tech condition setup")
	}
	if before.TechCondition != "damaged" || before.TechEventID == nil || *before.TechEventID != techEventID ||
		before.TechAt == nil || !before.TechAt.Equal(techFact) {
		t.Fatalf("tech provenance fixture = %+v, want event %d at %v", before, techEventID, techFact)
	}

	_, conflicts := env.stageAndConfirm(ctx, "fields-2.xlsx", DefaultEventsProducer, []eventTestRow{{
		containerName: "CSQU3054383", eventType: "GATE_IN", planned: "actual",
		factDate: "2026-12-01", facility: "Терминал Южный", load: "empty", rowID: "fields-1",
	}})
	if len(conflicts) != 1 || conflicts[0].Status != StatusConflict || conflicts[0].ReviewID == nil ||
		conflicts[0].ReviewStatus != "pending" {
		t.Fatalf("conflict outcome = %+v", conflicts)
	}
	reviewID := *conflicts[0].ReviewID
	base := map[string]any{
		"target_event_id":  origEventID,
		"location_mode":    "at_facility",
		"facility_id":      env.facilitySouthID,
		"last_facility_id": env.facilitySouthID,
		"load_status":      "empty",
		"trip_status":      "none",
		"trip_number":      "",
	}

	assertUnchanged := func(stage string) {
		t.Helper()
		var status string
		var reviewedBy *int64
		var reviewedAt *time.Time
		var acceptedEvent *int64
		if err := env.pool.QueryRow(ctx, `
SELECT status, reviewed_by, reviewed_at, accepted_event_id
FROM event_reviews WHERE id = $1`, reviewID).Scan(&status, &reviewedBy, &reviewedAt, &acceptedEvent); err != nil {
			t.Fatalf("%s: load review: %v", stage, err)
		}
		if status != "pending" || reviewedBy != nil || reviewedAt != nil || acceptedEvent != nil {
			t.Fatalf("%s: review changed: status=%q by=%v at=%v accepted=%v", stage, status, reviewedBy, reviewedAt, acceptedEvent)
		}
		if n := env.countRows(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 3 {
			t.Fatalf("%s: events = %d, want 3", stage, n)
		}
		if n := env.countRows(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 1 {
			t.Fatalf("%s: reviews = %d, want 1", stage, n)
		}
		env.assertProjection(cid, before)
	}

	for _, forbidden := range []struct {
		field string
		value any
	}{
		{"tech_condition", "ok"},
		{"company_share_minor", int64(0)},
		{"payer", "company"},
		{"cost_minor", int64(0)},
		{"survey_id", int64(1)},
		{"repair_job_id", int64(1)},
		{"result_condition", "ok"},
	} {
		payloadMap := make(map[string]any, len(base)+1)
		for k, v := range base {
			payloadMap[k] = v
		}
		payloadMap[forbidden.field] = forbidden.value
		payloadBytes, marshalErr := json.Marshal(payloadMap)
		if marshalErr != nil {
			t.Fatalf("marshal forbidden field %s: %v", forbidden.field, marshalErr)
		}
		if err := env.events.AcceptReview(ctx, reviewID, env.dispatcherID, "dispatcher", "reason", payloadBytes); !errors.Is(err, containers.ErrInvalid) || !strings.Contains(err.Error(), forbidden.field) {
			t.Fatalf("forbidden field %q error = %v, want invalid naming field", forbidden.field, err)
		}
		assertUnchanged("forbidden field " + forbidden.field)
	}

	invalidPayloads := []json.RawMessage{
		nil,
		json.RawMessage(``),
		json.RawMessage(`{`),
		json.RawMessage(`[]`),
		json.RawMessage(`{}`),
		json.RawMessage(`{"location_mode":"at_facility","facility_id":1,"load_status":"empty","trip_status":"none"}`),
		json.RawMessage(`{"target_event_id":0,"location_mode":"at_facility","facility_id":1,"load_status":"empty","trip_status":"none"}`),
		json.RawMessage(`{"target_event_id":"1","location_mode":"at_facility","facility_id":1,"load_status":"empty","trip_status":"none"}`),
		json.RawMessage(`{"target_event_id":1.5,"location_mode":"at_facility","facility_id":1,"load_status":"empty","trip_status":"none"}`),
		json.RawMessage(`{"target_event_id":1,"location_mode":"at_facility","facility_id":1,"load_status":"empty","trip_status":"none"} trailing`),
	}
	for i, payload := range invalidPayloads {
		if err := env.events.AcceptReview(ctx, reviewID, env.dispatcherID, "dispatcher", "reason", payload); !errors.Is(err, containers.ErrInvalid) {
			t.Fatalf("invalid correction payload[%d] %q error = %v, want containers.ErrInvalid", i, payload, err)
		}
		assertUnchanged(fmt.Sprintf("invalid payload %d", i))
	}

	env.createContainer("CSQU3050080")
	_, other := env.stageAndConfirm(ctx, "fields-other.xlsx", DefaultEventsProducer, []eventTestRow{{
		containerName: "CSQU3050080", eventType: "GATE_IN", planned: "actual",
		factDate: "2026-12-01", facility: "Терминал Северный", load: "full", rowID: "fields-other",
	}})
	if len(other) != 1 || other[0].EventID == nil {
		t.Fatalf("other container outcome = %+v", other)
	}
	base["target_event_id"] = *other[0].EventID
	foreignTarget, err := json.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	if err := env.events.AcceptReview(ctx, reviewID, env.dispatcherID, "dispatcher", "foreign target", foreignTarget); !errors.Is(err, containers.ErrInvalid) {
		t.Fatalf("correction targeting another container error = %v, want containers.ErrInvalid", err)
	}
	assertUnchanged("foreign target")
	base["target_event_id"] = extraEventID
	nonSourceTarget, err := json.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	if err := env.events.AcceptReview(ctx, reviewID, env.dispatcherID, "dispatcher", "non-source target", nonSourceTarget); !errors.Is(err, containers.ErrInvalid) {
		t.Fatalf("correction targeting another container event error = %v, want containers.ErrInvalid", err)
	}
	assertUnchanged("non-source target")
	base["target_event_id"] = origEventID

	allowedBytes, err := json.Marshal(base)
	if err != nil {
		t.Fatalf("marshal allowed correction: %v", err)
	}
	if err := env.events.AcceptReview(ctx, reviewID, env.dispatcherID, "dispatcher", "movement correction", allowedBytes); err != nil {
		t.Fatalf("AcceptReview movement correction: %v", err)
	}
	var corrID int64
	var corrPayload []byte
	if err := env.pool.QueryRow(ctx, `
SELECT id, payload FROM container_events WHERE container_id = $1 AND event_type = 'CORRECTION'`, cid).Scan(&corrID, &corrPayload); err != nil {
		t.Fatalf("query correction event: %v", err)
	}
	var corrPayloadObj map[string]any
	if err := json.Unmarshal(corrPayload, &corrPayloadObj); err != nil {
		t.Fatalf("decode correction payload: %v", err)
	}
	if corrPayloadObj["target_event_id"] != float64(origEventID) {
		t.Fatalf("correction target_event_id = %v, want original event %d", corrPayloadObj["target_event_id"], origEventID)
	}
	if corrPayloadObj["tech_condition"] != "damaged" {
		t.Fatalf("correction payload tech_condition = %v, want preserved damaged", corrPayloadObj["tech_condition"])
	}
	for _, key := range []string{"company_share_minor", "payer", "cost_minor", "survey_id", "repair_job_id", "result_condition"} {
		if _, exists := corrPayloadObj[key]; exists {
			t.Fatalf("correction payload unexpectedly contains %q: %v", key, corrPayloadObj)
		}
	}
	after := eventsProjection{
		LocationMode: "at_facility", FacilityID: &env.facilitySouthID, LastFacilityID: &env.facilitySouthID,
		LocationEventID: &corrID, LoadStatus: "empty", LoadEventID: &corrID,
		TripStatus: "none", TripNumber: "", TripEventID: before.TripEventID,
		TechCondition: "damaged", TechEventID: before.TechEventID, TechAt: before.TechAt,
		Version: before.Version + 1,
	}
	env.assertProjection(cid, after)
	if n := env.countRows(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 4 {
		t.Fatalf("events after movement correction = %d, want 4", n)
	}
	gotAfter, ok := env.projection(cid)
	if !ok {
		t.Fatal("projection missing after movement correction")
	}
	// T5 preserves tech provenance for movement-only correction: exact equality
	// with pre-correction tech_event_id/tech_at, not the correction event.
	if !eventsInt64PtrEqual(gotAfter.TechEventID, before.TechEventID) || !eventsTimePtrEqual(gotAfter.TechAt, before.TechAt) {
		t.Fatalf("movement-only correction changed tech provenance: before event=%v at=%v; after event=%v at=%v",
			before.TechEventID, before.TechAt, gotAfter.TechEventID, gotAfter.TechAt)
	}
	mismatch, err := env.store.RebuildAndCompare(ctx, cid)
	if err != nil || mismatch {
		t.Fatalf("RebuildAndCompare after correction = %v, %v, want false, nil", mismatch, err)
	}
	futureDate := time.Now().UTC().Add(48 * time.Hour).Format("2006-01-02")
	_, lateOutcomes := env.stageAndConfirm(ctx, "fields-after.xlsx", DefaultEventsProducer, []eventTestRow{{
		containerName: "CSQU3054383", eventType: "GATE_OUT", planned: "actual",
		factDate: futureDate, reason: "выезд после коррекции", rowID: "fields-after",
	}})
	if len(lateOutcomes) != 1 || lateOutcomes[0].Status != StatusCreated || lateOutcomes[0].EventID == nil {
		t.Fatalf("late-check after correction outcome = %+v, want created", lateOutcomes)
	}
	mismatch, err = env.store.RebuildAndCompare(ctx, cid)
	if err != nil || mismatch {
		t.Fatalf("RebuildAndCompare after late-check flow = %v, %v, want false, nil", mismatch, err)
	}
}

func TestConfirmEventsAuthorizationAndBatchValidation(t *testing.T) {
	env := newEventsTestEnv(t)
	ctx := context.Background()
	env.createContainer("CSQU3054383")
	data := buildEventsWorkbook(t, "События", eventWorkbookRows(eventTestRow{
		containerName: "CSQU3054383", eventType: "GATE_OUT", planned: "actual",
		factDate: "2026-12-01", rowID: "auth-1",
	}))
	rows := parseEventsWorkbook(t, data)
	hash := sha256Hex(data)

	for _, authorID := range []int64{env.leaseManagerID, env.terminalWorkerID, env.accountantID, 999999} {
		if _, err := env.events.StageEvents(ctx, "forbidden.xlsx", hash, DefaultEventsProducer, rows, authorID); !errors.Is(err, ErrForbidden) {
			t.Fatalf("StageEvents(author=%d) error = %v, want ErrForbidden", authorID, err)
		}
	}
	for _, sha := range []string{"", "abc", strings.Repeat("a", 63), strings.Repeat("g", 64)} {
		if _, err := env.events.StageEvents(ctx, "bad.xlsx", sha, DefaultEventsProducer, rows, env.dispatcherID); !errors.Is(err, ErrInvalidFileHash) {
			t.Fatalf("StageEvents(sha=%q) error = %v, want ErrInvalidFileHash", sha, err)
		}
	}
	for _, producer := range []string{"", "   ", "bad:producer", ":leading", "-leading", "has space", strings.Repeat("a", 65)} {
		if _, err := env.events.StageEvents(ctx, "producer.xlsx", hash, producer, rows, env.dispatcherID); !errors.Is(err, ErrInvalidProducer) {
			t.Fatalf("StageEvents(producer=%q) error = %v, want ErrInvalidProducer", producer, err)
		}
	}
	badRows := []EventRow{rows[0]}
	badRows[0].Status = StatusCreated
	if _, err := env.events.StageEvents(ctx, "bad-status.xlsx", hash, DefaultEventsProducer, badRows, env.dispatcherID); err == nil {
		t.Fatal("StageEvents(unsupported status) error = nil, want error")
	}
	if n := env.countRows(`SELECT count(*) FROM import_batches`); n != 0 {
		t.Fatalf("batches after rejected stages = %d, want 0", n)
	}

	batch1, err := env.events.StageEvents(ctx, "batch1.xlsx", hash, DefaultEventsProducer, rows, env.dispatcherID)
	if err != nil {
		t.Fatalf("StageEvents batch1: %v", err)
	}
	batch2, err := env.events.StageEvents(ctx, "batch2.xlsx", hash, DefaultEventsProducer, rows, env.dispatcherID)
	if err != nil {
		t.Fatalf("StageEvents batch2: %v", err)
	}
	ids1 := env.batchImportRowIDs(batch1)
	ids2 := env.batchImportRowIDs(batch2)
	if len(ids1) != 1 || len(ids2) != 1 {
		t.Fatalf("batch ids = %v / %v", ids1, ids2)
	}

	staged, err := env.events.EventsBatchRows(ctx, batch1, env.dispatcherID)
	if err != nil {
		t.Fatalf("EventsBatchRows: %v", err)
	}
	if len(staged) != 1 || staged[0].RowID != ids1[0] || staged[0].RowNo != 2 ||
		staged[0].ContainerNumberRaw != "CSQU3054383" || staged[0].SourceRowID != "auth-1" ||
		staged[0].Status != StatusOK || staged[0].Processed {
		t.Fatalf("staged rows = %+v", staged)
	}
	if _, err := env.events.EventsBatchRows(ctx, batch1, env.leaseManagerID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("EventsBatchRows(non-dispatcher) error = %v, want ErrForbidden", err)
	}
	if _, err := env.events.EventsBatchRows(ctx, 999999, env.dispatcherID); !errors.Is(err, ErrBatchNotFound) {
		t.Fatalf("EventsBatchRows(unknown batch) error = %v, want ErrBatchNotFound", err)
	}

	var registryBatchID int64
	if err := env.pool.QueryRow(ctx, `INSERT INTO import_batches (kind, file_name, file_sha256, sheet_name, profile, uploaded_by) VALUES ('registry', 'registry.xlsx', $1, '', '{}'::jsonb, $2) RETURNING id`, strings.Repeat("b", 64), env.dispatcherID).Scan(&registryBatchID); err != nil {
		t.Fatalf("insert registry batch: %v", err)
	}
	if _, err := env.events.EventsBatchRows(ctx, registryBatchID, env.dispatcherID); !errors.Is(err, ErrBatchKind) {
		t.Fatalf("EventsBatchRows(registry batch) error = %v, want ErrBatchKind", err)
	}
	if _, err := env.events.ConfirmEvents(ctx, registryBatchID, nil, env.dispatcherID); !errors.Is(err, ErrBatchKind) {
		t.Fatalf("ConfirmEvents(registry batch) error = %v, want ErrBatchKind", err)
	}
	if _, err := env.events.ConfirmEvents(ctx, 999999, ids1, env.dispatcherID); !errors.Is(err, ErrBatchNotFound) {
		t.Fatalf("ConfirmEvents(unknown batch) error = %v, want ErrBatchNotFound", err)
	}
	for _, authorID := range []int64{env.leaseManagerID, env.terminalWorkerID, env.accountantID, 999999} {
		outcomes, err := env.events.ConfirmEvents(ctx, batch1, ids1, authorID)
		if !errors.Is(err, ErrForbidden) || len(outcomes) != 0 {
			t.Fatalf("ConfirmEvents(author=%d) outcomes=%+v err=%v, want ErrForbidden", authorID, outcomes, err)
		}
	}
	if _, err := env.pool.Exec(ctx, `UPDATE users SET is_active = FALSE WHERE id = $1`, env.dispatcherID); err != nil {
		t.Fatalf("deactivate dispatcher: %v", err)
	}
	inactiveStageErr := func() error {
		_, err := env.events.StageEvents(ctx, "inactive.xlsx", hash, DefaultEventsProducer, rows, env.dispatcherID)
		return err
	}()
	inactiveConfirmErr := func() error {
		_, err := env.events.ConfirmEvents(ctx, batch1, ids1, env.dispatcherID)
		return err
	}()
	if _, err := env.pool.Exec(ctx, `UPDATE users SET is_active = TRUE WHERE id = $1`, env.dispatcherID); err != nil {
		t.Fatalf("reactivate dispatcher: %v", err)
	}
	if !errors.Is(inactiveStageErr, ErrForbidden) || !errors.Is(inactiveConfirmErr, ErrForbidden) {
		t.Fatalf("inactive dispatcher stage=%v confirm=%v, want ErrForbidden", inactiveStageErr, inactiveConfirmErr)
	}
	if _, err := env.events.ConfirmEvents(ctx, batch1, []int64{999999}, env.dispatcherID); !errors.Is(err, ErrRowNotInBatch) {
		t.Fatalf("ConfirmEvents(unknown row) error = %v, want ErrRowNotInBatch", err)
	}
	if _, err := env.events.ConfirmEvents(ctx, batch1, []int64{ids2[0]}, env.dispatcherID); !errors.Is(err, ErrRowNotInBatch) {
		t.Fatalf("ConfirmEvents(foreign row) error = %v, want ErrRowNotInBatch", err)
	}
	if n := env.countRows(`SELECT count(*) FROM container_events WHERE container_id IS NOT NULL`); n != 0 {
		t.Fatalf("events after forbidden/invalid confirms = %d, want 0", n)
	}
	if n := env.countRows(`SELECT count(*) FROM import_rows WHERE batch_id = $1 AND processed_at IS NOT NULL`, batch1); n != 0 {
		t.Fatalf("processed rows after forbidden confirms = %d, want 0", n)
	}

	outcomes, err := env.events.ConfirmEvents(ctx, batch1, ids1, env.dispatcherID)
	if err != nil {
		t.Fatalf("ConfirmEvents batch1: %v", err)
	}
	if len(outcomes) != 1 || outcomes[0].Status != StatusCreated || outcomes[0].EventID == nil {
		t.Fatalf("batch1 outcomes = %+v", outcomes)
	}
}

func TestEventsBatchBelongsToUploader(t *testing.T) {
	env := newEventsTestEnv(t)
	ctx := context.Background()
	env.createContainer("CSQU3054383")
	batchID, _, _ := env.stageEventsRows(ctx, "owned.xlsx", DefaultEventsProducer, []eventTestRow{{
		containerName: "CSQU3054383", eventType: "GATE_OUT", planned: "actual",
		factDate: "2026-12-01", rowID: "owned-1",
	}})
	ids := env.batchImportRowIDs(batchID)
	var otherID int64
	if err := env.pool.QueryRow(ctx, `
INSERT INTO users (username, password_hash, role)
SELECT 'other_dispatcher', password_hash, 'dispatcher' FROM users WHERE id = $1
RETURNING id`, env.dispatcherID).Scan(&otherID); err != nil {
		t.Fatalf("insert second dispatcher: %v", err)
	}
	t.Cleanup(func() {
		if _, err := env.pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, otherID); err != nil {
			t.Errorf("remove second dispatcher: %v", err)
		}
	})
	t.Run("preview", func(t *testing.T) {
		if rows, err := env.events.EventsBatchRows(ctx, batchID, otherID); !errors.Is(err, ErrForbidden) || len(rows) != 0 {
			t.Errorf("another dispatcher's preview returned %d rows, error = %v; want ErrForbidden and no rows", len(rows), err)
		}
	})
	t.Run("confirm", func(t *testing.T) {
		if outcomes, err := env.events.ConfirmEvents(ctx, batchID, ids, otherID); !errors.Is(err, ErrForbidden) || len(outcomes) != 0 {
			t.Errorf("another dispatcher's confirm returned %d outcomes, error = %v; want ErrForbidden and no outcomes", len(outcomes), err)
		}
	})
	if n := env.countRows(`SELECT count(*) FROM import_rows WHERE batch_id = $1 AND processed_at IS NOT NULL`, batchID); n != 0 {
		t.Errorf("processed rows after denied confirmation = %d, want 0", n)
	}
}

func TestConfirmEventsMissingContainerFacilityAndInvalidRows(t *testing.T) {
	env := newEventsTestEnv(t)
	ctx := context.Background()
	cid := env.createContainer("CSQU3054383")
	rows := []eventTestRow{
		{containerName: "CSQU3050080", eventType: "GATE_IN", planned: "actual", factDate: "2026-12-01", facility: "Терминал Северный", load: "full", rowID: "miss-1"},
		{containerName: "CSQU3054383", eventType: "GATE_IN", planned: "actual", factDate: "2026-12-02", facility: "Неизвестная площадка", load: "full", rowID: "fac-1"},
		{containerName: "CSQU3054383", eventType: "LEASE_ISSUED", planned: "actual", factDate: "2026-12-03", rowID: "lease-1"},
		{containerName: "CSQU3054383", eventType: "UNKNOWN_EVENT", planned: "actual", factDate: "2026-12-03", rowID: "unk-1"},
		{containerName: "CSQU3054384", eventType: "GATE_OUT", planned: "actual", factDate: "2026-12-03", rowID: "bad-1"},
		{containerName: "CSQU3054383", eventType: "GATE_OUT", planned: "actual", factDate: "2026-12-04", rowID: "out-1"},
	}
	batchID, parsed, _ := env.stageEventsRows(ctx, "mixed.xlsx", DefaultEventsProducer, rows)
	wantParse := []string{StatusOK, StatusOK, StatusInvalid, StatusError, StatusError, StatusOK}
	for i, want := range wantParse {
		if parsed[i].Status != want {
			t.Fatalf("parse row[%d] = %q (%+v), want %q", i, parsed[i].Status, parsed[i], want)
		}
	}
	ids := env.batchImportRowIDs(batchID)
	reversed := make([]int64, len(ids))
	for i := range ids {
		reversed[i] = ids[len(ids)-1-i]
	}
	outcomes, err := env.events.ConfirmEvents(ctx, batchID, reversed, env.dispatcherID)
	if err != nil {
		t.Fatalf("ConfirmEvents mixed: %v", err)
	}
	if len(outcomes) != 6 {
		t.Fatalf("outcomes len = %d, want 6", len(outcomes))
	}
	wantStatuses := []string{StatusInvalid, StatusInvalid, StatusInvalid, StatusError, StatusError, StatusCreated}
	for i, want := range wantStatuses {
		if outcomes[i].RowNo != i+2 || outcomes[i].Status != want {
			t.Fatalf("outcome[%d] = %+v, want row %d status %q", i, outcomes[i], i+2, want)
		}
	}
	if !strings.Contains(outcomes[0].Reason, "нет в реестре") || outcomes[0].ContainerID != nil || outcomes[0].EventID != nil {
		t.Fatalf("missing container outcome = %+v", outcomes[0])
	}
	if outcomes[1].Reason == "" || outcomes[1].ContainerID == nil || *outcomes[1].ContainerID != cid || outcomes[1].EventID != nil {
		t.Fatalf("missing facility outcome = %+v", outcomes[1])
	}
	if outcomes[2].Reason == "" || outcomes[2].EventID != nil || outcomes[3].Reason == "" ||
		outcomes[4].Reason == "" || !strings.Contains(outcomes[4].Reason, "контрольная") {
		t.Fatalf("invalid/error outcomes = %+v %+v %+v", outcomes[2], outcomes[3], outcomes[4])
	}
	if outcomes[5].EventID == nil || outcomes[5].ContainerID == nil || *outcomes[5].ContainerID != cid {
		t.Fatalf("created outcome = %+v", outcomes[5])
	}
	if n := env.countRows(`SELECT count(*) FROM containers`); n != 1 {
		t.Fatalf("containers count = %d, want 1 (no auto-create)", n)
	}
	if n := env.countRows(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 1 {
		t.Fatalf("events count = %d, want 1", n)
	}
	if n := env.countRows(`SELECT count(*) FROM event_reviews`); n != 0 {
		t.Fatalf("reviews count = %d, want 0", n)
	}

	eventID := *outcomes[5].EventID
	var eventType, externalID string
	var seq int
	if err := env.pool.QueryRow(ctx, `SELECT append_seq, event_type, external_id FROM container_events WHERE id = $1`, eventID).Scan(&seq, &eventType, &externalID); err != nil {
		t.Fatalf("query created event: %v", err)
	}
	if seq != 1 || eventType != "GATE_OUT" || externalID != "excel-v1:out-1" {
		t.Fatalf("created event = seq=%d type=%q ext=%q", seq, eventType, externalID)
	}
	env.assertProjection(cid, eventsProjection{
		LocationMode: "in_transit", FacilityID: nil, LastFacilityID: nil,
		LocationEventID: &eventID, LoadStatus: "unknown", LoadEventID: nil,
		TripStatus: "none", TripNumber: "", TripEventID: nil,
		TechCondition: "unknown", Version: 1,
	})
	var confirmedBy *int64
	var confirmedAt *time.Time
	if err := env.pool.QueryRow(ctx, `SELECT confirmed_by, confirmed_at FROM import_batches WHERE id = $1`, batchID).Scan(&confirmedBy, &confirmedAt); err != nil {
		t.Fatalf("query batch: %v", err)
	}
	if confirmedBy == nil || *confirmedBy != env.dispatcherID || confirmedAt == nil {
		t.Fatalf("batch confirmed_by=%v confirmed_at=%v", confirmedBy, confirmedAt)
	}
	replay, err := env.events.ConfirmEvents(ctx, batchID, reversed, env.dispatcherID)
	if err != nil {
		t.Fatalf("replay ConfirmEvents: %v", err)
	}
	if len(replay) != len(outcomes) {
		t.Fatalf("replay outcomes len = %d, want %d", len(replay), len(outcomes))
	}
	for i := range outcomes {
		a, b := outcomes[i], replay[i]
		if a.RowID != b.RowID || a.RowNo != b.RowNo || a.Status != b.Status || a.Reason != b.Reason ||
			!eventsInt64PtrEqual(a.ContainerID, b.ContainerID) || !eventsInt64PtrEqual(a.EventID, b.EventID) ||
			!eventsInt64PtrEqual(a.ReviewID, b.ReviewID) {
			t.Fatalf("replay outcome[%d] = %+v, want %+v", i, b, a)
		}
	}
	if n := env.countRows(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 1 {
		t.Fatalf("events after replay = %d, want 1", n)
	}
}

func TestConfirmEventsSequencePartialResumeAndReplay(t *testing.T) {
	env := newEventsTestEnv(t)
	ctx := context.Background()
	cid := env.createContainer("CSQU3054383")
	rows := []eventTestRow{
		{containerName: "CSQU3054383", eventType: "GATE_IN", planned: "actual", factDate: "2026-12-01", facility: "Терминал Северный", load: "full", rowID: "seq-1"},
		{containerName: "CSQU3054383", eventType: "TRIP_ASSIGNED", planned: "planned", factDate: "2026-12-02", trip: "TRIP-2048", rowID: "seq-2"},
		{containerName: "CSQU3054383", eventType: "TRIP_RELEASED", planned: "actual", factDate: "2026-12-03", trip: "TRIP-2048", reason: "Перевозка отменена", rowID: "seq-3"},
		{containerName: "CSQU3054383", eventType: "GATE_IN", planned: "actual", factDate: "2026-12-04", facility: "Терминал Южный", load: "empty", rowID: "seq-4"},
		{containerName: "CSQU3054383", eventType: "GATE_OUT", planned: "actual", factDate: "2026-12-05", reason: "выезд", rowID: "seq-5"},
	}
	batchID, _, _ := env.stageEventsRows(ctx, "sequence.xlsx", DefaultEventsProducer, rows)
	ids := env.batchImportRowIDs(batchID)
	if len(ids) != 5 {
		t.Fatalf("batch ids len = %d, want 5", len(ids))
	}

	part1, err := env.events.ConfirmEvents(ctx, batchID, []int64{ids[1], ids[0]}, env.dispatcherID)
	if err != nil {
		t.Fatalf("partial ConfirmEvents: %v", err)
	}
	if len(part1) != 5 || part1[0].RowNo != 2 || part1[1].RowNo != 3 ||
		part1[0].Status != StatusCreated || part1[1].Status != StatusCreated ||
		part1[0].EventID == nil || part1[1].EventID == nil {
		t.Fatalf("partial outcomes = %+v", part1)
	}
	for i, outcome := range part1[2:] {
		if outcome.RowID != ids[i+2] || outcome.RowNo != i+4 || outcome.Status != StatusNotProcessed || outcome.EventID != nil {
			t.Errorf("partial unselected outcome = %+v, want not_processed for row %d", outcome, i+4)
		}
	}
	if n := env.countRows(`SELECT count(*) FROM import_rows WHERE batch_id = $1 AND processed_at IS NULL AND status = 'ok'`, batchID); n != 3 {
		t.Errorf("unprocessed staged rows after partial confirm = %d, want 3", n)
	}
	e1, e2 := *part1[0].EventID, *part1[1].EventID
	env.assertProjection(cid, eventsProjection{
		LocationMode: "at_facility", FacilityID: &env.facilityNorthID, LastFacilityID: &env.facilityNorthID,
		LocationEventID: &e1, LoadStatus: "full", LoadEventID: &e1,
		TripStatus: "active", TripNumber: "TRIP-2048", TripEventID: &e2,
		TechCondition: "unknown", Version: 2,
	})
	var confirmedBy *int64
	var confirmedAt *time.Time
	if err := env.pool.QueryRow(ctx, `SELECT confirmed_by, confirmed_at FROM import_batches WHERE id = $1`, batchID).Scan(&confirmedBy, &confirmedAt); err != nil {
		t.Fatalf("query partial batch: %v", err)
	}
	if confirmedBy != nil || confirmedAt != nil {
		t.Fatalf("partial batch confirmed_by=%v confirmed_at=%v, want nil", confirmedBy, confirmedAt)
	}

	part2, err := env.events.ConfirmEvents(ctx, batchID, []int64{ids[4], ids[3], ids[2]}, env.dispatcherID)
	if err != nil {
		t.Fatalf("resume ConfirmEvents: %v", err)
	}
	if len(part2) != 5 {
		t.Fatalf("resume outcomes = %+v", part2)
	}
	for i, outcome := range part2 {
		if outcome.RowID != ids[i] || outcome.RowNo != i+2 {
			t.Errorf("resume outcome[%d] = %+v, want row %d", i, outcome, i+2)
		}
		if i < 2 {
			if outcome.Status != StatusNotProcessed || outcome.EventID != nil {
				t.Errorf("resume outcome[%d] = %+v, want not_processed for unselected row", i, outcome)
			}
		} else if outcome.Status != StatusCreated || outcome.EventID == nil {
			t.Fatalf("resume outcome[%d] = %+v, want created", i, outcome)
		}
	}
	e3, e4, e5 := *part2[2].EventID, *part2[3].EventID, *part2[4].EventID

	eventRows, err := env.pool.Query(ctx, `
SELECT append_seq, event_type, planned_or_actual, fact_date, date_only, external_id, reason, payload
FROM container_events WHERE container_id = $1 ORDER BY append_seq`, cid)
	if err != nil {
		t.Fatalf("query events: %v", err)
	}
	defer eventRows.Close()
	type storedEvent struct {
		seq      int
		typ      string
		planned  string
		factDate time.Time
		dateOnly bool
		external string
		reason   string
		payload  map[string]any
	}
	var stored []storedEvent
	for eventRows.Next() {
		var item storedEvent
		var payloadBytes []byte
		if err := eventRows.Scan(&item.seq, &item.typ, &item.planned, &item.factDate, &item.dateOnly, &item.external, &item.reason, &payloadBytes); err != nil {
			t.Fatalf("scan event: %v", err)
		}
		if err := json.Unmarshal(payloadBytes, &item.payload); err != nil {
			t.Fatalf("decode event payload: %v", err)
		}
		stored = append(stored, item)
	}
	if err := eventRows.Err(); err != nil {
		t.Fatalf("iterate events: %v", err)
	}
	if len(stored) != 5 {
		t.Fatalf("stored event count = %d, want 5", len(stored))
	}
	wantTypes := []string{"GATE_IN", "TRIP_ASSIGNED", "TRIP_RELEASED", "GATE_IN", "GATE_OUT"}
	for i, item := range stored {
		if item.seq != i+1 || item.typ != wantTypes[i] || item.external != fmt.Sprintf("excel-v1:seq-%d", i+1) {
			t.Fatalf("event[%d] = %+v, want seq %d type %q", i, item, i+1, wantTypes[i])
		}
		if !item.dateOnly || !item.factDate.Equal(time.Date(2026, 12, i+1, 0, 0, 0, 0, time.UTC)) {
			t.Fatalf("event[%d] fact = %v dateOnly=%v, want 2026-12-%02d date-only", i, item.factDate, item.dateOnly, i+1)
		}
	}
	if stored[0].payload["facility_id"] != float64(env.facilityNorthID) || stored[0].payload["load_status"] != "full" {
		t.Fatalf("event1 payload = %v", stored[0].payload)
	}
	if stored[1].payload["trip_number"] != "TRIP-2048" || stored[2].payload["trip_number"] != "TRIP-2048" ||
		stored[2].reason != "Перевозка отменена" {
		t.Fatalf("trip events = %+v / %+v", stored[1], stored[2])
	}
	if stored[3].payload["facility_id"] != float64(env.facilitySouthID) || stored[3].payload["load_status"] != "empty" {
		t.Fatalf("event4 payload = %v", stored[3].payload)
	}
	if len(stored[4].payload) != 0 || stored[4].reason != "выезд" {
		t.Fatalf("event5 = %+v", stored[4])
	}

	wantFinal := eventsProjection{
		LocationMode: "in_transit", FacilityID: nil, LastFacilityID: &env.facilitySouthID,
		LocationEventID: &e5, LoadStatus: "empty", LoadEventID: &e4,
		TripStatus: "none", TripNumber: "", TripEventID: &e3,
		TechCondition: "unknown", Version: 5,
	}
	env.assertProjection(cid, wantFinal)
	if err := env.pool.QueryRow(ctx, `SELECT confirmed_by, confirmed_at FROM import_batches WHERE id = $1`, batchID).Scan(&confirmedBy, &confirmedAt); err != nil {
		t.Fatalf("query confirmed batch: %v", err)
	}
	if confirmedBy == nil || *confirmedBy != env.dispatcherID || confirmedAt == nil {
		t.Fatalf("batch confirmation = by=%v at=%v", confirmedBy, confirmedAt)
	}
	firstConfirmedAt := *confirmedAt

	reversed := make([]int64, len(ids))
	for i := range ids {
		reversed[i] = ids[len(ids)-1-i]
	}
	replay, err := env.events.ConfirmEvents(ctx, batchID, reversed, env.dispatcherID)
	if err != nil {
		t.Fatalf("replay ConfirmEvents: %v", err)
	}
	if len(replay) != 5 {
		t.Fatalf("replay outcomes len = %d, want 5", len(replay))
	}
	wantEventIDs := []int64{e1, e2, e3, e4, e5}
	for i, outcome := range replay {
		if outcome.RowID != ids[i] || outcome.RowNo != i+2 || outcome.Status != StatusCreated || outcome.EventID == nil || *outcome.EventID != wantEventIDs[i] {
			t.Errorf("replay outcome[%d] = %+v, want stored event %d", i, outcome, wantEventIDs[i])
		}
	}
	if n := env.countRows(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 5 {
		t.Fatalf("events after replay = %d, want 5", n)
	}
	if n := env.countRows(`SELECT COALESCE(MAX(append_seq), 0) FROM container_events WHERE container_id = $1`, cid); n != 5 {
		t.Fatalf("max seq after replay = %d, want 5", n)
	}
	env.assertProjection(cid, wantFinal)
	if err := env.pool.QueryRow(ctx, `SELECT confirmed_at FROM import_batches WHERE id = $1`, batchID).Scan(&confirmedAt); err != nil {
		t.Fatalf("query replay batch: %v", err)
	}
	if confirmedAt == nil || !confirmedAt.Equal(firstConfirmedAt) {
		t.Fatalf("confirmed_at changed on replay: %v -> %v", firstConfirmedAt, confirmedAt)
	}
	mismatch, err := env.store.RebuildAndCompare(ctx, cid)
	if err != nil || mismatch {
		t.Fatalf("RebuildAndCompare = %v, %v, want false, nil", mismatch, err)
	}
}

func TestConfirmEventsRevalidatesRawPayload(t *testing.T) {
	env := newEventsTestEnv(t)
	ctx := context.Background()
	cid := env.createContainer("CSQU3054383")
	batchID, _, _ := env.stageEventsRows(ctx, "tamper.xlsx", DefaultEventsProducer, []eventTestRow{
		{containerName: "CSQU3054383", eventType: "GATE_OUT", planned: "actual", factDate: "2026-12-01", rowID: "t-1"},
		{containerName: "CSQU3054383", eventType: "GATE_OUT", planned: "actual", factDate: "2026-12-02", rowID: "t-2"},
	})
	ids := env.batchImportRowIDs(batchID)
	if len(ids) != 2 {
		t.Fatalf("batch ids = %v", ids)
	}
	if _, err := env.pool.Exec(ctx, `
UPDATE import_rows SET raw_payload = jsonb_set(raw_payload, '{event_type}', to_jsonb('LEASE_ISSUED'::text)), status = 'ok'
WHERE id = $1`, ids[0]); err != nil {
		t.Fatalf("tamper raw payload: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `
UPDATE import_rows SET status = 'invalid', reason = 'stale'
WHERE id = $1`, ids[1]); err != nil {
		t.Fatalf("tamper stored status: %v", err)
	}
	outcomes, err := env.events.ConfirmEvents(ctx, batchID, ids, env.dispatcherID)
	if err != nil {
		t.Fatalf("ConfirmEvents tampered: %v", err)
	}
	if len(outcomes) != 2 {
		t.Fatalf("outcomes len = %d, want 2", len(outcomes))
	}
	if outcomes[0].Status != StatusInvalid || outcomes[0].Reason == "" || outcomes[0].EventID != nil {
		t.Fatalf("tampered invalid outcome = %+v", outcomes[0])
	}
	if outcomes[1].Status != StatusCreated || outcomes[1].EventID == nil {
		t.Fatalf("tampered valid outcome = %+v", outcomes[1])
	}
	if n := env.countRows(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 1 {
		t.Fatalf("events count = %d, want 1", n)
	}
	var external string
	var seq int
	if err := env.pool.QueryRow(ctx, `SELECT append_seq, external_id FROM container_events WHERE id = $1`, *outcomes[1].EventID).Scan(&seq, &external); err != nil {
		t.Fatalf("query created event: %v", err)
	}
	if seq != 1 || external != "excel-v1:t-2" {
		t.Fatalf("created event = seq=%d ext=%q", seq, external)
	}
	var rowStatus string
	if err := env.pool.QueryRow(ctx, `SELECT status FROM import_rows WHERE id = $1`, ids[0]).Scan(&rowStatus); err != nil {
		t.Fatalf("query tampered row: %v", err)
	}
	if rowStatus != StatusInvalid {
		t.Fatalf("tampered row stored status = %q, want invalid", rowStatus)
	}
}

func TestConfirmEventsAcceptReviewDateOnlyTodayAndCandidateGuard(t *testing.T) {
	env := newEventsTestEnv(t)
	ctx := context.Background()
	cid := env.createContainer("CSQU3054383")
	today := time.Now().UTC().Format("2006-01-02")
	_, created := env.stageAndConfirm(ctx, "today-events.xlsx", DefaultEventsProducer, []eventTestRow{{
		containerName: "CSQU3054383", eventType: "GATE_IN", planned: "actual",
		factDate: today, facility: "Терминал Северный", load: "full", rowID: "today-1",
	}})
	if len(created) != 1 || created[0].Status != StatusCreated || created[0].EventID == nil {
		t.Fatalf("created today outcome = %+v", created)
	}
	origEventID := *created[0].EventID
	_, conflicts := env.stageAndConfirm(ctx, "today-conflict.xlsx", DefaultEventsProducer, []eventTestRow{{
		containerName: "CSQU3054383", eventType: "GATE_IN", planned: "actual",
		factDate: today, facility: "Терминал Южный", load: "empty", rowID: "today-1",
	}})
	if len(conflicts) != 1 || conflicts[0].Status != StatusConflict || conflicts[0].ReviewID == nil {
		t.Fatalf("today conflict outcome = %+v", conflicts)
	}
	reviewID := *conflicts[0].ReviewID
	correction := map[string]any{
		"target_event_id":  origEventID,
		"location_mode":    "at_facility",
		"facility_id":      env.facilitySouthID,
		"last_facility_id": env.facilitySouthID,
		"load_status":      "empty",
		"trip_status":      "none",
		"trip_number":      "",
	}
	correctionBytes, err := json.Marshal(correction)
	if err != nil {
		t.Fatalf("marshal correction: %v", err)
	}
	if err := env.events.AcceptReview(ctx, reviewID, env.dispatcherID, "dispatcher", "confirmed today correction", correctionBytes); err != nil {
		t.Fatalf("AcceptReview date-only today: %v", err)
	}
	var reviewStatus string
	var acceptedEvent *int64
	if err := env.pool.QueryRow(ctx, `SELECT status, accepted_event_id FROM event_reviews WHERE id = $1`, reviewID).Scan(&reviewStatus, &acceptedEvent); err != nil {
		t.Fatalf("load accepted review: %v", err)
	}
	if reviewStatus != "accepted" || acceptedEvent == nil || *acceptedEvent <= 0 {
		t.Fatalf("review = status %q accepted_event %v, want accepted", reviewStatus, acceptedEvent)
	}
	corrID := *acceptedEvent
	var corrSeq int
	var corrType, corrExternal, corrRef string
	if err := env.pool.QueryRow(ctx, `
SELECT append_seq, event_type, external_id, COALESCE(source_ref, '')
FROM container_events WHERE id = $1`, corrID).Scan(&corrSeq, &corrType, &corrExternal, &corrRef); err != nil {
		t.Fatalf("load correction event: %v", err)
	}
	wantReviewRef := fmt.Sprintf("review:%d", reviewID)
	if corrSeq != 2 || corrType != "CORRECTION" || corrExternal != wantReviewRef || corrRef != wantReviewRef {
		t.Fatalf("correction event = seq %d type %q external %q ref %q, want seq2 %q", corrSeq, corrType, corrExternal, corrRef, wantReviewRef)
	}
	if n := env.countRows(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 2 {
		t.Fatalf("events after accept = %d, want 2", n)
	}
	if n := env.countRows(`SELECT count(*) FROM event_reviews WHERE container_id = $1 AND status = 'pending'`, cid); n != 0 {
		t.Fatalf("pending reviews after accept = %d, want 0", n)
	}
	if n := env.countRows(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 1 {
		t.Fatalf("reviews after accept = %d, want 1", n)
	}
	afterAccept := eventsProjection{
		LocationMode: "at_facility", FacilityID: &env.facilitySouthID, LastFacilityID: &env.facilitySouthID,
		LocationEventID: &corrID, LoadStatus: "empty", LoadEventID: &corrID,
		TripStatus: "none", TripNumber: "", TripEventID: nil,
		TechCondition: "unknown", Version: 2,
	}
	env.assertProjection(cid, afterAccept)
	if err := env.events.AcceptReview(ctx, reviewID, env.dispatcherID, "dispatcher", "confirmed today correction", correctionBytes); err != nil {
		t.Fatalf("repeat AcceptReview: %v", err)
	}
	if n := env.countRows(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 2 {
		t.Fatalf("events after repeat accept = %d, want 2", n)
	}
	if n := env.countRows(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 1 {
		t.Fatalf("reviews after repeat accept = %d, want 1", n)
	}
	env.assertProjection(cid, afterAccept)
	mismatch, err := env.store.RebuildAndCompare(ctx, cid)
	if err != nil || mismatch {
		t.Fatalf("RebuildAndCompare = %v, %v, want false, nil", mismatch, err)
	}

	candidateBytes, err := json.Marshal(map[string]any{"event_type": "LEASE_ISSUED", "container_id": cid})
	if err != nil {
		t.Fatalf("marshal financial candidate: %v", err)
	}
	var financialReviewID int64
	if err := env.pool.QueryRow(ctx, `
INSERT INTO event_reviews (container_id, candidate_payload, source, external_id, status)
VALUES ($1, $2::jsonb, 'form', 'financial-candidate-1', 'pending')
RETURNING id`, cid, string(candidateBytes)).Scan(&financialReviewID); err != nil {
		t.Fatalf("insert financial review candidate: %v", err)
	}
	if err := env.events.AcceptReview(ctx, financialReviewID, env.dispatcherID, "dispatcher", "try approve financial", correctionBytes); !errors.Is(err, ErrForbidden) {
		t.Fatalf("AcceptReview financial candidate error = %v, want ErrForbidden", err)
	}
	if err := env.events.RejectReview(ctx, financialReviewID, env.dispatcherID, "dispatcher", "try reject financial"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("RejectReview financial candidate error = %v, want ErrForbidden", err)
	}
	if n := env.countRows(`SELECT count(*) FROM event_reviews WHERE id = $1 AND status = 'pending' AND accepted_event_id IS NULL`, financialReviewID); n != 1 {
		t.Fatalf("financial review changed after forbidden decisions")
	}
	if n := env.countRows(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 2 {
		t.Fatalf("events after financial candidate rejection = %d, want 2", n)
	}
	env.assertProjection(cid, afterAccept)
	if err := env.events.AcceptReview(ctx, 999999, env.dispatcherID, "dispatcher", "missing", correctionBytes); !errors.Is(err, containers.ErrNotFound) {
		t.Fatalf("AcceptReview missing review error = %v, want containers.ErrNotFound", err)
	}
}

func TestEventsCrossContainerConflictRejectOnly(t *testing.T) {
	env := newEventsTestEnv(t)
	ctx := context.Background()
	cidA := env.createContainer("CSQU3054383")
	cidB := env.createContainer("CSQU3050080")
	_, createdA := env.stageAndConfirm(ctx, "cross-a.xlsx", DefaultEventsProducer, []eventTestRow{{
		containerName: "CSQU3054383", eventType: "GATE_IN", planned: "actual",
		factDate: "2026-12-01", facility: "Терминал Северный", load: "full", rowID: "cross-row",
	}})
	if len(createdA) != 1 || createdA[0].Status != StatusCreated || createdA[0].EventID == nil {
		t.Fatalf("container A created outcome = %+v", createdA)
	}
	eventAID := *createdA[0].EventID
	batchB, conflictsB := env.stageAndConfirm(ctx, "cross-b.xlsx", DefaultEventsProducer, []eventTestRow{{
		containerName: "CSQU3050080", eventType: "GATE_IN", planned: "actual",
		factDate: "2026-12-01", facility: "Терминал Южный", load: "empty", rowID: "cross-row",
	}})
	if len(conflictsB) != 1 || conflictsB[0].Status != StatusConflict || conflictsB[0].ReviewID == nil ||
		conflictsB[0].ReviewStatus != "pending" || !conflictsB[0].ReviewRejectOnly {
		t.Fatalf("container B cross-container conflict outcome = %+v", conflictsB)
	}
	reviewID := *conflictsB[0].ReviewID
	staged, err := env.events.EventsBatchRows(ctx, batchB, env.dispatcherID)
	if err != nil {
		t.Fatalf("EventsBatchRows after cross conflict: %v", err)
	}
	if len(staged) != 1 || staged[0].ReviewID == nil || *staged[0].ReviewID != reviewID ||
		staged[0].ReviewStatus != "pending" || !staged[0].ReviewRejectOnly {
		t.Fatalf("staged cross-container review row = %+v", staged)
	}
	payload, err := json.Marshal(map[string]any{
		"target_event_id":  eventAID,
		"location_mode":    "at_facility",
		"facility_id":      env.facilitySouthID,
		"last_facility_id": env.facilitySouthID,
		"load_status":      "empty",
		"trip_status":      "none",
		"trip_number":      "",
	})
	if err != nil {
		t.Fatalf("marshal cross correction: %v", err)
	}
	err = env.events.AcceptReview(ctx, reviewID, env.dispatcherID, "dispatcher", "try cross accept", payload)
	var rejectOnly ReviewRejectOnlyError
	if !errors.As(err, &rejectOnly) || rejectOnly.ReviewID != reviewID || !strings.Contains(err.Error(), "reject-only") {
		t.Fatalf("cross-container AcceptReview error = %v, want ReviewRejectOnlyError", err)
	}
	if !errors.Is(err, containers.ErrInvalid) {
		t.Fatalf("cross-container AcceptReview error = %v, want unwrap containers.ErrInvalid", err)
	}
	var status string
	var reviewedBy, acceptedEventID *int64
	var reviewedAt *time.Time
	if err := env.pool.QueryRow(ctx, `SELECT status, reviewed_by, reviewed_at, accepted_event_id FROM event_reviews WHERE id = $1`, reviewID).Scan(&status, &reviewedBy, &reviewedAt, &acceptedEventID); err != nil {
		t.Fatalf("load cross review: %v", err)
	}
	if status != "pending" || reviewedBy != nil || reviewedAt != nil || acceptedEventID != nil {
		t.Fatalf("cross review changed after rejected accept: status=%q by=%v at=%v accepted=%v", status, reviewedBy, reviewedAt, acceptedEventID)
	}
	if n := env.countRows(`SELECT count(*) FROM container_events WHERE container_id = $1`, cidB); n != 0 {
		t.Fatalf("events in container B after rejected accept = %d, want 0", n)
	}
	if _, ok := env.projection(cidB); ok {
		t.Fatal("projection created for container B after rejected accept")
	}
	if n := env.countRows(`SELECT count(*) FROM container_events WHERE container_id = $1`, cidA); n != 1 {
		t.Fatalf("events in container A after rejected accept = %d, want 1", n)
	}
	if err := env.events.RejectReview(ctx, reviewID, env.dispatcherID, "dispatcher", "cross-container reject allowed"); err != nil {
		t.Fatalf("RejectReview cross-container conflict: %v", err)
	}
	if err := env.pool.QueryRow(ctx, `SELECT status, reviewed_by, accepted_event_id FROM event_reviews WHERE id = $1`, reviewID).Scan(&status, &reviewedBy, &acceptedEventID); err != nil {
		t.Fatalf("reload cross review after reject: %v", err)
	}
	if status != "rejected" || reviewedBy == nil || *reviewedBy != env.dispatcherID || acceptedEventID != nil {
		t.Fatalf("cross review after reject = status=%q by=%v accepted=%v", status, reviewedBy, acceptedEventID)
	}
}

func TestEventsImporterFacilities(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		im   *EventsImporter
	}{
		{name: "nil importer", im: nil},
		{name: "nil pool", im: NewEventsImporter(nil)},
	} {
		facilities, err := tc.im.Facilities(ctx)
		if err != nil {
			t.Fatalf("%s Facilities() error = %v, want nil", tc.name, err)
		}
		if facilities == nil || len(facilities) != 0 {
			t.Fatalf("%s Facilities() = %#v, want empty non-nil slice", tc.name, facilities)
		}
	}

	env := newEventsTestEnv(t)
	facilities, err := env.events.Facilities(ctx)
	if err != nil {
		t.Fatalf("Facilities() error = %v", err)
	}
	names := make(map[int64]string, len(facilities))
	for _, facility := range facilities {
		if facility.ID <= 0 || strings.TrimSpace(facility.NameDisplay) == "" {
			t.Fatalf("Facilities() returned invalid entry %+v", facility)
		}
		names[facility.ID] = facility.NameDisplay
	}
	if names[env.facilityNorthID] != "Терминал Северный" || names[env.facilitySouthID] != "Терминал Южный" {
		t.Fatalf("Facilities() = %+v, want seeded north and south facilities", facilities)
	}

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := env.events.Facilities(cancelled); err == nil {
		t.Fatal("Facilities(cancelled context) error = nil, want propagated database error")
	}
}

func TestEventsPlannedActualMatrixPreviewAndConfirm(t *testing.T) {
	env := newEventsTestEnv(t)
	ctx := context.Background()
	cid := env.createContainer("CSQU3054383")
	batchID, parsed, _ := env.stageEventsRows(ctx, "matrix.xlsx", DefaultEventsProducer, []eventTestRow{
		{containerName: "CSQU3054383", eventType: "TRIP_ASSIGNED", planned: "actual", factDate: "2026-12-01", trip: "T-BAD", rowID: "matrix-bad-assign"},
		{containerName: "CSQU3054383", eventType: "GATE_IN", planned: "planned", factDate: "2026-12-01", facility: "Терминал Северный", load: "full", rowID: "matrix-bad-gate"},
		{containerName: "CSQU3054383", eventType: "TRIP_ASSIGNED", planned: "planned", factDate: "2026-12-02", trip: "T-1", rowID: "matrix-assign"},
		{containerName: "CSQU3054383", eventType: "TRIP_RELEASED", planned: "planned", factDate: "2026-12-03", trip: "T-1", reason: "отмена", rowID: "matrix-release"},
	})
	wantStatuses := []string{StatusInvalid, StatusInvalid, StatusOK, StatusOK}
	if len(parsed) != len(wantStatuses) {
		t.Fatalf("parsed matrix rows = %d, want %d", len(parsed), len(wantStatuses))
	}
	for i, want := range wantStatuses {
		if parsed[i].Status != want {
			t.Fatalf("parsed row %d status = %q (%s), want %q", i, parsed[i].Status, parsed[i].ParseReason, want)
		}
	}
	if !strings.Contains(parsed[0].ParseReason, "planned") || !strings.Contains(parsed[1].ParseReason, "actual") {
		t.Fatalf("matrix parse reasons = %q / %q", parsed[0].ParseReason, parsed[1].ParseReason)
	}
	staged, err := env.events.EventsBatchRows(ctx, batchID, env.dispatcherID)
	if err != nil {
		t.Fatalf("EventsBatchRows matrix: %v", err)
	}
	if len(staged) != len(wantStatuses) {
		t.Fatalf("staged matrix rows = %d, want %d", len(staged), len(wantStatuses))
	}
	for i, want := range wantStatuses {
		if staged[i].Status != want {
			t.Fatalf("staged row %d status = %q, want %q", i, staged[i].Status, want)
		}
	}
	ids := env.batchImportRowIDs(batchID)
	outcomes, err := env.events.ConfirmEvents(ctx, batchID, ids, env.dispatcherID)
	if err != nil {
		t.Fatalf("ConfirmEvents matrix: %v", err)
	}
	wantOutcomes := []string{StatusInvalid, StatusInvalid, StatusCreated, StatusCreated}
	if len(outcomes) != len(wantOutcomes) {
		t.Fatalf("matrix outcomes = %d, want %d", len(outcomes), len(wantOutcomes))
	}
	for i, want := range wantOutcomes {
		if outcomes[i].Status != want {
			t.Fatalf("outcome row %d status = %q (%s), want %q", i, outcomes[i].Status, outcomes[i].Reason, want)
		}
	}
	if outcomes[0].EventID != nil || outcomes[1].EventID != nil {
		t.Fatalf("invalid matrix rows created events: %+v", outcomes)
	}
	if n := env.countRows(`SELECT count(*) FROM container_events WHERE container_id = $1`, cid); n != 2 {
		t.Fatalf("matrix events = %d, want 2", n)
	}
	if n := env.countRows(`SELECT count(*) FROM event_reviews WHERE container_id = $1`, cid); n != 0 {
		t.Fatalf("matrix reviews = %d, want 0", n)
	}
	snap, ok := env.projection(cid)
	if !ok || snap.TripStatus != "none" || snap.TripNumber != "" || snap.TripEventID == nil {
		t.Fatalf("matrix projection = %+v (ok=%v), want released trip none with ref", snap, ok)
	}
	if mismatch, err := env.store.RebuildAndCompare(ctx, cid); err != nil || mismatch {
		t.Fatalf("RebuildAndCompare matrix = %v, %v, want false, nil", mismatch, err)
	}
}
