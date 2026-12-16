package db

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	"kudabox/internal/web"
)

const postgresTestImage = "postgres:16-alpine"

func startPostgres(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()
	ctx := context.Background()

	container, err := tcpostgres.Run(ctx, postgresTestImage,
		tcpostgres.WithDatabase("kudabox_test"),
		tcpostgres.WithUsername("kudabox"),
		tcpostgres.WithPassword("kudabox"),
		tcpostgres.BasicWaitStrategies(),
	)
	if err != nil {
		t.Fatalf("start postgres container: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := container.Terminate(cleanupCtx); err != nil {
			t.Logf("terminate postgres container: %v", err)
		}
	})

	dsn, err := container.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("postgres connection string: %v", err)
	}

	pool, err := Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("Connect() error = %v", err)
	}
	t.Cleanup(pool.Close)
	return pool, dsn
}

func migrationFS() fstest.MapFS {
	return fstest.MapFS{
		"0001_synthetic.sql": {
			Data: []byte("-- +goose Up\nCREATE TABLE t1b_synthetic_one (id integer PRIMARY KEY);\n-- +goose Down\nDROP TABLE t1b_synthetic_one;\n"),
		},
		"0002_synthetic.sql": {
			Data: []byte("-- +goose Up\nCREATE TABLE t1b_synthetic_two (id integer PRIMARY KEY);\n-- +goose Down\nDROP TABLE t1b_synthetic_two;\n"),
		},
	}
}

func gooseVersion(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	var version int64
	if err := pool.QueryRow(context.Background(), `SELECT max(version_id) FROM goose_db_version`).Scan(&version); err != nil {
		t.Fatalf("read goose version: %v", err)
	}
	return version
}

type gooseHistoryRow struct {
	version int64
	applied bool
}

func setGooseHistory(t *testing.T, pool *pgxpool.Pool, rows []gooseHistoryRow) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `DELETE FROM goose_db_version`); err != nil {
		t.Fatalf("clear goose history: %v", err)
	}
	for _, row := range rows {
		if _, err := pool.Exec(ctx, `INSERT INTO goose_db_version (version_id, is_applied) VALUES ($1, $2)`, row.version, row.applied); err != nil {
			t.Fatalf("insert goose history version %d: %v", row.version, err)
		}
	}
}

func TestReadyRejectsIncompleteOrUnknownMigrationHistory(t *testing.T) {
	pool, _ := startPostgres(t)
	ctx := context.Background()
	fullFS := migrationFS()

	t.Run("readiness does not create version table", func(t *testing.T) {
		if err := readyFS(ctx, pool, fullFS); err == nil {
			t.Fatal("readyFS() on fresh database error = nil, want not ready")
		}
		var exists bool
		if err := pool.QueryRow(ctx, `SELECT to_regclass('goose_db_version') IS NOT NULL`).Scan(&exists); err != nil {
			t.Fatalf("check version table: %v", err)
		}
		if exists {
			t.Fatal("readyFS() created goose_db_version as a side effect")
		}
	})

	if err := migrateFS(ctx, pool, fullFS); err != nil {
		t.Fatalf("migrateFS() error = %v", err)
	}

	tests := []struct {
		name      string
		rows      []gooseHistoryRow
		wantReady bool
	}{
		{
			name: "missing earlier migration",
			rows: []gooseHistoryRow{
				{version: 0, applied: true},
				{version: 2, applied: true},
			},
		},
		{
			name: "latest record not applied",
			rows: []gooseHistoryRow{
				{version: 0, applied: true},
				{version: 1, applied: true},
				{version: 2, applied: false},
			},
		},
		{
			name: "rollback history after apply",
			rows: []gooseHistoryRow{
				{version: 0, applied: true},
				{version: 1, applied: true},
				{version: 2, applied: true},
				{version: 2, applied: false},
			},
		},
		{
			name: "latest record re-applied after rollback",
			rows: []gooseHistoryRow{
				{version: 0, applied: true},
				{version: 1, applied: true},
				{version: 2, applied: false},
				{version: 2, applied: true},
			},
			wantReady: true,
		},
		{
			name: "unknown ahead version",
			rows: []gooseHistoryRow{
				{version: 0, applied: true},
				{version: 1, applied: true},
				{version: 2, applied: true},
				{version: 3, applied: true},
			},
		},
		{
			name: "unknown non-baseline version not applied",
			rows: []gooseHistoryRow{
				{version: 0, applied: true},
				{version: 1, applied: true},
				{version: 2, applied: true},
				{version: 3, applied: false},
			},
		},
		{
			name: "only baseline",
			rows: []gooseHistoryRow{
				{version: 0, applied: true},
			},
		},
		{
			name: "exact applied set",
			rows: []gooseHistoryRow{
				{version: 0, applied: true},
				{version: 1, applied: true},
				{version: 2, applied: true},
			},
			wantReady: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setGooseHistory(t, pool, tt.rows)
			err := readyFS(ctx, pool, fullFS)
			if tt.wantReady && err != nil {
				t.Fatalf("readyFS() error = %v, want ready", err)
			}
			if !tt.wantReady && err == nil {
				t.Fatal("readyFS() error = nil, want not ready")
			}
		})
	}
}

