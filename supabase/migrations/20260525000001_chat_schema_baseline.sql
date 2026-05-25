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
