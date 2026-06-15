ALTER TABLE email_otps
  ADD COLUMN verify_token_hash TEXT NOT NULL DEFAULT '';
