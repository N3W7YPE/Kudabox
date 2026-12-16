package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/xuri/excelize/v2"
)

const eventsSheet = "События"

var eventsHeader = []string{
	"container_number",
	"event_type",
	"planned_or_actual",
	"fact_date",
	"fact_time",
	"facility",
	"load_status",
	"trip_number",
	"reason",
	"row_id",
}

var demoEventRows = [][]string{
	{"CSQU3054383", "GATE_IN", "actual", "2026-12-01", "09:00", "Терминал Северный", "empty", "", "Прибытие на терминал", "evt-001"},
	{"CSQU3054383", "TRIP_ASSIGNED", "planned", "2026-12-02", "10:00", "", "", "TRIP-2048", "Назначение перевозки", "evt-002"},
	{"CSQU3054383", "TRIP_RELEASED", "actual", "2026-12-02", "18:00", "", "", "TRIP-2048", "Перевозка отменена", "evt-003"},
	{"CSQU3054383", "GATE_IN", "actual", "2026-12-03", "09:00", "Терминал Северный", "empty", "", "Прибытие на терминал", "evt-004"},
}

func columnName(col int) string {
	col++
	name := ""
	for col > 0 {
		rem := (col - 1) % 26
		name = string(rune('A'+rem)) + name
		col = (col - 1) / 26
	}
	return name
}

func writeEventsWorkbook(out string) error {
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}
	f := excelize.NewFile()
	if err := f.SetSheetName("Sheet1", eventsSheet); err != nil {
		_ = f.Close()
		return fmt.Errorf("rename sheet: %w", err)
	}
	allRows := append([][]string{eventsHeader}, demoEventRows...)
	for i, cells := range allRows {
		rowNo := i + 1
		for j, value := range cells {
			cell := fmt.Sprintf("%s%d", columnName(j), rowNo)
			if err := f.SetCellValue(eventsSheet, cell, value); err != nil {
				_ = f.Close()
				return fmt.Errorf("set cell %s: %w", cell, err)
			}
		}
	}
	if err := f.SaveAs(out); err != nil {
		_ = f.Close()
		return fmt.Errorf("save workbook: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close workbook: %w", err)
	}
	return nil
}

func main() {
	out := flag.String("out", "testdata/demo_events.xlsx", "output XLSX path")
	flag.Parse()
	if err := writeEventsWorkbook(*out); err != nil {
		log.Fatalf("generate demo events: %v", err)
	}
	fmt.Printf("wrote %s\n", *out)
}
