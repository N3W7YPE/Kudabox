// Package ai содержит аудит и контуры read-only ИИ-помощников Kudabox.
package ai

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// AuditEntry описывает одну metadata-only запись аудита ИИ.
// Сырые запросы, факты и фото сюда не входят.
type AuditEntry struct {
	ActorID       int64
	Role          string
	Kind          string
	InputHash     string
	Source        string
	Provider      string
	Model         string
	PromptVersion string
	ResultCount   int
	ErrorCode     string
}

// Store записывает записи аудита ИИ в PostgreSQL.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore создаёт Store поверх пула PostgreSQL.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// Log вставляет запись аудита. Nil Store или nil pool — no-op без паники.
func (s *Store) Log(ctx context.Context, entry AuditEntry) error {
	if s == nil || s.pool == nil {
		return nil
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO ai_audit_log (
			actor_id, role, kind, input_hash, source, provider, model,
			prompt_version, result_count, error_code
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
		entry.ActorID,
		entry.Role,
		entry.Kind,
		entry.InputHash,
		entry.Source,
		entry.Provider,
		entry.Model,
		entry.PromptVersion,
		entry.ResultCount,
		entry.ErrorCode,
	)
	if err != nil {
		return fmt.Errorf("insert ai audit log: %w", err)
	}
	return nil
}