func TestZeroMigrationsNeverReady(t *testing.T) {
	pool, _ := startPostgres(t)
	ctx := context.Background()
	emptyFS := fstest.MapFS{}

	if err := migrateFS(ctx, pool, emptyFS); err == nil {
		t.Fatal("migrateFS() with no migrations error = nil, want error")
	}
	if err := readyFS(ctx, pool, emptyFS); err == nil {
		t.Fatal("readyFS() with no migrations error = nil, want not ready")
	}
}

func TestMigrateReadyAndServerLifecycle(t *testing.T) {
	pool, _ := startPostgres(t)
	ctx := context.Background()
	fullFS := migrationFS()
	oneMigrationFS := fstest.MapFS{
		"0001_synthetic.sql": fullFS["0001_synthetic.sql"],
	}

	if err := migrateFS(ctx, pool, oneMigrationFS); err != nil {
		t.Fatalf("migrateFS() one migration error = %v", err)
	}
	if got, want := gooseVersion(t, pool), int64(1); got != want {
		t.Fatalf("goose version = %d, want latest applied migration %d", got, want)
	}
	if err := readyFS(ctx, pool, oneMigrationFS); err != nil {
		t.Fatalf("readyFS() with matching applied migration error = %v", err)
	}
	if err := readyFS(ctx, pool, fullFS); err == nil {
		t.Fatal("readyFS() error = nil, want not ready when a newer migration is not applied")
	}

	if err := migrateFS(ctx, pool, fullFS); err != nil {
		t.Fatalf("migrateFS() full error = %v", err)
	}
	if err := migrateFS(ctx, pool, fullFS); err != nil {
		t.Fatalf("migrateFS() replay error = %v", err)
	}
	if got, want := gooseVersion(t, pool), int64(2); got != want {
		t.Fatalf("goose version = %d, want latest migration %d", got, want)
	}
	if err := readyFS(ctx, pool, fullFS); err != nil {
		t.Fatalf("readyFS() error = %v", err)
	}
	if err := readyFS(ctx, pool, oneMigrationFS); err == nil {
		t.Fatal("readyFS() error = nil, want not ready when database is ahead of embedded migrations")
	}

	srv := web.New(web.Deps{
		CheckReady: func(checkCtx context.Context) error {
			return readyFS(checkCtx, pool, fullFS)
		},
	})
	ts := httptest.NewServer(srv.Handler)
	defer ts.Close()

	assertStatus(t, ts.URL+"/healthz", http.StatusOK)
	assertStatus(t, ts.URL+"/readyz", http.StatusOK)

	pool.Close()

	assertStatus(t, ts.URL+"/healthz", http.StatusOK)
	assertStatus(t, ts.URL+"/readyz", http.StatusServiceUnavailable)
}

func assertStatus(t *testing.T, url string, want int) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != want {
		t.Fatalf("GET %s status = %d, want %d", url, resp.StatusCode, want)
	}
}
