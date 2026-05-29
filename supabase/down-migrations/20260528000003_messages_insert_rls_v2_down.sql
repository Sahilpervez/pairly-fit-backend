-- Restore the B1 placeholder so messages go back to being unwriteable.
DROP POLICY IF EXISTS "messages_insert_v2" ON messages;
CREATE POLICY "messages_insert_placeholder" ON messages
  FOR INSERT WITH CHECK (false);
