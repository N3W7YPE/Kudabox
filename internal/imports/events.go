package imports

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/xuri/excelize/v2"

	"kudabox/internal/containers"
	"kudabox/internal/domain"
)

// DefaultEventsProducer задает имя источника событий по умолчанию для шаблона v1.
const DefaultEventsProducer = "excel-v1"

// EventsTemplateVersion задает версию фиксированного шаблона импорта событий.
const EventsTemplateVersion = "v1"

// EventsHeader задает точные имена колонок шаблона событий v1 в порядке следования.
var EventsHeader = []string{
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

// ErrInvalidProducer сообщает, что имя источника событий недопустимо.
var ErrInvalidProducer = errors.New("imports: invalid producer")

// CorrectionFieldError reports a field that is not part of an operational correction.
type CorrectionFieldError struct {
	Field string
}

func (e CorrectionFieldError) Error() string {
	return fmt.Sprintf("correction field %q is not allowed for an operational correction", e.Field)
}

func (e CorrectionFieldError) Unwrap() error { return containers.ErrInvalid }

// ReviewRejectOnlyError сообщает, что конфликт external_id относится к разным
// контейнерам: принятие такого кандидата запрещено контрактом T5/T8, решение
// может быть только отклонено (reject). Ошибка валидации, а не запрета роли.
type ReviewRejectOnlyError struct {
	ReviewID int64
	Reason   string
}

func (e ReviewRejectOnlyError) Error() string {
	if e.Reason == "" {
		return fmt.Sprintf("review %d: cross-container external_id conflict is reject-only", e.ReviewID)
	}
	return fmt.Sprintf("review %d: %s", e.ReviewID, e.Reason)
}

func (e ReviewRejectOnlyError) Unwrap() error { return containers.ErrInvalid }

var producerNamespacePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// EventRow описывает одну разобранную строку шаблона событий v1.
type EventRow struct {
	RowNo                     int
	Sheet                     string
	ContainerNumberRaw        string
	ContainerNumberNormalized string
	EventType                 domain.EventType
	PlannedOrActual           domain.PlannedActual
	FactDate                  time.Time
	DateOnly                  bool
	Facility                  string
	LoadStatus                string
	TripNumber                string
	Reason                    string
	RowID                     string
	Status                    string
	ParseReason               string
}

// EventOutcome описывает результат подтверждения выбранной строки загрузки событий.
type EventOutcome struct {
	RowID        int64
	RowNo        int
	Status       string
	Reason       string
	ContainerID  *int64
	EventID      *int64
	ReviewID     *int64
	ReviewStatus string
	// ReviewRejectOnly означает cross-container external_id conflict:
	// принятие запрещено (ReviewRejectOnlyError), T9 показывает только reject.
	ReviewRejectOnly bool
}

// StagedEventRow описывает сохраненную сервером строку загрузки событий.
type StagedEventRow struct {
	RowID                     int64
	RowNo                     int
	Sheet                     string
	ContainerNumberRaw        string
	ContainerNumberNormalized string
	EventType                 string
	PlannedOrActual           string
	FactDate                  time.Time
	DateOnly                  bool
	Facility                  string
	LoadStatus                string
	TripNumber                string
	Reason                    string
	SourceRowID               string
	Status                    string
	ParseReason               string
	ContainerID               *int64
	EventID                   *int64
	ReviewID                  *int64
	ReviewStatus              string
	// ReviewRejectOnly отмечает cross-container external_id conflict для T9:
	// в интерфейсе доступно только отклонение, без формы принятия.
	ReviewRejectOnly bool
	Processed        bool
}

type eventValidationInput struct {
	ContainerNumberRaw string
	EventType          string
	PlannedOrActual    string
	FactDate           time.Time
	DateOnly           bool
	FactDateError      string
	Facility           string
	LoadStatus         string
	TripNumber         string
	Reason             string
	RowID              string
}

func validateEventContainer(raw string) (normalized, status, reason string) {
	if strings.TrimSpace(raw) == "" {
		return "", StatusInvalid, "не указан номер контейнера"
	}
	n, err := domain.ValidateContainerNumber(raw)
	if err != nil {
		var check domain.ErrCheckDigit
		switch {
		case errors.Is(err, domain.ErrCategory):
			return "", StatusError, "категория контейнера должна быть U"
		case errors.As(err, &check):
			return "", StatusError, fmt.Sprintf("неверная контрольная цифра: ожидается %d", check.Expected)
		case errors.Is(err, domain.ErrFormat):
			return "", StatusError, "неверный формат номера контейнера"
		default:
			return "", StatusError, "ошибка проверки номера контейнера"
		}
	}
	return n.Number, StatusOK, ""
}

func classifyEventInput(in eventValidationInput) (string, string) {
	if _, status, reason := validateEventContainer(in.ContainerNumberRaw); status != StatusOK {
		return status, reason
	}
	if strings.TrimSpace(in.RowID) == "" {
		return StatusInvalid, "не указан row_id"
	}
	eventType := domain.EventType(strings.ToUpper(strings.TrimSpace(in.EventType)))
	if eventType == "" {
		return StatusError, "не указан тип события"
	}
	switch eventType {
	case domain.EventGateIn, domain.EventGateOut, domain.EventTripAssigned, domain.EventTripReleased:
	case domain.EventLeaseIssued, domain.EventLeaseReturned, domain.EventSurveyCompleted,
		domain.EventRepairDispatched, domain.EventRepairCompleted, domain.EventInventoryConfirmed,
		domain.EventCorrection:
		return StatusInvalid, fmt.Sprintf("тип события %s нельзя загрузить из Excel: доступны только GATE_IN, GATE_OUT, TRIP_ASSIGNED, TRIP_RELEASED", eventType)
	default:
		return StatusError, fmt.Sprintf("неизвестный тип события %q", eventType)
	}
	planned := strings.ToLower(strings.TrimSpace(in.PlannedOrActual))
	if planned != string(domain.Planned) && planned != string(domain.Actual) {
		return StatusError, "planned_or_actual должен быть planned или actual"
	}
	switch eventType {
	case domain.EventGateIn, domain.EventGateOut:
		if planned != string(domain.Actual) {
			return StatusInvalid, fmt.Sprintf("для %s planned_or_actual должен быть actual", eventType)
		}
	case domain.EventTripAssigned:
		if planned != string(domain.Planned) {
			return StatusInvalid, "для TRIP_ASSIGNED planned_or_actual должен быть planned"
		}
	case domain.EventTripReleased:
		// TRIP_RELEASED допускает planned и actual.
	}
	if in.FactDateError != "" {
		return StatusError, in.FactDateError
	}
	if in.FactDate.IsZero() {
		return StatusError, "не указана или некорректна дата факта"
	}
	load := strings.ToLower(strings.TrimSpace(in.LoadStatus))
	if load != "" && load != "full" && load != "empty" && load != "unknown" {
		return StatusInvalid, "недопустимая гружёность load_status: ожидается full, empty или unknown"
	}
	switch eventType {
	case domain.EventGateIn:
		if strings.TrimSpace(in.Facility) == "" {
			return StatusInvalid, "для GATE_IN не указана площадка"
		}
		if load == "" {
			return StatusInvalid, "для GATE_IN не указана гружёность"
		}
	case domain.EventTripAssigned:
		if strings.TrimSpace(in.TripNumber) == "" {
			return StatusInvalid, "для TRIP_ASSIGNED не указан номер рейса"
		}
	case domain.EventTripReleased:
		if strings.TrimSpace(in.TripNumber) == "" {
			return StatusInvalid, "для TRIP_RELEASED не указан номер рейса"
		}
		if strings.TrimSpace(in.Reason) == "" {
			return StatusInvalid, "для TRIP_RELEASED не указана причина"
		}
	}
	return StatusOK, ""
}

func operatorLocation() *time.Location {
	loc, err := time.LoadLocation("Europe/Kaliningrad")
	if err != nil {
		return time.FixedZone("Europe/Kaliningrad", 2*60*60)
	}
	return loc
}

func parseFactDateTime(dateRaw, timeRaw string) (time.Time, bool, string) {
	dateRaw = strings.TrimSpace(dateRaw)
	timeRaw = strings.TrimSpace(timeRaw)
	if dateRaw == "" {
		return time.Time{}, false, "не указана дата факта"
	}
	date, err := time.Parse("2006-01-02", dateRaw)
	if err != nil {
		return time.Time{}, false, "неверная дата факта: ожидается YYYY-MM-DD"
	}
	if timeRaw == "" {
		return time.Date(date.Year(), date.Month(), date.Day(), 0, 0, 0, 0, time.UTC), true, ""
	}
	layout := "15:04"
	if len(timeRaw) == 8 {
		layout = "15:04:05"
	} else if len(timeRaw) != 5 {
		return time.Time{}, false, "неверное время факта: ожидается HH:MM или HH:MM:SS"
	}
	parsedTime, err := time.Parse(layout, timeRaw)
	if err != nil {
		return time.Time{}, false, "неверное время факта: ожидается HH:MM или HH:MM:SS"
	}
	loc := operatorLocation()
	return time.Date(date.Year(), date.Month(), date.Day(), parsedTime.Hour(), parsedTime.Minute(), parsedTime.Second(), 0, loc).UTC(), false, ""
}

func validateEventsHeader(row []string) error {
	end := len(row)
	for end > 0 && strings.TrimSpace(row[end-1]) == "" {
		end--
	}
	if end != len(EventsHeader) {
		return fmt.Errorf("%w: events header must have %d columns in order", ErrLayout, len(EventsHeader))
	}
	for i, want := range EventsHeader {
		got := strings.TrimSpace(row[i])
		if !strings.EqualFold(got, want) {
			return fmt.Errorf("%w: column %d header %q, want %q", ErrLayout, i+1, row[i], want)
		}
	}
	return nil
}

// ParseEvents потоково читает первый лист XLSX и возвращает строки шаблона событий v1.
func ParseEvents(r io.Reader, limit RowLimit) ([]EventRow, error) {
	if r == nil {
		return nil, errors.New("imports: nil workbook reader")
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
		return nil, fmt.Errorf("%w: file exceeds %d bytes", ErrLimit, limit.MaxBytes)
	}
	options := excelize.Options{
		UnzipSizeLimit:    boundedMultiply(limit.MaxBytes, 10),
		UnzipXMLSizeLimit: boundedMultiply(limit.MaxBytes, 4),
	}
	workbook, err := excelize.OpenReader(bytes.NewReader(data), options)
	if err != nil {
		if isExcelizeSizeLimitError(err) {
			return nil, fmt.Errorf("%w: unpacked workbook exceeds the safe size limit: %v", ErrLimit, err)
		}
		return nil, fmt.Errorf("open xlsx: %w", err)
	}
	defer func() { _ = workbook.Close() }()

	sheets := workbook.GetSheetList()
	if len(sheets) == 0 {
		return nil, fmt.Errorf("%w: workbook has no sheets", ErrLayout)
	}
	if len(sheets) > limit.MaxSheets {
		return nil, fmt.Errorf("%w: workbook has %d sheets, limit %d", ErrLimit, len(sheets), limit.MaxSheets)
	}
	sheet := sheets[0]
	rowsIter, err := workbook.Rows(sheet)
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
		return nil, fmt.Errorf("%w: header row has %d columns, limit %d", ErrLimit, len(header), limit.MaxColumns)
	}
	cells := int64(len(header))
	if cells > limit.MaxCells {
		return nil, fmt.Errorf("%w: sheet has more than %d cells", ErrLimit, limit.MaxCells)
	}
	if err := validateEventsHeader(header); err != nil {
		return nil, err
	}
	result := make([]EventRow, 0)
	rowNo := 1
	dataRows := 0
	for rowsIter.Next() {
		rowNo++
		scannedRows++
		if scannedRows > limit.MaxScannedRows {
			return nil, fmt.Errorf("%w: sheet has more than %d scanned rows", ErrLimit, limit.MaxScannedRows)
		}
		columns, err := rowsIter.Columns()
		if err != nil {
			return nil, fmt.Errorf("read row %d: %w", rowNo, err)
		}
		if len(columns) > limit.MaxColumns {
			return nil, fmt.Errorf("%w: row %d has %d columns, limit %d", ErrLimit, rowNo, len(columns), limit.MaxColumns)
		}
		if int64(len(columns)) > limit.MaxCells-cells {
			return nil, fmt.Errorf("%w: sheet has more than %d cells", ErrLimit, limit.MaxCells)
		}
		cells += int64(len(columns))
		if isFullyEmptyRow(columns) {
			continue
		}
		dataRows++
		if dataRows > limit.MaxRows {
			return nil, fmt.Errorf("%w: sheet has more than %d data rows", ErrLimit, limit.MaxRows)
		}
		result = append(result, parseEventRow(rowNo, sheet, columns))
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

func parseEventRow(rowNo int, sheet string, columns []string) EventRow {
	rawContainer := cellValue(columns, 0)
	eventTypeRaw := strings.ToUpper(strings.TrimSpace(cellValue(columns, 1)))
	plannedRaw := strings.ToLower(strings.TrimSpace(cellValue(columns, 2)))
	factDate, dateOnly, factDateErr := parseFactDateTime(cellValue(columns, 3), cellValue(columns, 4))
	row := EventRow{
		RowNo:              rowNo,
		Sheet:              sheet,
		ContainerNumberRaw: rawContainer,
		EventType:          domain.EventType(eventTypeRaw),
		PlannedOrActual:    domain.PlannedActual(plannedRaw),
		FactDate:           factDate,
		DateOnly:           dateOnly,
		Facility:           strings.TrimSpace(cellValue(columns, 5)),
		LoadStatus:         strings.ToLower(strings.TrimSpace(cellValue(columns, 6))),
		TripNumber:         strings.TrimSpace(cellValue(columns, 7)),
		Reason:             strings.TrimSpace(cellValue(columns, 8)),
		RowID:              strings.TrimSpace(cellValue(columns, 9)),
	}
	if normalized, status, _ := validateEventContainer(rawContainer); status == StatusOK {
		row.ContainerNumberNormalized = normalized
	}
	row.Status, row.ParseReason = classifyEventInput(eventValidationInput{
		ContainerNumberRaw: rawContainer,
		EventType:          eventTypeRaw,
		PlannedOrActual:    plannedRaw,
		FactDate:           factDate,
		DateOnly:           dateOnly,
		FactDateError:      factDateErr,
		Facility:           row.Facility,
		LoadStatus:         row.LoadStatus,
		TripNumber:         row.TripNumber,
		Reason:             row.Reason,
		RowID:              row.RowID,
	})
	return row
}

type eventBatchProfile struct {
	Producer string `json:"producer"`
	Template string `json:"template"`
}

type eventRowPayload struct {
	RowNo                     int    `json:"row_no"`
	Sheet                     string `json:"sheet"`
	ContainerNumberRaw        string `json:"container_number_raw"`
	ContainerNumberNormalized string `json:"container_number_normalized"`
	EventType                 string `json:"event_type"`
	PlannedOrActual           string `json:"planned_or_actual"`
	FactDate                  string `json:"fact_date"`
	DateOnly                  bool   `json:"date_only"`
	Facility                  string `json:"facility"`
	LoadStatus                string `json:"load_status"`
	TripNumber                string `json:"trip_number"`
	Reason                    string `json:"reason"`
	RowID                     string `json:"row_id"`
	Status                    string `json:"status"`
	ParseReason               string `json:"parse_reason"`
}

func eventRowPayloadFromRow(row EventRow) eventRowPayload {
	factDate := ""
	if !row.FactDate.IsZero() {
		utc := row.FactDate.UTC()
		if row.DateOnly {
			factDate = utc.Format("2006-01-02")
		} else {
			factDate = utc.Format(time.RFC3339Nano)
		}
	}
	normalized := row.ContainerNumberNormalized
	if n, status, _ := validateEventContainer(row.ContainerNumberRaw); status == StatusOK {
		normalized = n
	}
	return eventRowPayload{
		RowNo:                     row.RowNo,
		Sheet:                     row.Sheet,
		ContainerNumberRaw:        row.ContainerNumberRaw,
		ContainerNumberNormalized: normalized,
		EventType:                 string(row.EventType),
		PlannedOrActual:           string(row.PlannedOrActual),
		FactDate:                  factDate,
		DateOnly:                  row.DateOnly,
		Facility:                  row.Facility,
		LoadStatus:                row.LoadStatus,
		TripNumber:                row.TripNumber,
		Reason:                    row.Reason,
		RowID:                     row.RowID,
		Status:                    row.Status,
		ParseReason:               row.ParseReason,
	}
}

func eventRowFromPayload(raw []byte) (EventRow, error) {
	var p eventRowPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return EventRow{}, fmt.Errorf("decode events raw payload: %w", err)
	}
	factDate := time.Time{}
	factDateErr := ""
	factRaw := strings.TrimSpace(p.FactDate)
	switch {
	case factRaw == "":
		factDateErr = "не указана дата факта"
	case p.DateOnly:
		parsed, err := time.Parse("2006-01-02", factRaw)
		if err != nil {
			factDateErr = "неверная дата факта: ожидается YYYY-MM-DD"
		} else {
			factDate = parsed.UTC()
		}
	default:
		parsed, err := time.Parse(time.RFC3339Nano, factRaw)
		if err != nil {
			factDateErr = "неверная дата факта"
		} else {
			factDate = parsed.UTC()
		}
	}
	row := EventRow{
		RowNo:              p.RowNo,
		Sheet:              p.Sheet,
		ContainerNumberRaw: p.ContainerNumberRaw,
		EventType:          domain.EventType(strings.ToUpper(strings.TrimSpace(p.EventType))),
		PlannedOrActual:    domain.PlannedActual(strings.ToLower(strings.TrimSpace(p.PlannedOrActual))),
		FactDate:           factDate,
		DateOnly:           p.DateOnly,
		Facility:           strings.TrimSpace(p.Facility),
		LoadStatus:         strings.ToLower(strings.TrimSpace(p.LoadStatus)),
		TripNumber:         strings.TrimSpace(p.TripNumber),
		Reason:             strings.TrimSpace(p.Reason),
		RowID:              strings.TrimSpace(p.RowID),
	}
	if normalized, status, _ := validateEventContainer(row.ContainerNumberRaw); status == StatusOK {
		row.ContainerNumberNormalized = normalized
	}
	row.Status, row.ParseReason = classifyEventInput(eventValidationInput{
		ContainerNumberRaw: row.ContainerNumberRaw,
		EventType:          string(row.EventType),
		PlannedOrActual:    string(row.PlannedOrActual),
		FactDate:           factDate,
		DateOnly:           p.DateOnly,
		FactDateError:      factDateErr,
		Facility:           row.Facility,
		LoadStatus:         row.LoadStatus,
		TripNumber:         row.TripNumber,
		Reason:             row.Reason,
		RowID:              row.RowID,
	})
	return row, nil
}

// EventsImporter сохраняет и подтверждает события из XLSX и решения по конфликтам.
type EventsImporter struct {
	pool    *pgxpool.Pool
	store   *containers.Store
	gateway *containers.Gateway
}

// NewEventsImporter создает импортер событий над пулом pgx.
func NewEventsImporter(pool *pgxpool.Pool) *EventsImporter {
	store := containers.NewStore(pool)
	return &EventsImporter{pool: pool, store: store, gateway: containers.NewGateway(pool, store)}
}

// StageEvents сохраняет загрузку событий и строки одной транзакцией.
func (im *EventsImporter) StageEvents(ctx context.Context, fileName, fileSHA256, producer string, rows []EventRow, authorID int64) (batchID int64, err error) {
	if im == nil || im.pool == nil {
		return 0, errors.New("imports: events importer is not configured")
	}
	producer = strings.TrimSpace(producer)
	if producer == "" {
		return 0, fmt.Errorf("%w: producer is required", ErrInvalidProducer)
	}
	if !producerNamespacePattern.MatchString(producer) {
		return 0, fmt.Errorf("%w: producer %q must match [A-Za-z0-9][A-Za-z0-9._-]{0,63}", ErrInvalidProducer, producer)
	}
	hash, err := normalizeSHA256(fileSHA256)
	if err != nil {
		return 0, err
	}
	for i := range rows {
		if rows[i].RowNo <= 0 {
			return 0, fmt.Errorf("imports: row at index %d has invalid row number", i)
		}
		switch rows[i].Status {
		case StatusOK, StatusError, StatusInvalid:
		default:
			return 0, fmt.Errorf("imports: row %d has unsupported status %q", rows[i].RowNo, rows[i].Status)
		}
	}
	sheetName := ""
	if len(rows) > 0 {
		sheetName = rows[0].Sheet
	}
	profileJSON, err := json.Marshal(eventBatchProfile{Producer: producer, Template: EventsTemplateVersion})
	if err != nil {
		return 0, fmt.Errorf("marshal events profile: %w", err)
	}
	tx, err := im.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin stage events transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := requireActiveDispatcher(ctx, tx, authorID); err != nil {
		return 0, err
	}
	err = tx.QueryRow(ctx, `
INSERT INTO import_batches (kind, file_name, file_sha256, sheet_name, profile, uploaded_by)
VALUES ('events', $1, $2, $3, $4::jsonb, $5)
RETURNING id`, fileName, hash, sheetName, string(profileJSON), authorID).Scan(&batchID)
	if err != nil {
		return 0, fmt.Errorf("insert import batch: %w", err)
	}
	for _, row := range rows {
		payload := eventRowPayloadFromRow(row)
		payloadJSON, err := json.Marshal(payload)
		if err != nil {
			return 0, fmt.Errorf("marshal row %d payload: %w", row.RowNo, err)
		}
		var normalized *string
		if n, status, _ := validateEventContainer(row.ContainerNumberRaw); status == StatusOK {
			value := n
			normalized = &value
		}
		externalID := ""
		if rowID := strings.TrimSpace(row.RowID); rowID != "" {
			externalID = producer + ":" + rowID
		}
		rowSheet := row.Sheet
		if rowSheet == "" {
			rowSheet = sheetName
		}
		if _, err := tx.Exec(ctx, `
INSERT INTO import_rows (
    batch_id, row_no, sheet_name, raw_payload, container_number_normalized,
    external_id, status, reason
) VALUES ($1, $2, $3, $4::jsonb, $5, $6, $7, $8)`,
			batchID, row.RowNo, rowSheet, string(payloadJSON), normalized,
			externalID, row.Status, row.ParseReason); err != nil {
			return 0, fmt.Errorf("insert import row %d: %w", row.RowNo, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit stage events transaction: %w", err)
	}
	return batchID, nil
}

type eventBatchRow struct {
	ID             int64
	RowNo          int
	Raw            []byte
	StoredStatus   string
	StoredReason   string
	ContainerID    *int64
	CreatedEventID *int64
	EventReviewID  *int64
	Processed      bool
}

func loadEventsBatchProfile(ctx context.Context, q queryRower, batchID, authorID int64) (string, error) {
	var kind, producer string
	var uploadedBy int64
	err := q.QueryRow(ctx, `SELECT kind, uploaded_by, COALESCE(profile->>'producer', '') FROM import_batches WHERE id = $1`, batchID).Scan(&kind, &uploadedBy, &producer)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("%w: batch %d", ErrBatchNotFound, batchID)
	}
	if err != nil {
		return "", fmt.Errorf("load import batch: %w", err)
	}
	if uploadedBy != authorID {
		return "", fmt.Errorf("%w: batch %d belongs to another user", ErrForbidden, batchID)
	}
	if kind != "events" {
		return "", fmt.Errorf("%w: batch %d has kind %q", ErrBatchKind, batchID, kind)
	}
	producer = strings.TrimSpace(producer)
	if producer == "" {
		return "", fmt.Errorf("%w: batch %d has no events producer", ErrInvalidProducer, batchID)
	}
	return producer, nil
}

func loadEventBatchRows(ctx context.Context, pool *pgxpool.Pool, batchID int64) (map[int64]eventBatchRow, error) {
	rows, err := pool.Query(ctx, `
SELECT r.id, r.row_no, r.raw_payload, r.status, r.reason,
       r.container_id, r.created_event_id, r.event_review_id, r.processed_at IS NOT NULL
FROM import_rows r
WHERE r.batch_id = $1
ORDER BY r.row_no, r.id`, batchID)
	if err != nil {
		return nil, fmt.Errorf("load import rows: %w", err)
	}
	defer rows.Close()
	byID := make(map[int64]eventBatchRow)
	for rows.Next() {
		var row eventBatchRow
		if err := rows.Scan(&row.ID, &row.RowNo, &row.Raw, &row.StoredStatus, &row.StoredReason,
			&row.ContainerID, &row.CreatedEventID, &row.EventReviewID, &row.Processed); err != nil {
			return nil, fmt.Errorf("scan import row: %w", err)
		}
		byID[row.ID] = row
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate import rows: %w", err)
	}
	return byID, nil
}

func storedEventOutcome(row eventBatchRow) EventOutcome {
	return EventOutcome{
		RowID:       row.ID,
		RowNo:       row.RowNo,
		Status:      row.StoredStatus,
		Reason:      row.StoredReason,
		ContainerID: row.ContainerID,
		EventID:     row.CreatedEventID,
		ReviewID:    row.EventReviewID,
	}
}

// EventsBatchRows возвращает серверные строки загрузки событий для предпросмотра.
func (im *EventsImporter) EventsBatchRows(ctx context.Context, batchID int64, authorID int64) ([]StagedEventRow, error) {
	if im == nil || im.pool == nil {
		return nil, errors.New("imports: events importer is not configured")
	}
	if err := requireActiveDispatcher(ctx, im.pool, authorID); err != nil {
		return nil, err
	}
	if _, err := loadEventsBatchProfile(ctx, im.pool, batchID, authorID); err != nil {
		return nil, err
	}
	rows, err := im.pool.Query(ctx, `
SELECT r.id, r.row_no, r.sheet_name, r.raw_payload, r.status, r.reason,
       r.container_id, r.created_event_id, r.event_review_id, r.processed_at IS NOT NULL,
       COALESCE(er.status, ''),
       COALESCE(ce.container_id IS NOT NULL AND ce.container_id <> er.container_id, false)
FROM import_rows r
LEFT JOIN event_reviews er ON er.id = r.event_review_id
LEFT JOIN container_events ce ON ce.id = CASE
    WHEN (er.candidate_payload->>'existing_event_id') ~ '^[0-9]+$'
    THEN (er.candidate_payload->>'existing_event_id')::bigint
END
WHERE r.batch_id = $1
ORDER BY r.row_no, r.id`, batchID)
	if err != nil {
		return nil, fmt.Errorf("load import rows: %w", err)
	}
	defer rows.Close()
	result := make([]StagedEventRow, 0)
	for rows.Next() {
		var (
			id                                    int64
			rowNoInt                              int
			sheetName, storedStatus, storedReason string
			rawBytes                              []byte
			containerID, eventID, reviewID        *int64
			processed                             bool
			reviewStatus                          string
			reviewRejectOnly                      bool
		)
		if err := rows.Scan(&id, &rowNoInt, &sheetName, &rawBytes, &storedStatus, &storedReason,
			&containerID, &eventID, &reviewID, &processed, &reviewStatus, &reviewRejectOnly); err != nil {
			return nil, fmt.Errorf("scan import row: %w", err)
		}
		row, err := eventRowFromPayload(rawBytes)
		if err != nil {
			return nil, fmt.Errorf("decode import row %d payload: %w", rowNoInt, err)
		}
		result = append(result, StagedEventRow{
			RowID:                     id,
			RowNo:                     rowNoInt,
			Sheet:                     sheetName,
			ContainerNumberRaw:        row.ContainerNumberRaw,
			ContainerNumberNormalized: row.ContainerNumberNormalized,
			EventType:                 string(row.EventType),
			PlannedOrActual:           string(row.PlannedOrActual),
			FactDate:                  row.FactDate,
			DateOnly:                  row.DateOnly,
			Facility:                  row.Facility,
			LoadStatus:                row.LoadStatus,
			TripNumber:                row.TripNumber,
			Reason:                    row.Reason,
			SourceRowID:               row.RowID,
			Status:                    storedStatus,
			ParseReason:               storedReason,
			ContainerID:               containerID,
			EventID:                   eventID,
			ReviewID:                  reviewID,
			ReviewStatus:              reviewStatus,
			ReviewRejectOnly:          reviewRejectOnly,
			Processed:                 processed,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate import rows: %w", err)
	}
	return result, nil
}

// ConfirmEvents подтверждает выбранные строки загрузки событий по одной транзакции на строку.
func (im *EventsImporter) ConfirmEvents(ctx context.Context, batchID int64, selectedRowIDs []int64, authorID int64) (outcomes []EventOutcome, err error) {
	if im == nil || im.pool == nil || im.store == nil || im.gateway == nil {
		return nil, errors.New("imports: events importer is not configured")
	}
	if err := requireActiveDispatcher(ctx, im.pool, authorID); err != nil {
		return nil, err
	}
	producer, err := loadEventsBatchProfile(ctx, im.pool, batchID, authorID)
	if err != nil {
		return nil, err
	}
	byID, err := loadEventBatchRows(ctx, im.pool, batchID)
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
	all := make([]eventBatchRow, 0, len(byID))
	for _, row := range byID {
		all = append(all, row)
	}
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].RowNo != all[j].RowNo {
			return all[i].RowNo < all[j].RowNo
		}
		return all[i].ID < all[j].ID
	})
	outcomes = make([]EventOutcome, 0, len(all))
	for _, info := range all {
		if !seen[info.ID] {
			outcomes = append(outcomes, EventOutcome{RowID: info.ID, RowNo: info.RowNo, Status: StatusNotProcessed, Reason: "строка не выбрана"})
			continue
		}
		if err := ctx.Err(); err != nil {
			return outcomes, err
		}
		outcome, err := im.confirmEventRow(ctx, batchID, producer, info, authorID)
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
	// A decision can commit while confirm is processing rows or marking the
	// batch done. Read the status of all returned reviews in a fresh snapshot.
	if err := im.refreshOutcomeReviewStatuses(ctx, outcomes); err != nil {
		return nil, err
	}
	return outcomes, nil
}

var errImportRowAlreadyProcessed = errors.New("imports: import row already processed")

func eventInt64Arg(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func eventConflictReason(conflict containers.ConflictError) string {
	switch conflict.Reason {
	case "external_id_conflict":
		return "конфликт: тот же external_id с другим payload"
	case "late_or_ambiguous_fact":
		return "поздний факт требует сверки"
	case "":
		return "конфликт события"
	default:
		return "конфликт: " + conflict.Reason
	}
}

func (im *EventsImporter) confirmEventRow(ctx context.Context, batchID int64, producer string, info eventBatchRow, authorID int64) (EventOutcome, error) {
	if info.Processed {
		return storedEventOutcome(info), nil
	}
	row, err := eventRowFromPayload(info.Raw)
	if err != nil {
		return EventOutcome{}, fmt.Errorf("decode import row %d payload: %w", info.RowNo, err)
	}
	rowNo := info.RowNo
	row.RowNo = rowNo
	if row.Status != StatusOK {
		return im.finalizeEventRow(ctx, batchID, info.ID, authorID, row.Status, row.ParseReason, nil, nil, nil)
	}
	var containerID int64
	err = im.pool.QueryRow(ctx, `SELECT id FROM containers WHERE container_number = $1`, row.ContainerNumberNormalized).Scan(&containerID)
	if errors.Is(err, pgx.ErrNoRows) {
		reason := fmt.Sprintf("контейнер %s нет в реестре", row.ContainerNumberNormalized)
		return im.finalizeEventRow(ctx, batchID, info.ID, authorID, StatusInvalid, reason, nil, nil, nil)
	}
	if err != nil {
		return EventOutcome{}, fmt.Errorf("load container %s: %w", row.ContainerNumberNormalized, err)
	}
	var facilityID int64
	if row.EventType == domain.EventGateIn {
		err = im.pool.QueryRow(ctx, `
SELECT id FROM facilities
WHERE name_normalized = lower(btrim($1))
   OR lower(btrim(name_display)) = lower(btrim($1))
ORDER BY CASE WHEN name_normalized = lower(btrim($1)) THEN 0 ELSE 1 END, id
LIMIT 1`, row.Facility).Scan(&facilityID)
		if errors.Is(err, pgx.ErrNoRows) {
			reason := fmt.Sprintf("площадка %q не найдена в справочнике", row.Facility)
			return im.finalizeEventRow(ctx, batchID, info.ID, authorID, StatusInvalid, reason, &containerID, nil, nil)
		}
		if err != nil {
			return EventOutcome{}, fmt.Errorf("load facility %q: %w", row.Facility, err)
		}
	}
	ev, err := buildImportedEvent(row, facilityID)
	if err != nil {
		return EventOutcome{}, err
	}
	externalID := producer + ":" + row.RowID
	sourceRef := fmt.Sprintf("batch:%d:row:%d", batchID, rowNo)
	actor := containers.Actor{ID: authorID, Role: "dispatcher"}
	var createdEventID int64
	gatewayErr := im.gateway.WithCommand(ctx, containerID, actor, func(tx *containers.Tx, locked containers.Container) error {
		if err := requireActiveDispatcher(ctx, tx, authorID); err != nil {
			return err
		}
		eventID, _, appendErr := im.store.AppendEvent(ctx, tx, containerID, authorID, "import", sourceRef, externalID, ev)
		if appendErr != nil {
			return appendErr
		}
		tag, updateErr := tx.Exec(ctx, `
UPDATE import_rows
SET status = $3, reason = $4, container_id = $5, created_event_id = $6,
    event_review_id = NULL, processed_by = $7, processed_at = now()
WHERE id = $1 AND batch_id = $2 AND processed_at IS NULL`,
			info.ID, batchID, StatusCreated, "", containerID, eventID, authorID)
		if updateErr != nil {
			return fmt.Errorf("update import row %d: %w", info.ID, updateErr)
		}
		if tag.RowsAffected() != 1 {
			return errImportRowAlreadyProcessed
		}
		createdEventID = eventID
		return nil
	})
	if gatewayErr == nil {
		cid := containerID
		eid := createdEventID
		return EventOutcome{RowID: info.ID, RowNo: rowNo, Status: StatusCreated, ContainerID: &cid, EventID: &eid}, nil
	}
	if errors.Is(gatewayErr, ErrForbidden) {
		return EventOutcome{}, gatewayErr
	}
	if errors.Is(gatewayErr, errImportRowAlreadyProcessed) {
		outcome, found, loadErr := im.loadStoredEventOutcome(ctx, batchID, info.ID)
		if loadErr != nil {
			return EventOutcome{}, loadErr
		}
		if found {
			return outcome, nil
		}
		return EventOutcome{}, fmt.Errorf("import row %d already processed concurrently", info.ID)
	}
	var conflict containers.ConflictError
	if errors.As(gatewayErr, &conflict) {
		reason := eventConflictReason(conflict)
		reviewID := conflict.ReviewID
		return im.finalizeEventRow(ctx, batchID, info.ID, authorID, StatusConflict, reason, &containerID, nil, &reviewID)
	}
	if errors.Is(gatewayErr, containers.ErrDuplicate) {
		reason := "событие с таким external_id уже существует"
		return im.finalizeEventRow(ctx, batchID, info.ID, authorID, StatusDuplicate, reason, &containerID, nil, nil)
	}
	var transition domain.ErrTransition
	if errors.Is(gatewayErr, containers.ErrInvalid) || errors.As(gatewayErr, &transition) {
		reason := gatewayErr.Error()
		if errors.As(gatewayErr, &transition) && transition.Reason != "" {
			reason = "недопустимый переход: " + transition.Reason
		}
		return im.finalizeEventRow(ctx, batchID, info.ID, authorID, StatusInvalid, reason, &containerID, nil, nil)
	}
	if errors.Is(gatewayErr, containers.ErrNotFound) {
		reason := fmt.Sprintf("контейнер %s нет в реестре", row.ContainerNumberNormalized)
		return im.finalizeEventRow(ctx, batchID, info.ID, authorID, StatusInvalid, reason, nil, nil, nil)
	}
	return EventOutcome{}, fmt.Errorf("append imported event for row %d: %w", row.RowNo, gatewayErr)
}

func buildImportedEvent(row EventRow, facilityID int64) (domain.Event, error) {
	ev := domain.Event{
		Type:     row.EventType,
		Planned:  row.PlannedOrActual,
		FactDate: row.FactDate,
		DateOnly: row.DateOnly,
		Reason:   row.Reason,
	}
	switch row.EventType {
	case domain.EventGateIn:
		encoded, err := json.Marshal(domain.GateInPayload{FacilityID: facilityID, LoadStatus: row.LoadStatus})
		if err != nil {
			return domain.Event{}, fmt.Errorf("marshal GATE_IN payload: %w", err)
		}
		ev.Payload = encoded
	case domain.EventGateOut:
		ev.Payload = json.RawMessage("{}")
	case domain.EventTripAssigned:
		encoded, err := json.Marshal(domain.TripAssignedPayload{TripNumber: row.TripNumber})
		if err != nil {
			return domain.Event{}, fmt.Errorf("marshal TRIP_ASSIGNED payload: %w", err)
		}
		ev.Payload = encoded
	case domain.EventTripReleased:
		encoded, err := json.Marshal(domain.TripReleasedPayload{TripNumber: row.TripNumber})
		if err != nil {
			return domain.Event{}, fmt.Errorf("marshal TRIP_RELEASED payload: %w", err)
		}
		ev.Payload = encoded
	default:
		return domain.Event{}, fmt.Errorf("%w: unsupported import event type %q", containers.ErrInvalid, row.EventType)
	}
	return ev, nil
}

func (im *EventsImporter) finalizeEventRow(ctx context.Context, batchID, rowID, authorID int64, status, reason string, containerID, eventID, reviewID *int64) (EventOutcome, error) {
	tx, err := im.pool.Begin(ctx)
	if err != nil {
		return EventOutcome{}, fmt.Errorf("begin confirm row %d transaction: %w", rowID, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := requireActiveDispatcher(ctx, tx, authorID); err != nil {
		return EventOutcome{}, err
	}
	var rowNo int
	var processed bool
	var storedStatus, storedReason string
	var storedContainer, storedEvent, storedReview *int64
	err = tx.QueryRow(ctx, `
SELECT row_no, processed_at IS NOT NULL, status, reason, container_id, created_event_id, event_review_id
FROM import_rows WHERE id = $1 AND batch_id = $2 FOR UPDATE`, rowID, batchID).Scan(
		&rowNo, &processed, &storedStatus, &storedReason, &storedContainer, &storedEvent, &storedReview)
	if errors.Is(err, pgx.ErrNoRows) {
		return EventOutcome{}, fmt.Errorf("%w: row %d", ErrRowNotInBatch, rowID)
	}
	if err != nil {
		return EventOutcome{}, fmt.Errorf("lock import row %d: %w", rowID, err)
	}
	if processed {
		return EventOutcome{
			RowID: rowID, RowNo: rowNo, Status: storedStatus, Reason: storedReason,
			ContainerID: storedContainer, EventID: storedEvent, ReviewID: storedReview,
		}, nil
	}
	if _, err := tx.Exec(ctx, `
UPDATE import_rows
SET status = $3, reason = $4, container_id = $5, created_event_id = $6,
    event_review_id = $7, processed_by = $8, processed_at = now()
WHERE id = $1 AND batch_id = $2`,
		rowID, batchID, status, reason, eventInt64Arg(containerID), eventInt64Arg(eventID),
		eventInt64Arg(reviewID), authorID); err != nil {
		return EventOutcome{}, fmt.Errorf("update import row %d: %w", rowID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return EventOutcome{}, fmt.Errorf("commit import row %d: %w", rowID, err)
	}
	return EventOutcome{
		RowID: rowID, RowNo: rowNo, Status: status, Reason: reason,
		ContainerID: containerID, EventID: eventID, ReviewID: reviewID,
	}, nil
}

func (im *EventsImporter) refreshOutcomeReviewStatuses(ctx context.Context, outcomes []EventOutcome) error {
	var ids []int64
	for _, outcome := range outcomes {
		if outcome.ReviewID != nil {
			ids = append(ids, *outcome.ReviewID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	rows, err := im.pool.Query(ctx, `
SELECT er.id, er.status,
       COALESCE(ce.container_id IS NOT NULL AND ce.container_id <> er.container_id, false)
FROM event_reviews er
LEFT JOIN container_events ce ON ce.id = CASE
    WHEN (er.candidate_payload->>'existing_event_id') ~ '^[0-9]+$'
    THEN (er.candidate_payload->>'existing_event_id')::bigint
END
WHERE er.id = ANY($1::bigint[])`, ids)
	if err != nil {
		return fmt.Errorf("load review statuses: %w", err)
	}
	defer rows.Close()
	statuses := make(map[int64]string, len(ids))
	rejectOnly := make(map[int64]bool, len(ids))
	for rows.Next() {
		var id int64
		var status string
		var isRejectOnly bool
		if err := rows.Scan(&id, &status, &isRejectOnly); err != nil {
			return fmt.Errorf("scan review status: %w", err)
		}
		statuses[id] = status
		rejectOnly[id] = isRejectOnly
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate review statuses: %w", err)
	}
	for i := range outcomes {
		if id := outcomes[i].ReviewID; id != nil {
			outcomes[i].ReviewStatus = statuses[*id]
			outcomes[i].ReviewRejectOnly = rejectOnly[*id]
		}
	}
	return nil
}

func (im *EventsImporter) loadStoredEventOutcome(ctx context.Context, batchID, rowID int64) (EventOutcome, bool, error) {
	var rowNo int
	var processed bool
	var status, reason string
	var containerID, eventID, reviewID *int64
	err := im.pool.QueryRow(ctx, `
SELECT r.row_no, r.processed_at IS NOT NULL, r.status, r.reason,
       r.container_id, r.created_event_id, r.event_review_id
FROM import_rows r
WHERE r.id = $1 AND r.batch_id = $2`, rowID, batchID).Scan(
		&rowNo, &processed, &status, &reason, &containerID, &eventID, &reviewID)
	if errors.Is(err, pgx.ErrNoRows) {
		return EventOutcome{}, false, fmt.Errorf("%w: row %d", ErrRowNotInBatch, rowID)
	}
	if err != nil {
		return EventOutcome{}, false, fmt.Errorf("load import row %d: %w", rowID, err)
	}
	if !processed {
		return EventOutcome{}, false, nil
	}
	return EventOutcome{
		RowID: rowID, RowNo: rowNo, Status: status, Reason: reason,
		ContainerID: containerID, EventID: eventID, ReviewID: reviewID,
	}, true, nil
}

func operationalReviewCandidateType(eventType string) bool {
	switch domain.EventType(eventType) {
	case domain.EventGateIn, domain.EventGateOut, domain.EventTripAssigned, domain.EventTripReleased, domain.EventCorrection:
		return true
	default:
		return false
	}
}

func lockOperationalReview(ctx context.Context, tx *containers.Tx, reviewID, containerID int64) (status string, existingEventID int64, err error) {
	var candidateType string
	err = tx.QueryRow(ctx, `
SELECT COALESCE(candidate_payload->>'event_type', ''), status,
       CASE WHEN (candidate_payload->>'existing_event_id') ~ '^[0-9]+$'
            THEN (candidate_payload->>'existing_event_id')::bigint
            ELSE 0 END
FROM event_reviews WHERE id = $1 AND container_id = $2 FOR UPDATE`, reviewID, containerID).Scan(&candidateType, &status, &existingEventID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, fmt.Errorf("%w: review %d", containers.ErrNotFound, reviewID)
	}
	if err != nil {
		return "", 0, fmt.Errorf("load review %d candidate: %w", reviewID, err)
	}
	if !operationalReviewCandidateType(candidateType) {
		return "", 0, fmt.Errorf("%w: review %d candidate event_type %q is not an operational event", ErrForbidden, reviewID, candidateType)
	}
	return status, existingEventID, nil
}

// AcceptReview принимает pending-запись event_reviews с явной операционной коррекцией.
//
// Cross-container external_id conflict (candidate existing_event_id указывает
// на событие другого контейнера) является reject-only: возвращается
// ReviewRejectOnlyError, запись остаётся pending, RejectReview при этом
// разрешён. Для T9: при ReviewRejectOnly показывать только отклонение.
func (im *EventsImporter) AcceptReview(ctx context.Context, reviewID, reviewerID int64, actorRole, reason string, correctionPayload json.RawMessage) error {
	return im.decideReview(ctx, reviewID, reviewerID, actorRole, true, reason, correctionPayload)
}

// RejectReview отклоняет pending-запись event_reviews с причиной.
func (im *EventsImporter) RejectReview(ctx context.Context, reviewID, reviewerID int64, actorRole, reason string) error {
	return im.decideReview(ctx, reviewID, reviewerID, actorRole, false, reason, nil)
}

var dispatcherOperationalCorrectionFields = map[string]struct{}{
	"target_event_id":  {},
	"location_mode":    {},
	"facility_id":      {},
	"last_facility_id": {},
	"load_status":      {},
	"trip_status":      {},
	"trip_number":      {},
}

func correctionTargetEventID(fields map[string]json.RawMessage) (int64, error) {
	var targetEventID int64
	if err := json.Unmarshal(fields["target_event_id"], &targetEventID); err != nil || targetEventID <= 0 {
		return 0, fmt.Errorf("%w: correction target_event_id must be a positive integer", containers.ErrInvalid)
	}
	return targetEventID, nil
}

func parseDispatcherCorrectionPayload(raw json.RawMessage) (map[string]json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, fmt.Errorf("%w: correction payload must be a JSON object", containers.ErrInvalid)
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	var fields map[string]json.RawMessage
	if err := dec.Decode(&fields); err != nil {
		return nil, fmt.Errorf("%w: malformed correction payload: %v", containers.ErrInvalid, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: trailing data in correction payload", containers.ErrInvalid)
	}
	if fields == nil {
		return nil, fmt.Errorf("%w: correction payload must be a JSON object", containers.ErrInvalid)
	}
	if len(fields) == 0 {
		return nil, fmt.Errorf("%w: correction payload must be a non-empty JSON object", containers.ErrInvalid)
	}
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if _, ok := dispatcherOperationalCorrectionFields[key]; !ok {
			return nil, CorrectionFieldError{Field: key}
		}
	}
	rawTarget, ok := fields["target_event_id"]
	if !ok {
		return nil, fmt.Errorf("%w: correction payload requires target_event_id", containers.ErrInvalid)
	}
	var targetEventID int64
	if err := json.Unmarshal(rawTarget, &targetEventID); err != nil || targetEventID <= 0 {
		return nil, fmt.Errorf("%w: correction target_event_id must be a positive integer", containers.ErrInvalid)
	}
	return fields, nil
}

func acceptedCorrectionTechCondition(ctx context.Context, q queryRower, reviewID, containerID int64) (string, bool, error) {
	var payloadBytes []byte
	err := q.QueryRow(ctx, `
SELECT ce.payload
FROM event_reviews er
JOIN container_events ce ON ce.id = er.accepted_event_id AND ce.container_id = er.container_id
WHERE er.id = $1 AND er.container_id = $2 AND ce.event_type = 'CORRECTION'`, reviewID, containerID).Scan(&payloadBytes)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("load accepted correction for review %d: %w", reviewID, err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payloadBytes, &fields); err != nil {
		return "", false, fmt.Errorf("decode accepted correction for review %d: %w", reviewID, err)
	}
	rawTech, ok := fields["tech_condition"]
	if !ok {
		return "", false, nil
	}
	var techCondition string
	if err := json.Unmarshal(rawTech, &techCondition); err != nil {
		return "", false, nil
	}
	return techCondition, true, nil
}

func currentContainerTechCondition(ctx context.Context, q queryRower, containerID int64) (string, error) {
	var techCondition string
	err := q.QueryRow(ctx, `SELECT tech_condition FROM container_state WHERE container_id = $1`, containerID).Scan(&techCondition)
	if errors.Is(err, pgx.ErrNoRows) {
		return "unknown", nil
	}
	if err != nil {
		return "", fmt.Errorf("load container %d tech_condition: %w", containerID, err)
	}
	if strings.TrimSpace(techCondition) == "" {
		return "unknown", nil
	}
	return techCondition, nil
}

func dispatcherCorrectionPayloadWithTechCondition(fields map[string]json.RawMessage, techCondition string) (json.RawMessage, error) {
	encodedTech, err := json.Marshal(techCondition)
	if err != nil {
		return nil, fmt.Errorf("encode current tech_condition: %w", err)
	}
	merged := make(map[string]json.RawMessage, len(fields)+1)
	for key, value := range fields {
		merged[key] = value
	}
	merged["tech_condition"] = encodedTech
	payload, err := json.Marshal(merged)
	if err != nil {
		return nil, fmt.Errorf("%w: encode correction payload: %v", containers.ErrInvalid, err)
	}
	return payload, nil
}

func (im *EventsImporter) decideReview(ctx context.Context, reviewID, reviewerID int64, actorRole string, accept bool, reason string, correctionPayload json.RawMessage) error {
	if im == nil || im.pool == nil || im.store == nil || im.gateway == nil {
		return errors.New("imports: events importer is not configured")
	}
	if actorRole != "dispatcher" {
		return fmt.Errorf("%w: role %q cannot decide event review", ErrForbidden, actorRole)
	}
	if err := requireActiveDispatcher(ctx, im.pool, reviewerID); err != nil {
		return err
	}
	var containerID int64
	var candidateType string
	err := im.pool.QueryRow(ctx, `SELECT container_id, COALESCE(candidate_payload->>'event_type', '') FROM event_reviews WHERE id = $1`, reviewID).Scan(&containerID, &candidateType)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("%w: review %d", containers.ErrNotFound, reviewID)
	}
	if err != nil {
		return fmt.Errorf("load review %d: %w", reviewID, err)
	}
	if !operationalReviewCandidateType(candidateType) {
		return fmt.Errorf("%w: review %d candidate event_type %q is not an operational event", ErrForbidden, reviewID, candidateType)
	}
	err = im.gateway.WithCommand(ctx, containerID, containers.Actor{ID: reviewerID, Role: "dispatcher"}, func(tx *containers.Tx, locked containers.Container) error {
		if err := requireActiveDispatcher(ctx, tx, reviewerID); err != nil {
			return err
		}
		status, existingEventID, err := lockOperationalReview(ctx, tx, reviewID, containerID)
		if err != nil {
			return err
		}
		if accept && status == "pending" && existingEventID > 0 {
			var sourceContainerID int64
			err := tx.QueryRow(ctx, `SELECT container_id FROM container_events WHERE id = $1`, existingEventID).Scan(&sourceContainerID)
			if errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("%w: conflict source event %d not found", containers.ErrInvalid, existingEventID)
			}
			if err != nil {
				return fmt.Errorf("load conflict source event %d: %w", existingEventID, err)
			}
			if sourceContainerID != containerID {
				return ReviewRejectOnlyError{
					ReviewID: reviewID,
					Reason:   "cross-container external_id conflict is reject-only",
				}
			}
		}
		if !accept || status != "pending" {
			// T5 decides replays by action, before validating reason or payload.
			// For an already accepted review with a non-empty repeat payload,
			// recreate the server-enriched payload so T5's canonical comparison
			// treats the original dispatcher payload as the same payload.
			if accept && status == "accepted" {
				if len(correctionPayload) == 0 {
					return im.store.ApplyAcceptedReview(ctx, tx, reviewID, reviewerID, accept, reason, nil)
				}
				fields, parseErr := parseDispatcherCorrectionPayload(correctionPayload)
				if parseErr != nil {
					return fmt.Errorf("%w: review %d accepted with a different correction payload", containers.ErrReviewDecided, reviewID)
				}
				storedTech, foundTech, techErr := acceptedCorrectionTechCondition(ctx, tx, reviewID, containerID)
				if techErr != nil {
					return techErr
				}
				if foundTech {
					payload, payloadErr := dispatcherCorrectionPayloadWithTechCondition(fields, storedTech)
					if payloadErr != nil {
						return payloadErr
					}
					return im.store.ApplyAcceptedReview(ctx, tx, reviewID, reviewerID, accept, reason, payload)
				}
			}
			return im.store.ApplyAcceptedReview(ctx, tx, reviewID, reviewerID, accept, reason, correctionPayload)
		}
		correctionFields, err := parseDispatcherCorrectionPayload(correctionPayload)
		if err != nil {
			return err
		}
		targetEventID, err := correctionTargetEventID(correctionFields)
		if err != nil {
			return err
		}
		if existingEventID > 0 && targetEventID != existingEventID {
			return fmt.Errorf("%w: correction target_event_id %d must reference conflict source event %d", containers.ErrInvalid, targetEventID, existingEventID)
		}
		// T8 injects current tech_condition only to satisfy the full state
		// required by domain.Reduce; the dispatcher cannot edit it. T5 preserves
		// tech_event_id/tech_at for unchanged axes, so a movement-only correction
		// keeps the original technical fact provenance.
		techCondition, err := currentContainerTechCondition(ctx, tx, containerID)
		if err != nil {
			return err
		}
		payload, err := dispatcherCorrectionPayloadWithTechCondition(correctionFields, techCondition)
		if err != nil {
			return err
		}
		return im.store.ApplyAcceptedReview(ctx, tx, reviewID, reviewerID, accept, reason, payload)
	})
	if err != nil {
		return fmt.Errorf("decide review %d: %w", reviewID, err)
	}
	return nil
}
