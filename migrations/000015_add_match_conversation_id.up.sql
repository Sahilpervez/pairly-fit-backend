-- migrations/000015_add_match_conversation_id.up.sql
-- Adds a nullable conversation_id column to matches.
-- Mirrors the pattern of 000014 (bookings.conversation_id from B6).
-- Set by discovery.Service.Swipe atomically with the match create and the
-- conversation.create.dm outbox enqueue. Null for pre-B8 matches that
-- were created before this column existed.
-- Backfilled from the legacy conversations table before that table is
-- dropped in migration 000016.

ALTER TABLE matches ADD COLUMN conversation_id UUID;

-- Backfill: copy conversation IDs from the legacy table while it still exists.
-- Matches with no conversation row (pre-B5 legacy matches) remain NULL.
UPDATE matches
SET conversation_id = c.id
FROM conversations c
WHERE c.match_id = matches.id;
