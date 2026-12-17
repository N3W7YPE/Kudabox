package imports

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/xuri/excelize/v2"

	"kudabox/internal/domain"
)

var (
	testPool *pgxpool.Pool
	testPG   *postgres.PostgresContainer
)

// testMigrationAdvisoryLock координирует миграции пакетов imports и web на
// одной одноразовой БД: CREATE EXTENSION btree_gist нельзя выполнять
// параллельно из двух тестовых процессов и повторно при уже установленном
// расширении.
const testMigrationAdvisoryLock int64 = 7740202501

func TestMain(m *testing.M) {
	ctx := context.Background()
	dsn := os.Getenv("KUDABOX_TEST_DSN")
	if dsn == "" {
		ctr, err := postgres.Run(ctx, "postgres:16-alpine",
			postgres.WithDatabase("kudabox_test"),
			postgres.WithUsername("kudabox"),
			postgres.WithPassword("kudabox"),
			postgres.BasicWaitStrategies(),
		)
		if err != nil {
			fmt.Fprintf(os.Stderr, "start postgres container: %v\n", err)
			os.Exit(1)
		}
		testPG = ctr
		dsn, err = ctr.ConnectionString(ctx, "sslmode=disable")
		if err != nil {
			fmt.Fprintf(os.Stderr, "postgres connection string: %v\n", err)
			_ = ctr.Terminate(ctx)
			os.Exit(1)
		}
	}
	pool, err := openTestPool(ctx, dsn)
	if err != nil {
		fmt.Fprintf(os.Stderr, "connect postgres: %v\n", err)
		if testPG != nil {
			_ = testPG.Terminate(context.Background())
		}
		os.Exit(1)
	}
	if err := prepareTestDatabase(ctx, pool); err != nil {
		fmt.Fprintf(os.Stderr, "prepare test database: %v\n", err)
		pool.Close()
		if testPG != nil {
			_ = testPG.Terminate(context.Background())
		}
		os.Exit(1)
	}
	testPool = pool
	code := m.Run()
	pool.Close()
	if testPG != nil {
		_ = testPG.Terminate(context.Background())
	}
	os.Exit(code)
}

func openTestPool(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	deadline := time.Now().Add(30 * time.Second)
	var lastErr error
	for {
		pool, err := pgxpool.New(ctx, dsn)
		if err != nil {
			return nil, err
		}
		pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err = pool.Ping(pingCtx)
		cancel()
		if err == nil {
			return pool, nil
		}
		pool.Close()
		lastErr = err
		if time.Now().After(deadline) {
			return nil, lastErr
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func prepareTestDatabase(ctx context.Context, pool *pgxpool.Pool) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", testMigrationAdvisoryLock); err != nil {
		return err
	}
	defer func() {
		_, _ = conn.Exec(context.Background(), "SELECT pg_advisory_unlock($1)", testMigrationAdvisoryLock)
	}()
	if _, err := conn.Exec(ctx, "DROP SCHEMA IF EXISTS public CASCADE"); err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, "CREATE SCHEMA public"); err != nil {
		return err
	}
	paths := []string{
		filepath.Join("..", "db", "migrations", "0001_schema.sql"),
		filepath.Join("..", "db", "migrations", "0002_seed_users_facilities.sql"),
		filepath.Join("..", "db", "migrations", "0003_gateway_schema.sql"),
		filepath.Join("..", "db", "migrations", "0004_review_dedup.sql"),
		filepath.Join("..", "db", "migrations", "0005_ai_audit.sql"),
	}
	for _, path := range paths {
		sql, err := readMigrationUp(path)
		if err != nil {
			return err
		}
		if _, err := conn.Conn().PgConn().Exec(ctx, sql).ReadAll(); err != nil {
			return fmt.Errorf("apply %s: %w", path, err)
		}
	}
	return nil
}

func readMigrationUp(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	text := string(data)
	if i := strings.Index(text, "-- +goose Down"); i >= 0 {
		text = text[:i]
	}
	var b strings.Builder
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "-- +goose ") {
			continue
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String(), nil
}

type importTestEnv struct {
	t                *testing.T
	pool             *pgxpool.Pool
	importer         *RegistryImporter
	dispatcherID     int64
	leaseManagerID   int64
	terminalWorkerID int64
	accountantID     int64
}

func newImportTestEnv(t *testing.T) *importTestEnv {
	t.Helper()
	ctx := context.Background()
	_, err := testPool.Exec(ctx, `TRUNCATE TABLE import_rows, import_batches, photos, surveys, exchange_record_history, exchange_records, accruals, leases, repair_jobs, event_reviews, container_state, container_events, containers RESTART IDENTITY CASCADE`)
	if err != nil {
		t.Fatalf("truncate mutable tables: %v", err)
	}
	env := &importTestEnv{
		t:        t,
		pool:     testPool,
		importer: NewRegistryImporter(testPool),
	}
	env.dispatcherID = env.lookupUser("dispatcher")
	env.leaseManagerID = env.lookupUser("lease_mgr")
	env.terminalWorkerID = env.lookupUser("terminal")
	env.accountantID = env.lookupUser("accountant")
	return env
}

func (e *importTestEnv) lookupUser(username string) int64 {
	e.t.Helper()
	var id int64
	if err := e.pool.QueryRow(context.Background(), `SELECT id FROM users WHERE username = $1`, username).Scan(&id); err != nil {
		e.t.Fatalf("lookup user %s: %v", username, err)
	}
	return id
}

func (e *importTestEnv) containerCount() int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), `SELECT count(*) FROM containers`).Scan(&n); err != nil {
		e.t.Fatalf("count containers: %v", err)
	}
	return n
}

