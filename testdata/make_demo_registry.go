package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/xuri/excelize/v2"
)

const (
	registrySheet   = "БПК Репозиция"
	registryHeaderA = "№"
	registryHeaderB = "Тип"
	registryHeaderC = "Номер контейнера"
	validRows       = 1000
	firstSerial     = 305438
)

func isoValue(c byte) int {
	if c >= '0' && c <= '9' {
		return int(c - '0')
	}
	value := 10
	for letter := byte('A'); letter <= c; letter++ {
		for value%11 == 0 {
			value++
		}
		if letter == c {
			return value
		}
		value++
	}
	return 0
}

func isoCheckDigit(prefix10 string) int {
	sum := 0
	for i := 0; i < len(prefix10); i++ {
		sum += isoValue(prefix10[i]) << i
	}
	remainder := sum % 11
	if remainder == 10 {
		return 0
	}
	return remainder
}

func containerNumber(serial int) string {
	base := fmt.Sprintf("CSQU%06d", serial)
	return fmt.Sprintf("%s%d", base, isoCheckDigit(base))
}

func writeRegistryWorkbook(out string) error {
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}
	f := excelize.NewFile()
	if err := f.SetSheetName("Sheet1", registrySheet); err != nil {
		_ = f.Close()
		return fmt.Errorf("rename sheet: %w", err)
	}
	set := func(cell string, value any) error {
		if err := f.SetCellValue(registrySheet, cell, value); err != nil {
			return fmt.Errorf("set cell %s: %w", cell, err)
		}
		return nil
	}
	for _, header := range []struct {
		cell  string
		value string
	}{
		{"A1", registryHeaderA},
		{"B1", registryHeaderB},
		{"C1", registryHeaderC},
	} {
		if err := set(header.cell, header.value); err != nil {
			_ = f.Close()
			return err
		}
	}
	for i := 0; i < validRows; i++ {
		rowNo := i + 2
		if err := set(fmt.Sprintf("A%d", rowNo), i+1); err != nil {
			_ = f.Close()
			return err
		}
		if err := set(fmt.Sprintf("B%d", rowNo), "20'DC"); err != nil {
			_ = f.Close()
			return err
		}
		if err := set(fmt.Sprintf("C%d", rowNo), containerNumber(firstSerial+i)); err != nil {
			_ = f.Close()
			return err
		}
	}
	duplicateRow := validRows + 2
	if err := set(fmt.Sprintf("A%d", duplicateRow), validRows+1); err != nil {
		_ = f.Close()
		return err
	}
	if err := set(fmt.Sprintf("B%d", duplicateRow), "20'DC"); err != nil {
		_ = f.Close()
		return err
	}
	if err := set(fmt.Sprintf("C%d", duplicateRow), " csqu 3054383 "); err != nil {
		_ = f.Close()
		return err
	}
	badRow := validRows + 3
	if err := set(fmt.Sprintf("A%d", badRow), validRows+2); err != nil {
		_ = f.Close()
		return err
	}
	if err := set(fmt.Sprintf("B%d", badRow), "40'HC"); err != nil {
		_ = f.Close()
		return err
	}
	if err := set(fmt.Sprintf("C%d", badRow), "CSQU3054384"); err != nil {
		_ = f.Close()
		return err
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
	out := flag.String("out", "testdata/demo_registry.xlsx", "output XLSX path")
	flag.Parse()
	if err := writeRegistryWorkbook(*out); err != nil {
		log.Fatalf("generate demo registry: %v", err)
	}
	fmt.Printf("wrote %s\n", *out)
}
