# Phase 5 — B1 Foundation: Implementation Spec

**Status:** ready for Forge  
**Design source:** `docs/phase5-supabase-chat-design.md` §§A, C, D, G, H, J.2, K-B1  
**Author:** Quill  
**Date:** 2026-05-25

---

## 1. Purpose and Scope

B1 lays the infrastructure for all subsequent B-phases. No chat functionality is wired in B1; this phase purely proves the three-seam architecture is structurally sound.

Deliverable groups:

1. **Supabase CLI bootstrap** — `supabase/` directory skeleton, `config.toml`, migration directory, empty seed and functions stubs.
2. **Baseline schema migration** — all 7 Supabase chat tables plus 4 SQL helper functions.
3. **RLS skeleton migration** — `ENABLE/FORCE ROW LEVEL SECURITY` on all 7 tables plus the minimal skeletal policies. Messages INSERT is an explicit `WITH CHECK (false)` placeholder until B5.
4. **JWT minting + auth wiring** — `internal/auth/supabase_jwt.go`, new `AuthResponse` fields, new `/auth/supabase-token` endpoint. Soft-fail on mint error.
5. **Account-deletion endpoints** — `DELETE /api/v1/users/me` and `DELETE /api/v1/admin/users/:id` for App Store / Play Store compliance. Soft-delete only. Outbox enqueue is a no-op stub in `internal/outbox/stub.go`; the real dispatcher lands in B2.
6. **CI workflow** — `.github/workflows/supabase-migrate.yml`.

B1 does NOT implement: outbox worker, webhook trigger, storage bucket, realtime publication, conversation provisioning, presence, or legacy chat removal. Those are B2–B8.

---

## 2. File-by-File Spec

### Group 1: Supabase CLI Bootstrap

---

#### `supabase/config.toml` (new)

Minimal config pointing at the hosted project. No local stack (constraint §2 in brief).

```toml
# supabase/config.toml
# Generated for hosted project zhuqlquisogwhnlpnrwx.
# Do NOT run `supabase start` — we use hosted Supabase only (see docs/phase5-supabase-chat-brief.md §"Hard constraints" #2).

project_id = "zhuqlquisogwhnlpnrwx"

[api]
enabled = true
port = 54321                # irrelevant for hosted-only, required by CLI schema

[db]
port = 54322                # irrelevant for hosted-only, required by CLI schema
shadow_port = 54320
major_version = 15

[db.migrations]
schema_paths = ["./migrations"]

[studio]
enabled = false

[inbucket]
enabled = false

[storage]
enabled = true

[auth]
enabled = false             # we do not use Supabase Auth; we mint JWTs ourselves

[edge_runtime]
enabled = false             # Edge Functions deferred (see docs/supabase-chat-deferred-features.md)

[realtime]
enabled = true
```

**Acceptance:** `supabase link --project-ref zhuqlquisogwhnlpnrwx` completes without error; `supabase db diff --linked` shows zero diff (no migrations applied yet).

---

#### `supabase/seed.sql` (new)

```sql
-- seed.sql: empty for v1. Seed data is not used in hosted-only workflow.
```

---

#### `supabase/functions/.gitkeep` (new)

Empty file. Bootstraps the directory so future Edge Functions can be added without restructuring. Do not add any function code.

---

#### `.gitignore` additions

Append to the repo root `.gitignore`:

```
# Supabase CLI local state
.branches/
.temp/
supabase/.temp/
```

---

### Group 2: Baseline Schema Migration

---

#### `supabase/migrations/20260525000001_chat_schema_baseline.sql` (new)

This migration creates all 7 chat tables, their indexes, the `updated_at` trigger helper, and the 4 SQL helper functions. Run order within the file: extensions → helpers → tables → indexes.

