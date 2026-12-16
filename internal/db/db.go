// Package db открывает пул PostgreSQL и применяет встроенные goose-миграции.
package db

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
)

//go:embed all:migrations
var embeddedMigrations embed.FS

// Connect создаёт пул pgx и проверяет соединение с PostgreSQL.
func Connect(ctx context.Context, url string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, fmt.Errorf("parse database url: %w", err)
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("create database pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	return pool, nil
}

// Migrate применяет все встроенные миграции к базе.
func Migrate(pool *pgxpool.Pool) error {
	fsys, err := embeddedMigrationFS()
	if err != nil {
		return err
	}
	return migrateFS(context.Background(), pool, fsys)
}

// Ready проверяет доступность БД и совпадение применённой версии goose с последней миграцией.
func Ready(ctx context.Context, pool *pgxpool.Pool) error {
	fsys, err := embeddedMigrationFS()
	if err != nil {
		return err
	}
	return readyFS(ctx, pool, fsys)
}

func embeddedMigrationFS() (fs.FS, error) {
	sub, err := fs.Sub(embeddedMigrations, "migrations")
	if err != nil {
		return nil, fmt.Errorf("open embedded migrations: %w", err)
	}
	return sub, nil
}

func migrateFS(ctx context.Context, pool *pgxpool.Pool, fsys fs.FS) error {
	if pool == nil {
		return errors.New("nil database pool")
	}
	sqlDB := stdlib.OpenDBFromPool(pool)
	defer sqlDB.Close()

	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, fsys)
	if err != nil {
		return fmt.Errorf("load migrations: %w", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		return fmt.Errorf("apply migrations: %w", err)
	}
	return nil
}

func readyFS(ctx context.Context, pool *pgxpool.Pool, fsys fs.FS) error {
	if pool == nil {
		return errors.New("nil database pool")
	}
	if err := pool.Ping(ctx); err != nil {
		return fmt.Errorf("ping database: %w", err)
	}

	sqlDB := stdlib.OpenDBFromPool(pool)
	defer sqlDB.Close()

	provider, err := goose.NewProvider(goose.DialectPostgres, sqlDB, fsys)
	if err != nil {
		return fmt.Errorf("load migrations: %w", err)
	}
	sources := provider.ListSources()
	if len(sources) == 0 {
		return errors.New("no migrations found")
	}
	expected := make(map[int64]struct{}, len(sources))
	for _, source := range sources {
		expected[source.Version] = struct{}{}
	}

	var tableExists bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_tables WHERE (current_schema() IS NULL OR schemaname = current_schema()) AND tablename = $1)`, goose.DefaultTablename).Scan(&tableExists); err != nil {
		return fmt.Errorf("check migration version table: %w", err)
	}
	if !tableExists {
		return errors.New("migration version table does not exist")
	}

	// Goose хранит историю версий: для каждой версии действует последняя запись по id
	// (ListMigrations в закреплённой версии сортирует по id DESC). Baseline 0 не является миграцией.
	rows, err := pool.Query(ctx, fmt.Sprintf(`SELECT version_id, is_applied FROM %s ORDER BY id DESC`, goose.DefaultTablename))
	if err != nil {
		return fmt.Errorf("read migration history: %w", err)
	}
	defer rows.Close()

	appliedVersions := make(map[int64]bool, len(sources))
	for rows.Next() {
		var version int64
		var applied bool
		if err := rows.Scan(&version, &applied); err != nil {
			return fmt.Errorf("scan migration history: %w", err)
		}
		if version == 0 {
			continue
		}
		if _, seen := appliedVersions[version]; seen {
			continue
		}
		appliedVersions[version] = applied
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read migration history: %w", err)
	}

	for version := range expected {
		applied, found := appliedVersions[version]
		if !found {
			return fmt.Errorf("database is missing migration version %d", version)
		}
		if !applied {
			return fmt.Errorf("database migration version %d is not applied", version)
		}
	}
	for version := range appliedVersions {
		if _, found := expected[version]; !found {
			return fmt.Errorf("database has unknown migration version %d", version)
		}
	}
	return nil
}