func (e *importTestEnv) batchRowIDs(batchID int64) []int64 {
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

type xlsxTestRow struct {
	numberRaw string
	typeRaw   string
}

func buildRegistryWorkbook(t *testing.T, sheetName, headerA, headerB, headerC string, data []xlsxTestRow) []byte {
	t.Helper()
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()
	if sheetName != "Sheet1" {
		if err := f.SetSheetName("Sheet1", sheetName); err != nil {
			t.Fatalf("rename sheet: %v", err)
		}
	}
	for cell, value := range map[string]string{"A1": headerA, "B1": headerB, "C1": headerC} {
		if err := f.SetCellValue(sheetName, cell, value); err != nil {
			t.Fatalf("set header cell %s: %v", cell, err)
		}
	}
	for i, row := range data {
		rowNo := i + 2
		if row.typeRaw != "" {
			if err := f.SetCellValue(sheetName, fmt.Sprintf("B%d", rowNo), row.typeRaw); err != nil {
				t.Fatalf("set B%d: %v", rowNo, err)
			}
		}
		if row.numberRaw != "" {
			if err := f.SetCellValue(sheetName, fmt.Sprintf("C%d", rowNo), row.numberRaw); err != nil {
				t.Fatalf("set C%d: %v", rowNo, err)
			}
		}
	}
	buf, err := f.WriteToBuffer()
	if err != nil {
		t.Fatalf("write workbook buffer: %v", err)
	}
	return buf.Bytes()
}

func defaultRegistryWorkbook(t *testing.T, data []xlsxTestRow) []byte {
	t.Helper()
	return buildRegistryWorkbook(t, "БПК Репозиция", "№", "Тип", "Номер контейнера", data)
}

// buildRegistryWorkbookWithCells собирает книгу реестра с базовым заголовком и
// одной валидной строкой, дополняя её указанными ячейками и пустыми строками.
func buildRegistryWorkbookWithCells(t *testing.T, headerCells, dataCells map[string]string, emptyRows ...int) []byte {
	t.Helper()
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()
	const sheet = "БПК Репозиция"
	if err := f.SetSheetName("Sheet1", sheet); err != nil {
		t.Fatalf("rename sheet: %v", err)
	}
	base := map[string]string{
		"A1": "№",
		"B1": "Тип",
		"C1": "Номер контейнера",
		"B2": "20'DC",
		"C2": "CSQU3054383",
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
		t.Fatalf("write workbook buffer: %v", err)
	}
	return buf.Bytes()
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func isoTestValue(c byte) int {
	if c >= '0' && c <= '9' {
		return int(c - '0')
	}
	value := 10
	for letter := byte('A'); letter <= c; letter++ {
		if value%11 == 0 {
			value++
		}
		if letter == c {
			return value
		}
		value++
	}
	return 0
}

func isoTestCheckDigit(prefix10 string) int {
	sum := 0
	for i := 0; i < 10; i++ {
		sum += isoTestValue(prefix10[i]) << i
	}
	remainder := sum % 11
	if remainder == 10 {
		return 0
	}
	return remainder
}

func makeValidContainerNumber(prefix3 string, serial int) string {
	base := fmt.Sprintf("%sU%06d", prefix3, serial)
	return fmt.Sprintf("%s%d", base, isoTestCheckDigit(base))
}

func outcomeCounts(outcomes []RowOutcome) map[string]int {
	counts := make(map[string]int)
	for _, outcome := range outcomes {
		counts[outcome.Status]++
	}
	return counts
}

func TestDefaultProfileAndLimit(t *testing.T) {
	want := SheetProfile{SheetName: "БПК Репозиция", NumberColumn: "C", TypeColumn: "B"}
	if RegistryProfile != want {
		t.Fatalf("RegistryProfile = %+v, want %+v", RegistryProfile, want)
	}
	limit := DefaultRowLimit()
	if limit.MaxBytes != 10<<20 || limit.MaxRows != 10000 || limit.MaxSheets != 100 ||
		limit.MaxColumns != 256 || limit.MaxScannedRows != 20000 || limit.MaxCells != 200000 {
		t.Fatalf("DefaultRowLimit() = %+v, want MaxBytes=10485760 MaxRows=10000 MaxSheets=100 MaxColumns=256 MaxScannedRows=20000 MaxCells=200000", limit)
	}
	cases := []struct {
		column string
		want   int
		ok     bool
	}{
		{"A", 0, true},
		{"B", 1, true},
		{"C", 2, true},
		{"Z", 25, true},
		{"AA", 26, true},
		{"XFD", 16383, true},
		{"xfd", 16383, true},
		{"XFE", 0, false},
		{"A1", 0, false},
		{"", 0, false},
		{"1", 0, false},
	}
	for _, tc := range cases {
		got, err := ColumnIndex(tc.column)
		if tc.ok {
			if err != nil {
				t.Errorf("ColumnIndex(%q) unexpected error: %v", tc.column, err)
			} else if got != tc.want {
				t.Errorf("ColumnIndex(%q) = %d, want %d", tc.column, got, tc.want)
			}
			continue
		}
		if err == nil {
			t.Errorf("ColumnIndex(%q) error = nil, want ErrLayout", tc.column)
		} else if !errors.Is(err, ErrLayout) {
			t.Errorf("ColumnIndex(%q) error = %v, want ErrLayout", tc.column, err)
		}
	}
}

func TestValidateLayoutAndSwappedProfile(t *testing.T) {
	header := [][]string{{"№", "Тип", "Номер контейнера"}}
	if err := ValidateLayout(header, RegistryProfile); err != nil {
		t.Fatalf("ValidateLayout(default header) = %v, want nil", err)
	}
	englishHeader := [][]string{{"", "Container Type", "Container Number"}}
	if err := ValidateLayout(englishHeader, RegistryProfile); err != nil {
		t.Fatalf("ValidateLayout(english header) = %v, want nil", err)
	}

	swapped := SheetProfile{SheetName: "БПК Репозиция", NumberColumn: "B", TypeColumn: "C"}
	invalidCases := []struct {
		name    string
		rows    [][]string
		profile SheetProfile
	}{
		{"swapped B/C", header, swapped},
		{"same columns", header, SheetProfile{SheetName: "БПК Репозиция", NumberColumn: "B", TypeColumn: "B"}},
		{"bad column letter", header, SheetProfile{SheetName: "БПК Репозиция", NumberColumn: "XFE", TypeColumn: "B"}},
		{"empty sheet name", header, SheetProfile{SheetName: "  ", NumberColumn: "C", TypeColumn: "B"}},
		{"missing header", nil, RegistryProfile},
		{"short header", [][]string{{"№", "Тип"}}, RegistryProfile},
		{"wrong header text", [][]string{{"№", "Тип", "Комментарий"}}, RegistryProfile},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateLayout(tc.rows, tc.profile)
			if !errors.Is(err, ErrLayout) {
				t.Fatalf("ValidateLayout error = %v, want ErrLayout", err)
			}
		})
	}

	data := defaultRegistryWorkbook(t, []xlsxTestRow{
		{numberRaw: "CSQU3054383", typeRaw: "20'DC"},
		{numberRaw: "CSQU3054384", typeRaw: "20'DC"},
		{numberRaw: " csqu 3054383 ", typeRaw: "20'DC"},
	})
	rows, err := ParseRegistry(bytes.NewReader(data), swapped, DefaultRowLimit())
	if !errors.Is(err, ErrLayout) {
		t.Fatalf("ParseRegistry(swapped) error = %v, want ErrLayout", err)
	}
	if rows != nil {
		t.Fatalf("ParseRegistry(swapped) rows = %+v, want nil", rows)
	}
	missingSheet := RegistryProfile
	missingSheet.SheetName = "Нет такого листа"
	rows, err = ParseRegistry(bytes.NewReader(data), missingSheet, DefaultRowLimit())
	if !errors.Is(err, ErrLayout) {
		t.Fatalf("ParseRegistry(missing sheet) error = %v, want ErrLayout", err)
	}
	if rows != nil {
		t.Fatalf("ParseRegistry(missing sheet) rows = %+v, want nil", rows)
	}
}