```sql
-- =============================================================================
-- Phase 5 B1: Chat schema baseline
-- Tables: chat_users, conversations, chat_participants, messages,
--         message_reads, chat_blocks, chat_presence
-- Helper functions: chat_is_participant, chat_blocked_either,
--                   chat_user_active, other_participant_id
-- =============================================================================

-- ---------------------------------------------------------------------------
-- 1. Helper: updated_at auto-bump trigger (reusable)
-- ---------------------------------------------------------------------------
CREATE OR REPLACE FUNCTION fn_set_updated_at()
RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
  NEW.updated_at = NOW();
  RETURN NEW;
END;
$$;

-- ---------------------------------------------------------------------------
-- 2. chat_users — Go user mirror. Worker UPSERTs from supabase_outbox events.
--    No FK to auth.users; we mint our own JWTs and do not use Supabase Auth.
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS chat_users (
  id               UUID        PRIMARY KEY,                        -- matches users.id in App PG; no FK (cross-DB)
  display_name     TEXT        NOT NULL DEFAULT '',
  avatar_url       TEXT,
  verified_gender  TEXT        NOT NULL DEFAULT 'unverified',
  is_banned        BOOLEAN     NOT NULL DEFAULT FALSE,
  deleted_at       TIMESTAMPTZ,
  updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Partial index for active-user join scans (RLS and worker drain hot path)
CREATE INDEX IF NOT EXISTS idx_chat_users_active
  ON chat_users (id)
  WHERE deleted_at IS NULL AND is_banned = FALSE;

CREATE OR REPLACE TRIGGER trg_chat_users_updated_at
  BEFORE UPDATE ON chat_users
  FOR EACH ROW EXECUTE FUNCTION fn_set_updated_at();

-- ---------------------------------------------------------------------------
-- 3. conversations — provisioned by the outbox worker, never by mobile direct.
--    kind='dm' (from a match) or 'coach_dm' (from a booking) in v1.
--    String column: future kinds (group, event_meetup) slot in without migration.
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS conversations (
  id              UUID        PRIMARY KEY,                         -- allocated in Go before outbox enqueue
  kind            TEXT        NOT NULL
                    CHECK (kind IN ('dm', 'coach_dm')),           -- extend CHECK when new kinds land
  source_id       UUID        NOT NULL,                           -- match.id or booking.id; no FK (cross-DB)
  created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  last_message_at TIMESTAMPTZ,
  deleted_at      TIMESTAMPTZ,
  UNIQUE (kind, source_id)                                        -- one chat per match / booking; UPSERT relies on this
);

CREATE INDEX IF NOT EXISTS idx_conversations_last_msg
  ON conversations (last_message_at DESC NULLS LAST);

-- ---------------------------------------------------------------------------
-- 4. chat_participants — N:N junction; v1 always 2 rows per conversation.
--    FK to chat_users: safe because both tables live in this Supabase project.
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS chat_participants (
  conversation_id  UUID        NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
  user_id          UUID        NOT NULL REFERENCES chat_users(id) ON DELETE CASCADE,
  joined_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  role             TEXT        NOT NULL DEFAULT 'member',          -- reserved; 'admin' for future coach_group
  PRIMARY KEY (conversation_id, user_id)
);

CREATE INDEX IF NOT EXISTS idx_chat_participants_user
  ON chat_participants (user_id);                                  -- hot path: RLS participant check

-- ---------------------------------------------------------------------------
-- 5. messages — mobile writes directly via PostgREST; RLS enforces all rules.
--    Go never writes messages (§A.2 data ownership table).
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS messages (
  id               UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
  conversation_id  UUID        NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
  sender_id        UUID        NOT NULL REFERENCES chat_users(id),
  kind             TEXT        NOT NULL DEFAULT 'text'
                     CHECK (kind IN ('text', 'image', 'gif')),
  body             TEXT        NOT NULL DEFAULT '',                -- caption for image/gif; may be ''
  attachment_key   TEXT,                                          -- storage key in chat-attachments bucket; non-null when kind='image'
  created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  edited_at        TIMESTAMPTZ,                                   -- reserved for [DEFERRED §Message editing]
  deleted_at       TIMESTAMPTZ                                    -- reserved for [DEFERRED §Message soft-deletion]
);

-- Covers list queries and cursor-based pagination
CREATE INDEX IF NOT EXISTS idx_messages_conv_created
  ON messages (conversation_id, created_at DESC);

-- ---------------------------------------------------------------------------
-- 6. message_reads — mobile writes to mark messages read; Realtime pushes
--    the change to the sender's UI.
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS message_reads (
  message_id  UUID        NOT NULL REFERENCES messages(id) ON DELETE CASCADE,
  user_id     UUID        NOT NULL REFERENCES chat_users(id),
  read_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  PRIMARY KEY (message_id, user_id)
);

-- ---------------------------------------------------------------------------
-- 7. chat_blocks — mirror of App PG `blocks` table (blocker_id, blocked_id).
--    Worker applies block.upsert / block.delete outbox events (B2).
--    RLS checks both directions for symmetry (see §C.2).
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS chat_blocks (
  blocker_id  UUID        NOT NULL REFERENCES chat_users(id) ON DELETE CASCADE,
  blocked_id  UUID        NOT NULL REFERENCES chat_users(id) ON DELETE CASCADE,
  created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  PRIMARY KEY (blocker_id, blocked_id)
);

CREATE INDEX IF NOT EXISTS idx_chat_blocks_blocked
  ON chat_blocks (blocked_id);

-- ---------------------------------------------------------------------------
-- 8. chat_presence — mobile UPSERTs on Realtime channel join; DELETEs on leave.
--    Webhook handler reads this to decide whether to fire FCM (B3/B7).
--    Rows older than 5 minutes are treated as stale by the webhook predicate.
-- ---------------------------------------------------------------------------
CREATE TABLE IF NOT EXISTS chat_presence (
  user_id          UUID        NOT NULL REFERENCES chat_users(id) ON DELETE CASCADE,
  conversation_id  UUID        NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
  joined_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
  PRIMARY KEY (user_id, conversation_id)
);

-- ---------------------------------------------------------------------------
-- 9. SQL helper functions (SECURITY DEFINER STABLE)
--    These bypass RLS for the helper's own internal SELECTs so the predicate
--    can probe tables the calling role might not otherwise see.
--    Postgres caches STABLE function results within a single statement,
--    so the cost is one PK probe per *distinct* (conv, user) pair per statement.
-- ---------------------------------------------------------------------------

-- Returns true if user_id is a participant in conv_id.
CREATE OR REPLACE FUNCTION chat_is_participant(conv_id UUID, p_user_id UUID)
RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER AS $$
  SELECT EXISTS (
    SELECT 1 FROM chat_participants
    WHERE conversation_id = conv_id
      AND user_id = p_user_id
  );
$$;

-- Returns true if either (a blocked b) or (b blocked a).
CREATE OR REPLACE FUNCTION chat_blocked_either(a UUID, b UUID)
RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER AS $$
  SELECT EXISTS (
    SELECT 1 FROM chat_blocks
    WHERE (blocker_id = a AND blocked_id = b)
       OR (blocker_id = b AND blocked_id = a)
  );
$$;

-- Returns true if the user exists in chat_users, is not banned, and is not deleted.
CREATE OR REPLACE FUNCTION chat_user_active(p_user_id UUID)
RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER AS $$
  SELECT EXISTS (
    SELECT 1 FROM chat_users
    WHERE id = p_user_id
      AND deleted_at IS NULL
      AND is_banned = FALSE
  );
$$;

-- Returns the *other* participant in a 1:1 conversation.
-- Used by the webhook trigger (B3) for recipient resolution.
-- NOTE: assumes exactly 2 participants (v1 DM and coach_DM are always 1:1).
-- When group chats land (B5+), the messages-INSERT RLS predicate is already
-- written in the group-chat-ready NOT EXISTS form (§J.2 #3), so this helper
-- is only needed for non-RLS use (e.g. B3 webhook trigger).
CREATE OR REPLACE FUNCTION other_participant_id(conv_id UUID, me UUID)
RETURNS UUID
LANGUAGE sql STABLE SECURITY DEFINER AS $$
  SELECT user_id FROM chat_participants
  WHERE conversation_id = conv_id
    AND user_id <> me
  LIMIT 1;
$$;

-- ---------------------------------------------------------------------------
-- 10. Trigger: bump conversations.last_message_at on every message INSERT
-- ---------------------------------------------------------------------------
CREATE OR REPLACE FUNCTION fn_messages_bump_last_message_at()
RETURNS TRIGGER LANGUAGE plpgsql AS $$
BEGIN
  UPDATE conversations
  SET last_message_at = NEW.created_at
  WHERE id = NEW.conversation_id;
  RETURN NULL;
END;
$$;

CREATE OR REPLACE TRIGGER trg_messages_bump_last_message_at
  AFTER INSERT ON messages
  FOR EACH ROW EXECUTE FUNCTION fn_messages_bump_last_message_at();
```

**Acceptance:** `supabase db push --linked` applies cleanly. `supabase db diff --linked` shows zero diff afterward. Each table is visible in the Supabase dashboard under Table Editor.

**Down migration** (`20260525000001_chat_schema_baseline_down.sql`):

```sql
-- Drop in reverse dependency order
DROP TRIGGER IF EXISTS trg_messages_bump_last_message_at ON messages;
DROP FUNCTION IF EXISTS fn_messages_bump_last_message_at();
DROP FUNCTION IF EXISTS other_participant_id(UUID, UUID);
DROP FUNCTION IF EXISTS chat_user_active(UUID);
DROP FUNCTION IF EXISTS chat_blocked_either(UUID, UUID);
DROP FUNCTION IF EXISTS chat_is_participant(UUID, UUID);
DROP TABLE IF EXISTS chat_presence;
DROP TABLE IF EXISTS chat_blocks;
DROP TABLE IF EXISTS message_reads;
DROP TABLE IF EXISTS messages;
DROP TABLE IF EXISTS chat_participants;
DROP TABLE IF EXISTS conversations;
DROP TABLE IF EXISTS chat_users;
DROP TRIGGER IF EXISTS trg_chat_users_updated_at ON chat_users;
DROP FUNCTION IF EXISTS fn_set_updated_at();
```

---

### Group 3: RLS Skeleton Migration

---

#### `supabase/migrations/20260525000002_chat_rls.sql` (new)

```sql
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
```

**Acceptance:** After push, connecting with the anon key and attempting to INSERT into `messages` returns a `42501 insufficient privilege` error. Connecting with service_role key can INSERT freely (service_role bypasses RLS).

