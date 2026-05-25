-- users: relax email to nullable, swap unique constraint for a partial unique index
ALTER TABLE users ALTER COLUMN email DROP NOT NULL;
ALTER TABLE users DROP CONSTRAINT IF EXISTS users_email_key;
CREATE UNIQUE INDEX idx_users_email_unique
    ON users(email)
    WHERE email IS NOT NULL AND deleted_at IS NULL;

-- users: phone columns + partial unique index (E.164, present + not soft-deleted)
ALTER TABLE users ADD COLUMN phone TEXT;
ALTER TABLE users ADD COLUMN phone_verified BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE users ADD COLUMN phone_verified_at TIMESTAMPTZ;
CREATE UNIQUE INDEX idx_users_phone_unique
    ON users(phone)
    WHERE phone IS NOT NULL AND deleted_at IS NULL;

-- email_otps
CREATE TABLE email_otps (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id     UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    code_hash   TEXT NOT NULL,
    expires_at  TIMESTAMPTZ NOT NULL,
    consumed_at TIMESTAMPTZ,
    attempts    INTEGER NOT NULL DEFAULT 0,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_email_otps_user_id ON email_otps(user_id);
CREATE INDEX idx_email_otps_active
    ON email_otps(user_id, created_at DESC)
    WHERE consumed_at IS NULL;
