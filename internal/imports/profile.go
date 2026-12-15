// Package imports реализует разбор и подтверждение загрузок XLSX.
package imports

import (
	"errors"
	"fmt"
	"strings"
)

// SheetProfile описывает профиль листа реестра контейнеров.
type SheetProfile struct {
	// SheetName - имя листа книги.
	SheetName string `json:"sheet_name"`
	// NumberColumn - буква колонки с номером контейнера.
	NumberColumn string `json:"number_column"`
	// TypeColumn - буква колонки с типом контейнера.
	TypeColumn string `json:"type_column"`
}

// RegistryProfile - демонстрационный профиль листа "БПК Репозиция":
// номер контейнера в колонке C, тип в колонке B.
var RegistryProfile = SheetProfile{
	SheetName:    "БПК Репозиция",
	NumberColumn: "C",
	TypeColumn:   "B",
}

// RowLimit задает пределы загрузки XLSX.
type RowLimit struct {
	// MaxBytes - максимальный размер файла XLSX в байтах.
	MaxBytes int64
	// MaxRows - максимальное число строк данных после заголовка.
	MaxRows int
	// MaxSheets - максимальное число листов книги.
	MaxSheets int
	// MaxColumns - максимальное число ячеек/колонок в строке, возвращаемой
	// итератором строк Excelize, включая строку заголовков и пустые строки.
	// Завершающие пустые отформатированные ячейки, которые Excelize не возвращает,
	// в MaxColumns/MaxCells не входят и ограничиваются лимитом распакованного
	// размера книги и MaxScannedRows.
	MaxColumns int
	// MaxScannedRows - максимальное число итераций чтения строк,
	// включая строку заголовков и пустые строки.
	MaxScannedRows int
	// MaxCells - максимальное суммарное число ячеек в строках, возвращаемых
	// итератором строк Excelize, включая строку заголовков и пустые строки.
	// Завершающие пустые отформатированные ячейки, которые Excelize не возвращает,
	// в MaxCells не входят и ограничиваются лимитом распакованного размера книги
	// и MaxScannedRows.
	MaxCells int64
}

// DefaultRowLimit возвращает демо-лимиты: 10 МБ, 10 000 строк данных, 100 листов,
// 256 колонок в строке, 20 000 прочитанных строк и 200 000 ячеек. MaxColumns и
// MaxCells считаются по строкам и ячейкам, которые возвращает итератор строк
// Excelize, включая строку заголовков и пустые строки; завершающие пустые
// отформатированные ячейки, не возвращённые Excelize, ограничиваются лимитом
// распакованного размера книги и MaxScannedRows.
func DefaultRowLimit() RowLimit {
	return RowLimit{
		MaxBytes:       10 << 20,
		MaxRows:        10000,
		MaxSheets:      100,
		MaxColumns:     256,
		MaxScannedRows: 20000,
		MaxCells:       200000,
	}
}

// Ошибки классификации импорта.
var (
	// ErrLayout сообщает о несовпадении профиля листа, заголовков или раскладки.
	ErrLayout = errors.New("imports: invalid sheet layout")
	// ErrLimit сообщает о превышении лимита размера, строк, листов, колонок,
	// ячеек или распакованного размера книги XLSX.
	ErrLimit = errors.New("imports: import limit exceeded")
	// ErrForbidden сообщает, что автор не активный диспетчер.
	ErrForbidden = errors.New("imports: forbidden")
	// ErrInvalidFileHash сообщает, что SHA-256 файла не является 64 hex-символами.
	ErrInvalidFileHash = errors.New("imports: invalid file sha256")
	// ErrBatchNotFound сообщает, что загрузка не найдена.
	ErrBatchNotFound = errors.New("imports: import batch not found")
	// ErrBatchKind сообщает, что загрузка не относится к реестру.
	ErrBatchKind = errors.New("imports: import batch kind mismatch")
	// ErrRowNotInBatch сообщает, что строка не принадлежит указанной загрузке.
	ErrRowNotInBatch = errors.New("imports: row does not belong to batch")
)

