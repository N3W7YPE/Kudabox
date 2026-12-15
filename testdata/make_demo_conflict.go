package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/xuri/excelize/v2"
)

const conflictSheet = "БПК Репозиция"

func writeConflictWorkbook(out string) error {
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}
	f := excelize.NewFile()
	if err := f.SetSheetName("Sheet1", conflictSheet); err != nil {
		_ = f.Close()
		return fmt.Errorf("rename sheet: %w", err)
	}
	rows := [][]string{
		{"№", "Тип", "Номер контейнера"},
		{"1", "20'DC", "CSQU3054383"},
		{"2", "40'HC", "CSQU3054383"},
		{"3", "20'DC", "CSQU3050080"},
		{"4", "20'DC", " csqu 3054383 "},
	}
	for i, row := range rows {
		for j, value := range row {
			cell, err := excelize.CoordinatesToCellName(j+1, i+1)
			if err != nil {
				_ = f.Close()
				return err
			}
			if err := f.SetCellValue(conflictSheet, cell, value); err != nil {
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
	out := flag.String("out", "testdata/demo_registry_conflict.xlsx", "output XLSX path")
	flag.Parse()
	if err := writeConflictWorkbook(*out); err != nil {
		log.Fatalf("generate conflict registry fixture: %v", err)
	}
	fmt.Printf("wrote %s\n", *out)
}
