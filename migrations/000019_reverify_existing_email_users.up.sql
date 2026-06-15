-- One-time re-verification of existing email/password accounts.
--
-- The signup/verification redesign added a login gate: unverified accounts must
-- complete an email OTP before they receive app tokens. Accounts created before
-- this change had is_email_verified set TRUE at signup (there was no gate), so
-- they would skip verification forever. Flip them back to unverified to force a
-- one-time OTP re-verification on their next login.
--
-- Scope: only genuine email/password accounts (password_hash present + an email).
-- OAuth (Google/Apple) and phone-only accounts authenticate via provider flows
-- that bypass the email gate, so flipping them would have no effect and is
-- intentionally excluded. Only currently-verified, non-deleted rows are touched.
UPDATE users
SET is_email_verified = FALSE,
    updated_at = NOW()
WHERE password_hash IS NOT NULL
  AND email IS NOT NULL
  AND is_email_verified = TRUE
  AND deleted_at IS NULL;