**Down migration** (`20260525000002_chat_rls_down.sql`):

```sql
-- Drop all policies and disable RLS (reverse of up migration)
DO $$
DECLARE
  r RECORD;
BEGIN
  FOR r IN
    SELECT schemaname, tablename, policyname
    FROM pg_policies
    WHERE tablename IN (
      'chat_users','conversations','chat_participants',
      'messages','message_reads','chat_blocks','chat_presence'
    )
  LOOP
    EXECUTE format('DROP POLICY IF EXISTS %I ON %I.%I',
      r.policyname, r.schemaname, r.tablename);
  END LOOP;
END;
$$;

ALTER TABLE chat_presence  DISABLE ROW LEVEL SECURITY;
ALTER TABLE chat_blocks    DISABLE ROW LEVEL SECURITY;
ALTER TABLE message_reads  DISABLE ROW LEVEL SECURITY;
ALTER TABLE messages       DISABLE ROW LEVEL SECURITY;
ALTER TABLE chat_participants DISABLE ROW LEVEL SECURITY;
ALTER TABLE conversations  DISABLE ROW LEVEL SECURITY;
ALTER TABLE chat_users     DISABLE ROW LEVEL SECURITY;
```

---

### Group 4: JWT Minting + Auth Wiring

---

#### `internal/auth/supabase_jwt.go` (new)

```go
package auth

import (
    "fmt"
    "time"

    "github.com/golang-jwt/jwt/v5"
    "github.com/google/uuid"
    "github.com/pairly/fit-backend/internal/config"
)

// supabaseClaims are the JWT claims sent to Supabase PostgREST / Realtime / Storage.
// The "role" claim routes the request to the row-level-secured "authenticated" role
// inside Supabase. "iss" identifies our minter for audit logs.
type supabaseClaims struct {
    jwt.RegisteredClaims
    Role string `json:"role"`
}

// SupabaseJWTService mints HS256 tokens for Supabase.
// Separated from JWTService so the two secrets and TTLs never get confused.
type SupabaseJWTService struct {
    secret []byte
    ttl    time.Duration // 1h per §J.2 #5
    issuer string        // "pairly-fit-api"
}

// NewSupabaseJWTService creates a SupabaseJWTService from configuration.
// Returns an error if SUPABASE_JWT_SECRET is empty — callers should log a
// warning and treat mint failures as soft-errors (§J.2 #4).
func NewSupabaseJWTService(cfg *config.Config) (*SupabaseJWTService, error) {
    if cfg.Supabase.JWTSecret == "" {
        return nil, fmt.Errorf("SUPABASE_JWT_SECRET is not configured")
    }
    ttl := cfg.Supabase.JWTTokenTTL
    if ttl == 0 {
        ttl = time.Hour // default per §J.2 #5
    }
    return &SupabaseJWTService{
        secret: []byte(cfg.Supabase.JWTSecret),
        ttl:    ttl,
        issuer: "pairly-fit-api",
    }, nil
}

// MintToken returns a signed Supabase JWT and the seconds-until-expiry.
// Claims: sub=userID, aud="authenticated", role="authenticated", iss, iat, exp.
func (s *SupabaseJWTService) MintToken(userID uuid.UUID) (token string, expiresIn int64, err error) {
    now := time.Now()
    exp := now.Add(s.ttl)

    claims := supabaseClaims{
        RegisteredClaims: jwt.RegisteredClaims{
            Subject:   userID.String(),
            Audience:  jwt.ClaimStrings{"authenticated"},
            Issuer:    s.issuer,
            IssuedAt:  jwt.NewNumericDate(now),
            ExpiresAt: jwt.NewNumericDate(exp),
        },
        Role: "authenticated",
    }

    t := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
    signed, err := t.SignedString(s.secret)
    if err != nil {
        return "", 0, fmt.Errorf("signing supabase token: %w", err)
    }

    return signed, int64(s.ttl.Seconds()), nil
}
```

Key design notes:
- No `Verify` method — Go never consumes Supabase JWTs. Supabase verifies them internally.
- The `aud` field must be `"authenticated"` (string, not array) per Supabase's PostgREST convention. Using `jwt.ClaimStrings{"authenticated"}` marshals correctly.
- TTL is 1h per §J.2 #5. The staleness window is acceptable because RLS checks `chat_user_active(auth.uid())` which reads the mirror — not the JWT.

---

#### `internal/config/config.go` (modified)

Add `JWTTokenTTL` to the `Supabase` sub-struct and load `SUPABASE_JWT_TOKEN_TTL` env var.

**Struct change** — inside the `Supabase` block:

```go
Supabase struct {
    URL           string
    ServiceRoleKey string
    AnonKey        string
    JWTSecret      string
    JWTTokenTTL    time.Duration // default 1h; env SUPABASE_JWT_TOKEN_TTL
}
```

**Load change** — after the existing `cfg.Supabase.JWTSecret = ...` line:

```go
supabaseJWTTTL, err := time.ParseDuration(getEnv("SUPABASE_JWT_TOKEN_TTL", "1h"))
if err != nil {
    return nil, fmt.Errorf("invalid SUPABASE_JWT_TOKEN_TTL: %w", err)
}
cfg.Supabase.JWTTokenTTL = supabaseJWTTTL
```

---

#### `.env.example` (modified)

Append after the existing `SUPABASE_JWT_SECRET` line:

```
# Supabase JWT issued to mobile clients alongside the app JWT on login.
# Default 1h; shorter = fewer stale-ban windows, more refresh traffic.
SUPABASE_JWT_TOKEN_TTL=1h
```

---

#### `internal/auth/dto.go` (modified)

Add two fields to `AuthResponse`:

```go
type AuthResponse struct {
    AccessToken            string        `json:"access_token"`
    RefreshToken           string        `json:"refresh_token"`
    ExpiresIn              int64         `json:"expires_in"`
    SupabaseToken          string        `json:"supabase_token"`           // empty on soft-fail
    SupabaseTokenExpiresIn int64         `json:"supabase_token_expires_in"` // 0 on soft-fail
    User                   *UserResponse `json:"user"`
}
```

No other changes to this file.

---

#### `internal/auth/service.go` (modified)

Three changes:

**1. Extend `Service` struct and `NewService` constructor to accept `*SupabaseJWTService`:**

```go
type Service struct {
    repo        AuthRepository
    jwt         *JWTService
    supabaseJWT *SupabaseJWTService // nil-safe; see soft-fail rule below
    cfg         *config.Config
    faceVerif   Verifier
    emailer     email.Emailer
    fbVerif     FirebaseVerifier
}

func NewService(
    repo      AuthRepository,
    jwt       *JWTService,
    supabase  *SupabaseJWTService, // pass nil if SUPABASE_JWT_SECRET not configured
    cfg       *config.Config,
    faceVerif Verifier,
    emailer   email.Emailer,
    fbVerif   FirebaseVerifier,
) *Service {
    return &Service{
        repo:        repo,
        jwt:         jwt,
        supabaseJWT: supabase,
        cfg:         cfg,
        faceVerif:   faceVerif,
        emailer:     emailer,
        fbVerif:     fbVerif,
    }
}
```

