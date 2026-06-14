-- migrations/000016_drop_legacy_chat_tables.up.sql
-- approved-destructive
-- Removes the three legacy local-Postgres chat tables now that all chat
-- lives in hosted Supabase (B5 match->DM, B6 booking->coach_DM).
-- conversation_id values have been backfilled to matches (migration 000015)
-- before this runs.
-- FK order: message_reads -> messages -> conversations.

DROP TABLE IF EXISTS message_reads;
DROP TABLE IF EXISTS messages;
DROP TABLE IF EXISTS conversations;
