-- Down migration for 20260525000002_chat_rls.sql.
-- Drops all chat RLS policies and disables row-level security.

DO $$
DECLARE
  r RECORD;
BEGIN
  FOR r IN
    SELECT schemaname, tablename, policyname
    FROM pg_policies
    WHERE tablename IN (
      'chat_users','conversations','chat_participants',
      'messages','message_reads','chat_blocks','chat_presence'
    )
  LOOP
    EXECUTE format('DROP POLICY IF EXISTS %I ON %I.%I',
      r.policyname, r.schemaname, r.tablename);
  END LOOP;
END;
$$;

ALTER TABLE chat_presence  DISABLE ROW LEVEL SECURITY;
ALTER TABLE chat_blocks    DISABLE ROW LEVEL SECURITY;
ALTER TABLE message_reads  DISABLE ROW LEVEL SECURITY;
ALTER TABLE messages       DISABLE ROW LEVEL SECURITY;
ALTER TABLE chat_participants DISABLE ROW LEVEL SECURITY;
ALTER TABLE conversations  DISABLE ROW LEVEL SECURITY;
ALTER TABLE chat_users     DISABLE ROW LEVEL SECURITY;
