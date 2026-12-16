package imports

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/xuri/excelize/v2"

	"kudabox/internal/domain"
)

// Машиночитаемые статусы строк реестра и результата подтверждения.
const (
	RegistryMappingVersion = "v1"
	StatusOK               = "ok"
	StatusError            = "error"
	StatusDuplicate        = "duplicate"
	StatusConflict         = "conflict"
	StatusInvalid          = "invalid"
	StatusCreated          = "created"
	StatusNotProcessed     = "not_processed"
)

// RegistryRow описывает одну разобранную строку реестра из XLSX.
type RegistryRow struct {
	// RowNo - номер строки листа с единицы: первая строка данных имеет номер 2.
	RowNo int
	// Sheet - имя листа из профиля.
	Sheet string
	// NumberRaw - исходное значение колонки номера без изменений.
	NumberRaw string
	// SizeTypeRaw - исходное значение колонки типа без изменений.
	SizeTypeRaw string
	// Status - результат разбора: ok, error, duplicate, conflict или invalid.
	Status string
	// ExpectedDigit - ожидаемая контрольная цифра для ошибки checksum.
	ExpectedDigit int
	// Reason - понятная причина статуса строки.
	Reason string
}

// RowOutcome описывает результат подтверждения выбранной строки загрузки.
type RowOutcome struct {
	RowID         int64
	RowNo         int
	Status        string
	Reason        string
	ExpectedDigit int
	ContainerID   *int64
}

// StagedRow описывает сохраненную сервером строку загрузки для предпросмотра.
type StagedRow struct {
	RowID         int64
	RowNo         int
	NumberRaw     string
	SizeTypeRaw   string
	Status        string
	Reason        string
	ExpectedDigit int
	ContainerID   *int64
	Processed     bool
}

type rawClassification struct {
	Status        string
	Normalized    string
	Type          string
	Reason        string
	ExpectedDigit int
}

// classifyRaw проверяет исходные значения строки без доверия сохраненному статусу.
func classifyRaw(numberRaw, typeRaw string) rawClassification {
	if strings.TrimSpace(numberRaw) == "" {
		return rawClassification{Status: StatusInvalid, Reason: "не указан номер контейнера"}
	}
	trimmedType := strings.TrimSpace(typeRaw)
	if trimmedType == "" {
		return rawClassification{Status: StatusInvalid, Reason: "не указан тип контейнера"}
	}
	normalized, err := domain.ValidateContainerNumber(numberRaw)
	if err != nil {
		var check domain.ErrCheckDigit
		switch {
		case errors.Is(err, domain.ErrCategory):
			return rawClassification{Status: StatusError, Reason: "категория контейнера должна быть U"}
		case errors.As(err, &check):
			return rawClassification{
				Status:        StatusError,
				Reason:        fmt.Sprintf("неверная контрольная цифра: ожидается %d", check.Expected),
				ExpectedDigit: check.Expected,
			}
		case errors.Is(err, domain.ErrFormat):
			return rawClassification{Status: StatusError, Reason: "неверный формат номера контейнера"}
		default:
			return rawClassification{Status: StatusError, Reason: "ошибка проверки номера контейнера"}
		}
	}
	return rawClassification{Status: StatusOK, Normalized: normalized.Number, Type: trimmedType}
}

func classifyParseRow(rowNo int, sheet, numberRaw, typeRaw string, firstType map[string]string) RegistryRow {
	row := RegistryRow{
		RowNo:       rowNo,
		Sheet:       sheet,
		NumberRaw:   numberRaw,
		SizeTypeRaw: typeRaw,
	}
	class := classifyRaw(numberRaw, typeRaw)
	switch class.Status {
	case StatusInvalid:
		row.Status = StatusInvalid
		row.Reason = class.Reason
	case StatusError:
		row.Status = StatusError
		row.Reason = class.Reason
		row.ExpectedDigit = class.ExpectedDigit
	default:
		if previousType, ok := firstType[class.Normalized]; ok {
			if previousType == class.Type {
				row.Status = StatusDuplicate
				row.Reason = "дубль номера в файле"
			} else {
				row.Status = StatusConflict
				row.Reason = fmt.Sprintf("конфликт типа контейнера в файле: ранее указан %q, сейчас %q", previousType, class.Type)
			}
		} else {
			firstType[class.Normalized] = class.Type
			row.Status = StatusOK
		}
	}
	return row
}

