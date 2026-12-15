package imports

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	"os"
	"path/filepath"
	"testing"
	"time"

	"kudabox/internal/domain"
)

func readTestdataFixture(t *testing.T, name string) []byte {
	t.Helper()
	path := filepath.Join("..", "..", "testdata", name)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixture %s: %v", path, err)
	}
	return data
}

func TestDemoRegistryFixtureParseAndImport(t *testing.T) {
	data := readTestdataFixture(t, "demo_registry.xlsx")
	limit := DefaultRowLimit()
	if len(data) == 0 || int64(len(data)) > limit.MaxBytes {
		t.Fatalf("demo_registry.xlsx size = %d bytes, want 1..%d", len(data), limit.MaxBytes)
	}

	rows, err := ParseRegistry(bytes.NewReader(data), RegistryProfile, limit)
	if err != nil {
		t.Fatalf("ParseRegistry(demo_registry.xlsx): %v", err)
	}
	if len(rows) != 1002 {
		t.Fatalf("ParseRegistry rows = %d, want 1002", len(rows))
	}
	parseCounts := make(map[string]int)
	hasCSQU := false
	for i, row := range rows {
		parseCounts[row.Status]++
		if row.RowNo != i+2 || row.Sheet != "БПК Репозиция" {
			t.Fatalf("row[%d] row_no=%d sheet=%q, want row_no=%d sheet=БПК Репозиция", i, row.RowNo, row.Sheet, i+2)
		}
		if row.Status == StatusOK && row.NumberRaw == "CSQU3054383" {
			hasCSQU = true
		}
	}
	if parseCounts[StatusOK] != 1000 || parseCounts[StatusDuplicate] != 1 || parseCounts[StatusError] != 1 || len(parseCounts) != 3 {
		t.Fatalf("parse counts = %v, want ok=1000 duplicate=1 error=1", parseCounts)
	}
	if !hasCSQU {
		t.Fatalf("valid rows do not include CSQU3054383")
	}
	if rows[0].NumberRaw != "CSQU3054383" || rows[0].SizeTypeRaw != "20'DC" || rows[0].Status != StatusOK {
		t.Fatalf("first valid row = %+v", rows[0])
	}
	duplicate := rows[1000]
	if duplicate.RowNo != 1002 || duplicate.NumberRaw != " csqu 3054383 " || duplicate.SizeTypeRaw != "20'DC" || duplicate.Status != StatusDuplicate || duplicate.Reason == "" {
		t.Fatalf("duplicate row = %+v", duplicate)
	}
	bad := rows[1001]
	if bad.RowNo != 1003 || bad.NumberRaw != "CSQU3054384" || bad.SizeTypeRaw != "40'HC" || bad.Status != StatusError || bad.ExpectedDigit != 3 || bad.Reason == "" {
		t.Fatalf("bad checksum row = %+v", bad)
	}

	swapped := SheetProfile{SheetName: "БПК Репозиция", NumberColumn: "B", TypeColumn: "C"}
	if err := ValidateLayout([][]string{{"№", "Тип", "Номер контейнера"}}, swapped); !errors.Is(err, ErrLayout) {
		t.Fatalf("ValidateLayout(swapped) error = %v, want ErrLayout", err)
	}
	if swappedRows, err := ParseRegistry(bytes.NewReader(data), swapped, limit); !errors.Is(err, ErrLayout) || swappedRows != nil {
		t.Fatalf("ParseRegistry(swapped) rows=%d err=%v, want nil ErrLayout", len(swappedRows), err)
	}

	env := newImportTestEnv(t)
	ctx := context.Background()
	hash := sha256Hex(data)
	batch1, err := env.importer.StageRegistry(ctx, "demo_registry.xlsx", hash, RegistryProfile, rows, env.dispatcherID)
	if err != nil {
		t.Fatalf("StageRegistry batch1: %v", err)
	}
	outcomes1, err := env.importer.ConfirmRegistry(ctx, batch1, env.batchRowIDs(batch1), env.dispatcherID)
	if err != nil {
		t.Fatalf("ConfirmRegistry batch1: %v", err)
	}
	counts1 := outcomeCounts(outcomes1)
	if len(outcomes1) != 1002 || counts1[StatusCreated] != 1000 || counts1[StatusDuplicate] != 1 || counts1[StatusError] != 1 {
		t.Fatalf("batch1 outcome counts = %v len=%d, want created=1000 duplicate=1 error=1", counts1, len(outcomes1))
	}
	if outcomes1[1000].Status != StatusDuplicate || outcomes1[1000].ContainerID == nil {
		t.Fatalf("batch1 duplicate outcome = %+v", outcomes1[1000])
	}
	if outcomes1[1001].Status != StatusError || outcomes1[1001].ExpectedDigit != 3 || outcomes1[1001].ContainerID != nil {
		t.Fatalf("batch1 bad checksum outcome = %+v", outcomes1[1001])
	}
	if got := env.containerCount(); got != 1000 {
		t.Fatalf("containers after batch1 = %d, want 1000", got)
	}
	var sizeType string
	if err := env.pool.QueryRow(ctx, `SELECT size_type_code FROM containers WHERE container_number = 'CSQU3054383'`).Scan(&sizeType); err != nil {
		t.Fatalf("query CSQU3054383: %v", err)
	}
	if sizeType != "20'DC" {
		t.Fatalf("CSQU3054383 size_type_code = %q, want 20'DC", sizeType)
	}

	batch2, err := env.importer.StageRegistry(ctx, "demo_registry.xlsx", hash, RegistryProfile, rows, env.dispatcherID)
	if err != nil {
		t.Fatalf("StageRegistry batch2: %v", err)
	}
	outcomes2, err := env.importer.ConfirmRegistry(ctx, batch2, env.batchRowIDs(batch2), env.dispatcherID)
	if err != nil {
		t.Fatalf("ConfirmRegistry batch2: %v", err)
	}
	counts2 := outcomeCounts(outcomes2)
	if len(outcomes2) != 1002 || counts2[StatusCreated] != 0 || counts2[StatusDuplicate] != 1001 || counts2[StatusError] != 1 {
		t.Fatalf("batch2 outcome counts = %v len=%d, want created=0 duplicate=1001 error=1", counts2, len(outcomes2))
	}
	if got := env.containerCount(); got != 1000 {
		t.Fatalf("containers after replay = %d, want 1000", got)
	}
}

