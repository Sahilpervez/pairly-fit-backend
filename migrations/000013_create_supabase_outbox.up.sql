-- migrations/000013_create_supabase_outbox.up.sql
-- Supabase outbox table for at-least-once event delivery to Supabase PostgREST.
-- Worker drains this table using FOR UPDATE SKIP LOCKED.
-- See docs/phase5-supabase-chat-design.md §B for design rationale.

CREATE TABLE supabase_outbox (
    id             UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    event_type     TEXT        NOT NULL,
    aggregate_id   UUID        NOT NULL,
    payload        JSONB       NOT NULL,
    status         TEXT        NOT NULL DEFAULT 'pending',
    attempts       INT         NOT NULL DEFAULT 0,
    last_error     TEXT,
    next_retry_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    sent_at        TIMESTAMPTZ
);

-- Worker hot path: pending rows eligible for dispatch ordered by creation time.
-- Partial index keeps the scan narrow once sent/dead rows accumulate.
CREATE INDEX idx_outbox_drain
    ON supabase_outbox (next_retry_at)
    WHERE status = 'pending';

-- Backfill scripts and ad-hoc queries by entity.
CREATE INDEX idx_outbox_aggregate
    ON supabase_outbox (aggregate_id, event_type);