func TestParseRegistryValidErrorDuplicate(t *testing.T) {
	data := defaultRegistryWorkbook(t, []xlsxTestRow{
		{numberRaw: "CSQU3054383", typeRaw: "20'DC"},
		{numberRaw: "CSQU3054384", typeRaw: "20'DC"},
		{numberRaw: " csqu 3054383 ", typeRaw: "20'DC"},
	})
	rows, err := ParseRegistry(bytes.NewReader(data), RegistryProfile, DefaultRowLimit())
	if err != nil {
		t.Fatalf("ParseRegistry: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("ParseRegistry returned %d rows, want 3", len(rows))
	}
	if rows[0].RowNo != 2 || rows[0].Sheet != "БПК Репозиция" || rows[0].NumberRaw != "CSQU3054383" || rows[0].SizeTypeRaw != "20'DC" || rows[0].Status != "ok" || rows[0].Reason != "" || rows[0].ExpectedDigit != 0 {
		t.Fatalf("row 0 = %+v", rows[0])
	}
	if rows[1].RowNo != 3 || rows[1].Status != "error" || rows[1].ExpectedDigit != 3 || rows[1].Reason == "" || rows[1].NumberRaw != "CSQU3054384" {
		t.Fatalf("row 1 = %+v", rows[1])
	}
	if rows[2].RowNo != 4 || rows[2].NumberRaw != " csqu 3054383 " || rows[2].SizeTypeRaw != "20'DC" || rows[2].Status != "duplicate" || rows[2].Reason == "" {
		t.Fatalf("row 2 = %+v", rows[2])
	}
}

func TestParseRegistryLimits(t *testing.T) {
	many := make([]xlsxTestRow, 10001)
	for i := range many {
		many[i] = xlsxTestRow{numberRaw: "CSQU3054383", typeRaw: "20'DC"}
	}
	limitData := defaultRegistryWorkbook(t, many)
	rows, err := ParseRegistry(bytes.NewReader(limitData), RegistryProfile, DefaultRowLimit())
	if !errors.Is(err, ErrLimit) {
		t.Fatalf("ParseRegistry(10001 rows) error = %v, want ErrLimit", err)
	}
	if rows != nil {
		t.Fatalf("ParseRegistry(10001 rows) rows = %d, want nil", len(rows))
	}

	smallData := defaultRegistryWorkbook(t, []xlsxTestRow{{numberRaw: "CSQU3054383", typeRaw: "20'DC"}})
	bytesLimit := DefaultRowLimit()
	bytesLimit.MaxBytes = int64(len(smallData)) - 1
	rows, err = ParseRegistry(bytes.NewReader(smallData), RegistryProfile, bytesLimit)
	if !errors.Is(err, ErrLimit) {
		t.Fatalf("ParseRegistry(MaxBytes) error = %v, want ErrLimit", err)
	}
	if rows != nil {
		t.Fatalf("ParseRegistry(MaxBytes) rows = %d, want nil", len(rows))
	}

	twoSheets := buildRegistryWorkbook(t, "БПК Репозиция", "№", "Тип", "Номер контейнера", []xlsxTestRow{{numberRaw: "CSQU3054383", typeRaw: "20'DC"}})
	f, err := excelize.OpenReader(bytes.NewReader(twoSheets))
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
	sheetLimit := DefaultRowLimit()
	sheetLimit.MaxSheets = 1
	rows, err = ParseRegistry(bytes.NewReader(buf.Bytes()), RegistryProfile, sheetLimit)
	if !errors.Is(err, ErrLimit) {
		t.Fatalf("ParseRegistry(MaxSheets) error = %v, want ErrLimit", err)
	}
	if rows != nil {
		t.Fatalf("ParseRegistry(MaxSheets) rows = %d, want nil", len(rows))
	}
}

func TestParseRegistryColumnLimit(t *testing.T) {
	limit := DefaultRowLimit()
	limit.MaxColumns = 5

	exactHeader := buildRegistryWorkbookWithCells(t, map[string]string{"D1": "Доп", "E1": "Ещё"}, nil)
	rows, err := ParseRegistry(bytes.NewReader(exactHeader), RegistryProfile, limit)
	if err != nil {
		t.Fatalf("ParseRegistry(header width 5) error = %v, want nil", err)
	}
	if len(rows) != 1 {
		t.Fatalf("ParseRegistry(header width 5) rows = %d, want 1", len(rows))
	}

	overHeader := buildRegistryWorkbookWithCells(t, map[string]string{"D1": "Доп", "E1": "Ещё", "F1": "Лишнее"}, nil)
	rows, err = ParseRegistry(bytes.NewReader(overHeader), RegistryProfile, limit)
	if !errors.Is(err, ErrLimit) {
		t.Fatalf("ParseRegistry(header width 6) error = %v, want ErrLimit", err)
	}
	if rows != nil {
		t.Fatalf("ParseRegistry(header width 6) rows = %d, want nil", len(rows))
	}

	exactRow := buildRegistryWorkbookWithCells(t, map[string]string{"D1": "Доп", "E1": "Ещё"}, map[string]string{"E2": "x"})
	rows, err = ParseRegistry(bytes.NewReader(exactRow), RegistryProfile, limit)
	if err != nil {
		t.Fatalf("ParseRegistry(row width 5) error = %v, want nil", err)
	}
	if len(rows) != 1 {
		t.Fatalf("ParseRegistry(row width 5) rows = %d, want 1", len(rows))
	}

	overRow := buildRegistryWorkbookWithCells(t, nil, map[string]string{"F2": "x"})
	rows, err = ParseRegistry(bytes.NewReader(overRow), RegistryProfile, limit)
	if !errors.Is(err, ErrLimit) {
		t.Fatalf("ParseRegistry(row width 6) error = %v, want ErrLimit", err)
	}
	if rows != nil {
		t.Fatalf("ParseRegistry(row width 6) rows = %d, want nil", len(rows))
	}
}

func TestParseRegistryCellLimit(t *testing.T) {
	limit := DefaultRowLimit()
	limit.MaxCells = 6

	exact := buildRegistryWorkbookWithCells(t, nil, nil)
	rows, err := ParseRegistry(bytes.NewReader(exact), RegistryProfile, limit)
	if err != nil {
		t.Fatalf("ParseRegistry(6 cells) error = %v, want nil", err)
	}
	if len(rows) != 1 {
		t.Fatalf("ParseRegistry(6 cells) rows = %d, want 1", len(rows))
	}

	over := buildRegistryWorkbookWithCells(t, nil, map[string]string{"D2": "x"})
	rows, err = ParseRegistry(bytes.NewReader(over), RegistryProfile, limit)
	if !errors.Is(err, ErrLimit) {
		t.Fatalf("ParseRegistry(7 cells) error = %v, want ErrLimit", err)
	}
	if rows != nil {
		t.Fatalf("ParseRegistry(7 cells) rows = %d, want nil", len(rows))
	}
}

func TestParseRegistryScannedRowLimit(t *testing.T) {
	limit := DefaultRowLimit()
	limit.MaxScannedRows = 3

	exact := buildRegistryWorkbookWithCells(t, nil, nil, 3)
	rows, err := ParseRegistry(bytes.NewReader(exact), RegistryProfile, limit)
	if err != nil {
		t.Fatalf("ParseRegistry(3 scanned rows) error = %v, want nil", err)
	}
	if len(rows) != 1 {
		t.Fatalf("ParseRegistry(3 scanned rows) rows = %d, want 1", len(rows))
	}

	over := buildRegistryWorkbookWithCells(t, nil, nil, 3, 4)
	rows, err = ParseRegistry(bytes.NewReader(over), RegistryProfile, limit)
	if !errors.Is(err, ErrLimit) {
		t.Fatalf("ParseRegistry(4 scanned rows) error = %v, want ErrLimit", err)
	}
	if rows != nil {
		t.Fatalf("ParseRegistry(4 scanned rows) rows = %d, want nil", len(rows))
	}
}

func buildPaddedRegistryWorkbook(t *testing.T, payloadSize int) []byte {
	t.Helper()
	base := defaultRegistryWorkbook(t, []xlsxTestRow{{numberRaw: "CSQU3054383", typeRaw: "20'DC"}})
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

func TestParseRegistryUnpackedSizeLimit(t *testing.T) {
	padded := buildPaddedRegistryWorkbook(t, 1<<20)
	limit := DefaultRowLimit()
	limit.MaxBytes = int64(len(padded))

	rows, err := ParseRegistry(bytes.NewReader(padded), RegistryProfile, limit)
	if !errors.Is(err, ErrLimit) {
		t.Fatalf("ParseRegistry(unpacked size) error = %v, want ErrLimit", err)
	}
	if rows != nil {
		t.Fatalf("ParseRegistry(unpacked size) rows = %d, want nil", len(rows))
	}
	if !strings.Contains(err.Error(), "unpacked") {
		t.Fatalf("ParseRegistry(unpacked size) error = %v, want clear unpacked size message", err)
	}
}

func TestStageBatchRowsAndReplay(t *testing.T) {
	env := newImportTestEnv(t)
	ctx := context.Background()
	data := defaultRegistryWorkbook(t, []xlsxTestRow{
		{numberRaw: "CSQU3054383", typeRaw: "20'DC"},
		{numberRaw: "CSQU3050080", typeRaw: "40'HC"},
		{numberRaw: "CSQU3054384", typeRaw: "20'DC"},
	})
	rows, err := ParseRegistry(bytes.NewReader(data), RegistryProfile, DefaultRowLimit())
	if err != nil {
		t.Fatalf("ParseRegistry: %v", err)
	}
	hash := sha256Hex(data)
	batch1, err := env.importer.StageRegistry(ctx, "registry.xlsx", hash, RegistryProfile, rows, env.dispatcherID)
	if err != nil {
		t.Fatalf("StageRegistry batch1: %v", err)
	}
	if batch1 <= 0 {
		t.Fatalf("batch1 id = %d", batch1)
	}
	var kind, fileName, storedHash, sheetName, profileText string
	var uploadedBy int64
	var confirmedBy *int64
	var confirmedAt *time.Time
	if err := env.pool.QueryRow(ctx, `SELECT kind, file_name, file_sha256, sheet_name, profile::text, uploaded_by, confirmed_by, confirmed_at FROM import_batches WHERE id = $1`, batch1).Scan(&kind, &fileName, &storedHash, &sheetName, &profileText, &uploadedBy, &confirmedBy, &confirmedAt); err != nil {
		t.Fatalf("query batch: %v", err)
	}
	if kind != "registry" || fileName != "registry.xlsx" || storedHash != hash || sheetName != "БПК Репозиция" || uploadedBy != env.dispatcherID || confirmedBy != nil || confirmedAt != nil {
		t.Fatalf("batch row = kind=%q file=%q hash=%q sheet=%q uploaded=%d confirmedBy=%v confirmedAt=%v", kind, fileName, storedHash, sheetName, uploadedBy, confirmedBy, confirmedAt)
	}
	if !strings.Contains(profileText, `"number_column"`) || !strings.Contains(profileText, `"C"`) || !strings.Contains(profileText, `"type_column"`) || !strings.Contains(profileText, `"B"`) || !strings.Contains(profileText, `"mapping_version"`) || !strings.Contains(profileText, `"v1"`) {
		t.Fatalf("profile json = %s", profileText)
	}

	staged, err := env.importer.BatchRows(ctx, batch1, env.dispatcherID)
	if err != nil {
		t.Fatalf("BatchRows: %v", err)
	}
	if len(staged) != 3 {
		t.Fatalf("BatchRows len = %d, want 3", len(staged))
	}
	if staged[0].RowNo != 2 || staged[0].NumberRaw != "CSQU3054383" || staged[0].SizeTypeRaw != "20'DC" || staged[0].Status != "ok" || staged[0].Processed {
		t.Fatalf("staged[0] = %+v", staged[0])
	}
	if staged[2].RowNo != 4 || staged[2].Status != "error" || staged[2].ExpectedDigit != 3 || staged[2].Reason == "" {
		t.Fatalf("staged[2] = %+v", staged[2])
	}

	ids := env.batchRowIDs(batch1)
	outcomes, err := env.importer.ConfirmRegistry(ctx, batch1, ids, env.dispatcherID)
	if err != nil {
		t.Fatalf("ConfirmRegistry batch1: %v", err)
	}
	if len(outcomes) != 3 {
		t.Fatalf("outcomes len = %d, want 3", len(outcomes))
	}
	if outcomes[0].RowNo != 2 || outcomes[0].Status != "created" || outcomes[0].ContainerID == nil {
		t.Fatalf("outcome[0] = %+v", outcomes[0])
	}
	if outcomes[1].RowNo != 3 || outcomes[1].Status != "created" || outcomes[1].ContainerID == nil {
		t.Fatalf("outcome[1] = %+v", outcomes[1])
	}
	if outcomes[2].RowNo != 4 || outcomes[2].Status != "error" || outcomes[2].ExpectedDigit != 3 || outcomes[2].ContainerID != nil {
		t.Fatalf("outcome[2] = %+v", outcomes[2])
	}
	if got := env.containerCount(); got != 2 {
		t.Fatalf("containers after batch1 = %d, want 2", got)
	}
	if err := env.pool.QueryRow(ctx, `SELECT confirmed_by, confirmed_at FROM import_batches WHERE id = $1`, batch1).Scan(&confirmedBy, &confirmedAt); err != nil {
		t.Fatalf("query confirmed batch: %v", err)
	}
	if confirmedBy == nil || *confirmedBy != env.dispatcherID || confirmedAt == nil {
		t.Fatalf("confirmed_by=%v confirmed_at=%v, want dispatcher and timestamp", confirmedBy, confirmedAt)
	}

	batch2, err := env.importer.StageRegistry(ctx, "registry.xlsx", hash, RegistryProfile, rows, env.dispatcherID)
	if err != nil {
		t.Fatalf("StageRegistry batch2: %v", err)
	}
	if batch2 == batch1 {
		t.Fatalf("batch2 id = batch1 id = %d", batch2)
	}
	ids2 := env.batchRowIDs(batch2)
	outcomes2, err := env.importer.ConfirmRegistry(ctx, batch2, ids2, env.dispatcherID)
	if err != nil {
		t.Fatalf("ConfirmRegistry batch2: %v", err)
	}
	counts2 := outcomeCounts(outcomes2)
	if counts2["created"] != 0 || counts2["duplicate"] != 2 || counts2["error"] != 1 {
		t.Fatalf("batch2 outcomes counts = %v, want created=0 duplicate=2 error=1", counts2)
	}
	if got := env.containerCount(); got != 2 {
		t.Fatalf("containers after replay = %d, want 2", got)
	}
}

func TestRegistryImportThousandRowsAndReplay(t *testing.T) {
	env := newImportTestEnv(t)
	ctx := context.Background()
	rowsData := make([]xlsxTestRow, 0, 1002)
	seen := make(map[string]bool)
	add := func(number string) {
		if seen[number] {
			t.Fatalf("duplicate generated test number %s", number)
		}
		seen[number] = true
		rowsData = append(rowsData, xlsxTestRow{numberRaw: number, typeRaw: "20'DC"})
	}
	if _, err := domain.ValidateContainerNumber("CSQU3054383"); err != nil {
		t.Fatalf("fixture CSQU3054383 invalid: %v", err)
	}
	add("CSQU3054383")
	for serial := 200000; len(rowsData) < 1000; serial++ {
		number := makeValidContainerNumber("CSQ", serial)
		if _, err := domain.ValidateContainerNumber(number); err != nil {
			t.Fatalf("generated number %s invalid: %v", number, err)
		}
		add(number)
	}
	rowsData = append(rowsData, xlsxTestRow{numberRaw: " csqu 3054383 ", typeRaw: "20'DC"})
	rowsData = append(rowsData, xlsxTestRow{numberRaw: "CSQU3054384", typeRaw: "20'DC"})

	data := defaultRegistryWorkbook(t, rowsData)
	rows, err := ParseRegistry(bytes.NewReader(data), RegistryProfile, DefaultRowLimit())
	if err != nil {
		t.Fatalf("ParseRegistry: %v", err)
	}
	if len(rows) != 1002 {
		t.Fatalf("ParseRegistry len = %d, want 1002", len(rows))
	}
	parseCounts := make(map[string]int)
	for _, row := range rows {
		parseCounts[row.Status]++
	}
	if parseCounts["ok"] != 1000 || parseCounts["duplicate"] != 1 || parseCounts["error"] != 1 {
		t.Fatalf("parse counts = %v, want ok=1000 duplicate=1 error=1", parseCounts)
	}
	if rows[1000].Status != "duplicate" || rows[1001].Status != "error" || rows[1001].ExpectedDigit != 3 {
		t.Fatalf("last rows = %+v / %+v", rows[1000], rows[1001])
	}

	hash := sha256Hex(data)
	batch1, err := env.importer.StageRegistry(ctx, "registry-1000.xlsx", hash, RegistryProfile, rows, env.dispatcherID)
	if err != nil {
		t.Fatalf("StageRegistry batch1: %v", err)
	}
	ids1 := env.batchRowIDs(batch1)
	outcomes1, err := env.importer.ConfirmRegistry(ctx, batch1, ids1, env.dispatcherID)
	if err != nil {
		t.Fatalf("ConfirmRegistry batch1: %v", err)
	}
	counts1 := outcomeCounts(outcomes1)
	if counts1["created"] != 1000 || counts1["duplicate"] != 1 || counts1["error"] != 1 {
		t.Fatalf("batch1 outcome counts = %v, want created=1000 duplicate=1 error=1", counts1)
	}
	if len(outcomes1) != 1002 {
		t.Fatalf("batch1 outcomes len = %d, want 1002", len(outcomes1))
	}
	if outcomes1[1001].Status != "error" || outcomes1[1001].ExpectedDigit != 3 || outcomes1[1001].ContainerID != nil {
		t.Fatalf("outcome bad checksum = %+v", outcomes1[1001])
	}
	if outcomes1[1000].Status != "duplicate" || outcomes1[1000].ContainerID == nil {
		t.Fatalf("outcome duplicate = %+v", outcomes1[1000])
	}
	if outcomes1[0].Status != "created" || outcomes1[0].ContainerID == nil || outcomes1[1000].ContainerID == nil || *outcomes1[0].ContainerID != *outcomes1[1000].ContainerID {
		t.Fatalf("duplicate outcome container id = %v, created id = %v", outcomes1[1000].ContainerID, outcomes1[0].ContainerID)
	}
	if got := env.containerCount(); got != 1000 {
		t.Fatalf("containers after first import = %d, want 1000", got)
	}
	var csquSize, csquOwner string
	if err := env.pool.QueryRow(ctx, `SELECT size_type_code, owner_code FROM containers WHERE container_number = 'CSQU3054383'`).Scan(&csquSize, &csquOwner); err != nil {
		t.Fatalf("query CSQU3054383: %v", err)
	}
	if csquSize != "20'DC" || csquOwner != "CSQ" {
		t.Fatalf("CSQU3054383 size=%q owner=%q, want 20'DC/CSQ", csquSize, csquOwner)
	}

	batch2, err := env.importer.StageRegistry(ctx, "registry-1000.xlsx", hash, RegistryProfile, rows, env.dispatcherID)
	if err != nil {
		t.Fatalf("StageRegistry batch2: %v", err)
	}
	ids2 := env.batchRowIDs(batch2)
	outcomes2, err := env.importer.ConfirmRegistry(ctx, batch2, ids2, env.dispatcherID)
	if err != nil {
		t.Fatalf("ConfirmRegistry batch2: %v", err)
	}
	counts2 := outcomeCounts(outcomes2)
	if counts2["created"] != 0 || counts2["duplicate"] != 1001 || counts2["error"] != 1 {
		t.Fatalf("batch2 outcome counts = %v, want created=0 duplicate=1001 error=1", counts2)
	}
	if got := env.containerCount(); got != 1000 {
		t.Fatalf("containers after replay = %d, want 1000", got)
	}
}

func TestConfirmRegistryResumePartialProgress(t *testing.T) {
	env := newImportTestEnv(t)
	ctx := context.Background()
	data := defaultRegistryWorkbook(t, []xlsxTestRow{
		{numberRaw: "CSQU3054383", typeRaw: "20'DC"},
		{numberRaw: "CSQU3050080", typeRaw: "40'HC"},
		{numberRaw: makeValidContainerNumber("CSQ", 200001), typeRaw: "20'DC"},
		{numberRaw: makeValidContainerNumber("CSQ", 200002), typeRaw: "40'HC"},
		{numberRaw: makeValidContainerNumber("CSQ", 200003), typeRaw: "20'DC"},
	})
	rows, err := ParseRegistry(bytes.NewReader(data), RegistryProfile, DefaultRowLimit())
	if err != nil {
		t.Fatalf("ParseRegistry: %v", err)
	}
	batchID, err := env.importer.StageRegistry(ctx, "resume.xlsx", sha256Hex(data), RegistryProfile, rows, env.dispatcherID)
	if err != nil {
		t.Fatalf("StageRegistry: %v", err)
	}
	ids := env.batchRowIDs(batchID)
	if len(ids) != 5 {
		t.Fatalf("batch ids len = %d, want 5", len(ids))
	}

	part1, err := env.importer.ConfirmRegistry(ctx, batchID, []int64{ids[1], ids[0]}, env.dispatcherID)
	if err != nil {
		t.Fatalf("partial ConfirmRegistry: %v", err)
	}
	if len(part1) != 5 || part1[0].RowNo != 2 || part1[1].RowNo != 3 || part1[0].Status != "created" || part1[1].Status != "created" {
		t.Fatalf("partial outcomes = %+v", part1)
	}
	for i := 2; i < len(part1); i++ {
		if part1[i].Status != StatusNotProcessed || part1[i].RowNo != i+2 || part1[i].ContainerID != nil {
			t.Fatalf("partial outcome[%d] = %+v, want not_processed row %d", i, part1[i], i+2)
		}
	}
	if got := env.containerCount(); got != 2 {
		t.Fatalf("containers after partial = %d, want 2", got)
	}
	var confirmedBy *int64
	var confirmedAt *time.Time
	if err := env.pool.QueryRow(ctx, `SELECT confirmed_by, confirmed_at FROM import_batches WHERE id = $1`, batchID).Scan(&confirmedBy, &confirmedAt); err != nil {
		t.Fatalf("query partial batch: %v", err)
	}
	if confirmedBy != nil || confirmedAt != nil {
		t.Fatalf("partial batch confirmed_by=%v confirmed_at=%v, want nil", confirmedBy, confirmedAt)
	}

	reversed := []int64{ids[4], ids[3], ids[2], ids[1], ids[0]}
	all1, err := env.importer.ConfirmRegistry(ctx, batchID, reversed, env.dispatcherID)
	if err != nil {
		t.Fatalf("resume ConfirmRegistry: %v", err)
	}
	if len(all1) != 5 {
		t.Fatalf("resume outcomes len = %d, want 5", len(all1))
	}
	for i, outcome := range all1 {
		if outcome.RowNo != i+2 || outcome.Status != "created" || outcome.ContainerID == nil {
			t.Fatalf("resume outcome[%d] = %+v", i, outcome)
		}
	}
	if *all1[0].ContainerID != *part1[0].ContainerID || *all1[1].ContainerID != *part1[1].ContainerID {
		t.Fatalf("resume changed prior container ids: %+v vs %+v", all1[:2], part1)
	}
	if got := env.containerCount(); got != 5 {
		t.Fatalf("containers after resume = %d, want 5", got)
	}
	var unprocessed int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM import_rows WHERE batch_id = $1 AND (processed_at IS NULL OR processed_by <> $2)`, batchID, env.dispatcherID).Scan(&unprocessed); err != nil {
		t.Fatalf("count unprocessed rows: %v", err)
	}
	if unprocessed != 0 {
		t.Fatalf("unprocessed rows = %d, want 0", unprocessed)
	}
	if err := env.pool.QueryRow(ctx, `SELECT confirmed_by, confirmed_at FROM import_batches WHERE id = $1`, batchID).Scan(&confirmedBy, &confirmedAt); err != nil {
		t.Fatalf("query confirmed batch: %v", err)
	}
	if confirmedBy == nil || *confirmedBy != env.dispatcherID || confirmedAt == nil {
		t.Fatalf("resume batch confirmed_by=%v confirmed_at=%v, want dispatcher/timestamp", confirmedBy, confirmedAt)
	}
	firstConfirmedAt := *confirmedAt

	all2, err := env.importer.ConfirmRegistry(ctx, batchID, reversed, env.dispatcherID)
	if err != nil {
		t.Fatalf("repeat ConfirmRegistry: %v", err)
	}
	if len(all2) != 5 {
		t.Fatalf("repeat outcomes len = %d, want 5", len(all2))
	}
	for i := range all1 {
		a, b := all1[i], all2[i]
		if a.RowID != b.RowID || a.RowNo != b.RowNo || a.Status != b.Status || a.Reason != b.Reason || a.ExpectedDigit != b.ExpectedDigit || (a.ContainerID == nil) != (b.ContainerID == nil) || (a.ContainerID != nil && *a.ContainerID != *b.ContainerID) {
			t.Fatalf("repeat outcome[%d] = %+v, want %+v", i, b, a)
		}
	}
	if got := env.containerCount(); got != 5 {
		t.Fatalf("containers after repeat = %d, want 5", got)
	}
	if err := env.pool.QueryRow(ctx, `SELECT confirmed_by, confirmed_at FROM import_batches WHERE id = $1`, batchID).Scan(&confirmedBy, &confirmedAt); err != nil {
		t.Fatalf("query repeat batch: %v", err)
	}
	if confirmedAt == nil || !confirmedAt.Equal(firstConfirmedAt) {
		t.Fatalf("confirmed_at changed on repeat: %v -> %v", firstConfirmedAt, confirmedAt)
	}
}

func TestConflictCategoryExistingAndInvalidRows(t *testing.T) {
	env := newImportTestEnv(t)
	ctx := context.Background()
	var existingConflictID int64
	if err := env.pool.QueryRow(ctx, `INSERT INTO containers (container_number, size_type_code, owner_code) VALUES ($1, $2, $3) RETURNING id`, "CSQU3050080", "40'HC", "CSQ").Scan(&existingConflictID); err != nil {
		t.Fatalf("insert existing conflict container: %v", err)
	}
	var existingDuplicateID int64
	if err := env.pool.QueryRow(ctx, `INSERT INTO containers (container_number, size_type_code, owner_code) VALUES ($1, $2, $3) RETURNING id`, "CSQU0001230", "40'HC", "CSQ").Scan(&existingDuplicateID); err != nil {
		t.Fatalf("insert existing duplicate container: %v", err)
	}
	data := defaultRegistryWorkbook(t, []xlsxTestRow{
		{numberRaw: "CSQU3054383", typeRaw: " 20'DC "},
		{numberRaw: "CSQU3054383", typeRaw: "40'HC"},
		{numberRaw: "CSQU3054384", typeRaw: "20'DC"},
		{numberRaw: "CSQJ3054386", typeRaw: "20'DC"},
		{numberRaw: "CSQZ3054387", typeRaw: "20'DC"},
		{numberRaw: "CSQU3050080", typeRaw: "20'DC"},
		{numberRaw: "CSQU0001230", typeRaw: "40'HC"},
		{numberRaw: "CSQU3054383", typeRaw: ""},
		{numberRaw: "", typeRaw: "20'DC"},
	})
	rows, err := ParseRegistry(bytes.NewReader(data), RegistryProfile, DefaultRowLimit())
	if err != nil {
		t.Fatalf("ParseRegistry: %v", err)
	}
	if len(rows) != 9 {
		t.Fatalf("ParseRegistry len = %d, want 9", len(rows))
	}
	wantParse := []string{"ok", "conflict", "error", "error", "error", "ok", "ok", "invalid", "invalid"}
	for i, want := range wantParse {
		if rows[i].Status != want {
			t.Fatalf("parse row[%d] status = %q (%+v), want %q", i, rows[i].Status, rows[i], want)
		}
	}
	if rows[1].Reason == "" {
		t.Fatalf("conflict row reason empty")
	}
	if rows[2].ExpectedDigit != 3 {
		t.Fatalf("bad checksum expected digit = %d, want 3", rows[2].ExpectedDigit)
	}
	if rows[3].Reason == "" || rows[4].Reason == "" || rows[7].Reason == "" || rows[8].Reason == "" {
		t.Fatalf("missing reasons: %+v", rows)
	}

	batchID, err := env.importer.StageRegistry(ctx, "conflicts.xlsx", sha256Hex(data), RegistryProfile, rows, env.dispatcherID)
	if err != nil {
		t.Fatalf("StageRegistry: %v", err)
	}
	ids := env.batchRowIDs(batchID)
	reversed := make([]int64, len(ids))
	for i := range ids {
		reversed[i] = ids[len(ids)-1-i]
	}
	outcomes, err := env.importer.ConfirmRegistry(ctx, batchID, reversed, env.dispatcherID)
	if err != nil {
		t.Fatalf("ConfirmRegistry: %v", err)
	}
	wantOutcomes := []string{"created", "conflict", "error", "error", "error", "conflict", "duplicate", "invalid", "invalid"}
	if len(outcomes) != len(wantOutcomes) {
		t.Fatalf("outcomes len = %d, want %d", len(outcomes), len(wantOutcomes))
	}
	for i, want := range wantOutcomes {
		if outcomes[i].RowNo != i+2 || outcomes[i].Status != want {
			t.Fatalf("outcome[%d] = %+v, want row %d status %q", i, outcomes[i], i+2, want)
		}
	}
	if outcomes[2].ExpectedDigit != 3 || outcomes[2].ContainerID != nil {
		t.Fatalf("bad checksum outcome = %+v", outcomes[2])
	}
	if outcomes[5].ContainerID == nil || *outcomes[5].ContainerID != existingConflictID {
		t.Fatalf("conflict outcome container id = %v, want %d", outcomes[5].ContainerID, existingConflictID)
	}
	if outcomes[6].Status != "duplicate" || outcomes[6].ContainerID == nil || *outcomes[6].ContainerID != existingDuplicateID {
		t.Fatalf("duplicate outcome = %+v, want existing id %d", outcomes[6], existingDuplicateID)
	}
	if outcomes[0].ContainerID == nil {
		t.Fatalf("created outcome container id nil")
	}
	if got := env.containerCount(); got != 3 {
		t.Fatalf("containers count = %d, want 3 (2 seeded + 1 created)", got)
	}
	var createdSize, createdOwner, existingSize string
	if err := env.pool.QueryRow(ctx, `SELECT size_type_code, owner_code FROM containers WHERE id = $1`, *outcomes[0].ContainerID).Scan(&createdSize, &createdOwner); err != nil {
		t.Fatalf("query created container: %v", err)
	}
	if createdSize != "20'DC" || createdOwner != "CSQ" {
		t.Fatalf("created container size=%q owner=%q, want 20'DC/CSQ", createdSize, createdOwner)
	}
	if err := env.pool.QueryRow(ctx, `SELECT size_type_code FROM containers WHERE id = $1`, existingConflictID).Scan(&existingSize); err != nil {
		t.Fatalf("query existing container: %v", err)
	}
	if existingSize != "40'HC" {
		t.Fatalf("existing container size overwritten to %q, want 40'HC", existingSize)
	}
}

func TestRegistryAuthorizationAndValidation(t *testing.T) {
	env := newImportTestEnv(t)
	ctx := context.Background()
	data := defaultRegistryWorkbook(t, []xlsxTestRow{
		{numberRaw: "CSQU3054383", typeRaw: "20'DC"},
		{numberRaw: "CSQU3050080", typeRaw: "40'HC"},
	})
	rows, err := ParseRegistry(bytes.NewReader(data), RegistryProfile, DefaultRowLimit())
	if err != nil {
		t.Fatalf("ParseRegistry: %v", err)
	}
	hash := sha256Hex(data)

	for _, sha := range []string{"", "abc", strings.Repeat("a", 63), strings.Repeat("g", 64)} {
		if _, err := env.importer.StageRegistry(ctx, "bad.xlsx", sha, RegistryProfile, rows, env.dispatcherID); !errors.Is(err, ErrInvalidFileHash) {
			t.Fatalf("StageRegistry(sha=%q) error = %v, want ErrInvalidFileHash", sha, err)
		}
	}
	var batchCount int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM import_batches`).Scan(&batchCount); err != nil {
		t.Fatalf("count batches: %v", err)
	}
	if batchCount != 0 {
		t.Fatalf("batches after invalid sha = %d, want 0", batchCount)
	}

	for _, authorID := range []int64{env.leaseManagerID, env.terminalWorkerID, env.accountantID, 999999} {
		if _, err := env.importer.StageRegistry(ctx, "forbidden.xlsx", hash, RegistryProfile, rows, authorID); !errors.Is(err, ErrForbidden) {
			t.Fatalf("StageRegistry(author=%d) error = %v, want ErrForbidden", authorID, err)
		}
	}
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM import_batches`).Scan(&batchCount); err != nil {
		t.Fatalf("count batches after forbidden stage: %v", err)
	}
	if batchCount != 0 {
		t.Fatalf("batches after forbidden stage = %d, want 0", batchCount)
	}

	upperHash := strings.ToUpper(hash)
	batchID, err := env.importer.StageRegistry(ctx, "registry.xlsx", upperHash, RegistryProfile, rows, env.dispatcherID)
	if err != nil {
		t.Fatalf("StageRegistry uppercase sha: %v", err)
	}
	var storedHash string
	if err := env.pool.QueryRow(ctx, `SELECT file_sha256 FROM import_batches WHERE id = $1`, batchID).Scan(&storedHash); err != nil {
		t.Fatalf("query stored hash: %v", err)
	}
	if storedHash != hash {
		t.Fatalf("stored hash = %q, want lowercase %q", storedHash, hash)
	}
	ids := env.batchRowIDs(batchID)
	secondBatch, err := env.importer.StageRegistry(ctx, "other.xlsx", strings.Repeat("a", 64), RegistryProfile, rows[:1], env.dispatcherID)
	if err != nil {
		t.Fatalf("StageRegistry second batch: %v", err)
	}
	otherIDs := env.batchRowIDs(secondBatch)

	for _, authorID := range []int64{env.leaseManagerID, env.terminalWorkerID, env.accountantID, 999999} {
		outcomes, err := env.importer.ConfirmRegistry(ctx, batchID, ids, authorID)
		if !errors.Is(err, ErrForbidden) {
			t.Fatalf("ConfirmRegistry(author=%d) error = %v, want ErrForbidden", authorID, err)
		}
		if len(outcomes) != 0 {
			t.Fatalf("ConfirmRegistry(author=%d) outcomes = %+v, want none", authorID, outcomes)
		}
	}
	if got := env.containerCount(); got != 0 {
		t.Fatalf("containers after forbidden confirms = %d, want 0", got)
	}
	var processed int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM import_rows WHERE batch_id = $1 AND processed_at IS NOT NULL`, batchID).Scan(&processed); err != nil {
		t.Fatalf("count processed: %v", err)
	}
	if processed != 0 {
		t.Fatalf("processed rows after forbidden confirms = %d, want 0", processed)
	}

	if _, err := env.importer.ConfirmRegistry(ctx, batchID, []int64{999999}, env.dispatcherID); !errors.Is(err, ErrRowNotInBatch) {
		t.Fatalf("ConfirmRegistry(unknown row) error = %v, want ErrRowNotInBatch", err)
	}
	if _, err := env.importer.ConfirmRegistry(ctx, batchID, []int64{otherIDs[0]}, env.dispatcherID); !errors.Is(err, ErrRowNotInBatch) {
		t.Fatalf("ConfirmRegistry(foreign row) error = %v, want ErrRowNotInBatch", err)
	}
	if _, err := env.importer.ConfirmRegistry(ctx, 999999, ids, env.dispatcherID); !errors.Is(err, ErrBatchNotFound) {
		t.Fatalf("ConfirmRegistry(unknown batch) error = %v, want ErrBatchNotFound", err)
	}

	var eventsBatchID int64
	if err := env.pool.QueryRow(ctx, `INSERT INTO import_batches (kind, file_name, file_sha256, sheet_name, profile, uploaded_by) VALUES ('events', 'events.xlsx', $1, '', '{}'::jsonb, $2) RETURNING id`, strings.Repeat("b", 64), env.dispatcherID).Scan(&eventsBatchID); err != nil {
		t.Fatalf("insert events batch: %v", err)
	}
	if _, err := env.importer.ConfirmRegistry(ctx, eventsBatchID, nil, env.dispatcherID); !errors.Is(err, ErrBatchKind) {
		t.Fatalf("ConfirmRegistry(events batch) error = %v, want ErrBatchKind", err)
	}

	if _, err := env.pool.Exec(ctx, `UPDATE users SET is_active = FALSE WHERE id = $1`, env.dispatcherID); err != nil {
		t.Fatalf("deactivate dispatcher: %v", err)
	}
	defer func() {
		if _, err := env.pool.Exec(context.Background(), `UPDATE users SET is_active = TRUE WHERE id = $1`, env.dispatcherID); err != nil {
			t.Errorf("reactivate dispatcher: %v", err)
		}
	}()
	if _, err := env.importer.ConfirmRegistry(ctx, batchID, ids, env.dispatcherID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("ConfirmRegistry(inactive dispatcher) error = %v, want ErrForbidden", err)
	}
	if _, err := env.importer.StageRegistry(ctx, "inactive.xlsx", hash, RegistryProfile, rows, env.dispatcherID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("StageRegistry(inactive dispatcher) error = %v, want ErrForbidden", err)
	}
	if got := env.containerCount(); got != 0 {
		t.Fatalf("containers after inactive checks = %d, want 0", got)
	}
}

