-- Run against a freshly migrated disposable database:
-- psql -X -f internal/db/testdata/t1a_invariants.sql
-- Fixtures and checks are rolled back; unexpected results exit nonzero.
\set ON_ERROR_STOP on
BEGIN;

CREATE TEMP TABLE t1a_failures (label text);

CREATE FUNCTION pg_temp.expect_error(label text, expected text, statement text)
RETURNS void LANGUAGE plpgsql AS $$
BEGIN
    EXECUTE statement;
    RAISE SQLSTATE 'PIT01';
EXCEPTION WHEN SQLSTATE 'PIT01' THEN
    INSERT INTO t1a_failures VALUES (label || ': unexpectedly succeeded');
WHEN OTHERS THEN
    IF SQLSTATE <> expected THEN
        INSERT INTO t1a_failures VALUES (label || ': got ' || SQLSTATE || ', expected ' || expected);
    END IF;
END;
$$;

INSERT INTO containers (id, container_number)
VALUES (-1, 'AAAU0000010'), (-2, 'BBBU0000020'), (-3, 'CCCU0000030');
INSERT INTO container_events
    (id, container_id, append_seq, event_type, planned_or_actual, fact_date, author_id, source, external_id, payload_hash)
SELECT e.id, e.container_id, e.seq, e.kind, 'actual', '2026-01-01', u.id, 'form', e.external_id, repeat('a', 64)
FROM (VALUES
    (-1, -1, 1, 'LEASE_ISSUED', 'fixture-lease-1-issue'),
    (-2, -1, 2, 'LEASE_RETURNED', 'fixture-lease-1-return'),
    (-3, -2, 1, 'LEASE_ISSUED', 'fixture-lease-2-issue'),
    (-4, -2, 2, 'LEASE_RETURNED', 'fixture-lease-2-return')
) AS e(id, container_id, seq, kind, external_id)
CROSS JOIN users u WHERE u.username = 'dispatcher';

SELECT pg_temp.expect_error('container event requires external id on insert', '23502', $$
    INSERT INTO container_events
        (id, container_id, append_seq, event_type, planned_or_actual, fact_date, author_id, source, payload_hash)
    SELECT -20, -1, 100, 'GATE_IN', 'actual', '2026-01-01', id, 'form', repeat('a', 64)
    FROM users WHERE username = 'dispatcher'
$$);
SELECT pg_temp.expect_error('container event rejects empty external id', '23514', $$
    INSERT INTO container_events
        (id, container_id, append_seq, event_type, planned_or_actual, fact_date, author_id, source, external_id, payload_hash)
    SELECT -21, -1, 101, 'GATE_IN', 'actual', '2026-01-01', id, 'form', '', repeat('a', 64)
    FROM users WHERE username = 'dispatcher'
$$);
SELECT pg_temp.expect_error('container event rejects whitespace-only external id', '23514', $$
    INSERT INTO container_events
        (id, container_id, append_seq, event_type, planned_or_actual, fact_date, author_id, source, external_id, payload_hash)
    SELECT -22, -1, 102, 'GATE_IN', 'actual', '2026-01-01', id, 'form', '   ', repeat('a', 64)
    FROM users WHERE username = 'dispatcher'
$$);
SELECT pg_temp.expect_error('container event rejects tab/newline-only external id', '23514', $$
    INSERT INTO container_events
        (id, container_id, append_seq, event_type, planned_or_actual, fact_date, author_id, source, external_id, payload_hash)
    SELECT -23, -1, 103, 'GATE_IN', 'actual', '2026-01-01', id, 'form', E'\t\n', repeat('a', 64)
    FROM users WHERE username = 'dispatcher'
$$);
INSERT INTO container_events
    (id, container_id, append_seq, event_type, planned_or_actual, fact_date, author_id, source, external_id, payload_hash)
SELECT -10, -1, 3, 'GATE_IN', 'actual', '2026-01-01', id, 'form', 'fixture-normal-key', repeat('b', 64)
FROM users WHERE username = 'dispatcher';
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM container_events
        WHERE id = -10
          AND external_id = 'fixture-normal-key'
    ) THEN
        RAISE EXCEPTION 'normal external id event was not inserted';
    END IF;
END
$$;
SELECT pg_temp.expect_error('duplicate source/external id key', '23505', $$
    INSERT INTO container_events
        (container_id, append_seq, event_type, planned_or_actual, fact_date, author_id, source, external_id, payload_hash)
    SELECT -1, 4, 'GATE_IN', 'actual', '2026-01-01', id, 'form', 'fixture-normal-key', repeat('c', 64)
    FROM users WHERE username = 'dispatcher'
$$);

INSERT INTO leases
    (id, container_id, lessee, issued_on, returned_on, daily_rate_minor, free_days,
     day_rule, vat_mode, vat_rate_bps, rounding_mode, timezone, terms_version, status)
