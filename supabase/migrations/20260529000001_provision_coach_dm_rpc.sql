-- supabase/migrations/20260529000001_provision_coach_dm_rpc.sql
-- Creates provision_coach_dm_conversation(), a SECURITY DEFINER RPC called by the
-- outbox worker to atomically insert one conversations row + two chat_participants
-- rows for a coach DM conversation. Called via PostgREST RPC:
--   POST /rest/v1/rpc/provision_coach_dm_conversation
--   Headers: apikey: service_role, Authorization: Bearer service_role
--   Body: { "p_conv_id": uuid, "p_booking_id": uuid, "p_client": uuid, "p_provider": uuid }
--
-- Parallel to provision_dm_conversation() (B5) which hardcodes kind='dm'.
-- This function hardcodes kind='coach_dm' and uses p_booking_id as source_id.
-- Both functions are additive: B5's RPC is not modified.
--
-- Idempotency: ON CONFLICT DO NOTHING on PRIMARY KEY (conversations.id) and
-- UNIQUE (kind, source_id) for conversations; PRIMARY KEY (conversation_id, user_id)
-- for chat_participants. Re-applying the same event is a no-op.
--
-- FK ordering: chat_participants.user_id FKs to chat_users(id). Both client and
-- provider must be mirrored into chat_users before this RPC runs. Both are users
-- who log in, so user.upsert events are enqueued at login (before booking can exist).
-- The outbox drains FIFO; if a user.upsert is still pending, the FK violation surfaces
-- as an error which the worker retries (handler returns the error — does NOT swallow).

CREATE OR REPLACE FUNCTION provision_coach_dm_conversation(
  p_conv_id    UUID,
  p_booking_id UUID,
  p_client     UUID,
  p_provider   UUID
) RETURNS VOID
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = public
AS $$
BEGIN
  -- Insert the conversation row. kind='coach_dm', source_id=booking_id.
  -- ON CONFLICT on (id) and UNIQUE(kind, source_id) — both guards active.
  INSERT INTO conversations (id, kind, source_id)
  VALUES (p_conv_id, 'coach_dm', p_booking_id)
  ON CONFLICT DO NOTHING;

  -- Insert client as participant.
  INSERT INTO chat_participants (conversation_id, user_id)
  VALUES (p_conv_id, p_client)
  ON CONFLICT DO NOTHING;

  -- Insert provider as participant.
  INSERT INTO chat_participants (conversation_id, user_id)
  VALUES (p_conv_id, p_provider)
  ON CONFLICT DO NOTHING;
END;
$$;

-- SECURITY: Lock the RPC to service_role ONLY.
-- The function is SECURITY DEFINER and bypasses RLS. If authenticated/anon could
-- call it, any user with a valid Supabase JWT could forge coach_dm conversations or
-- insert themselves as a participant — a privilege-escalation hole.
--
-- IMPORTANT (empirically verified during B5 smoke on the hosted project):
-- REVOKE ... FROM PUBLIC is NOT sufficient on Supabase. Supabase ships
-- ALTER DEFAULT PRIVILEGES that explicitly GRANT EXECUTE to `anon` and
-- `authenticated` on every function created in the public schema. Those are direct
-- role grants, not part of PUBLIC, so they survive a REVOKE FROM PUBLIC.
-- We MUST revoke them by name. Post-fix grant set must be {postgres, service_role}.
-- Verify with: SELECT grantee FROM aclexplode(proacl) WHERE grantee::text NOT IN
-- ('postgres','service_role') AND privilege_type='EXECUTE'
-- FROM pg_proc WHERE proname='provision_coach_dm_conversation';
REVOKE EXECUTE ON FUNCTION provision_coach_dm_conversation(UUID, UUID, UUID, UUID)
  FROM PUBLIC, anon, authenticated;
GRANT EXECUTE ON FUNCTION provision_coach_dm_conversation(UUID, UUID, UUID, UUID)
  TO service_role;