func TestConfirmRegistryRevalidatesRawPayload(t *testing.T) {
	env := newImportTestEnv(t)
	ctx := context.Background()
	data := defaultRegistryWorkbook(t, []xlsxTestRow{
		{numberRaw: "CSQU3054383", typeRaw: "20'DC"},
		{numberRaw: "CSQU3050080", typeRaw: "40'HC"},
	})
	rows, err := ParseRegistry(bytes.NewReader(data), RegistryProfile, DefaultRowLimit())
	if err != nil {
		t.Fatalf("ParseRegistry: %v", err)
	}
	batchID, err := env.importer.StageRegistry(ctx, "tampered.xlsx", sha256Hex(data), RegistryProfile, rows, env.dispatcherID)
	if err != nil {
		t.Fatalf("StageRegistry: %v", err)
	}
	ids := env.batchRowIDs(batchID)
	if _, err := env.pool.Exec(ctx, `UPDATE import_rows SET raw_payload = jsonb_set(raw_payload, '{number_raw}', to_jsonb($2::text)), status = 'ok' WHERE id = $1`, ids[0], "CSQU3054384"); err != nil {
		t.Fatalf("tamper first row raw: %v", err)
	}
	if _, err := env.pool.Exec(ctx, `UPDATE import_rows SET raw_payload = jsonb_set(raw_payload, '{number_raw}', to_jsonb($2::text)), status = 'error', reason = 'stale' WHERE id = $1`, ids[1], "CSQU0001230"); err != nil {
		t.Fatalf("tamper second row raw: %v", err)
	}
	outcomes, err := env.importer.ConfirmRegistry(ctx, batchID, ids, env.dispatcherID)
	if err != nil {
		t.Fatalf("ConfirmRegistry tampered: %v", err)
	}
	if len(outcomes) != 2 {
		t.Fatalf("outcomes len = %d, want 2", len(outcomes))
	}
	if outcomes[0].Status != "error" || outcomes[0].ExpectedDigit != 3 || outcomes[0].ContainerID != nil {
		t.Fatalf("tampered invalid outcome = %+v, want error expected 3", outcomes[0])
	}
	if outcomes[1].Status != "created" || outcomes[1].ContainerID == nil {
		t.Fatalf("tampered valid outcome = %+v, want created", outcomes[1])
	}
	if got := env.containerCount(); got != 1 {
		t.Fatalf("containers count = %d, want 1", got)
	}
	var number string
	if err := env.pool.QueryRow(ctx, `SELECT container_number FROM containers WHERE id = $1`, *outcomes[1].ContainerID).Scan(&number); err != nil {
		t.Fatalf("query created container: %v", err)
	}
	if number != "CSQU0001230" {
		t.Fatalf("created container number = %q, want CSQU0001230", number)
	}
}