**2. Modify `issueTokens` to mint and attach the Supabase token (soft-fail per §J.2 #4):**

```go
func (s *Service) issueTokens(ctx context.Context, user *User) (*AuthResponse, error) {
    // ... existing refresh token + app JWT logic unchanged ...

    resp := &AuthResponse{
        AccessToken:  accessToken,
        RefreshToken: raw,
        ExpiresIn:    int64(s.cfg.JWT.AccessTTL.Seconds()),
        User:         user.ToResponse(),
    }

    // Mint Supabase JWT — soft-fail per §J.2 #4.
    // A failure (e.g. SUPABASE_JWT_SECRET not set in CI) must not break login.
    // Mobile recovers by calling POST /auth/supabase-token on next chat open.
    if s.supabaseJWT != nil {
        sbToken, sbExp, err := s.supabaseJWT.MintToken(user.ID)
        if err != nil {
            slog.WarnContext(ctx, "supabase jwt mint failed (soft-fail)",
                "user_id", user.ID, "error", err)
        } else {
            resp.SupabaseToken = sbToken
            resp.SupabaseTokenExpiresIn = sbExp
        }
    }

    return resp, nil
}
```

**3. Add `MintSupabaseToken` service method (used by the `/auth/supabase-token` endpoint):**

```go
// MintSupabaseToken mints a fresh Supabase JWT for the given user.
// Soft-fail: returns empty string + 0 + nil if supabaseJWT is not configured.
// Hard error only on internal signing failures when supabaseJWT IS configured.
func (s *Service) MintSupabaseToken(ctx context.Context, userID uuid.UUID) (token string, expiresIn int64, err error) {
    if s.supabaseJWT == nil {
        slog.WarnContext(ctx, "supabase jwt not configured; returning empty token", "user_id", userID)
        return "", 0, nil
    }
    t, exp, err := s.supabaseJWT.MintToken(userID)
    if err != nil {
        return "", 0, fmt.Errorf("minting supabase token: %w", err)
    }
    return t, exp, nil
}
```

Also update `VerifyFaceScan` which builds its own `AuthResponse` directly (does not call `issueTokens`). After building the response, add the same soft-fail mint block:

```go
// After building resp in VerifyFaceScan:
if s.supabaseJWT != nil {
    sbToken, sbExp, err := s.supabaseJWT.MintToken(user.ID)
    if err != nil {
        slog.WarnContext(ctx, "supabase jwt mint failed in face-scan (soft-fail)",
            "user_id", user.ID, "error", err)
    } else {
        resp.SupabaseToken = sbToken
        resp.SupabaseTokenExpiresIn = sbExp
    }
}
```

---

#### `internal/auth/handler.go` (modified)

Add `supabaseToken` handler and register it in `RegisterAuthed`.

**New handler method:**

```go
// supabaseToken mints a fresh Supabase JWT for the authenticated user.
//
// @Summary      Mint Supabase JWT
// @Description  Returns a fresh Supabase HS256 JWT for direct Supabase PostgREST / Realtime / Storage access.
//               Soft-fail: if SUPABASE_JWT_SECRET is not configured, returns 200 with empty token fields.
//               Call this when the mobile client's supabase_token has expired or was not received on login.
// @Tags         auth
// @Produce      json
// @Security     BearerAuth
// @Success      200  {object}  SupabaseTokenResponse
// @Failure      401  {object}  httpx.AppError
// @Failure      500  {object}  httpx.AppError
// @Router       /api/v1/auth/supabase-token [post]
func (h *Handler) supabaseToken(c *gin.Context) {
    userIDStr, _ := c.Get("userID")
    userID, err := uuid.Parse(userIDStr.(string))
    if err != nil {
        httpx.Unauthorized(c, "invalid user id in token")
        return
    }

    token, expiresIn, err := h.svc.MintSupabaseToken(c.Request.Context(), userID)
    if err != nil {
        httpx.WriteError(c, err) // 500 — only fires when supabaseJWT IS configured but signing fails
        return
    }

    httpx.OK(c, SupabaseTokenResponse{
        SupabaseToken:          token,
        SupabaseTokenExpiresIn: expiresIn,
    })
}
```

**Add to `RegisterAuthed`:**

```go
func (h *Handler) RegisterAuthed(rg *gin.RouterGroup) {
    auth := rg.Group("/auth")
    {
        auth.POST("/logout", h.logout)
        auth.POST("/face-scan/verify", h.verifyFaceScan)
        auth.GET("/me", h.me)
        auth.POST("/supabase-token", h.supabaseToken) // new
    }
}
```

---

#### `internal/auth/dto.go` (modified — additional type)

Add `SupabaseTokenResponse` alongside `AuthResponse`:

```go
// SupabaseTokenResponse is returned by POST /auth/supabase-token.
type SupabaseTokenResponse struct {
    SupabaseToken          string `json:"supabase_token"`
    SupabaseTokenExpiresIn int64  `json:"supabase_token_expires_in"`
}
```

---

#### `cmd/api/main.go` (modified)

Two changes only (keep minimal):

**1. Construct `SupabaseJWTService` after config load:**

```go
// After `jwt := auth.NewJWTService(cfg)`:
supabaseJWT, err := auth.NewSupabaseJWTService(cfg)
if err != nil {
    // Soft-fail: log warning but do not exit. Chat JWT minting will be unavailable
    // until SUPABASE_JWT_SECRET is set, but non-chat flows continue normally.
    slogger.Warn("supabase jwt service unavailable", "error", err)
    supabaseJWT = nil
}
```

**2. Pass `supabaseJWT` into `auth.NewService`:**

```go
authSvc := auth.NewService(authRepo, jwt, supabaseJWT, cfg, faceVerif, emailer, fbVerif)
```

No other changes to `main.go` in B1.

---

### Group 5: Account-Deletion Endpoints

---

#### `internal/outbox/stub.go` (new)

The `supabase_outbox` table does not exist yet (it is B2's job). This stub provides the interface that B1's account-deletion path calls. B2 replaces this file with the real implementation. Forge must NOT add the real outbox table migration here.

```go
// Package outbox exposes the OutboxEnqueuer interface consumed by domain services.
// In B1, the only implementation is a no-op stub. B2 introduces the real
// supabase_outbox table and replaces this stub with a PGRepository-backed impl.
package outbox

import (
    "context"
    "log/slog"

    "github.com/google/uuid"
)

// OutboxEnqueuer is the consumer-local interface for domain services.
// Declare it in each consumer package (auth, user, admin) and satisfy it
// structurally with *StubEnqueuer (B1) or *Service (B2+).
// See docs/phase5-supabase-chat-design.md §B.6.1 for the canonical pattern.
type OutboxEnqueuer interface {
    Enqueue(ctx context.Context, eventType string, aggregateID uuid.UUID, payload any) error
}

// StubEnqueuer is a no-op implementation of OutboxEnqueuer.
// It logs the enqueue attempt (useful for verifying call sites without the
// real outbox table). B2 replaces this with a *Service that writes to
// supabase_outbox inside the caller's transaction.
type StubEnqueuer struct{}

// NewStubEnqueuer returns a StubEnqueuer. Pass this into user.Service and
// admin.Service constructors in cmd/api/main.go for B1.
func NewStubEnqueuer() *StubEnqueuer {
    return &StubEnqueuer{}
}

func (s *StubEnqueuer) Enqueue(ctx context.Context, eventType string, aggregateID uuid.UUID, payload any) error {
    // B1: no-op stub. Real enqueue lands in B2 when supabase_outbox table exists.
    // Do NOT remove this log line — it confirms the call site is wired.
    slog.InfoContext(ctx, "outbox.Enqueue (stub — B2 will make this real)",
        "event_type", eventType,
        "aggregate_id", aggregateID,
    )
    return nil
}
```

---

#### `internal/user/service.go` (modified)

**Add `OutboxEnqueuer` interface (consumer-local per design §B.6.1):**

```go
// OutboxEnqueuer is the consumer-local interface for user.Service.
// Satisfied structurally by *outbox.StubEnqueuer (B1) and *outbox.Service (B2+).
type OutboxEnqueuer interface {
    Enqueue(ctx context.Context, eventType string, aggregateID uuid.UUID, payload any) error
}
```

**Extend `Service` struct:**

```go
type Service struct {
    repo    UserRepository
    storage storage.BlobStore
    cfg     *config.Config
    outbox  OutboxEnqueuer
}
```

**Extend `NewService`:**

```go
func NewService(repo UserRepository, storage storage.BlobStore, cfg *config.Config, outbox OutboxEnqueuer) *Service {
    return &Service{
        repo:    repo,
        storage: storage,
        cfg:     cfg,
        outbox:  outbox,
    }
}
```

**Add `DeleteAccount` method:**

```go
// DeleteAccount soft-deletes the user account for App Store / Play Store compliance.
// In a single GORM transaction:
//   1. Sets users.deleted_at = NOW()
//   2. Nulls email and phone (frees partial-unique indexes so the address can be re-used on re-signup)
//   3. Revokes all active refresh tokens for the user
//   4. Enqueues a user.delete outbox event (no-op in B1; real in B2)
//
// Idempotent: calling this on an already-deleted user returns nil.
//
// The outbox event mirrors the soft-delete into Supabase chat_users (B2).
// Hard-delete cascade across Supabase is deferred — see docs/supabase-chat-deferred-features.md
// "Account deletion cascade across Supabase".
func (s *Service) DeleteAccount(ctx context.Context, userID uuid.UUID) error {
    return s.repo.DeleteAccount(ctx, userID, s.outbox)
}
```

**Note:** The actual transaction logic lives in `UserRepository.DeleteAccount` so the repo owns the DB transaction. The repo calls `outbox.Enqueue` inside the transaction. This satisfies the "enqueue inside the caller's existing txn" contract from §H handoff rule #6.

---

#### `internal/user/repository.go` (modified)

**Extend interface:**

```go
type UserRepository interface {
    // ... existing methods ...
    DeleteAccount(ctx context.Context, userID uuid.UUID, outbox OutboxEnqueuer) error
}
```

**Implement `DeleteAccount` on `PGRepository`:**

```go
// DeleteAccount soft-deletes the user: sets deleted_at, nulls email/phone,
// revokes all refresh tokens, and enqueues the outbox event — all in one transaction.
func (r *PGRepository) DeleteAccount(ctx context.Context, userID uuid.UUID, enqueuer OutboxEnqueuer) error {
    return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
        // 1. Soft-delete and null out unique-constraint columns.
        // The partial unique indexes on email and phone exclude deleted_at IS NOT NULL
        // (see migration 000012), so nulling them is not strictly required for correctness
        // but is defensive: it frees those values for re-signup after deletion.
        result := tx.Exec(`
            UPDATE users
            SET deleted_at = NOW(),
                email      = NULL,
                phone      = NULL
            WHERE id = ? AND deleted_at IS NULL
        `, userID)
        if result.Error != nil {
            return fmt.Errorf("soft-deleting user: %w", result.Error)
        }
        // Already deleted — idempotent, not an error.

        // 2. Revoke all active refresh tokens.
        if err := tx.
            Model(&RefreshToken{}).
            Where("user_id = ? AND revoked_at IS NULL", userID).
            Updates(map[string]any{"revoked_at": gorm.Expr("NOW()")}).Error; err != nil {
            return fmt.Errorf("revoking refresh tokens: %w", err)
        }

        // 3. Enqueue outbox event (no-op in B1; real write in B2).
        // This call is inside the transaction — if the transaction rolls back,
        // the log message fires but no persistent side-effect occurs (B1 stub).
        // In B2, the real Enqueue will INSERT into supabase_outbox within this txn.
        if err := enqueuer.Enqueue(ctx, "user.delete", userID, map[string]any{
            "user_id": userID,
        }); err != nil {
            return fmt.Errorf("enqueueing user.delete: %w", err)
        }

        return nil
    })
}
```

**Important:** `RefreshToken` is defined in `internal/auth/dto.go`. The user repository cannot import from `internal/auth` (circular). Instead, reference the `refresh_tokens` table by raw SQL:

```go
// Replace step 2 with raw SQL to avoid circular import:
if err := tx.Exec(`
    UPDATE refresh_tokens
    SET revoked_at = NOW()
    WHERE user_id = ? AND revoked_at IS NULL
`, userID).Error; err != nil {
    return fmt.Errorf("revoking refresh tokens: %w", err)
}
```

---

#### `internal/user/handler.go` (modified)

**Add `deleteMe` handler:**

```go
// deleteMe handles DELETE /api/v1/users/me.
//
// @Summary      Delete own account
// @Description  Soft-deletes the authenticated user's account (App Store / Play Store compliance).
//               Sets deleted_at, nulls email and phone, revokes all refresh tokens.
//               Idempotent: re-calling on an already-deleted account returns 204.
//               Hard-delete cascade across Supabase is deferred — see deferred features doc.
// @Tags         users
// @Security     BearerAuth
// @Success      204
// @Failure      401  {object}  httpx.AppError
// @Router       /api/v1/users/me [delete]
func (h *Handler) deleteMe(c *gin.Context) {
    userIDStr, _ := c.Get("userID")
    userID, err := uuid.Parse(userIDStr.(string))
    if err != nil {
        httpx.Unauthorized(c, "invalid user id in token")
        return
    }

    if err := h.svc.DeleteAccount(c.Request.Context(), userID); err != nil {
        httpx.WriteError(c, err)
        return
    }
    httpx.NoContent(c)
}
```

**Register in `Register`:**

Add to the `profile` group or at the top of `Register` — mount it on the users base group, not under `/profile`:

```go
func (h *Handler) Register(rg *gin.RouterGroup) {
    // Self-deletion — top-level /users/me
    users := rg.Group("/users")
    {
        users.DELETE("/me", h.deleteMe)
    }

    // Onboarding (existing)
    onboarding := rg.Group("/onboarding")
    // ... etc unchanged
```

---

#### `internal/admin/service.go` (modified)

**Add `OutboxEnqueuer` interface (consumer-local):**

```go
// OutboxEnqueuer is the consumer-local interface for admin.Service.
// Satisfied structurally by *outbox.StubEnqueuer (B1) and *outbox.Service (B2+).
type OutboxEnqueuer interface {
    Enqueue(ctx context.Context, eventType string, aggregateID uuid.UUID, payload any) error
}
```

**Extend `AdminRepository` interface:**

```go
type AdminRepository interface {
    // ... existing methods ...
    DeleteUser(ctx context.Context, adminID, targetID uuid.UUID, reason string, outbox OutboxEnqueuer) error
}
```

**Extend `Service` struct and constructor:**

```go
type Service struct {
    repo   AdminRepository
    outbox OutboxEnqueuer
}

func NewService(repo AdminRepository, outbox OutboxEnqueuer) *Service {
    return &Service{repo: repo, outbox: outbox}
}
```

**Add `DeleteUser` method:**

```go
// DeleteUser soft-deletes a user on behalf of an admin.
// Writes an audit log entry and enqueues user.delete (no-op B1; real B2).
// Same soft-delete semantics as user.Service.DeleteAccount.
func (s *Service) DeleteUser(ctx context.Context, adminID, targetID uuid.UUID, reason string) error {
    return s.repo.DeleteUser(ctx, adminID, targetID, reason, s.outbox)
}
```

---

#### `internal/admin/repository.go` (modified)

**Implement `DeleteUser` on `PGRepository`:**

```go
// DeleteUser soft-deletes the target user, writes an audit log, and enqueues
// the outbox event — all in one transaction.
func (r *PGRepository) DeleteUser(
    ctx context.Context,
    adminID, targetID uuid.UUID,
    reason string,
    enqueuer OutboxEnqueuer,
) error {
    return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
        // 1. Soft-delete + null unique constraint columns
        if err := tx.Exec(`
            UPDATE users
            SET deleted_at = NOW(),
                email      = NULL,
                phone      = NULL
            WHERE id = ? AND deleted_at IS NULL
        `, targetID).Error; err != nil {
            return fmt.Errorf("soft-deleting user (admin): %w", err)
        }

        // 2. Revoke active refresh tokens
        if err := tx.Exec(`
            UPDATE refresh_tokens
            SET revoked_at = NOW()
            WHERE user_id = ? AND revoked_at IS NULL
        `, targetID).Error; err != nil {
            return fmt.Errorf("revoking refresh tokens (admin delete): %w", err)
        }

        // 3. Audit log — uses the existing audit_logs table from migration 000011.
        if err := tx.Exec(`
            INSERT INTO audit_logs (actor_id, action, target_type, target_id, meta)
            VALUES (?, 'admin.delete_user', 'user', ?, jsonb_build_object('reason', ?))
        `, adminID, targetID, reason).Error; err != nil {
            return fmt.Errorf("writing audit log: %w", err)
        }

        // 4. Outbox event (stub in B1)
        if err := enqueuer.Enqueue(ctx, "user.delete", targetID, map[string]any{
            "user_id": targetID,
        }); err != nil {
            return fmt.Errorf("enqueueing user.delete (admin): %w", err)
        }

        return nil
    })
}
```

---

#### `internal/admin/handler.go` (modified)

**Add `deleteUser` handler:**

```go
// deleteUser handles DELETE /api/v1/admin/users/:id.
//
// @Summary      Delete a user (admin)
// @Description  Soft-deletes a user account, revokes tokens, writes audit log, enqueues outbox event.
//               Idempotent. reason is optional.
// @Tags         admin
// @Security     BearerAuth
// @Param        id      path   string  true   "Target user ID (UUID)"
// @Param        reason  query  string  false  "Deletion reason for audit log"
// @Success      204
// @Failure      400  {object}  httpx.AppError
// @Failure      401  {object}  httpx.AppError
// @Failure      403  {object}  httpx.AppError
// @Router       /admin/users/{id} [delete]
func (h *Handler) deleteUser(c *gin.Context) {
    targetID, err := uuid.Parse(c.Param("id"))
    if err != nil {
        httpx.BadRequest(c, "invalid user id", nil)
        return
    }

    // The admin actor ID comes from the JWT (same pattern as ban/unban).
    adminIDStr, _ := c.Get("userID")
    adminID, err := uuid.Parse(adminIDStr.(string))
    if err != nil {
        httpx.Unauthorized(c, "invalid admin id in token")
        return
    }

    reason := c.Query("reason")

    if err := h.svc.DeleteUser(c.Request.Context(), adminID, targetID, reason); err != nil {
        writeAdminError(c, err)
        return
    }

    httpx.NoContent(c)
}
```

**Register in `Register`:**

```go
func (h *Handler) Register(admin *gin.RouterGroup) {
    users := admin.Group("/users")
    {
        users.GET("", h.listUsers)
        users.POST("/:id/ban", h.banUser)
        users.POST("/:id/unban", h.unbanUser)
        users.DELETE("/:id", h.deleteUser) // new
    }
    // reports unchanged
```

---

#### `cmd/api/main.go` (modified — account-deletion wiring)

```go
// Import outbox package
import "github.com/pairly/fit-backend/internal/outbox"

// After supabaseJWT construction:
outboxStub := outbox.NewStubEnqueuer()

// Modify service constructors:
userSvc  := user.NewService(userRepo, blob, cfg, outboxStub)
adminSvc := admin.NewService(adminRepo, outboxStub)
```

---

### Group 6: CI Workflow

---

#### `.github/workflows/supabase-migrate.yml` (new)

```yaml
# Supabase migration CI
# PR: runs `supabase db diff --linked` and fails if unexpected changes are detected.
# Merge to main: runs `supabase db push --linked` to apply migrations.
#
# Required GitHub secrets:
#   SUPABASE_ACCESS_TOKEN  — personal access token for a service-owner account
#   SUPABASE_PROJECT_REF   — zhuqlquisogwhnlpnrwx
#
# Pinned Supabase CLI version: update when a new release is needed.
# Current pin: v2 (latest stable at time of B1). Update by bumping `version:` below.

name: supabase-migrate

on:
  push:
    branches: [main]
    paths:
      - 'supabase/migrations/**'
  pull_request:
    paths:
      - 'supabase/migrations/**'

jobs:
  migrate:
    name: Supabase migrations
    runs-on: ubuntu-latest
    timeout-minutes: 10

    steps:
      - name: Checkout
        uses: actions/checkout@v4

      - name: Setup Supabase CLI
        uses: supabase/setup-cli@v1
        with:
          version: latest   # pin to a specific semver (e.g. 2.x) once a stable version is confirmed

      - name: Link to hosted project
        run: supabase link --project-ref ${{ secrets.SUPABASE_PROJECT_REF }}
        env:
          SUPABASE_ACCESS_TOKEN: ${{ secrets.SUPABASE_ACCESS_TOKEN }}

      # Safety gate: fail if any migration SQL contains DROP TABLE without
      # an explicit approval comment in the file. This prevents accidental
      # destructive migrations from merging silently. (B8 will contain DROP TABLE
      # and must include the comment.)
      - name: Check for unsafe DROP TABLE
        run: |
          UNSAFE=$(grep -rn 'DROP TABLE' supabase/migrations/ | grep -v '-- approved-destructive' || true)
          if [ -n "$UNSAFE" ]; then
            echo "ERROR: Found DROP TABLE statement(s) without '-- approved-destructive' comment:"
            echo "$UNSAFE"
            echo "Add '-- approved-destructive' on the same line to approve."
            exit 1
          fi

      - name: Dry-run diff (PRs only)
        if: github.event_name == 'pull_request'
        run: supabase db diff --linked
        env:
          SUPABASE_ACCESS_TOKEN: ${{ secrets.SUPABASE_ACCESS_TOKEN }}

      - name: Apply migrations (merge to main only)
        if: github.event_name == 'push' && github.ref == 'refs/heads/main'
        run: supabase db push --linked
        env:
          SUPABASE_ACCESS_TOKEN: ${{ secrets.SUPABASE_ACCESS_TOKEN }}
```

**Acceptance:** A PR touching `supabase/migrations/` triggers the workflow; it reports the diff without applying. Merging to main applies the migration. A migration file containing `DROP TABLE` without `-- approved-destructive` fails the workflow.

---

## 3. Migration SQL Summary

Two migration files live in `supabase/migrations/`:

| File | Purpose |
|---|---|
| `20260525000001_chat_schema_baseline.sql` | All 7 tables + 4 helper functions + last_message_at trigger |
| `20260525000002_chat_rls.sql` | ENABLE/FORCE RLS + skeletal policies on all 7 tables |

Both have corresponding `_down.sql` files for rollback.

No App PG migrations in B1. The App PG migration sequence is currently at `000012`. The next App PG migration (B2) will be `000013_create_supabase_outbox`.

---

## 4. New Environment Variables

| Variable | Default | Required | Used by | Notes |
|---|---|---|---|---|
| `SUPABASE_JWT_TOKEN_TTL` | `1h` | No | `internal/config/config.go` | TTL for Supabase JWTs minted by Go; 1h per §J.2 #5 |

Variables already in config that B1 now actively uses (were loaded but unused before):

| Variable | Already in config.go | Notes |
|---|---|---|
| `SUPABASE_JWT_SECRET` | Yes (line 127) | Now used by `SupabaseJWTService.MintToken` |

B3 will add: `SUPABASE_WEBHOOK_SECRET`, `SUPABASE_WEBHOOK_URL`, `SUPABASE_DB_URL`.

---

## 5. Acceptance Criteria

- [ ] `supabase/config.toml` exists; `supabase link --project-ref zhuqlquisogwhnlpnrwx` completes without error.
- [ ] `supabase db push --linked` applies both migrations cleanly (no errors, no diff remaining).
- [ ] All 7 chat tables are visible in the Supabase dashboard.
- [ ] All 4 SQL helper functions are present: `chat_is_participant`, `chat_blocked_either`, `chat_user_active`, `other_participant_id`.
- [ ] `go build ./...` passes after all Go changes.
- [ ] `go vet ./...` passes.
- [ ] `POST /api/v1/auth/login` (with valid credentials) returns a response containing `supabase_token` (non-empty string) and `supabase_token_expires_in` (3600).
- [ ] The returned `supabase_token` decodes at jwt.io using `SUPABASE_JWT_SECRET` and shows `aud: ["authenticated"]`, `role: "authenticated"`, `sub: <user-uuid>`.
- [ ] `POST /api/v1/auth/supabase-token` (with valid app JWT) returns `{supabase_token, supabase_token_expires_in}`.
- [ ] If `SUPABASE_JWT_SECRET` is removed from env, login still returns 200/201 with empty `supabase_token` fields (soft-fail).
- [ ] `DELETE /api/v1/users/me` (authenticated) returns 204 and sets `users.deleted_at` in App PG.
- [ ] A second `DELETE /api/v1/users/me` on the already-deleted user returns 204 (idempotent).
- [ ] After `DELETE /users/me`, `users.email` and `users.phone` are NULL in App PG.
- [ ] After `DELETE /users/me`, all `refresh_tokens` rows for that user have `revoked_at` set.
- [ ] `DELETE /api/v1/admin/users/:id` (admin-role JWT, valid UUID) returns 204 and soft-deletes.
- [ ] `DELETE /api/v1/admin/users/:id` writes a row to `audit_logs` with `action='admin.delete_user'`.
- [ ] `internal/outbox/stub.go` exists; `StubEnqueuer.Enqueue` logs `outbox.Enqueue (stub...)` when account-deletion is triggered (visible in `docker compose up` logs).
- [ ] Attempting to INSERT into `messages` via PostgREST with an anon JWT returns `42501 insufficient privilege` (RLS skeleton active).
- [ ] Inserting into `messages` via service_role key succeeds (service_role bypasses RLS).
- [ ] `.github/workflows/supabase-migrate.yml` exists; a test PR with a migration file containing `DROP TABLE` without `-- approved-destructive` fails the workflow check.
- [ ] `supabase/functions/.gitkeep` exists.
- [ ] Swagger annotations on `POST /auth/supabase-token`, `DELETE /users/me`, `DELETE /admin/users/{id}` are present; `make swagger` regenerates without errors.

---

## 6. Test Strategy

### Unit tests

**`internal/auth/supabase_jwt_test.go` (new)**

Table-driven tests for `SupabaseJWTService.MintToken`:

| Case | Input | Expected |
|---|---|---|
| Happy path | valid userID, 1h TTL | token parses; claims match (sub, aud, role, iss, exp window) |
| Zero TTL in config | config.Supabase.JWTTokenTTL = 0 | defaults to 1h |
| Empty secret | NewSupabaseJWTService with empty secret | constructor returns error |
| Token format | any valid call | token is 3-part dot-separated HS256 JWT |

Use `github.com/golang-jwt/jwt/v5` directly to decode and assert claims. Do not call Supabase.

**`internal/auth/service_test.go` (existing — extend)**

Add tests for `MintSupabaseToken`:

| Case | Input | Expected |
|---|---|---|
| supabaseJWT is nil | Service constructed with nil SupabaseJWTService | returns `"", 0, nil` (soft-fail) |
| supabaseJWT configured | valid SupabaseJWTService | returns non-empty token, expiresIn=3600, nil error |

Extend existing `issueTokens` tests to assert `SupabaseToken` is populated when supabaseJWT is non-nil.

**`internal/user/service_test.go` (existing — extend)**

Add test for `DeleteAccount`:

| Case | Arrange | Assert |
|---|---|---|
| Happy path | user exists, not deleted | `users.deleted_at` set, email=NULL, phone=NULL, refresh_tokens revoked, StubEnqueuer.Enqueue called once |
| Idempotent | user already deleted | no error, no second audit entry |
| Outbox stub called | any deletion | StubEnqueuer receives event_type="user.delete", aggregate_id=userID |

Use a test DB (in-process SQLite or test Postgres via `testcontainers`). If the test suite already uses a real PG container, follow the existing pattern.

**`internal/admin/service_test.go` (existing — extend)**

Add test for `DeleteUser`:

| Case | Assert |
|---|---|
| Happy path | deleted_at set, audit_logs row exists, StubEnqueuer called |
| Non-existent user | returns nil (idempotent — same as BanUser behavior in existing tests) |

### Handler tests

**`internal/auth/handler_supabase_token_test.go` (new)**

Use `httptest.NewRecorder` pattern from existing `handler_otp_test.go`:

| Case | Setup | Assert |
|---|---|---|
| Valid JWT | mock service returns `("token", 3600, nil)` | 200, body has `supabase_token` + `supabase_token_expires_in` |
| Missing JWT | no auth header | 401 |
| Mint failure | mock service returns `("", 0, errors.New("sign error"))` | 500 |

**`internal/user/handler_delete_test.go` (new)**

| Case | Assert |
|---|---|
| Valid auth | 204, `DeleteAccount` called |
| No auth | 401 |
| Second call | 204 (idempotent) |

**`internal/admin/handler_delete_user_test.go` (new)**

| Case | Assert |
|---|---|
| Admin JWT, valid UUID | 204 |
| Non-admin JWT | 403 (RequireRole middleware) |
| Invalid UUID | 400 |

---

## 7. Smoke Test

Run `docker compose up --build` first to start the API.

```bash
# 1. Register a user — response should include supabase_token
curl -s -X POST http://localhost:8080/api/v1/auth/signup \
  -H "Content-Type: application/json" \
  -d '{"email":"smoke@example.com","password":"Passw0rd!"}' | jq .

# Expected: { "access_token": "...", "supabase_token": "ey...", "supabase_token_expires_in": 3600, ... }

# 2. Save the tokens for later steps
ACCESS_TOKEN=$(curl -s -X POST http://localhost:8080/api/v1/auth/login \
  -H "Content-Type: application/json" \
  -d '{"email":"smoke@example.com","password":"Passw0rd!"}' | jq -r .access_token)

SUPABASE_TOKEN=$(curl -s -X POST http://localhost:8080/api/v1/auth/login \
  -H "Content-Type: application/json" \
  -d '{"email":"smoke@example.com","password":"Passw0rd!"}' | jq -r .supabase_token)

# 3. Decode the Supabase token at jwt.io (manual) OR via CLI:
echo $SUPABASE_TOKEN | cut -d. -f2 | base64 -d 2>/dev/null | jq .
# Expected claims: { "sub": "<uuid>", "aud": ["authenticated"], "role": "authenticated", "iss": "pairly-fit-api", "iat": ..., "exp": ... }

# 4. Refresh the Supabase token via the dedicated endpoint
curl -s -X POST http://localhost:8080/api/v1/auth/supabase-token \
  -H "Authorization: Bearer $ACCESS_TOKEN" | jq .
# Expected: { "supabase_token": "ey...", "supabase_token_expires_in": 3600 }

# 5. Delete own account
curl -s -X DELETE http://localhost:8080/api/v1/users/me \
  -H "Authorization: Bearer $ACCESS_TOKEN" -v
# Expected: HTTP 204 No Content

# 6. Confirm deleted_at is set (direct DB query — requires psql access to App PG)
psql $DATABASE_URL -c "SELECT id, deleted_at, email, phone FROM users WHERE email IS NULL ORDER BY created_at DESC LIMIT 1;"
# Expected: row with deleted_at NOT NULL, email = NULL, phone = NULL

# 7. Confirm idempotency — second delete returns 204
curl -s -X DELETE http://localhost:8080/api/v1/users/me \
  -H "Authorization: Bearer $ACCESS_TOKEN" -v
# Expected: HTTP 204 (token is still technically valid within its 15m window)

# 8. Admin deletion — register a second user, delete via admin endpoint
# (requires an existing admin-role user; create one via psql if needed)
# psql $DATABASE_URL -c "UPDATE users SET role='admin' WHERE email='admin@example.com';"
ADMIN_TOKEN=<admin-access-token>
TARGET_ID=<target-user-uuid>

curl -s -X DELETE "http://localhost:8080/api/v1/admin/users/$TARGET_ID?reason=smoke-test" \
  -H "Authorization: Bearer $ADMIN_TOKEN" -v
# Expected: HTTP 204

# 9. Verify audit log
psql $DATABASE_URL -c "SELECT action, target_id, meta FROM audit_logs WHERE action='admin.delete_user' ORDER BY created_at DESC LIMIT 1;"
# Expected: action='admin.delete_user', target_id=<TARGET_ID>, meta={'reason':'smoke-test'}

# 10. Verify Supabase schema (requires supabase link)
supabase db diff --linked
# Expected: no diff (all migrations applied)
```

---

## 8. Open Questions

After reading §J.2 (all 7 questions marked RESOLVED 2026-05-25), there are **zero open questions** that block B1 implementation.

One under-specification was found during spec writing:

**Under-specification: `OutboxEnqueuer` interface import path**

The design §B.6.1 specifies a consumer-local interface declared in each consumer package. The spec implements this correctly (`user.OutboxEnqueuer`, `admin.OutboxEnqueuer`). However, both interfaces are identical. Forge should define them in their respective packages (not a shared `internal/outbox` interface) to match the existing cross-domain pattern (`chat.ChatNotifier`, `booking.BookingNotifier`). The structural satisfaction happens at `cmd/api/main.go`'s composition root where `*outbox.StubEnqueuer` is passed to both. This is already codified in the spec but Forge must not import `internal/outbox.OutboxEnqueuer` from within `internal/user` or `internal/admin` — those packages declare their own local interfaces.

---

## Handoff to Forge

Implement in this order to minimize compilation breakage:

1. `internal/auth/supabase_jwt.go` — self-contained, no deps on changed files.
2. `internal/config/config.go` — add `JWTTokenTTL` field and loader.
3. `internal/auth/dto.go` — add `SupabaseToken`, `SupabaseTokenExpiresIn` to `AuthResponse`; add `SupabaseTokenResponse`.
4. `internal/auth/service.go` — extend constructor + `issueTokens` + add `MintSupabaseToken`.
5. `internal/auth/handler.go` — add `supabaseToken` handler + register route.
6. `internal/outbox/stub.go` — new package, no external deps.
7. `internal/user/service.go` + `repository.go` — add `OutboxEnqueuer` interface + `DeleteAccount`.
8. `internal/user/handler.go` — add `deleteMe` + register route.
9. `internal/admin/service.go` + `repository.go` — extend interface + `DeleteUser`.
10. `internal/admin/handler.go` — add `deleteUser` + register route.
11. `cmd/api/main.go` — wire `supabaseJWT` and `outboxStub`; update `NewService` calls.
12. `.env.example` — add `SUPABASE_JWT_TOKEN_TTL`.
13. `supabase/config.toml`, `supabase/seed.sql`, `supabase/functions/.gitkeep`.
14. `supabase/migrations/20260525000001_chat_schema_baseline.sql` + `_down.sql`.
15. `supabase/migrations/20260525000002_chat_rls.sql` + `_down.sql`.
16. `.github/workflows/supabase-migrate.yml`.
17. `.gitignore` additions.
18. Tests: `supabase_jwt_test.go`, handler tests, service tests.
19. `make swagger` to regenerate Swagger docs.

After all files compile: run `supabase db push --linked` against the hosted project, then execute the smoke test script in §7.
