-- supabase/migrations/20260528000003_messages_insert_rls_v2.sql
-- Replaces the B1 placeholder messages INSERT policy (WITH CHECK (false)) with
-- the full v2 group-chat-ready predicate per §J.2 #3 (resolved 2026-05-25).
--
-- v2 predicate (NOT EXISTS form):
--   sender_id = auth.uid()                                   -- caller is the sender
--   AND chat_is_participant(conversation_id, auth.uid())     -- caller is a participant
--   AND chat_user_active(auth.uid())                         -- caller not banned/deleted
--   AND NOT EXISTS (                                         -- no blocked pair
--       SELECT 1 FROM chat_participants p
--       WHERE p.conversation_id = messages.conversation_id
--         AND p.user_id <> auth.uid()::uuid
--         AND chat_blocked_either(auth.uid()::uuid, p.user_id)
--   )
--
-- NOTE: RLS WITH CHECK expressions have NO access to NEW/OLD (that is trigger /
-- rule syntax). The proposed row's columns are referenced by the table name:
-- `messages.conversation_id`. Inside the subquery a bare `conversation_id` would
-- bind to the inner alias `p`, so it MUST be qualified as `messages.conversation_id`.
--
-- The NOT EXISTS form handles N participants natively; no migration required
-- when group chats land. The other_participant_id() helper (created in
-- 20260525000001_chat_schema_baseline.sql) is retained for non-RLS uses
-- (e.g. webhook SQL: fn_notify_new_message resolves the recipient via a
-- similar inline query). See design §C.2 and §J.2 #3.

-- Drop the placeholder installed in B1.
DROP POLICY IF EXISTS "messages_insert_placeholder" ON messages;

-- Create the production INSERT policy.
CREATE POLICY "messages_insert_v2" ON messages
  FOR INSERT WITH CHECK (
    sender_id = auth.uid()::uuid
    AND chat_is_participant(conversation_id, auth.uid()::uuid)
    AND chat_user_active(auth.uid()::uuid)
    AND NOT EXISTS (
      SELECT 1
      FROM chat_participants p
      WHERE p.conversation_id = messages.conversation_id
        AND p.user_id <> auth.uid()::uuid
        AND chat_blocked_either(auth.uid()::uuid, p.user_id)
    )
  );