func TestDemoEventsFixtureParseAndImport(t *testing.T) {
	env := newEventsTestEnv(t)
	ctx := context.Background()

	registryData := readTestdataFixture(t, "demo_registry.xlsx")
	registryRows, err := ParseRegistry(bytes.NewReader(registryData), RegistryProfile, DefaultRowLimit())
	if err != nil {
		t.Fatalf("ParseRegistry(demo_registry.xlsx): %v", err)
	}
	registryBatch, err := env.importer.StageRegistry(ctx, "demo_registry.xlsx", sha256Hex(registryData), RegistryProfile, registryRows, env.dispatcherID)
	if err != nil {
		t.Fatalf("StageRegistry(demo_registry.xlsx): %v", err)
	}
	registryOutcomes, err := env.importer.ConfirmRegistry(ctx, registryBatch, env.batchRowIDs(registryBatch), env.dispatcherID)
	if err != nil {
		t.Fatalf("ConfirmRegistry(demo_registry.xlsx): %v", err)
	}
	registryCounts := outcomeCounts(registryOutcomes)
	if len(registryOutcomes) != 1002 || registryCounts[StatusCreated] != 1000 || registryCounts[StatusDuplicate] != 1 || registryCounts[StatusError] != 1 {
		t.Fatalf("registry outcome counts = %v len=%d, want created=1000 duplicate=1 error=1", registryCounts, len(registryOutcomes))
	}
	if got := env.containerCount(); got != 1000 {
		t.Fatalf("containers after registry fixture = %d, want 1000", got)
	}

	data := readTestdataFixture(t, "demo_events.xlsx")
	limit := DefaultRowLimit()
	if len(data) == 0 || int64(len(data)) > limit.MaxBytes {
		t.Fatalf("demo_events.xlsx size = %d bytes, want 1..%d", len(data), limit.MaxBytes)
	}
	rows, err := ParseEvents(bytes.NewReader(data), limit)
	if err != nil {
		t.Fatalf("ParseEvents(demo_events.xlsx): %v", err)
	}
	if len(rows) != 4 {
		t.Fatalf("ParseEvents rows = %d, want 4", len(rows))
	}
	wantTypes := []domain.EventType{domain.EventGateIn, domain.EventTripAssigned, domain.EventTripReleased, domain.EventGateIn}
	wantTimes := []time.Time{
		time.Date(2026, 12, 1, 7, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 2, 16, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 3, 7, 0, 0, 0, time.UTC),
	}
	for i, row := range rows {
		if row.RowNo != i+2 || row.Sheet != "События" {
			t.Fatalf("row[%d] row_no=%d sheet=%q, want row_no=%d sheet=События", i, row.RowNo, row.Sheet, i+2)
		}
		if row.Status != StatusOK || row.ParseReason != "" {
			t.Fatalf("row[%d] status=%q reason=%q, want ok", i, row.Status, row.ParseReason)
		}
		if row.ContainerNumberNormalized != "CSQU3054383" {
			t.Fatalf("row[%d] normalized container = %q, want CSQU3054383", i, row.ContainerNumberNormalized)
		}
		if row.EventType != wantTypes[i] {
			t.Fatalf("row[%d] event_type = %q, want %q", i, row.EventType, wantTypes[i])
		}
		if row.RowID != fmt.Sprintf("evt-%03d", i+1) {
			t.Fatalf("row[%d] row_id = %q, want evt-%03d", i, row.RowID, i+1)
		}
		if row.DateOnly {
			t.Fatalf("row[%d] DateOnly = true, want false (fact_time present)", i)
		}
		if row.FactDate.Location() != time.UTC || !row.FactDate.Equal(wantTimes[i]) {
			t.Fatalf("row[%d] FactDate = %v (%v), want %v UTC", i, row.FactDate, row.FactDate.Location(), wantTimes[i])
		}
	}
	if rows[0].PlannedOrActual != domain.Actual || rows[0].Facility != "Терминал Северный" || rows[0].LoadStatus != "empty" || rows[0].Reason != "Прибытие на терминал" {
		t.Fatalf("row0 = %+v", rows[0])
	}
	if rows[1].PlannedOrActual != domain.Planned || rows[1].TripNumber != "TRIP-2048" || rows[1].Facility != "" || rows[1].LoadStatus != "" || rows[1].Reason != "Назначение перевозки" {
		t.Fatalf("row1 = %+v", rows[1])
	}
	if rows[2].PlannedOrActual != domain.Actual || rows[2].TripNumber != "TRIP-2048" || rows[2].Reason != "Перевозка отменена" || rows[2].Facility != "" || rows[2].LoadStatus != "" {
		t.Fatalf("row2 = %+v", rows[2])
	}
	if rows[3].PlannedOrActual != domain.Actual || rows[3].Facility != "Терминал Северный" || rows[3].LoadStatus != "empty" || rows[3].Reason != "Прибытие на терминал" {
		t.Fatalf("row3 = %+v", rows[3])
	}

	producer := "excel-v1"
	eventsHash := sha256Hex(data)
	eventsBatch, err := env.events.StageEvents(ctx, "demo_events.xlsx", eventsHash, producer, rows, env.dispatcherID)
	if err != nil {
		t.Fatalf("StageEvents(demo_events.xlsx): %v", err)
	}
	eventOutcomes, err := env.events.ConfirmEvents(ctx, eventsBatch, env.batchImportRowIDs(eventsBatch), env.dispatcherID)
	if err != nil {
		t.Fatalf("ConfirmEvents(demo_events.xlsx): %v", err)
	}
	if len(eventOutcomes) != 4 {
		t.Fatalf("events outcomes len = %d, want 4", len(eventOutcomes))
	}
	var containerID int64
	if err := env.pool.QueryRow(ctx, `SELECT id FROM containers WHERE container_number = 'CSQU3054383'`).Scan(&containerID); err != nil {
		t.Fatalf("query CSQU3054383: %v", err)
	}
	for i, outcome := range eventOutcomes {
		if outcome.RowNo != i+2 || outcome.Status != StatusCreated || outcome.ContainerID == nil || outcome.EventID == nil {
			t.Fatalf("event outcome[%d] = %+v, want created row %d", i, outcome, i+2)
		}
		if *outcome.ContainerID != containerID {
			t.Fatalf("event outcome[%d] container id = %d, want %d", i, *outcome.ContainerID, containerID)
		}
	}
	e3 := *eventOutcomes[2].EventID
	e4 := *eventOutcomes[3].EventID
	env.assertProjection(containerID, eventsProjection{
		LocationMode:    "at_facility",
		FacilityID:      &env.facilityNorthID,
		LastFacilityID:  &env.facilityNorthID,
		LocationEventID: &e4,
		LoadStatus:      "empty",
		LoadEventID:     &e4,
		TripStatus:      "none",
		TripNumber:      "",
		TripEventID:     &e3,
		TechCondition:   "unknown",
		Version:         4,
	})
	mismatch, err := env.store.RebuildAndCompare(ctx, containerID)
	if err != nil || mismatch {
		t.Fatalf("RebuildAndCompare = %v, %v, want false, nil", mismatch, err)
	}

	eventRows, err := env.pool.Query(ctx, `SELECT append_seq, external_id FROM container_events WHERE container_id = $1 ORDER BY append_seq`, containerID)
	if err != nil {
		t.Fatalf("query container events: %v", err)
	}
	var seqs []int
	var externalIDs []string
	for eventRows.Next() {
		var seq int
		var externalID string
		if err := eventRows.Scan(&seq, &externalID); err != nil {
			eventRows.Close()
			t.Fatalf("scan container event: %v", err)
		}
		seqs = append(seqs, seq)
		externalIDs = append(externalIDs, externalID)
	}
	if err := eventRows.Err(); err != nil {
		eventRows.Close()
		t.Fatalf("iterate container events: %v", err)
	}
	eventRows.Close()
	if len(seqs) != 4 {
		t.Fatalf("container events count = %d, want 4", len(seqs))
	}
	for i := range seqs {
		if seqs[i] != i+1 {
			t.Fatalf("container event append_seq[%d] = %d, want %d", i, seqs[i], i+1)
		}
		if externalIDs[i] != fmt.Sprintf("excel-v1:evt-%03d", i+1) {
			t.Fatalf("container event external_id[%d] = %q, want excel-v1:evt-%03d", i, externalIDs[i], i+1)
		}
	}

	replayBatch, err := env.events.StageEvents(ctx, "demo_events.xlsx", eventsHash, producer, rows, env.dispatcherID)
	if err != nil {
		t.Fatalf("StageEvents replay: %v", err)
	}
	replayOutcomes, err := env.events.ConfirmEvents(ctx, replayBatch, env.batchImportRowIDs(replayBatch), env.dispatcherID)
	if err != nil {
		t.Fatalf("ConfirmEvents replay: %v", err)
	}
	replayCounts := make(map[string]int)
	for _, outcome := range replayOutcomes {
		replayCounts[outcome.Status]++
	}
	if len(replayOutcomes) != 4 || replayCounts[StatusDuplicate] != 4 || replayCounts[StatusCreated] != 0 {
		t.Fatalf("replay event outcome counts = %v len=%d, want duplicate=4 created=0", replayCounts, len(replayOutcomes))
	}
	if n := env.countRows(`SELECT count(*) FROM container_events WHERE container_id = $1`, containerID); n != 4 {
		t.Fatalf("container events after replay = %d, want 4", n)
	}
}

