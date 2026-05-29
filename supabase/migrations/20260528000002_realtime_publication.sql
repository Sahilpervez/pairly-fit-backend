-- supabase/migrations/20260528000002_realtime_publication.sql
-- Adds `messages` to the supabase_realtime publication so Realtime WS
-- subscribers receive row-change events for new messages.
--
-- Design §C.3: messages, message_reads, chat_presence all belong in the
-- publication. messages is the B5 prerequisite; the other two land in B7.
--
-- Wrapped in a DO block so re-applying is idempotent — ALTER PUBLICATION
-- ADD TABLE fails if the table is already in the publication on Postgres
-- versions that do not support IF NOT EXISTS on this statement.

DO $$
BEGIN
  IF NOT EXISTS (
    SELECT 1 FROM pg_publication_tables
    WHERE pubname = 'supabase_realtime' AND tablename = 'messages'
  ) THEN
    ALTER PUBLICATION supabase_realtime ADD TABLE messages;
  END IF;
END;
$$;
