package ai

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	"kudabox/internal/db"
)

var (
	testPool *pgxpool.Pool
	testPG   *tcpostgres.PostgresContainer
)

func TestMain(m *testing.M) {
	ctx := context.Background()
	dsn := os.Getenv("KUDABOX_TEST_DSN")
	if dsn == "" {
		container, err := tcpostgres.Run(ctx, "postgres:16-alpine",
			tcpostgres.WithDatabase("kudabox_test"),
			tcpostgres.WithUsername("kudabox"),
			tcpostgres.WithPassword("kudabox"),
			tcpostgres.BasicWaitStrategies(),
		)
		if err != nil {
			fmt.Fprintf(os.Stderr, "start postgres container: %v\n", err)
			os.Exit(1)
		}
		testPG = container
		dsn, err = container.ConnectionString(ctx, "sslmode=disable")
		if err != nil {
			fmt.Fprintf(os.Stderr, "postgres connection string: %v\n", err)
			_ = container.Terminate(ctx)
			os.Exit(1)
		}
	}
	pool, err := db.Connect(ctx, dsn)
	if err != nil {
		fmt.Fprintf(os.Stderr, "connect postgres: %v\n", err)
		if testPG != nil {
			_ = testPG.Terminate(ctx)
		}
		os.Exit(1)
	}
	if err := db.Migrate(pool); err != nil {
		fmt.Fprintf(os.Stderr, "migrate postgres: %v\n", err)
		pool.Close()
		if testPG != nil {
			_ = testPG.Terminate(ctx)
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

func lookupUserID(t *testing.T, username string) int64 {
	t.Helper()
	var id int64
	if err := testPool.QueryRow(context.Background(), `SELECT id FROM users WHERE username = $1`, username).Scan(&id); err != nil {
		t.Fatalf("lookup user %q: %v", username, err)
	}
	return id
}

func cleanAuditHash(t *testing.T, hash string) {
	t.Helper()
	t.Cleanup(func() {
		if _, err := testPool.Exec(context.Background(), `DELETE FROM ai_audit_log WHERE input_hash = $1`, hash); err != nil {
			t.Logf("cleanup ai_audit_log hash %s: %v", hash, err)
		}
	})
}

func TestMigration0005CreatesAuditTableWithoutMetaOrRawColumns(t *testing.T) {
	ctx := context.Background()
	rows, err := testPool.Query(ctx, `
		SELECT column_name
		FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name = 'ai_audit_log'
		ORDER BY ordinal_position`)
	if err != nil {
		t.Fatalf("query ai_audit_log columns: %v", err)
	}
	defer rows.Close()

	var columns []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan ai_audit_log column: %v", err)
		}
		columns = append(columns, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate ai_audit_log columns: %v", err)
	}

	want := []string{
		"id", "actor_id", "role", "kind", "input_hash", "source",
		"provider", "model", "prompt_version", "result_count", "error_code", "created_at",
	}
	if len(columns) != len(want) {
		t.Fatalf("ai_audit_log columns = %v, want %v", columns, want)
	}
	for i := range want {
		if columns[i] != want[i] {
			t.Errorf("column[%d] = %q, want %q", i, columns[i], want[i])
		}
	}
	for _, column := range columns {
		if column == "meta" {
			t.Error("ai_audit_log must not have a meta column")
		}
	}
}

func TestMigration0005AuditDefaults(t *testing.T) {
	ctx := context.Background()
	actorID := lookupUserID(t, "dispatcher")
	hash := strings.Repeat("d", 64)
	cleanAuditHash(t, hash)

	if _, err := testPool.Exec(ctx, `
		INSERT INTO ai_audit_log (actor_id, role, kind, input_hash, source)
		VALUES ($1, 'dispatcher', 'summary_brief', $2, 'rules')`, actorID, hash); err != nil {
		t.Fatalf("insert default audit row: %v", err)
	}

	var provider, model, promptVersion, errorCode string
	var resultCount int
	var createdAt time.Time
	if err := testPool.QueryRow(ctx, `
		SELECT provider, model, prompt_version, result_count, error_code, created_at
		FROM ai_audit_log WHERE input_hash = $1`, hash).
		Scan(&provider, &model, &promptVersion, &resultCount, &errorCode, &createdAt); err != nil {
		t.Fatalf("read default audit row: %v", err)
	}
	if provider != "" || model != "" || promptVersion != "" || resultCount != 0 || errorCode != "" {
		t.Errorf("defaults = (%q, %q, %q, %d, %q), want empty strings and 0", provider, model, promptVersion, resultCount, errorCode)
	}
	if createdAt.IsZero() {
		t.Error("created_at = zero time, want database default now()")
	}
}

func queryAuditRow(t *testing.T, inputHash string) (int64, AuditEntry, time.Time) {
	t.Helper()
	var id int64
	var entry AuditEntry
	var createdAt time.Time
	if err := testPool.QueryRow(context.Background(), `
		SELECT id, actor_id, role, kind, input_hash, source, provider, model,
		       prompt_version, result_count, error_code, created_at
		FROM ai_audit_log
		WHERE input_hash = $1`, inputHash).
		Scan(&id, &entry.ActorID, &entry.Role, &entry.Kind, &entry.InputHash, &entry.Source,
			&entry.Provider, &entry.Model, &entry.PromptVersion, &entry.ResultCount,
			&entry.ErrorCode, &createdAt); err != nil {
		t.Fatalf("query audit row for hash %s: %v", inputHash, err)
	}
	return id, entry, createdAt
}

func TestStoreLogPersistsAllFieldsForBothKindsAndSources(t *testing.T) {
	ctx := context.Background()
	store := NewStore(testPool)
	dispatcherID := lookupUserID(t, "dispatcher")
	terminalID := lookupUserID(t, "terminal")

	entries := []AuditEntry{
		{
			ActorID:       dispatcherID,
			Role:          "dispatcher",
			Kind:          "summary_brief",
			InputHash:     strings.Repeat("1", 64),
			Source:        "rules",
			Provider:      "",
			Model:         "",
			PromptVersion: "brief-v1",
			ResultCount:   4,
			ErrorCode:     "provider_unavailable",
		},
		{
			ActorID:       dispatcherID,
			Role:          "dispatcher",
			Kind:          "summary_brief",
			InputHash:     strings.Repeat("2", 64),
			Source:        "live",
			Provider:      "synthetic-cloud",
			Model:         "demo-model",
			PromptVersion: "brief-v1",
			ResultCount:   4,
			ErrorCode:     "",
		},
		{
			ActorID:       terminalID,
			Role:          "terminal_worker",
			Kind:          "container_scan",
			InputHash:     strings.Repeat("3", 64),
			Source:        "ocr",
			Provider:      "local-tesseract",
			Model:         "tesseract",
			PromptVersion: "ocr-v1",
			ResultCount:   2,
			ErrorCode:     "",
		},
	}

	for _, want := range entries {
		cleanAuditHash(t, want.InputHash)
		if err := store.Log(ctx, want); err != nil {
			t.Fatalf("Store.Log(%s/%s) error = %v", want.Kind, want.Source, err)
		}
		id, got, createdAt := queryAuditRow(t, want.InputHash)
		if id <= 0 {
			t.Errorf("audit id = %d, want positive", id)
		}
		if got != want {
			t.Errorf("audit row = %+v, want %+v", got, want)
		}
		if createdAt.IsZero() {
			t.Error("created_at = zero time, want database default now()")
		}
	}
}

func TestStoreLogNilSafe(t *testing.T) {
	ctx := context.Background()
	actorID := lookupUserID(t, "dispatcher")
	entry := AuditEntry{
		ActorID:       actorID,
		Role:          "dispatcher",
		Kind:          "summary_brief",
		InputHash:     strings.Repeat("4", 64),
		Source:        "rules",
		PromptVersion: "brief-v1",
		ResultCount:   1,
	}

	var nilStore *Store
	if err := nilStore.Log(ctx, entry); err != nil {
		t.Fatalf("nil Store.Log() error = %v", err)
	}
	if err := NewStore(nil).Log(ctx, entry); err != nil {
		t.Fatalf("NewStore(nil).Log() error = %v", err)
	}

	var count int
	if err := testPool.QueryRow(ctx, `SELECT count(*) FROM ai_audit_log WHERE input_hash = $1`, entry.InputHash).Scan(&count); err != nil {
		t.Fatalf("count nil-safe audit rows: %v", err)
	}
	if count != 0 {
		t.Errorf("nil-safe Store.Log() wrote %d rows, want 0", count)
	}
}

func TestStoreLogRejectsInvalidHashKindAndSource(t *testing.T) {
	ctx := context.Background()
	store := NewStore(testPool)
	actorID := lookupUserID(t, "dispatcher")
	validHash := strings.Repeat("c", 64)

	var before int
	if err := testPool.QueryRow(ctx, `SELECT count(*) FROM ai_audit_log`).Scan(&before); err != nil {
		t.Fatalf("count audit rows before: %v", err)
	}

	cases := []struct {
		name  string
		entry AuditEntry
	}{
		{
			name: "short hash",
			entry: AuditEntry{ActorID: actorID, Role: "dispatcher", Kind: "summary_brief",
				InputHash: strings.Repeat("a", 63), Source: "rules"},
		},
		{
			name: "non-hex hash",
			entry: AuditEntry{ActorID: actorID, Role: "dispatcher", Kind: "summary_brief",
				InputHash: strings.Repeat("g", 64), Source: "rules"},
		},
		{
			name: "uppercase hash",
			entry: AuditEntry{ActorID: actorID, Role: "dispatcher", Kind: "summary_brief",
				InputHash: strings.Repeat("A", 64), Source: "rules"},
		},
		{
			name: "invalid kind",
			entry: AuditEntry{ActorID: actorID, Role: "dispatcher", Kind: "chat",
				InputHash: validHash, Source: "rules"},
		},
		{
			name: "invalid source",
			entry: AuditEntry{ActorID: actorID, Role: "dispatcher", Kind: "summary_brief",
				InputHash: validHash, Source: "ai"},
		},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			err := store.Log(ctx, tt.entry)
			if err == nil {
				t.Fatal("Store.Log() error = nil, want constraint violation")
			}
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) {
				t.Fatalf("Store.Log() error = %v, want *pgconn.PgError", err)
			}
			if pgErr.Code != "23514" {
				t.Errorf("PostgreSQL error code = %q, want 23514 (check_violation)", pgErr.Code)
			}
		})
	}

	var after int
	if err := testPool.QueryRow(ctx, `SELECT count(*) FROM ai_audit_log`).Scan(&after); err != nil {
		t.Fatalf("count audit rows after: %v", err)
	}
	if after != before {
		t.Errorf("audit row count changed from %d to %d after rejected inserts", before, after)
	}
}