func TestDemoSampleJPEG(t *testing.T) {
	data := readTestdataFixture(t, "sample.jpg")
	if len(data) == 0 || len(data) > 10<<20 {
		t.Fatalf("sample.jpg size = %d bytes, want 1..%d", len(data), 10<<20)
	}
	if len(data) < 4 || data[0] != 0xff || data[1] != 0xd8 {
		t.Fatalf("sample.jpg does not start with JPEG SOI marker")
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("image.DecodeConfig(sample.jpg): %v", err)
	}
	if format != "jpeg" || cfg.Width <= 0 || cfg.Height <= 0 {
		t.Fatalf("DecodeConfig = format %q size %dx%d, want jpeg with positive size", format, cfg.Width, cfg.Height)
	}
	img, decodedFormat, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("image.Decode(sample.jpg): %v", err)
	}
	if decodedFormat != "jpeg" || img == nil {
		t.Fatalf("Decode = format %q img=%v, want jpeg", decodedFormat, img)
	}
	bounds := img.Bounds()
	if bounds.Dx() != cfg.Width || bounds.Dy() != cfg.Height {
		t.Fatalf("Decode bounds = %dx%d, want %dx%d", bounds.Dx(), bounds.Dy(), cfg.Width, cfg.Height)
	}
	if bytes.Contains(data, []byte("Exif\x00\x00")) {
		t.Fatalf("sample.jpg unexpectedly contains EXIF metadata")
	}
}
