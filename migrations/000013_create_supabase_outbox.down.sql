-- migrations/000013_create_supabase_outbox.down.sql
DROP INDEX IF EXISTS idx_outbox_aggregate;
DROP INDEX IF EXISTS idx_outbox_drain;
DROP TABLE IF EXISTS supabase_outbox;
