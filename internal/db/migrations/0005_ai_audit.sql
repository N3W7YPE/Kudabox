-- +goose Up
-- Metadata-only audit for read-only AI helpers: no raw prompts, facts or photos.
CREATE TABLE ai_audit_log (
    id BIGSERIAL PRIMARY KEY,
    actor_id BIGINT NOT NULL REFERENCES users(id),
    role TEXT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('summary_brief', 'container_scan')),
    input_hash TEXT NOT NULL CHECK (input_hash ~ '^[0-9a-f]{64}$'),
    source TEXT NOT NULL CHECK (source IN ('rules', 'live', 'ocr')),
    provider TEXT NOT NULL DEFAULT '',
    model TEXT NOT NULL DEFAULT '',
    prompt_version TEXT NOT NULL DEFAULT '',
    result_count INT NOT NULL DEFAULT 0,
    error_code TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE IF EXISTS ai_audit_log;