func boundedMultiply(value, factor int64) int64 {
	const maxInt64 = int64(^uint64(0) >> 1)
	if value <= 0 {
		return maxInt64
	}
	if value > maxInt64/factor {
		return maxInt64
	}
	return value * factor
}

// isExcelizeSizeLimitError распознает ошибку Excelize о превышении лимита
// распакованного размера книги: у библиотеки нет отдельного экспортированного
// типа для этой ошибки, поэтому проверяем текст newUnzipSizeLimitError.
func isExcelizeSizeLimitError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, excelize.ErrOptionsUnzipSizeLimit) {
		return true
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "unzip size exceeds") && strings.Contains(message, "bytes limit")
}

func isFullyEmptyRow(columns []string) bool {
	for _, cell := range columns {
		if strings.TrimSpace(cell) != "" {
			return false
		}
	}
	return true
}

func cellValue(columns []string, index int) string {
	if index < 0 || index >= len(columns) {
		return ""
	}
	return columns[index]
}

// ParseRegistry потоково читает лист XLSX по профилю и возвращает строки реестра.
//
// Размер файла, число листов и строк ограничиваются RowLimit; превышение
// возвращает ошибку с ErrLimit. Несовпадение листа, профиля или заголовков
// возвращает ошибку с ErrLayout до разбора строк данных. Читатель и ресурсы
// Excelize закрываются на всех путях.
func ParseRegistry(r io.Reader, p SheetProfile, limit RowLimit) ([]RegistryRow, error) {
	if r == nil {
		return nil, errors.New("imports: nil workbook reader")
	}
	if _, _, err := validateProfile(p); err != nil {
		return nil, err
	}
	limit = limit.withDefaults()

	const maxInt64 = int64(^uint64(0) >> 1)
	readLimit := limit.MaxBytes + 1
	if limit.MaxBytes >= maxInt64 {
		readLimit = maxInt64
	}
	data, err := io.ReadAll(io.LimitReader(r, readLimit))
	if err != nil {
		return nil, fmt.Errorf("read xlsx: %w", err)
	}
	if int64(len(data)) > limit.MaxBytes {
		return nil, fmt.Errorf("%w: MaxBytes: file has %d bytes, limit %d", ErrLimit, len(data), limit.MaxBytes)
	}

	options := excelize.Options{
		UnzipSizeLimit:    boundedMultiply(limit.MaxBytes, 10),
		UnzipXMLSizeLimit: boundedMultiply(limit.MaxBytes, 4),
	}
	workbook, err := excelize.OpenReader(bytes.NewReader(data), options)
	if err != nil {
		if isExcelizeSizeLimitError(err) {
			return nil, fmt.Errorf("%w: unpacked size limit exceeded (UnzipSizeLimit=%d, UnzipXMLSizeLimit=%d): %v", ErrLimit, options.UnzipSizeLimit, options.UnzipXMLSizeLimit, err)
		}
		return nil, fmt.Errorf("open xlsx: %w", err)
	}
	defer func() { _ = workbook.Close() }()

	sheets := workbook.GetSheetList()
	if len(sheets) == 0 {
		return nil, fmt.Errorf("%w: workbook has no sheets", ErrLayout)
	}
	if len(sheets) > limit.MaxSheets {
		return nil, fmt.Errorf("%w: MaxSheets: workbook has %d sheets, limit %d", ErrLimit, len(sheets), limit.MaxSheets)
	}
	sheetFound := false
	for _, sheet := range sheets {
		if sheet == p.SheetName {
			sheetFound = true
			break
		}
	}
	if !sheetFound {
		return nil, fmt.Errorf("%w: sheet %q not found", ErrLayout, p.SheetName)
	}

	rowsIter, err := workbook.Rows(p.SheetName)
	if err != nil {
		return nil, fmt.Errorf("open sheet rows: %w", err)
	}
	closed := false
	defer func() {
		if !closed {
			_ = rowsIter.Close()
		}
	}()

	if !rowsIter.Next() {
		if err := rowsIter.Error(); err != nil {
			return nil, fmt.Errorf("read header row: %w", err)
		}
		return nil, fmt.Errorf("%w: header row is missing", ErrLayout)
	}
	scannedRows := 1
	header, err := rowsIter.Columns()
	if err != nil {
		return nil, fmt.Errorf("read header row: %w", err)
	}
	if len(header) > limit.MaxColumns {
		return nil, fmt.Errorf("%w: MaxColumns: header row has %d columns, limit %d", ErrLimit, len(header), limit.MaxColumns)
	}
	cells := int64(len(header))
	if cells > limit.MaxCells {
		return nil, fmt.Errorf("%w: MaxCells: sheet has %d cells, limit %d", ErrLimit, cells, limit.MaxCells)
	}
	if err := ValidateLayout([][]string{header}, p); err != nil {
		return nil, err
	}
	numberIdx, typeIdx, err := validateProfile(p)
	if err != nil {
		return nil, err
	}

	result := make([]RegistryRow, 0)
	firstType := make(map[string]string)
	rowNo := 1
	dataRows := 0
	for rowsIter.Next() {
		rowNo++
		scannedRows++
		if scannedRows > limit.MaxScannedRows {
			return nil, fmt.Errorf("%w: MaxScannedRows: sheet has %d scanned rows, limit %d", ErrLimit, scannedRows, limit.MaxScannedRows)
		}
		columns, err := rowsIter.Columns()
		if err != nil {
			return nil, fmt.Errorf("read row %d: %w", rowNo, err)
		}
		if len(columns) > limit.MaxColumns {
			return nil, fmt.Errorf("%w: MaxColumns: row %d has %d columns, limit %d", ErrLimit, rowNo, len(columns), limit.MaxColumns)
		}
		if int64(len(columns)) > limit.MaxCells-cells {
			return nil, fmt.Errorf("%w: MaxCells: sheet has %d cells, limit %d", ErrLimit, cells+int64(len(columns)), limit.MaxCells)
		}
		cells += int64(len(columns))
		if isFullyEmptyRow(columns) {
			continue
		}
		dataRows++
		if dataRows > limit.MaxRows {
			return nil, fmt.Errorf("%w: MaxRows: sheet has %d data rows, limit %d", ErrLimit, dataRows, limit.MaxRows)
		}
		result = append(result, classifyParseRow(
			rowNo,
			p.SheetName,
			cellValue(columns, numberIdx),
			cellValue(columns, typeIdx),
			firstType,
		))
	}
	if err := rowsIter.Error(); err != nil {
		return nil, fmt.Errorf("iterate sheet rows: %w", err)
	}
	if err := rowsIter.Close(); err != nil {
		return nil, fmt.Errorf("close sheet rows: %w", err)
	}
	closed = true
	return result, nil
}

