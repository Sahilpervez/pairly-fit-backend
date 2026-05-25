-- =============================================================================
-- Phase 5 B1: RLS skeleton
-- Enables and forces RLS on all 7 chat tables.
-- Policies are minimal skeletons. The messages INSERT policy is an explicit
-- WITH CHECK (false) placeholder — nothing can write messages until B5 lands
-- the full participant + active + blocks predicate (§K-B5 in design doc).
-- =============================================================================

-- ---------------------------------------------------------------------------
-- chat_users
-- Public-readable mirror; only service_role (worker) may write.
-- ---------------------------------------------------------------------------
ALTER TABLE chat_users ENABLE ROW LEVEL SECURITY;
ALTER TABLE chat_users FORCE ROW LEVEL SECURITY;

CREATE POLICY "chat_users_select_all" ON chat_users
  FOR SELECT USING (true);                    -- any authenticated caller can read display names / avatars

CREATE POLICY "chat_users_insert_deny" ON chat_users
  FOR INSERT WITH CHECK (false);             -- worker uses service_role (bypasses RLS)

CREATE POLICY "chat_users_update_deny" ON chat_users
  FOR UPDATE USING (false);

CREATE POLICY "chat_users_delete_deny" ON chat_users
  FOR DELETE USING (false);

-- ---------------------------------------------------------------------------
-- conversations
-- Readable only by participants; writes are service_role only.
-- ---------------------------------------------------------------------------
ALTER TABLE conversations ENABLE ROW LEVEL SECURITY;
ALTER TABLE conversations FORCE ROW LEVEL SECURITY;

CREATE POLICY "conversations_select_participant" ON conversations
  FOR SELECT USING (
    chat_is_participant(id, auth.uid()::uuid)
    AND deleted_at IS NULL
  );

CREATE POLICY "conversations_insert_deny" ON conversations
  FOR INSERT WITH CHECK (false);

CREATE POLICY "conversations_update_deny" ON conversations
  FOR UPDATE USING (false);

CREATE POLICY "conversations_delete_deny" ON conversations
  FOR DELETE USING (false);

-- ---------------------------------------------------------------------------
-- chat_participants
-- Each caller sees their own rows plus rows for convos they participate in.
-- ---------------------------------------------------------------------------
ALTER TABLE chat_participants ENABLE ROW LEVEL SECURITY;
ALTER TABLE chat_participants FORCE ROW LEVEL SECURITY;

CREATE POLICY "chat_participants_select" ON chat_participants
  FOR SELECT USING (
    user_id = auth.uid()::uuid
    OR chat_is_participant(conversation_id, auth.uid()::uuid)
  );

CREATE POLICY "chat_participants_insert_deny" ON chat_participants
  FOR INSERT WITH CHECK (false);

CREATE POLICY "chat_participants_update_deny" ON chat_participants
  FOR UPDATE USING (false);

CREATE POLICY "chat_participants_delete_deny" ON chat_participants
  FOR DELETE USING (false);

-- ---------------------------------------------------------------------------
-- messages
-- SELECT: participant-only.
-- INSERT: explicit false placeholder. B5 replaces this with the full predicate
--         (sender=auth.uid, participant, active user, not blocked — group-ready
--          NOT EXISTS form per §J.2 #3).
-- UPDATE/DELETE: blocked v1; reserved for [DEFERRED §Message editing/soft-delete].
-- ---------------------------------------------------------------------------
ALTER TABLE messages ENABLE ROW LEVEL SECURITY;
ALTER TABLE messages FORCE ROW LEVEL SECURITY;

CREATE POLICY "messages_select_participant" ON messages
  FOR SELECT USING (
    chat_is_participant(conversation_id, auth.uid()::uuid)
  );

-- PLACEHOLDER: blocks all message inserts until B5 ships the real predicate.
-- B5 will DROP this policy and CREATE a new one with the full check.
CREATE POLICY "messages_insert_placeholder" ON messages
  FOR INSERT WITH CHECK (false);   -- intentional; see §K-B1 in phase5-supabase-chat-design.md

CREATE POLICY "messages_update_deny" ON messages
  FOR UPDATE USING (false);

CREATE POLICY "messages_delete_deny" ON messages
  FOR DELETE USING (false);

-- ---------------------------------------------------------------------------
-- message_reads
-- Caller sees reads they authored + reads on messages in their convos (sender
-- needs to see who-read-what). INSERT: self only, and caller must be a
-- participant in the parent message's conversation.
-- ---------------------------------------------------------------------------
ALTER TABLE message_reads ENABLE ROW LEVEL SECURITY;
ALTER TABLE message_reads FORCE ROW LEVEL SECURITY;

CREATE POLICY "message_reads_select" ON message_reads
  FOR SELECT USING (
    user_id = auth.uid()::uuid
    OR chat_is_participant(
      (SELECT conversation_id FROM messages WHERE id = message_id),
      auth.uid()::uuid
    )
  );

CREATE POLICY "message_reads_insert" ON message_reads
  FOR INSERT WITH CHECK (
    user_id = auth.uid()::uuid
    AND chat_is_participant(
      (SELECT conversation_id FROM messages WHERE id = message_id),
      auth.uid()::uuid
    )
  );

CREATE POLICY "message_reads_update_deny" ON message_reads
  FOR UPDATE USING (false);

CREATE POLICY "message_reads_delete_deny" ON message_reads
  FOR DELETE USING (false);

-- ---------------------------------------------------------------------------
-- chat_blocks
-- A user can see blocks they own (as blocker or blocked). Worker uses
-- service_role to write; RLS blocks all direct client writes.
-- ---------------------------------------------------------------------------
ALTER TABLE chat_blocks ENABLE ROW LEVEL SECURITY;
ALTER TABLE chat_blocks FORCE ROW LEVEL SECURITY;

CREATE POLICY "chat_blocks_select" ON chat_blocks
  FOR SELECT USING (
    blocker_id = auth.uid()::uuid
    OR blocked_id = auth.uid()::uuid
  );

CREATE POLICY "chat_blocks_insert_deny" ON chat_blocks
  FOR INSERT WITH CHECK (false);

CREATE POLICY "chat_blocks_update_deny" ON chat_blocks
  FOR UPDATE USING (false);

CREATE POLICY "chat_blocks_delete_deny" ON chat_blocks
  FOR DELETE USING (false);

-- ---------------------------------------------------------------------------
-- chat_presence
-- SELECT: participants only. INSERT: self + participant. UPDATE: self only
-- (heartbeat UPSERT bumps joined_at). DELETE: self only (on leave).
-- ---------------------------------------------------------------------------
ALTER TABLE chat_presence ENABLE ROW LEVEL SECURITY;
ALTER TABLE chat_presence FORCE ROW LEVEL SECURITY;

CREATE POLICY "chat_presence_select" ON chat_presence
  FOR SELECT USING (
    chat_is_participant(conversation_id, auth.uid()::uuid)
  );

CREATE POLICY "chat_presence_insert" ON chat_presence
  FOR INSERT WITH CHECK (
    user_id = auth.uid()::uuid
    AND chat_is_participant(conversation_id, auth.uid()::uuid)
  );

CREATE POLICY "chat_presence_update" ON chat_presence
  FOR UPDATE USING (user_id = auth.uid()::uuid);

CREATE POLICY "chat_presence_delete" ON chat_presence
  FOR DELETE USING (user_id = auth.uid()::uuid);
