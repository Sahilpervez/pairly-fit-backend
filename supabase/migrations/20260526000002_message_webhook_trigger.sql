-- supabase/migrations/20260526000002_message_webhook_trigger.sql
-- Enables pg_net + pgcrypto, creates the AFTER INSERT trigger on messages that
-- POSTs an HMAC-signed webhook to the Go API for FCM dispatch.
-- See docs/phase5-supabase-chat-design.md §§C.5, E for design rationale.

CREATE EXTENSION IF NOT EXISTS pgcrypto;
CREATE EXTENSION IF NOT EXISTS pg_net;

-- ---------------------------------------------------------------------------
-- fn_notify_new_message
-- AFTER INSERT on public.messages, FOR EACH ROW
-- Reads webhook URL + secret from Vault, builds a compact JSON payload with
-- the recipient_id pre-resolved, computes HMAC-SHA256, POSTs via pg_net.
-- ---------------------------------------------------------------------------
CREATE OR REPLACE FUNCTION fn_notify_new_message()
RETURNS TRIGGER
LANGUAGE plpgsql
SECURITY DEFINER
AS $$
DECLARE
  v_secret       text;
  v_url          text;
  v_recipient_id uuid;
  v_body         text;
  v_signature    text;
BEGIN
  -- Pull webhook URL from Vault (hot-read; no caching — rotation is immediate).
  SELECT decrypted_secret INTO v_url
  FROM vault.decrypted_secrets
  WHERE name = 'pairly_webhook_url'
  LIMIT 1;

  -- If URL is missing or still the placeholder, bail silently.
  -- Chat data is safe in Supabase; only the FCM push is lost.
  IF v_url IS NULL OR v_url = '' OR v_url LIKE 'PLACEHOLDER%' THEN
    RETURN NEW;
  END IF;

  -- Pull HMAC secret from Vault.
  SELECT decrypted_secret INTO v_secret
  FROM vault.decrypted_secrets
  WHERE name = 'pairly_webhook_secret'
  LIMIT 1;

  IF v_secret IS NULL OR v_secret = '' OR v_secret LIKE 'PLACEHOLDER%' THEN
    RETURN NEW;
  END IF;

  -- Resolve the recipient: the participant who is NOT the sender.
  -- For v1 DM / coach_dm conversations there is always exactly one other participant.
  -- LIMIT 1 is defensive for future group-chat cases (B3 only fires once per INSERT).
  SELECT user_id INTO v_recipient_id
  FROM public.chat_participants
  WHERE conversation_id = NEW.conversation_id
    AND user_id <> NEW.sender_id
  LIMIT 1;

  -- If no recipient found (conversation not yet provisioned / edge case), bail.
  IF v_recipient_id IS NULL THEN
    RETURN NEW;
  END IF;

  -- Build canonical JSONB payload (sorted keys, no whitespace — byte-stable
  -- for HMAC verification). Using jsonb (not json) is critical: pg_net
  -- serializes the body argument back to text via jsonb's canonical form,
  -- which differs from json_build_object's text form (json preserves build
  -- order; jsonb sorts keys). HMAC is computed on the jsonb canonical text,
  -- so when pg_net writes the same jsonb to the wire, the bytes match.
  v_body := jsonb_build_object(
    'event',           'message.new',
    'message_id',      NEW.id,
    'conversation_id', NEW.conversation_id,
    'sender_id',       NEW.sender_id,
    'recipient_id',    v_recipient_id,
    'kind',            NEW.kind,
    'created_at',      to_char(NEW.created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"')
  )::text;

  -- HMAC-SHA256 of the body bytes, hex-encoded.
  v_signature := encode(hmac(v_body, v_secret, 'sha256'), 'hex');

  -- Fire-and-forget POST via pg_net (non-blocking, 2s timeout).
  -- Return value (request ID bigint) is discarded — v1 is fire-and-forget.
  PERFORM net.http_post(
    url     := v_url,
    body    := v_body::jsonb,
    headers := json_build_object(
      'Content-Type',       'application/json',
      'X-Pairly-Signature', v_signature,
      'X-Pairly-Event',     'message.new'
    )::jsonb,
    timeout_milliseconds := 2000
  );

  RETURN NEW;
END;
$$;

-- ---------------------------------------------------------------------------
-- trg_new_message_webhook
-- Fires AFTER INSERT on messages, FOR EACH ROW.
-- One trigger covers all message kinds (text, image, gif).
-- ---------------------------------------------------------------------------
CREATE TRIGGER trg_new_message_webhook
  AFTER INSERT ON public.messages
  FOR EACH ROW
  EXECUTE FUNCTION fn_notify_new_message();
