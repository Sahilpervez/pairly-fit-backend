-- supabase/migrations/20260528000001_provision_dm_rpc.sql
-- Creates provision_dm_conversation(), a SECURITY DEFINER RPC called by the
-- outbox worker to atomically insert one conversations row + two chat_participants
-- rows for a DM conversation. Called via PostgREST RPC:
--   POST /rest/v1/rpc/provision_dm_conversation
--   Headers: apikey: service_role, Authorization: Bearer service_role
--   Body: { "p_conv_id": uuid, "p_match_id": uuid, "p_user_a": uuid, "p_user_b": uuid }
--
-- Idempotency: both INSERTs use ON CONFLICT DO NOTHING, keyed on the PRIMARY KEY /
-- UNIQUE constraints established in 20260525000001_chat_schema_baseline.sql.
--   conversations: PRIMARY KEY (id) + UNIQUE (kind, source_id)
--   chat_participants: PRIMARY KEY (conversation_id, user_id)
-- Re-applying the same event is a no-op. See §B.3 idempotency strategy.

CREATE OR REPLACE FUNCTION provision_dm_conversation(
  p_conv_id  UUID,
  p_match_id UUID,
  p_user_a   UUID,
  p_user_b   UUID
) RETURNS VOID
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = public
AS $$
BEGIN
  -- Insert the conversation row. ON CONFLICT on (id) means retries are no-ops.
  -- The UNIQUE (kind, source_id) constraint provides a second idempotency guard.
  INSERT INTO conversations (id, kind, source_id)
  VALUES (p_conv_id, 'dm', p_match_id)
  ON CONFLICT DO NOTHING;

  -- Insert participant A.
  INSERT INTO chat_participants (conversation_id, user_id)
  VALUES (p_conv_id, p_user_a)
  ON CONFLICT DO NOTHING;

  -- Insert participant B.
  INSERT INTO chat_participants (conversation_id, user_id)
  VALUES (p_conv_id, p_user_b)
  ON CONFLICT DO NOTHING;
END;
$$;

-- Lock the RPC to service_role ONLY. The function is SECURITY DEFINER, so it
-- runs with the owner's full access to conversations + chat_participants and
-- bypasses RLS. The ONLY caller is cmd/worker, which authenticates with the
-- service_role key. Granting authenticated/anon would let any user with a valid
-- Supabase JWT forge conversations or insert themselves as a participant in any
-- conversation — a privilege-escalation hole.
--
-- IMPORTANT (verified empirically on the hosted project): REVOKE … FROM PUBLIC
-- is NOT sufficient on Supabase. Supabase ships ALTER DEFAULT PRIVILEGES that
-- explicitly GRANT EXECUTE to `anon` and `authenticated` on every function
-- created in the public schema. Those are direct role grants, not part of
-- PUBLIC, so they survive a REVOKE FROM PUBLIC. We must revoke them by name.
REVOKE EXECUTE ON FUNCTION provision_dm_conversation(UUID, UUID, UUID, UUID) FROM PUBLIC, anon, authenticated;
GRANT EXECUTE ON FUNCTION provision_dm_conversation(UUID, UUID, UUID, UUID) TO service_role;
