-- supabase/migrations/20260526000001_webhook_vault_placeholders.sql
-- Creates placeholder Vault secrets for the HMAC webhook.
-- REAL values are injected by cmd/supabase-setup (reads from env: SUPABASE_WEBHOOK_SECRET,
-- SUPABASE_WEBHOOK_URL). Never hardcode secret values in migration files.
-- See docs/phase5-supabase-chat-design.md §G.3 for rationale.
--
-- IMPORTANT: Use vault.create_secret() — direct INSERT INTO vault.secrets is
-- denied for the migration role because it triggers pgsodium internals
-- (_crypto_aead_det_noncegen) that only the security-definer helper can run.

DO $$
BEGIN
  -- pairly_webhook_secret: HMAC key used by fn_notify_new_message to sign the
  -- payload and by the Go API to verify the signature.
  IF NOT EXISTS (SELECT 1 FROM vault.secrets WHERE name = 'pairly_webhook_secret') THEN
    PERFORM vault.create_secret(
      'PLACEHOLDER_REPLACE_VIA_SUPABASE_SETUP',
      'pairly_webhook_secret',
      'HMAC-SHA256 key used to sign the Supabase->Go webhook payload. Replaced by cmd/supabase-setup.'
    );
  END IF;

  -- pairly_webhook_url: full URL the trigger POSTs to; stored in Vault so
  -- dev/staging/prod resolve different endpoints without per-env migrations.
  IF NOT EXISTS (SELECT 1 FROM vault.secrets WHERE name = 'pairly_webhook_url') THEN
    PERFORM vault.create_secret(
      'PLACEHOLDER_REPLACE_VIA_SUPABASE_SETUP',
      'pairly_webhook_url',
      'Public URL the message-created webhook POSTs to. Replaced by cmd/supabase-setup.'
    );
  END IF;
END $$;