func TestConfirmRegistryBatchUploaderAndNotProcessedOutcomes(t *testing.T) {
	env := newImportTestEnv(t)
	ctx := context.Background()
	data := defaultRegistryWorkbook(t, []xlsxTestRow{
		{numberRaw: "CSQU3054383", typeRaw: "20'DC"},
		{numberRaw: "CSQU3050080", typeRaw: "40'HC"},
		{numberRaw: makeValidContainerNumber("CSQ", 200010), typeRaw: "20'DC"},
	})
	rows, err := ParseRegistry(bytes.NewReader(data), RegistryProfile, DefaultRowLimit())
	if err != nil {
		t.Fatalf("ParseRegistry: %v", err)
	}
	batchID, err := env.importer.StageRegistry(ctx, "partial.xlsx", sha256Hex(data), RegistryProfile, rows, env.dispatcherID)
	if err != nil {
		t.Fatalf("StageRegistry: %v", err)
	}
	ids := env.batchRowIDs(batchID)
	var otherID int64
	if err := env.pool.QueryRow(ctx, `INSERT INTO users (username, password_hash, role, is_active) SELECT 'dispatcher_other', password_hash, role, TRUE FROM users WHERE id = $1 ON CONFLICT (username) DO UPDATE SET is_active = TRUE RETURNING id`, env.dispatcherID).Scan(&otherID); err != nil {
		t.Fatalf("insert second dispatcher: %v", err)
	}
	defer func() { _, _ = env.pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, otherID) }()
	if _, err := env.importer.BatchRows(ctx, batchID, otherID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("BatchRows(other dispatcher) error = %v, want ErrForbidden", err)
	}
	if _, err := env.importer.ConfirmRegistry(ctx, batchID, ids, otherID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("ConfirmRegistry(other dispatcher) error = %v, want ErrForbidden", err)
	}
	if n := env.containerCount(); n != 0 {
		t.Fatalf("containers after foreign confirm = %d, want 0", n)
	}
	var processed int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM import_rows WHERE batch_id = $1 AND processed_at IS NOT NULL`, batchID).Scan(&processed); err != nil {
		t.Fatalf("count processed: %v", err)
	}
	if processed != 0 {
		t.Fatalf("processed rows after foreign confirm = %d, want 0", processed)
	}
	part, err := env.importer.ConfirmRegistry(ctx, batchID, []int64{ids[0]}, env.dispatcherID)
	if err != nil {
		t.Fatalf("partial ConfirmRegistry: %v", err)
	}
	if len(part) != 3 || part[0].RowNo != 2 || part[0].Status != StatusCreated || part[0].ContainerID == nil || part[1].Status != StatusNotProcessed || part[2].Status != StatusNotProcessed {
		t.Fatalf("partial outcomes = %+v", part)
	}
	if n := env.containerCount(); n != 1 {
		t.Fatalf("containers after partial = %d, want 1", n)
	}
	var unprocessedRows int
	if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM import_rows WHERE batch_id = $1 AND processed_at IS NULL`, batchID).Scan(&unprocessedRows); err != nil {
		t.Fatalf("count unprocessed rows: %v", err)
	}
	if unprocessedRows != 2 {
		t.Fatalf("unprocessed rows after partial = %d, want 2", unprocessedRows)
	}
	staged, err := env.importer.BatchRows(ctx, batchID, env.dispatcherID)
	if err != nil {
		t.Fatalf("BatchRows reload: %v", err)
	}
	if len(staged) != 3 || !staged[0].Processed || staged[1].Processed || staged[2].Processed {
		t.Fatalf("reloaded staged rows = %+v", staged)
	}
	all, err := env.importer.ConfirmRegistry(ctx, batchID, []int64{ids[2], ids[1]}, env.dispatcherID)
	if err != nil {
		t.Fatalf("resume ConfirmRegistry: %v", err)
	}
	if len(all) != 3 || all[0].Status != StatusNotProcessed || all[1].Status != StatusCreated || all[2].Status != StatusCreated {
		t.Fatalf("resume outcomes = %+v, want unselected processed row not_processed and selected created", all)
	}
	var confirmedBy *int64
	var confirmedAt *time.Time
	if err := env.pool.QueryRow(ctx, `SELECT confirmed_by, confirmed_at FROM import_batches WHERE id = $1`, batchID).Scan(&confirmedBy, &confirmedAt); err != nil {
		t.Fatalf("query confirmed batch: %v", err)
	}
	if confirmedBy == nil || *confirmedBy != env.dispatcherID || confirmedAt == nil {
		t.Fatalf("confirmed batch = by %v at %v, want dispatcher/timestamp", confirmedBy, confirmedAt)
	}
	if n := env.containerCount(); n != 3 {
		t.Fatalf("containers after resume = %d, want 3", n)
	}
}