VALUES (-1, -1, 'fixture', '2026-01-01', '2026-01-05', 100, 1,
        'return_day_free', 'vat_on_top', 0, 'total', 'UTC', 'v1', 'closed'),
       (-2, -2, 'fixture', '2026-01-01', '2026-01-05', 100, 1,
        'return_day_free', 'vat_on_top', 0, 'total', 'UTC', 'v1', 'closed');

INSERT INTO accruals
    (id, number, lease_id, kind, date_from, date_to_exclusive, period_days, paid_days,
     free_days_applied, rate_minor, free_days, day_rule, timezone, vat_mode, vat_rate_bps,
     rounding_mode, base_minor, vat_minor, total_minor, issue_event_id, return_event_id, terms_version)
VALUES (-1, 'T1A-ORIGINAL', -1, 'ORIGINAL', '2026-01-01', '2026-01-05', 4, 3, 1, 100, 1,
        'return_day_free', 'UTC', 'vat_on_top', 0, 'total', 300, 0, 300, -1, -2, 'v1');

-- Check ownership/period on the editable original before attaching the exchange.
SELECT pg_temp.expect_error('cross-container issue event', '23503',
    'UPDATE accruals SET issue_event_id = -3 WHERE id = -1');
SELECT pg_temp.expect_error('cross-container return event', '23503',
    'UPDATE accruals SET return_event_id = -4 WHERE id = -1');
SELECT pg_temp.expect_error('missing issue event preserves FK behavior', '23503',
    'UPDATE accruals SET issue_event_id = -999 WHERE id = -1');
SELECT pg_temp.expect_error('reassigning a lease would orphan its accrual event links', '23503',
    'UPDATE leases SET container_id = -3 WHERE id = -1');
SELECT pg_temp.expect_error('invalid period_days', '23514',
    'UPDATE accruals SET period_days = 5, paid_days = 4 WHERE id = -1');
SELECT pg_temp.expect_error('free_days_applied exceeds free_days', '23514',
    'UPDATE accruals SET free_days = 0 WHERE id = -1');

INSERT INTO exchange_records
    (id, accrual_id, external_id, mode, correlation_id, request_payload, request_hash)
VALUES (-1, -1, 't1a', 'mock', 't1a', '{"amount":300}', repeat('a', 64));
SELECT pg_temp.expect_error('accrual update after durable pending exchange', '23000',
    $$UPDATE accruals SET reason = 'changed' WHERE id = -1$$);
SELECT pg_temp.expect_error('pending exchange delete without history', '23000',
    'DELETE FROM exchange_records WHERE id = -1');
SELECT pg_temp.expect_error('request payload change while pending', '23000',
    $$UPDATE exchange_records SET request_payload = '{"amount":301}' WHERE id = -1$$);
SELECT pg_temp.expect_error('request hash change while pending', '23000',
    $$UPDATE exchange_records SET request_hash = repeat('b', 64) WHERE id = -1$$);
UPDATE exchange_records SET transport_state = 'request_in_progress' WHERE id = -1;
SELECT pg_temp.expect_error('sent accrual update', '23000',
    $$UPDATE accruals SET reason = 'changed' WHERE id = -1$$);
SELECT pg_temp.expect_error('sent accrual delete', '23000',
    'DELETE FROM accruals WHERE id = -1');
SELECT pg_temp.expect_error('request payload clearing after pending', '23000',
    'UPDATE exchange_records SET request_payload = NULL WHERE id = -1');
SELECT pg_temp.expect_error('request hash clearing after pending', '23000',
    'UPDATE exchange_records SET request_hash = NULL WHERE id = -1');

INSERT INTO accruals
    (id, number, lease_id, kind, adjusts_accrual_id, date_from, date_to_exclusive,
     period_days, paid_days, free_days_applied, rate_minor, free_days, day_rule, timezone,
     vat_mode, vat_rate_bps, rounding_mode, base_minor, vat_minor, total_minor, terms_version)
VALUES (-2, 'T1A-ADJUSTMENT', -1, 'ADJUSTMENT', -1, '2026-01-01', '2026-01-01',
        0, 0, 0, 0, 0, 'return_day_free', 'UTC', 'vat_on_top', 0, 'total', -100, 0, -100, 'v1');
SELECT pg_temp.expect_error('exchange delete without history', '23000',
    'DELETE FROM exchange_records WHERE id = -1');
INSERT INTO exchange_records
    (id, accrual_id, external_id, mode, correlation_id, request_payload, request_hash)