// RegistryImporter сохраняет и подтверждает загруженные строки реестра.
type RegistryImporter struct {
	pool *pgxpool.Pool
}

// NewRegistryImporter создает импортер реестра над пулом pgx.
func NewRegistryImporter(pool *pgxpool.Pool) *RegistryImporter {
	return &RegistryImporter{pool: pool}
}

type importRowPayload struct {
	NumberRaw     string `json:"number_raw"`
	SizeTypeRaw   string `json:"size_type_raw"`
	Status        string `json:"status"`
	ExpectedDigit int    `json:"expected_digit"`
	Reason        string `json:"reason"`
}

type queryRower interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// requireActiveDispatcher перечитывает роль и активность пользователя из БД.
func requireActiveDispatcher(ctx context.Context, q queryRower, authorID int64) error {
	if authorID <= 0 {
		return fmt.Errorf("%w: invalid author id", ErrForbidden)
	}
	var role string
	var active bool
	err := q.QueryRow(ctx, `SELECT role, is_active FROM users WHERE id = $1`, authorID).Scan(&role, &active)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: unknown author %d", ErrForbidden, authorID)
	}
	if err != nil {
		return fmt.Errorf("load author %d: %w", authorID, err)
	}
	if role != "dispatcher" || !active {
		return fmt.Errorf("%w: author %d is not an active dispatcher", ErrForbidden, authorID)
	}
	return nil
}

