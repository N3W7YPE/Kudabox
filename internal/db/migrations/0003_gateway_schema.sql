-- +goose Up
-- T5 gateway/reviews/projection hardening. Keeps 0001/0002 immutable.

ALTER TABLE container_events
    ADD CONSTRAINT container_events_external_id_not_blank
    CHECK (external_id = '' OR btrim(external_id) <> '');

ALTER TABLE event_reviews
    ADD CONSTRAINT event_reviews_external_id_not_blank
    CHECK (btrim(external_id) <> '');

CREATE INDEX event_reviews_pending_container_idx
    ON event_reviews (container_id, created_at, id)
    WHERE status = 'pending';

CREATE INDEX event_reviews_source_external_idx
    ON event_reviews (source, external_id, created_at);

-- Guard lease validation: return day before issue day must reach the table
-- CHECK constraint (SQLSTATE 23514), not fail inside daterange().
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION kudabox_leases_no_overlap()
RETURNS trigger
LANGUAGE plpgsql
AS $$
DECLARE
    new_range daterange;
BEGIN
    IF NEW.returned_on IS NOT NULL AND NEW.returned_on < NEW.issued_on THEN
        RETURN NEW;
    END IF;
    new_range := daterange(
        NEW.issued_on,
        CASE
            WHEN NEW.returned_on IS NULL THEN 'infinity'::date
            WHEN NEW.day_rule = 'both_edge_days' THEN NEW.returned_on + 1
            ELSE NEW.returned_on
        END,
        '[)'
    );
    IF EXISTS (
        SELECT 1
        FROM leases l
        WHERE l.container_id = NEW.container_id
            AND l.id <> NEW.id
            AND daterange(
                l.issued_on,
                CASE
                    WHEN l.returned_on IS NULL THEN 'infinity'::date
                    WHEN l.day_rule = 'both_edge_days' THEN l.returned_on + 1
                    ELSE l.returned_on
                END,
                '[)'
            ) && new_range
    ) THEN
        RAISE EXCEPTION 'lease intervals overlap for container %', NEW.container_id
            USING ERRCODE = 'exclusion_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose Down

DROP INDEX IF EXISTS event_reviews_source_external_idx;
DROP INDEX IF EXISTS event_reviews_pending_container_idx;

ALTER TABLE event_reviews
    DROP CONSTRAINT IF EXISTS event_reviews_external_id_not_blank;

ALTER TABLE container_events
    DROP CONSTRAINT IF EXISTS container_events_external_id_not_blank;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION kudabox_leases_no_overlap()
RETURNS trigger
LANGUAGE plpgsql
AS $$
DECLARE
    new_range daterange;
BEGIN
    IF NEW.returned_on IS NOT NULL AND NEW.returned_on < NEW.issued_on THEN
        RETURN NEW;
    END IF;
    new_range := daterange(
        NEW.issued_on,
        CASE
            WHEN NEW.returned_on IS NULL THEN 'infinity'::date
            WHEN NEW.day_rule = 'both_edge_days' THEN NEW.returned_on + 1
            ELSE NEW.returned_on
        END,
        '[)'
    );
    IF EXISTS (
        SELECT 1
        FROM leases l
        WHERE l.container_id = NEW.container_id
            AND l.id <> NEW.id
            AND daterange(
                l.issued_on,
                CASE
                    WHEN l.returned_on IS NULL THEN 'infinity'::date
                    WHEN l.day_rule = 'both_edge_days' THEN l.returned_on + 1
                    ELSE l.returned_on
                END,
                '[)'
            ) && new_range
    ) THEN
        RAISE EXCEPTION 'lease intervals overlap for container %', NEW.container_id
            USING ERRCODE = 'exclusion_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