func TestConfirmRegistryDuplicateRowSelectedAlone(t *testing.T) {
	env := newImportTestEnv(t)
	ctx := context.Background()
	data := defaultRegistryWorkbook(t, []xlsxTestRow{
		{numberRaw: "CSQU3054383", typeRaw: "20'DC"},
		{numberRaw: " csqu 3054383 ", typeRaw: "20'DC"},
	})
	rows, err := ParseRegistry(bytes.NewReader(data), RegistryProfile, DefaultRowLimit())
	if err != nil {
		t.Fatalf("ParseRegistry: %v", err)
	}
	if len(rows) != 2 || rows[0].Status != StatusOK || rows[1].Status != StatusDuplicate {
		t.Fatalf("parsed rows = %+v, want ok+duplicate", rows)
	}
	batchID, err := env.importer.StageRegistry(ctx, "dup.xlsx", sha256Hex(data), RegistryProfile, rows, env.dispatcherID)
	if err != nil {
		t.Fatalf("StageRegistry: %v", err)
	}
	ids := env.batchRowIDs(batchID)
	outcomes, err := env.importer.ConfirmRegistry(ctx, batchID, []int64{ids[1]}, env.dispatcherID)
	if err != nil {
		t.Fatalf("ConfirmRegistry duplicate-only: %v", err)
	}
	if len(outcomes) != 2 || outcomes[0].Status != StatusNotProcessed || outcomes[1].Status != StatusCreated || outcomes[1].ContainerID == nil {
		t.Fatalf("duplicate-only outcomes = %+v", outcomes)
	}
	createdID := *outcomes[1].ContainerID
	if n := env.containerCount(); n != 1 {
		t.Fatalf("containers after duplicate-only = %d, want 1", n)
	}
	var number, sizeType string
	if err := env.pool.QueryRow(ctx, `SELECT container_number, size_type_code FROM containers WHERE id = $1`, createdID).Scan(&number, &sizeType); err != nil {
		t.Fatalf("query created container: %v", err)
	}
	if number != "CSQU3054383" || sizeType != "20'DC" {
		t.Fatalf("created container = %s/%s, want CSQU3054383/20'DC", number, sizeType)
	}
	batch2, err := env.importer.StageRegistry(ctx, "dup2.xlsx", sha256Hex(data), RegistryProfile, rows, env.dispatcherID)
	if err != nil {
		t.Fatalf("StageRegistry batch2: %v", err)
	}
	ids2 := env.batchRowIDs(batch2)
	outcomes2, err := env.importer.ConfirmRegistry(ctx, batch2, []int64{ids2[1]}, env.dispatcherID)
	if err != nil {
		t.Fatalf("ConfirmRegistry existing duplicate-only: %v", err)
	}
	if len(outcomes2) != 2 || outcomes2[0].Status != StatusNotProcessed || outcomes2[1].Status != StatusDuplicate || outcomes2[1].ContainerID == nil || *outcomes2[1].ContainerID != createdID {
		t.Fatalf("existing duplicate-only outcomes = %+v", outcomes2)
	}
	if n := env.containerCount(); n != 1 {
		t.Fatalf("containers after existing duplicate-only = %d, want 1", n)
	}
}