func normalizeSHA256(value string) (string, error) {
	if len(value) != 64 {
		return "", fmt.Errorf("%w: expected 64 hex characters", ErrInvalidFileHash)
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') {
			continue
		}
		return "", fmt.Errorf("%w: non-hex character", ErrInvalidFileHash)
	}
	return strings.ToLower(value), nil
}

func validParseStatus(status string) bool {
	switch status {
	case StatusOK, StatusError, StatusDuplicate, StatusConflict, StatusInvalid:
		return true
	default:
		return false
	}
}

// StageRegistry сохраняет серверную загрузку реестра и строки одной транзакцией.
//
// Автор должен быть активным диспетчером. SHA-256 проверяется как 64 hex.
// Браузер получает только batchID; данные строк остаются на сервере.
func (im *RegistryImporter) StageRegistry(ctx context.Context, fileName, fileSHA256 string, p SheetProfile, rows []RegistryRow, authorID int64) (batchID int64, err error) {
	if im == nil || im.pool == nil {
		return 0, errors.New("imports: registry importer is not configured")
	}
	if _, _, err := validateProfile(p); err != nil {
		return 0, err
	}
	hash, err := normalizeSHA256(fileSHA256)
	if err != nil {
		return 0, err
	}
	for i := range rows {
		if rows[i].RowNo <= 0 {
			return 0, fmt.Errorf("imports: row at index %d has invalid row number", i)
		}
		if !validParseStatus(rows[i].Status) {
			return 0, fmt.Errorf("imports: row %d has unsupported status %q", rows[i].RowNo, rows[i].Status)
		}
		if rows[i].ExpectedDigit < 0 || rows[i].ExpectedDigit > 9 {
			return 0, fmt.Errorf("imports: row %d has invalid expected digit %d", rows[i].RowNo, rows[i].ExpectedDigit)
		}
	}
	profileJSON, err := json.Marshal(struct {
		SheetProfile
		MappingVersion string `json:"mapping_version"`
	}{SheetProfile: p, MappingVersion: RegistryMappingVersion})
	if err != nil {
		return 0, fmt.Errorf("marshal sheet profile: %w", err)
	}

	tx, err := im.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin stage transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := requireActiveDispatcher(ctx, tx, authorID); err != nil {
		return 0, err
	}
	err = tx.QueryRow(ctx, `
INSERT INTO import_batches (kind, file_name, file_sha256, sheet_name, profile, uploaded_by)
VALUES ('registry', $1, $2, $3, $4::jsonb, $5)
RETURNING id`, fileName, hash, p.SheetName, string(profileJSON), authorID).Scan(&batchID)
	if err != nil {
		return 0, fmt.Errorf("insert import batch: %w", err)
	}
	for _, row := range rows {
		payload := importRowPayload{
			NumberRaw:     row.NumberRaw,
			SizeTypeRaw:   row.SizeTypeRaw,
			Status:        row.Status,
			ExpectedDigit: row.ExpectedDigit,
			Reason:        row.Reason,
		}
		payloadJSON, err := json.Marshal(payload)
		if err != nil {
			return 0, fmt.Errorf("marshal row %d payload: %w", row.RowNo, err)
		}
		var normalized *string
		if n, err := domain.ValidateContainerNumber(row.NumberRaw); err == nil {
			value := n.Number
			normalized = &value
		}
		if _, err := tx.Exec(ctx, `
INSERT INTO import_rows (
    batch_id, row_no, sheet_name, raw_payload, container_number_normalized,
    status, reason, expected_digit
) VALUES ($1, $2, $3, $4::jsonb, $5, $6, $7, $8)`,
			batchID, row.RowNo, p.SheetName, string(payloadJSON), normalized,
			row.Status, row.Reason, row.ExpectedDigit); err != nil {
			return 0, fmt.Errorf("insert import row %d: %w", row.RowNo, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit stage transaction: %w", err)
	}
	return batchID, nil
}

// BatchRows возвращает серверные строки загрузки для предпросмотра и продолжения.
func (im *RegistryImporter) BatchRows(ctx context.Context, batchID int64, authorID int64) ([]StagedRow, error) {
	if im == nil || im.pool == nil {
		return nil, errors.New("imports: registry importer is not configured")
	}
	if err := requireActiveDispatcher(ctx, im.pool, authorID); err != nil {
		return nil, err
	}
	var kind string
	var uploadedBy int64
	err := im.pool.QueryRow(ctx, `SELECT kind, uploaded_by FROM import_batches WHERE id = $1`, batchID).Scan(&kind, &uploadedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("%w: batch %d", ErrBatchNotFound, batchID)
	}
	if err != nil {
		return nil, fmt.Errorf("load import batch: %w", err)
	}
	if uploadedBy != authorID {
		return nil, fmt.Errorf("%w: batch %d belongs to another user", ErrForbidden, batchID)
	}
	if kind != "registry" {
		return nil, fmt.Errorf("%w: batch %d has kind %q", ErrBatchKind, batchID, kind)
	}
	rows, err := im.pool.Query(ctx, `
SELECT id, row_no, raw_payload, status, reason, COALESCE(expected_digit, 0),
       container_id, processed_at IS NOT NULL
FROM import_rows
WHERE batch_id = $1
ORDER BY row_no, id`, batchID)
	if err != nil {
		return nil, fmt.Errorf("load import rows: %w", err)
	}
	defer rows.Close()
	result := make([]StagedRow, 0)
	for rows.Next() {
		var staged StagedRow
		var rawBytes []byte
		if err := rows.Scan(
			&staged.RowID, &staged.RowNo, &rawBytes, &staged.Status, &staged.Reason,
			&staged.ExpectedDigit, &staged.ContainerID, &staged.Processed,
		); err != nil {
			return nil, fmt.Errorf("scan import row: %w", err)
		}
		var payload importRowPayload
		if err := json.Unmarshal(rawBytes, &payload); err != nil {
			return nil, fmt.Errorf("decode import row %d payload: %w", staged.RowNo, err)
		}
		staged.NumberRaw = payload.NumberRaw
		staged.SizeTypeRaw = payload.SizeTypeRaw
		result = append(result, staged)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate import rows: %w", err)
	}
	return result, nil
}

type batchRowInfo struct {
	ID        int64
	RowNo     int
	Relation  string
	FirstType string
}

// loadBatchRowInfos перечитывает исходные payload строк загрузки и вычисляет
// отношение текущей строки к более ранним строкам файла: дубль или конфликт типа.
func loadBatchRowInfos(ctx context.Context, pool *pgxpool.Pool, batchID int64) (map[int64]batchRowInfo, error) {
	rows, err := pool.Query(ctx, `
SELECT id, row_no, raw_payload
FROM import_rows
WHERE batch_id = $1
ORDER BY row_no, id`, batchID)
	if err != nil {
		return nil, fmt.Errorf("load import rows: %w", err)
	}
	defer rows.Close()
	byID := make(map[int64]batchRowInfo)
	firstTypeByNumber := make(map[string]string)
	for rows.Next() {
		var id int64
		var rowNo int
		var rawBytes []byte
		if err := rows.Scan(&id, &rowNo, &rawBytes); err != nil {
			return nil, fmt.Errorf("scan import row: %w", err)
		}
		var payload importRowPayload
		if err := json.Unmarshal(rawBytes, &payload); err != nil {
			return nil, fmt.Errorf("decode import row %d payload: %w", rowNo, err)
		}
		info := batchRowInfo{ID: id, RowNo: rowNo, Relation: "unique"}
		class := classifyRaw(payload.NumberRaw, payload.SizeTypeRaw)
		if class.Status == StatusOK {
			if previousType, ok := firstTypeByNumber[class.Normalized]; ok {
				info.FirstType = previousType
				if previousType == class.Type {
					info.Relation = StatusDuplicate
				} else {
					info.Relation = StatusConflict
				}
			} else {
				firstTypeByNumber[class.Normalized] = class.Type
			}
		}
		byID[id] = info
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate import rows: %w", err)
	}
	return byID, nil
}

// ConfirmRegistry подтверждает выбранные строки загрузки по одной транзакции на строку.
//
// Метод заново проверяет активного диспетчера, вид загрузки, принадлежность строк
// и исходные данные raw_payload. Уже обработанные строки возвращают сохраненный
// результат без записи, что обеспечивает безопасное продолжение после обрыва.
func (im *RegistryImporter) ConfirmRegistry(ctx context.Context, batchID int64, selectedRowIDs []int64, authorID int64) (outcomes []RowOutcome, err error) {
	if im == nil || im.pool == nil {
		return nil, errors.New("imports: registry importer is not configured")
	}
	if err := requireActiveDispatcher(ctx, im.pool, authorID); err != nil {
		return nil, err
	}
	var kind string
	var uploadedBy int64
	err = im.pool.QueryRow(ctx, `SELECT kind, uploaded_by FROM import_batches WHERE id = $1`, batchID).Scan(&kind, &uploadedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("%w: batch %d", ErrBatchNotFound, batchID)
	}
	if err != nil {
		return nil, fmt.Errorf("load import batch: %w", err)
	}
	if uploadedBy != authorID {
		return nil, fmt.Errorf("%w: batch %d belongs to another user", ErrForbidden, batchID)
	}
	if kind != "registry" {
		return nil, fmt.Errorf("%w: batch %d has kind %q", ErrBatchKind, batchID, kind)
	}

	byID, err := loadBatchRowInfos(ctx, im.pool, batchID)
	if err != nil {
		return nil, err
	}
	seen := make(map[int64]bool, len(selectedRowIDs))
	for _, id := range selectedRowIDs {
		if _, ok := byID[id]; !ok {
			return nil, fmt.Errorf("%w: row %d", ErrRowNotInBatch, id)
		}
		seen[id] = true
	}
	all := make([]batchRowInfo, 0, len(byID))
	for _, info := range byID {
		all = append(all, info)
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].RowNo != all[j].RowNo {
			return all[i].RowNo < all[j].RowNo
		}
		return all[i].ID < all[j].ID
	})

	outcomes = make([]RowOutcome, 0, len(all))
	for _, info := range all {
		if !seen[info.ID] {
			outcomes = append(outcomes, RowOutcome{RowID: info.ID, RowNo: info.RowNo, Status: StatusNotProcessed, Reason: "строка не выбрана"})
			continue
		}
		if err := ctx.Err(); err != nil {
			return outcomes, err
		}
		outcome, err := im.confirmRow(ctx, batchID, info.ID, authorID, info.Relation, info.FirstType)
		if err != nil {
			return outcomes, err
		}
		outcomes = append(outcomes, outcome)
	}

	if _, err := im.pool.Exec(ctx, `
UPDATE import_batches b
SET confirmed_by = $2, confirmed_at = now()
WHERE b.id = $1
  AND b.confirmed_at IS NULL
  AND NOT EXISTS (
      SELECT 1 FROM import_rows r
      WHERE r.batch_id = b.id AND r.processed_at IS NULL
  )`, batchID, authorID); err != nil {
		return outcomes, fmt.Errorf("mark import batch confirmed: %w", err)
	}
	return outcomes, nil
}