// withDefaults заменяет неположительные лимиты значениями по умолчанию,
// чтобы ошибка конфигурации не отключала ограничения безопасности.
func (l RowLimit) withDefaults() RowLimit {
	defaults := DefaultRowLimit()
	if l.MaxBytes <= 0 {
		l.MaxBytes = defaults.MaxBytes
	}
	if l.MaxRows <= 0 {
		l.MaxRows = defaults.MaxRows
	}
	if l.MaxSheets <= 0 {
		l.MaxSheets = defaults.MaxSheets
	}
	if l.MaxColumns <= 0 {
		l.MaxColumns = defaults.MaxColumns
	}
	if l.MaxScannedRows <= 0 {
		l.MaxScannedRows = defaults.MaxScannedRows
	}
	if l.MaxCells <= 0 {
		l.MaxCells = defaults.MaxCells
	}
	return l
}

// ColumnIndex преобразует буквенное имя колонки Excel (A..XFD) в индекс с нуля.
func ColumnIndex(column string) (int, error) {
	name := strings.ToUpper(strings.TrimSpace(column))
	if name == "" || len(name) > 3 {
		return 0, fmt.Errorf("%w: invalid column %q", ErrLayout, column)
	}
	index := 0
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c < 'A' || c > 'Z' {
			return 0, fmt.Errorf("%w: invalid column %q", ErrLayout, column)
		}
		index = index*26 + int(c-'A'+1)
	}
	index--
	if index < 0 || index >= 16384 {
		return 0, fmt.Errorf("%w: column %q out of range", ErrLayout, column)
	}
	return index, nil
}

// validateProfile проверяет имена листа и колонок без чтения заголовков.
func validateProfile(p SheetProfile) (numberIdx, typeIdx int, err error) {
	if strings.TrimSpace(p.SheetName) == "" {
		return 0, 0, fmt.Errorf("%w: sheet name is empty", ErrLayout)
	}
	numberIdx, err = ColumnIndex(p.NumberColumn)
	if err != nil {
		return 0, 0, err
	}
	typeIdx, err = ColumnIndex(p.TypeColumn)
	if err != nil {
		return 0, 0, err
	}
	if numberIdx == typeIdx {
		return 0, 0, fmt.Errorf("%w: number and type columns must differ", ErrLayout)
	}
	return numberIdx, typeIdx, nil
}

// ValidateLayout проверяет профиль листа и строку заголовков до разбора данных.
//
// В заголовке колонки номера должно быть слово "номер" или "number",
// а в заголовке колонки типа - "тип" или "type". Перепутанный профиль
// возвращает ошибку с ErrLayout до обработки строк данных.
func ValidateLayout(rows [][]string, p SheetProfile) error {
	numberIdx, typeIdx, err := validateProfile(p)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return fmt.Errorf("%w: header row is missing", ErrLayout)
	}
	header := rows[0]
	if numberIdx >= len(header) || typeIdx >= len(header) {
		return fmt.Errorf("%w: header row does not contain columns %s and %s", ErrLayout, p.NumberColumn, p.TypeColumn)
	}
	numberHeader := strings.ToLower(strings.TrimSpace(header[numberIdx]))
	typeHeader := strings.ToLower(strings.TrimSpace(header[typeIdx]))
	if !strings.Contains(numberHeader, "номер") && !strings.Contains(numberHeader, "number") {
		return fmt.Errorf("%w: column %s header %q does not describe container number", ErrLayout, p.NumberColumn, header[numberIdx])
	}
	if !strings.Contains(typeHeader, "тип") && !strings.Contains(typeHeader, "type") {
		return fmt.Errorf("%w: column %s header %q does not describe container type", ErrLayout, p.TypeColumn, header[typeIdx])
	}
	return nil
}
