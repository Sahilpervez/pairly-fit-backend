-- ============================================================================
-- ROLLBACK CAVEAT — READ BEFORE RUNNING (verified 2026-05-24, see design §8.5)
-- ============================================================================
-- The final two statements below restore `email` to NOT NULL + unique. They
-- will FAIL with `ERROR: column "email" of relation "users" contains null
-- values` if any phone-only users (rows with email IS NULL) exist. This
-- migration intentionally does NOT auto-delete or mutate user rows -- silent
-- data loss in a rollback is worse than a hard stop.
--
-- Pre-down operator checklist:
--   1) Audit:
--        SELECT id, phone, created_at FROM users WHERE email IS NULL;
--   2) Pick ONE remediation (the trade-off is yours, not the migration's):
--        a) DELETE FROM users WHERE email IS NULL;
--             Hard delete. Cascades to refresh_tokens/email_otps. Use only
--             when you are certain those accounts can be discarded.
--        b) UPDATE users SET email = 'disabled-'||id||'@invalid' WHERE email IS NULL;
--             Preserves rows but quarantines them behind an unroutable address.
--             Safer if you may need to forensically restore the account later.
--   3) Re-run this down migration.
-- Also: if duplicate non-NULL emails exist (shouldn't, but defensive), the
-- UNIQUE constraint at the bottom will fail too -- dedupe first.
-- ============================================================================

DROP TABLE IF EXISTS email_otps;

DROP INDEX IF EXISTS idx_users_phone_unique;
ALTER TABLE users DROP COLUMN IF EXISTS phone_verified_at;
ALTER TABLE users DROP COLUMN IF EXISTS phone_verified;
ALTER TABLE users DROP COLUMN IF EXISTS phone;

DROP INDEX IF EXISTS idx_users_email_unique;
ALTER TABLE users ALTER COLUMN email SET NOT NULL;
ALTER TABLE users ADD CONSTRAINT users_email_key UNIQUE (email);