// confirmRow обрабатывает одну строку в отдельной транзакции.
// Имя BIC-владельца в containers.owner_code - первые три буквы номера,
// а не четырехбуквенный префикс domain.Normalized.OwnerCode из T2.
func (im *RegistryImporter) confirmRow(ctx context.Context, batchID, rowID, authorID int64, relation, firstType string) (RowOutcome, error) {
	tx, err := im.pool.Begin(ctx)
	if err != nil {
		return RowOutcome{}, fmt.Errorf("begin confirm row %d transaction: %w", rowID, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if err := requireActiveDispatcher(ctx, tx, authorID); err != nil {
		return RowOutcome{}, err
	}
	var rowNo int
	var rawBytes []byte
	var storedStatus, storedReason string
	var storedExpected int
	var storedContainerID *int64
	var processed bool
	err = tx.QueryRow(ctx, `
SELECT row_no, raw_payload, status, reason, COALESCE(expected_digit, 0),
       container_id, processed_at IS NOT NULL
FROM import_rows
WHERE id = $1 AND batch_id = $2
FOR UPDATE`, rowID, batchID).Scan(
		&rowNo, &rawBytes, &storedStatus, &storedReason, &storedExpected,
		&storedContainerID, &processed,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return RowOutcome{}, fmt.Errorf("%w: row %d", ErrRowNotInBatch, rowID)
	}
	if err != nil {
		return RowOutcome{}, fmt.Errorf("lock import row %d: %w", rowID, err)
	}
	if processed {
		return RowOutcome{
			RowID:         rowID,
			RowNo:         rowNo,
			Status:        storedStatus,
			Reason:        storedReason,
			ExpectedDigit: storedExpected,
			ContainerID:   storedContainerID,
		}, nil
	}

	var payload importRowPayload
	if err := json.Unmarshal(rawBytes, &payload); err != nil {
		return RowOutcome{}, fmt.Errorf("decode import row %d payload: %w", rowID, err)
	}
	class := classifyRaw(payload.NumberRaw, payload.SizeTypeRaw)
	finalStatus := ""
	finalReason := ""
	finalExpected := 0
	var finalContainerID *int64

	switch class.Status {
	case StatusInvalid:
		finalStatus = StatusInvalid
		finalReason = class.Reason
	case StatusError:
		finalStatus = StatusError
		finalReason = class.Reason
		finalExpected = class.ExpectedDigit
	case StatusOK:
		if relation == StatusConflict {
			finalStatus = StatusConflict
			finalReason = fmt.Sprintf("конфликт типа контейнера в файле: ранее указан %q, сейчас %q", firstType, class.Type)
			break
		}
		var insertedID int64
		err := tx.QueryRow(ctx, `
INSERT INTO containers (container_number, size_type_code, owner_code)
VALUES ($1, $2, $3)
ON CONFLICT (container_number) DO NOTHING
RETURNING id`, class.Normalized, class.Type, class.Normalized[:3]).Scan(&insertedID)
		if err == nil {
			finalStatus = StatusCreated
			finalContainerID = &insertedID
			break
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return RowOutcome{}, fmt.Errorf("insert container %s: %w", class.Normalized, err)
		}
		var existingID int64
		var existingType string
		if err := tx.QueryRow(ctx, `
SELECT id, size_type_code
FROM containers
WHERE container_number = $1`, class.Normalized).Scan(&existingID, &existingType); err != nil {
			return RowOutcome{}, fmt.Errorf("lookup existing container %s: %w", class.Normalized, err)
		}
		existingType = strings.TrimSpace(existingType)
		if existingType == class.Type {
			finalStatus = StatusDuplicate
			finalReason = "контейнер уже существует с тем же типом"
		} else {
			finalStatus = StatusConflict
			finalReason = fmt.Sprintf("конфликт типа с существующим контейнером: %q, в файле %q", existingType, class.Type)
		}
		finalContainerID = &existingID
	default:
		return RowOutcome{}, fmt.Errorf("unexpected row classification %q", class.Status)
	}

	if _, err := tx.Exec(ctx, `
UPDATE import_rows
SET status = $3, container_id = $4, reason = $5, expected_digit = $6,
    processed_by = $7, processed_at = now()
WHERE id = $1 AND batch_id = $2`,
		rowID, batchID, finalStatus, finalContainerID, finalReason,
		finalExpected, authorID); err != nil {
		return RowOutcome{}, fmt.Errorf("update import row %d: %w", rowID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return RowOutcome{}, fmt.Errorf("commit import row %d: %w", rowID, err)
	}
	return RowOutcome{
		RowID:         rowID,
		RowNo:         rowNo,
		Status:        finalStatus,
		Reason:        finalReason,
		ExpectedDigit: finalExpected,
		ContainerID:   finalContainerID,
	}, nil
}