VALUES (-3, -1, 't1a', 'mock', 't1a', '{"amount":300}', repeat('a', 64))
ON CONFLICT (accrual_id) DO NOTHING;
SELECT pg_temp.expect_error('exchange record requires request payload on insert', '23502', $$
    INSERT INTO exchange_records (id, accrual_id, external_id, mode, correlation_id, request_hash)
    VALUES (-2, -2, 't1a-adjustment', 'mock', 't1a-adjustment', repeat('a', 64))
$$);
SELECT pg_temp.expect_error('exchange record requires request hash on insert', '23502', $$
    INSERT INTO exchange_records (id, accrual_id, external_id, mode, correlation_id, request_payload)
    VALUES (-2, -2, 't1a-adjustment', 'mock', 't1a-adjustment', '{}')
$$);
SELECT pg_temp.expect_error('exchange record requires both request fields on insert', '23502', $$
    INSERT INTO exchange_records (id, accrual_id, external_id, mode, correlation_id)
    VALUES (-2, -2, 't1a-adjustment', 'mock', 't1a-adjustment')
$$);
INSERT INTO exchange_records
    (id, accrual_id, external_id, mode, correlation_id, request_payload, request_hash)
VALUES (-2, -2, 't1a-adjustment', 'mock', 't1a-adjustment', '{}', repeat('a', 64));
UPDATE exchange_records SET transport_state = 'request_in_progress' WHERE id = -2;
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM exchange_records
        WHERE id = -2
          AND transport_state = 'request_in_progress'
          AND request_payload = '{}'::jsonb
          AND request_hash = repeat('a', 64)
    ) THEN
        RAISE EXCEPTION 'request payload/hash must survive transition to request_in_progress';
    END IF;
END
$$;
SELECT pg_temp.expect_error('request fields must be set on insert, not initialized later', '23000',
    $$UPDATE exchange_records SET request_payload = '{"amount":301}', request_hash = repeat('b', 64) WHERE id = -2$$);

-- The insert must complete before the deferred check is forced, otherwise
-- an unexpectedly immediate trigger would break fixture setup here.
INSERT INTO surveys (id, container_id, return_event_id, verdict, author_id)
SELECT -1, -1, -2, 'wear', id FROM users WHERE username = 'dispatcher';
SELECT pg_temp.expect_error('survey without photo', '23514', 'SET CONSTRAINTS ALL IMMEDIATE');
DELETE FROM surveys WHERE id = -1;

INSERT INTO surveys (id, container_id, return_event_id, verdict, author_id)
SELECT -1, -1, -2, 'wear', id FROM users WHERE username = 'dispatcher';
INSERT INTO photos (id, survey_id, stored_path, mime, size_bytes, operation_id, payload_hash)
VALUES (-1, -1, 't1a.jpg', 'image/jpeg', 1, 't1a-operation', repeat('a', 64));
SET CONSTRAINTS ALL IMMEDIATE;
SELECT pg_temp.expect_error('deleting the only photo orphans its survey', '23514',
    'DELETE FROM photos WHERE id = -1');
SET CONSTRAINTS ALL DEFERRED;
INSERT INTO surveys (id, container_id, return_event_id, verdict, author_id)
SELECT -2, -2, -4, 'wear', id FROM users WHERE username = 'dispatcher';
DO $$
BEGIN
    UPDATE photos SET survey_id = -2 WHERE id = -1;
    PERFORM pg_temp.expect_error('moving a photo orphans the old survey', '23514', 'SET CONSTRAINTS ALL IMMEDIATE');
    UPDATE photos SET survey_id = -1 WHERE id = -1;
    DELETE FROM surveys WHERE id = -2;
END;
$$;
SET CONSTRAINTS ALL IMMEDIATE;

SELECT pg_temp.expect_error('overlapping serial lease', '23P01', $$
    INSERT INTO leases (id, container_id, lessee, issued_on, returned_on, daily_rate_minor,
                        free_days, day_rule, vat_mode, vat_rate_bps, rounding_mode, timezone, terms_version, status)
    VALUES (-3, -1, 'fixture', '2026-01-04', '2026-01-06', 100,
            1, 'return_day_free', 'vat_on_top', 0, 'total', 'UTC', 'v1', 'closed')
$$);
INSERT INTO leases (id, container_id, lessee, issued_on, returned_on, daily_rate_minor,
                    free_days, day_rule, vat_mode, vat_rate_bps, rounding_mode, timezone, terms_version, status)
VALUES (-4, -1, 'adjacent', '2026-01-05', '2026-01-06', 100,
        1, 'both_edge_days', 'vat_on_top', 0, 'total', 'UTC', 'v1', 'closed');
SELECT pg_temp.expect_error('both_edge_days includes the return date', '23P01',
    $$UPDATE leases SET issued_on = '2026-01-06', returned_on = '2026-01-08' WHERE id = -1$$);
SELECT pg_temp.expect_error('return before issue', '23514',
    $$UPDATE leases SET returned_on = '2025-12-30' WHERE id = -1$$);

DO $$
DECLARE
    failures text;
BEGIN
    SELECT string_agg(label, E'\n') INTO failures FROM t1a_failures;
    IF failures IS NOT NULL THEN
        RAISE EXCEPTION E'T1a invariant failures:\n%', failures;
    END IF;
END;
$$;
ROLLBACK;
\echo T1a invariant checks passed
