-- Down migration for 20260525000001_chat_schema_baseline.sql.
-- Drop in reverse dependency order. Marked approved-destructive — used only when
-- intentionally rolling back the chat baseline (e.g. local Supabase reset).
-- approved-destructive

DROP TRIGGER IF EXISTS trg_messages_bump_last_message_at ON messages;
DROP FUNCTION IF EXISTS fn_messages_bump_last_message_at();
DROP FUNCTION IF EXISTS other_participant_id(UUID, UUID);
DROP FUNCTION IF EXISTS chat_user_active(UUID);
DROP FUNCTION IF EXISTS chat_blocked_either(UUID, UUID);
DROP FUNCTION IF EXISTS chat_is_participant(UUID, UUID);
DROP TABLE IF EXISTS chat_presence;  -- approved-destructive
DROP TABLE IF EXISTS chat_blocks;    -- approved-destructive
DROP TABLE IF EXISTS message_reads;  -- approved-destructive
DROP TABLE IF EXISTS messages;       -- approved-destructive
DROP TABLE IF EXISTS chat_participants; -- approved-destructive
DROP TABLE IF EXISTS conversations;  -- approved-destructive
DROP TABLE IF EXISTS chat_users;     -- approved-destructive
DROP TRIGGER IF EXISTS trg_chat_users_updated_at ON chat_users;
DROP FUNCTION IF EXISTS fn_set_updated_at();
