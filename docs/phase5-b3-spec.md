# Phase 5 — B3 Webhook (pg_net + HMAC + Vault + Go receiver): Implementation Spec

**Status:** ready for Forge
**Design source:** `docs/phase5-supabase-chat-design.md` §§C.5, E, G.3, G.5, H, J.1, J.2, K-B3; `docs/phase5-supabase-chat-brief.md` constraints #6, #7, #11
**Author:** Quill
**Date:** 2026-05-26

---

## 1. Purpose and Scope

B3 wires the second of the three architecture seams: Supabase → Go HMAC webhook for FCM push dispatch on new messages. When a user inserts a `messages` row via Supabase PostgREST, a SQL trigger fires `pg_net.http_post` with an HMAC-signed payload to the Go API. The Go handler validates the signature, consults the presence + last_seen_at signals, and dispatches FCM if the recipient is genuinely offline.

Deliverable groups:

1. **Supabase migrations** — Vault placeholder rows (`pairly_webhook_secret`, `pairly_webhook_url`) in one migration; `pg_net` + `pgcrypto` extensions plus the trigger function + trigger in a second.
2. **`cmd/supabase-setup/main.go`** — one-shot binary that reads `SUPABASE_WEBHOOK_SECRET` and `SUPABASE_WEBHOOK_URL` from env and writes them into the Vault rows. Uses `database/sql` + `lib/pq` over `SUPABASE_DB_URL` (direct PG wire protocol — Vault lives in the `vault` schema, unreachable via PostgREST).
3. **`internal/notification/` modifications** — new method `HandleNewMessageWebhook`, new handler `supabaseNewMessageWebhook` on a separate un-throttled route group, in-memory LRU for idempotency, DTO for the webhook payload.
4. **`internal/supabase/client.go` additions** — `IsPresent(ctx, conversationID, userID)` and `GetConversationParticipants(ctx, conversationID)` (latter retained as a fallback utility; primary path is recipient in payload).
5. **Wiring** — three new config fields (`SUPABASE_WEBHOOK_SECRET`, `SUPABASE_WEBHOOK_URL`, `SUPABASE_DB_URL`), `notification.NewService` signature change, `cmd/api/main.go` mounts the webhook handler on the existing `webhookPublic` un-throttled group.

B3 does NOT implement: presence table migration (B7), messages-INSERT RLS predicate (B5), conversation provisioning (B5/B6), storage (B4), legacy chat removal (B8), `webhook_outbox` / pg_cron retry (deferred).

---

## 2. File-by-File Spec

---

### Group 1: Supabase Migrations

The two existing migrations are timestamped `20260525000001` and `20260525000002`. B3 migrations use the next available timestamp block `20260526000001` and `20260526000002`.

---

#### `supabase/migrations/20260526000001_webhook_vault_placeholders.sql` (new)

Creates two placeholder secrets in Supabase Vault. The migration never touches the actual secret values — only `cmd/supabase-setup` writes real values. The `INSERT ... WHERE NOT EXISTS` guard makes this idempotent: re-applying the migration (e.g., after a `supabase db reset`) does not duplicate or overwrite existing rows.

```sql
-- supabase/migrations/20260526000001_webhook_vault_placeholders.sql
-- Creates placeholder Vault secrets for the HMAC webhook.
-- REAL values are injected by cmd/supabase-setup (reads from env: SUPABASE_WEBHOOK_SECRET,
-- SUPABASE_WEBHOOK_URL). Never hardcode secret values in migration files.
-- See docs/phase5-supabase-chat-design.md §G.3 for rationale.

-- pairly_webhook_secret: HMAC key used by fn_notify_new_message to sign the payload
-- and by the Go API to verify the signature.
INSERT INTO vault.secrets (name, secret)
SELECT 'pairly_webhook_secret', 'PLACEHOLDER_REPLACE_VIA_SUPABASE_SETUP'
WHERE NOT EXISTS (
    SELECT 1 FROM vault.secrets WHERE name = 'pairly_webhook_secret'
);

-- pairly_webhook_url: full URL the trigger POSTs to; stored in Vault so
-- dev/staging/prod resolve different endpoints without per-env migrations.
INSERT INTO vault.secrets (name, secret)
SELECT 'pairly_webhook_url', 'PLACEHOLDER_REPLACE_VIA_SUPABASE_SETUP'
WHERE NOT EXISTS (
    SELECT 1 FROM vault.secrets WHERE name = 'pairly_webhook_url'
);
```

Down migration (`supabase/down-migrations/20260526000001_webhook_vault_placeholders_down.sql`):

```sql
-- approved-destructive
DELETE FROM vault.secrets WHERE name IN ('pairly_webhook_secret', 'pairly_webhook_url');
```

**Acceptance:** After `supabase db push --linked`, `SELECT name FROM vault.secrets WHERE name LIKE 'pairly_%'` returns two rows. Re-running `supabase db push` does not create duplicates.

---

#### `supabase/migrations/20260526000002_message_webhook_trigger.sql` (new)

Creates `pgcrypto` and `pg_net` extensions (idempotent), the trigger function `fn_notify_new_message`, and the trigger `trg_new_message_webhook`.

Design notes before the SQL:
- URL and secret are hot-read from Vault on every invocation (single `SELECT` each). This means rotating secrets takes effect immediately without re-deploying migrations.
- `recipient_id` is resolved by querying `chat_participants` inside the function. This eliminates the cross-DB round-trip that would otherwise require Go to call Supabase to learn who the other participant is (design §E.5 chosen option).
- The payload shape is **NOT** the same as the design §K-B3 task description's `{type, table, schema, record}` Supabase-realtime-style envelope. The design §E.3 (authoritative) specifies a compact custom payload. Forge follows the compact shape below.
- `pg_net.http_post` signature on hosted Supabase: `net.http_post(url text, body jsonb, headers jsonb, timeout_milliseconds int) RETURNS bigint`. The `PERFORM` keyword discards the return value (we don't need the request ID for fire-and-forget v1).
- `RETURN NEW` on an AFTER trigger is convention-safe; the return value is ignored by Postgres for row-level AFTER triggers.

```sql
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

  -- Build compact JSON payload (no whitespace — byte-stable for HMAC verification).
  -- The compact form ensures Go's HMAC check operates on the exact bytes pg_net sends.
  v_body := json_build_object(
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
```

Down migration (`supabase/down-migrations/20260526000002_message_webhook_trigger_down.sql`):

```sql
-- approved-destructive
DROP TRIGGER IF EXISTS trg_new_message_webhook ON public.messages;
DROP FUNCTION IF EXISTS fn_notify_new_message();
```

**Acceptance:**
- `supabase db push --linked` applies cleanly.
- `SELECT proname FROM pg_proc WHERE proname = 'fn_notify_new_message'` returns one row.
- `SELECT tgname FROM pg_trigger WHERE tgname = 'trg_new_message_webhook'` returns one row.
- `SELECT extname FROM pg_extension WHERE extname IN ('pgcrypto', 'pg_net')` returns both rows.
- After `cmd/supabase-setup` runs: `SELECT decrypted_secret FROM vault.decrypted_secrets WHERE name = 'pairly_webhook_url'` returns the real URL (not the placeholder).

---

### Group 2: `cmd/supabase-setup/main.go` (new)

One-shot binary. Run manually post-deploy and in CI after `supabase db push`. Uses `database/sql` + `lib/pq` over `SUPABASE_DB_URL` to connect directly to the Supabase Postgres wire port (5432). PostgREST does not expose the `vault` schema, so the worker's PostgREST path cannot be reused here.

**Vault UPDATE API:** Supabase Vault stores secrets via the `vault.secrets` table. The `decrypted_secret` column in `vault.decrypted_secrets` is a view — the underlying `vault.secrets.secret` column stores the pgsodium-encrypted ciphertext. The safe idempotent API is `vault.update_secret(id, new_secret, ...)`, but the simpler documented path is a direct `UPDATE vault.secrets SET secret = pgsodium.crypto_aead_det_encrypt(...)`. However, Vault also provides a wrapper function `vault.update_secret(secret_id uuid, new_secret text, new_name text DEFAULT NULL, new_description text DEFAULT NULL)` that handles re-encryption correctly.

**Resolution:** Use `vault.update_secret` helper. First, retrieve the `id` of the named secret, then call `SELECT vault.update_secret(id, $newValue)`. This is the pattern Supabase's own docs show for programmatic rotation.

```go
// cmd/supabase-setup/main.go
//
// One-shot bootstrap program. Run AFTER `supabase db push --linked` and BEFORE
// the API/worker are deployed. Pushes real HMAC secret + webhook URL into Supabase Vault.
//
// Required env vars:
//   SUPABASE_DB_URL          — direct Postgres connection string (postgres://...)
//   SUPABASE_WEBHOOK_SECRET  — the HMAC key (random 32-byte hex; same value as in Go env)
//   SUPABASE_WEBHOOK_URL     — full URL Go receives webhooks at
//                              (e.g. https://api.pairly.fit/internal/webhooks/supabase/new-message)
//
// Exit 0 on success, non-zero on any failure (CI-friendly).

package main

import (
    "context"
    "database/sql"
    "fmt"
    "log"
    "log/slog"
    "net/url"
    "os"
    "time"

    _ "github.com/lib/pq"
)

func main() {
    slogger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

    dbURL := requireEnv("SUPABASE_DB_URL")
    webhookSecret := requireEnv("SUPABASE_WEBHOOK_SECRET")
    webhookURL := requireEnv("SUPABASE_WEBHOOK_URL")

    // Validate the URL is at least parseable before connecting to avoid
    // a confusing Vault write of a obviously-broken URL.
    if _, err := url.ParseRequestURI(webhookURL); err != nil {
        slogger.Error("SUPABASE_WEBHOOK_URL is not a valid URL", "error", err)
        os.Exit(1)
    }

    db, err := sql.Open("postgres", dbURL)
    if err != nil {
        slogger.Error("open supabase db", "error", err)
        os.Exit(1)
    }
    defer db.Close()

    ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
    defer cancel()

    if err := db.PingContext(ctx); err != nil {
        slogger.Error("ping supabase db", "error", err)
        os.Exit(1)
    }

    if err := updateVaultSecret(ctx, slogger, db, "pairly_webhook_secret", webhookSecret); err != nil {
        slogger.Error("update vault secret", "name", "pairly_webhook_secret", "error", err)
        os.Exit(1)
    }
    slogger.Info("vault secret updated",
        "name", "pairly_webhook_secret",
        "secret_len", len(webhookSecret),  // log length, never the value
    )

    if err := updateVaultSecret(ctx, slogger, db, "pairly_webhook_url", webhookURL); err != nil {
        slogger.Error("update vault secret", "name", "pairly_webhook_url", "error", err)
        os.Exit(1)
    }

    parsed, _ := url.ParseRequestURI(webhookURL) // already validated above
    slogger.Info("vault secret updated",
        "name", "pairly_webhook_url",
        "url_host", parsed.Host,  // log host, never full URL (may carry auth)
    )

    slogger.Info("supabase-setup complete", "secrets_written", 2)
}

// updateVaultSecret looks up the Vault secret row by name and calls
// vault.update_secret to re-encrypt the new value.
// If the row is missing (migration not applied) it returns an error.
func updateVaultSecret(ctx context.Context, log *slog.Logger, db *sql.DB, name, newValue string) error {
    // Step 1: resolve the UUID of the named secret.
    var secretID string
    row := db.QueryRowContext(ctx,
        `SELECT id::text FROM vault.secrets WHERE name = $1 LIMIT 1`, name)
    if err := row.Scan(&secretID); err != nil {
        if err == sql.ErrNoRows {
            return fmt.Errorf("vault secret %q not found — did you run `supabase db push`?", name)
        }
        return fmt.Errorf("query vault secret id: %w", err)
    }

    // Step 2: call vault.update_secret which handles pgsodium re-encryption.
    _, err := db.ExecContext(ctx,
        `SELECT vault.update_secret($1::uuid, $2)`,
        secretID, newValue,
    )
    if err != nil {
        return fmt.Errorf("vault.update_secret: %w", err)
    }
    return nil
}

func requireEnv(key string) string {
    v := os.Getenv(key)
    if v == "" {
        log.Fatalf("%s is required", key)
    }
    return v
}
```

**Key properties:**
- `lib/pq` is already in `go.mod` (line 16). No new dependency.
- Logs secret LENGTH and URL HOST only, never the plaintext values.
- Exit 1 on any failure so CI step fails loudly.
- Idempotent: calling it twice leaves Vault with the same values (UPDATE is idempotent on the same value; `vault.update_secret` re-encrypts but the decrypted_secret view returns the same plaintext).

**Acceptance:** `go build ./cmd/supabase-setup` compiles. After running with valid env vars, `SELECT decrypted_secret FROM vault.decrypted_secrets WHERE name = 'pairly_webhook_secret'` returns the value matching `SUPABASE_WEBHOOK_SECRET`. Running it a second time exits 0 with no errors.

---

### Group 3: `internal/notification/` — Webhook Receiver

The notification domain gains three additions: a DTO in `model.go`, a new method on `Service`, and a new handler method in `handler.go`. The 5-file domain shape is preserved — no new files, no fragmentation.

---

#### `internal/notification/model.go` additions

Add the webhook payload DTO and a lean idempotency cache type to `model.go` alongside the existing `Notification` and `PushToken` structs.

```go
// SupabaseMessageWebhookPayload is the JSON body sent by fn_notify_new_message
// via pg_net.http_post. Field names match exactly what the SQL trigger builds.
// All UUIDs arrive as plain UUID strings (no braces).
type SupabaseMessageWebhookPayload struct {
    Event          string    `json:"event"`
    MessageID      uuid.UUID `json:"message_id"`
    ConversationID uuid.UUID `json:"conversation_id"`
    SenderID       uuid.UUID `json:"sender_id"`
    RecipientID    uuid.UUID `json:"recipient_id"`
    Kind           string    `json:"kind"`
    CreatedAt      string    `json:"created_at"`
}

// MessageIDCache is a small fixed-capacity in-memory idempotency store keyed by
// message UUID. Thread-safe via a RWMutex. Capacity-bounded with simple eviction:
// once cap is reached, the oldest half is dropped (FIFO order maintained via a
// circular-buffer-shaped []uuid.UUID insertion-order slice paired with a map).
//
// For v1 (single-instance API), this is sufficient. Horizontal scaling would
// require a shared store (see deferred ledger "Durable webhook delivery").
//
// Forge note: implement as a map[uuid.UUID]struct{} with a sync.RWMutex + a
// []uuid.UUID insertion-order ring of size cap. On Contains: RLock; on Add:
// Lock + evict if len == cap (remove oldest cap/2 entries). No external dep needed.
type MessageIDCache struct {
    cap    int
    mu     sync.RWMutex
    seen   map[uuid.UUID]struct{}
    order  []uuid.UUID  // insertion order for eviction
}

// NewMessageIDCache returns a cache with the given capacity (recommended: 2048).
func NewMessageIDCache(cap int) *MessageIDCache {
    return &MessageIDCache{
        cap:   cap,
        seen:  make(map[uuid.UUID]struct{}, cap),
        order: make([]uuid.UUID, 0, cap),
    }
}

// Contains reports whether id has been seen before. Thread-safe.
func (c *MessageIDCache) Contains(id uuid.UUID) bool {
    c.mu.RLock()
    defer c.mu.RUnlock()
    _, ok := c.seen[id]
    return ok
}

// Add records id as seen. If capacity is reached, the oldest cap/2 entries are
// evicted before inserting. Thread-safe.
func (c *MessageIDCache) Add(id uuid.UUID) {
    c.mu.Lock()
    defer c.mu.Unlock()
    if _, exists := c.seen[id]; exists {
        return // already present
    }
    if len(c.order) >= c.cap {
        evict := c.cap / 2
        for _, old := range c.order[:evict] {
            delete(c.seen, old)
        }
        c.order = c.order[evict:]
    }
    c.seen[id] = struct{}{}
    c.order = append(c.order, id)
}
```

Required new import in `model.go`: `"sync"`.

**Idempotency rationale:** In-memory LRU (implemented here as a fixed-cap eviction map) is the correct choice for v1 per design §E.4. `github.com/hashicorp/golang-lru/v2` is NOT in `go.sum` — verified by grep. The hand-rolled implementation avoids adding a dependency. Capacity 2048 with evict-oldest-half policy caps memory at `~2048 * 16 bytes (uuid) + map overhead ≈ ~200KB` — negligible. Multi-instance risk is noted in the deferred ledger and §8 Open Questions below.

---

#### `internal/notification/repository.go` addition

Add one method to the `Repository` interface and its `PGRepository` implementation for the `last_seen_at` lookup:

```go
// In Repository interface — add:
// GetLastSeenAt returns the last_seen_at timestamp for a user.
// Returns (zero time, nil) if the user exists but has never been seen.
// Returns (zero time, ErrNotFound) if the user does not exist.
GetLastSeenAt(ctx context.Context, userID uuid.UUID) (time.Time, error)

// PGRepository implementation:
func (r *PGRepository) GetLastSeenAt(ctx context.Context, userID uuid.UUID) (time.Time, error) {
    var lastSeen *time.Time
    err := r.db.WithContext(ctx).
        Table("users").
        Select("last_seen_at").
        Where("id = ?", userID).
        Scan(&lastSeen).Error
    if err != nil {
        return time.Time{}, fmt.Errorf("get last_seen_at: %w", err)
    }
    if lastSeen == nil {
        return time.Time{}, nil
    }
    return *lastSeen, nil
}
```

This keeps the `last_seen_at` query inside the notification package (co-located with the decision tree). It queries the `users` table in App PG directly — no Supabase round-trip.

---

#### `internal/notification/service.go` modifications

**Updated constructor signature:**

```go
// PresenceChecker is the consumer-local interface for the Supabase presence check.
// Satisfied structurally by *supabase.Client without importing that package here.
type PresenceChecker interface {
    IsPresent(ctx context.Context, conversationID, userID uuid.UUID) (bool, error)
}

// Service handles notification business logic.
type Service struct {
    repo     Repository
    pusher   push.Pusher
    presence PresenceChecker  // NEW: Supabase chat_presence check
    idCache  *MessageIDCache  // NEW: in-memory idempotency LRU
    log      *slog.Logger
}

// NewService creates a new notification Service.
// presence: must be a *supabase.Client (or a test fake) — consumer-local interface pattern.
// idCache: pass NewMessageIDCache(2048) from cmd/api/main.go.
func NewService(
    repo Repository,
    pusher push.Pusher,
    presence PresenceChecker,
    idCache *MessageIDCache,
    log *slog.Logger,
) *Service {
    return &Service{repo: repo, pusher: pusher, presence: presence, idCache: idCache, log: log}
}
```

**New method `HandleNewMessageWebhook`:**

```go
// HandleNewMessageWebhook orchestrates the FCM decision tree per design §E.6.
// Called by the webhook handler AFTER HMAC validation succeeds.
// Returns nil on all "skip push" branches (idempotent / presence / no tokens).
// Returns error only on unexpected failures (repo down, etc.) — the handler
// translates these to HTTP 500 so Supabase sees a failure (though with no retry
// in v1, the net effect is a lost push).
func (s *Service) HandleNewMessageWebhook(ctx context.Context, payload SupabaseMessageWebhookPayload) error {
    // Step 1: idempotency — if message already processed, return 200 silently.
    if s.idCache.Contains(payload.MessageID) {
        s.log.Debug("webhook idempotency cache hit", "message_id", payload.MessageID)
        return nil
    }

    // Step 2: presence check — if recipient is actively viewing this conversation, skip push.
    present, err := s.presence.IsPresent(ctx, payload.ConversationID, payload.RecipientID)
    if err != nil {
        // Presence check failure is non-fatal — fail open (send push anyway).
        s.log.Warn("presence check failed, proceeding to push",
            "conversation_id", payload.ConversationID,
            "recipient_id", payload.RecipientID,
            "error", err,
        )
    } else if present {
        s.log.Debug("recipient present, skipping FCM", "recipient_id", payload.RecipientID)
        s.idCache.Add(payload.MessageID)
        return nil
    }

    // Step 3: last_seen_at backup — if app is open (seen within 90s), skip push.
    lastSeen, err := s.repo.GetLastSeenAt(ctx, payload.RecipientID)
    if err != nil {
        s.log.Warn("get last_seen_at failed, proceeding to push",
            "recipient_id", payload.RecipientID,
            "error", err,
        )
    } else if !lastSeen.IsZero() && time.Since(lastSeen) < 90*time.Second {
        s.log.Debug("recipient recently active, skipping FCM",
            "recipient_id", payload.RecipientID,
            "last_seen_at", lastSeen,
        )
        s.idCache.Add(payload.MessageID)
        return nil
    }

    // Step 4: token check — v1 mute is "no tokens = no push".
    tokens, err := s.repo.TokensForUser(ctx, payload.RecipientID)
    if err != nil {
        return fmt.Errorf("get tokens for recipient: %w", err)
    }
    if len(tokens) == 0 {
        s.log.Debug("recipient has no device tokens, skipping FCM", "recipient_id", payload.RecipientID)
        s.idCache.Add(payload.MessageID)
        return nil
    }

    // Step 5: persist in-app notification feed row.
    notif := &Notification{
        ID:     uuid.New(),
        UserID: payload.RecipientID,
        Kind:   "chat_message",
        Payload: notificationPayloadBytes(payload),
    }
    if err := s.repo.Create(ctx, notif); err != nil {
        // Non-fatal: push can still be delivered even if the feed row fails.
        s.log.Warn("create notification feed row failed", "error", err)
    }

    // Step 6: dispatch FCM (fire-and-forget goroutine via SendToTokens).
    deeplink := fmt.Sprintf("pairly://chat/%s?message_id=%s",
        payload.ConversationID, payload.MessageID)
    _ = s.SendToTokens(ctx, tokens, push.PushPayload{
        Title: "New message",
        Body:  "You have a new message",
        Data: map[string]string{
            "deeplink":        deeplink,
            "conversation_id": payload.ConversationID.String(),
            "message_id":      payload.MessageID.String(),
            "kind":            payload.Kind,
        },
    })

    // Mark as processed AFTER dispatch attempt to reduce duplicate-push window.
    s.idCache.Add(payload.MessageID)
    return nil
}

// notificationPayloadBytes marshals the webhook payload into a JSON blob
// suitable for the notifications.payload column.
func notificationPayloadBytes(p SupabaseMessageWebhookPayload) json.RawMessage {
    b, err := json.Marshal(map[string]string{
        "conversation_id": p.ConversationID.String(),
        "message_id":      p.MessageID.String(),
        "sender_id":       p.SenderID.String(),
        "kind":            p.Kind,
    })
    if err != nil {
        return json.RawMessage(`{}`)
    }
    return b
}
```

New imports for `service.go`: `"crypto/hmac"`, `"crypto/sha256"`, `"encoding/hex"`, `"crypto/subtle"` (these are actually in the handler; listed here for completeness — only `fmt`, `time`, `encoding/json`, and `uuid` are new to the service).

---

#### `internal/notification/handler.go` modifications

Add a new public method `RegisterWebhook` called from `cmd/api/main.go` on the `webhookPublic` group, plus the internal handler `supabaseNewMessageWebhook`.

```go
// RegisterWebhook mounts the Supabase webhook receiver on an un-throttled group.
// Must NOT be called with the same group as Register (which is authed + rate-limited).
// Supabase pg_net retries on non-2xx — a 429 from rate-limiting would be treated
// as a failure and silently drop the push in v1 (no webhook_outbox retry queue).
func (h *Handler) RegisterWebhook(webhookPublic *gin.RouterGroup) {
    webhookPublic.POST("/internal/webhooks/supabase/new-message", h.supabaseNewMessageWebhook)
}

// supabaseNewMessageWebhook handles POST /internal/webhooks/supabase/new-message.
//
// Validation order:
//  1. Read body bytes (single read; cap 64KB to prevent DoS).
//  2. X-Pairly-Signature header: missing → 401.
//  3. HMAC-SHA256(body, secret) constant-time compare → mismatch → 401.
//  4. X-Pairly-Event header: missing/wrong → 400.
//  5. JSON unmarshal payload → malformed → 400.
//  6. Call svc.HandleNewMessageWebhook → error → 500.
//  7. Success (including idempotent replay) → 200.
//
// Note: no swagger annotation — this endpoint is not part of the public API contract.
func (h *Handler) supabaseNewMessageWebhook(c *gin.Context) {
    const maxBodyBytes = 64 * 1024 // 64KB DoS cap

    // Step 1: read body exactly once — HMAC must operate on the raw bytes.
    body, err := io.ReadAll(io.LimitReader(c.Request.Body, maxBodyBytes))
    if err != nil {
        h.svc.log.Warn("webhook read body error", "error", err)
        c.Status(http.StatusBadRequest)
        return
    }

    // Step 2: signature header.
    sigHeader := c.GetHeader("X-Pairly-Signature")
    if sigHeader == "" {
        h.svc.log.Warn("webhook missing X-Pairly-Signature")
        httpx.Unauthorized(c, "missing signature")
        return
    }

    // Step 3: HMAC verification (constant-time).
    if !verifyWebhookSignature([]byte(h.webhookSecret), body, sigHeader) {
        h.svc.log.Warn("webhook HMAC mismatch",
            "remote_addr", c.Request.RemoteAddr,
        )
        httpx.Unauthorized(c, "invalid signature")
        return
    }

    // Step 4: event header.
    eventHeader := c.GetHeader("X-Pairly-Event")
    if eventHeader != "message.new" {
        h.svc.log.Warn("webhook unexpected event type", "event", eventHeader)
        httpx.BadRequest(c, "unexpected event type", nil)
        return
    }

    // Step 5: unmarshal payload.
    var payload SupabaseMessageWebhookPayload
    if err := json.Unmarshal(body, &payload); err != nil {
        h.svc.log.Warn("webhook malformed JSON", "error", err)
        httpx.BadRequest(c, "malformed payload", nil)
        return
    }
    if payload.MessageID == uuid.Nil || payload.ConversationID == uuid.Nil {
        httpx.BadRequest(c, "missing required payload fields", nil)
        return
    }

    // Step 6: business logic.
    if err := h.svc.HandleNewMessageWebhook(c.Request.Context(), payload); err != nil {
        h.svc.log.Error("webhook handle error",
            "message_id", payload.MessageID,
            "error", err,
        )
        c.Status(http.StatusInternalServerError)
        return
    }

    // Step 7: always 200 on success (including idempotent replay).
    c.Status(http.StatusOK)
}

// verifyWebhookSignature computes HMAC-SHA256(body, secret), hex-encodes, and
// compares with the provided header value in constant time.
// Exported as a package-level function so it is directly unit-testable.
func verifyWebhookSignature(secret, body []byte, header string) bool {
    mac := hmac.New(sha256.New, secret)
    mac.Write(body)
    expected := hex.EncodeToString(mac.Sum(nil))
    return subtle.ConstantTimeCompare([]byte(expected), []byte(header)) == 1
}
```

**Handler struct change:** `Handler` gains a `webhookSecret []byte` field, populated at construction. Update `NewHandler`:

```go
// Handler exposes notification endpoints via Gin.
type Handler struct {
    svc           *Service
    webhookSecret []byte  // HMAC key for Supabase webhook validation
}

// NewHandler creates a new notification Handler.
// webhookSecret: raw bytes of SUPABASE_WEBHOOK_SECRET; required for webhook route.
// Pass nil (or empty) to disable the webhook handler (test mode without webhook).
func NewHandler(svc *Service, webhookSecret []byte) *Handler {
    return &Handler{svc: svc, webhookSecret: webhookSecret}
}
```

New imports for `handler.go`:
- `"crypto/hmac"`, `"crypto/sha256"`, `"crypto/subtle"`, `"encoding/hex"`, `"encoding/json"`, `"io"`, `"net/http"`

---

### Group 4: `internal/supabase/client.go` additions

Two new methods. Both use the existing service-role HTTP pattern already established by `UpsertChatUser`.

```go
// IsPresent reports whether a user has an active (non-stale) presence row for
// the given conversation. A row is "active" if joined_at >= now() - 5 minutes.
// Returns false (not present) on any error — fail-open for push delivery.
//
// URL pattern:
//   GET /rest/v1/chat_presence?user_id=eq.<uid>&conversation_id=eq.<cid>
//              &joined_at=gte.<5minago>&select=joined_at&limit=1
func (c *Client) IsPresent(ctx context.Context, conversationID, userID uuid.UUID) (bool, error) {
    threshold := time.Now().UTC().Add(-5 * time.Minute).Format(time.RFC3339)
    u := fmt.Sprintf(
        "%s/rest/v1/chat_presence?user_id=eq.%s&conversation_id=eq.%s&joined_at=gte.%s&select=joined_at&limit=1",
        c.baseURL,
        userID.String(),
        conversationID.String(),
        threshold,
    )
    req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
    if err != nil {
        return false, fmt.Errorf("supabase is_present request: %w", err)
    }
    req.Header.Set("apikey", c.serviceRoleKey)
    req.Header.Set("Authorization", "Bearer "+c.serviceRoleKey)
    req.Header.Set("Accept", "application/json")

    resp, err := c.http.Do(req)
    if err != nil {
        return false, fmt.Errorf("supabase is_present: %w", err)
    }
    defer resp.Body.Close()

    body, err := io.ReadAll(resp.Body)
    if err != nil {
        return false, fmt.Errorf("supabase is_present read body: %w", err)
    }

    if resp.StatusCode >= 400 {
        return false, fmt.Errorf("supabase is_present: status %d", resp.StatusCode)
    }

    // PostgREST returns a JSON array. Presence = non-empty array.
    var rows []json.RawMessage
    if err := json.Unmarshal(body, &rows); err != nil {
        return false, fmt.Errorf("supabase is_present decode: %w", err)
    }
    return len(rows) > 0, nil
}

// GetConversationParticipants returns all user_ids for a given conversation.
// For v1 DM / coach_dm conversations the slice always has length 2.
// Retained as a utility method (not used in the B3 webhook path directly —
// the trigger resolves the recipient in SQL — but useful for tests and future paths).
//
// URL pattern:
//   GET /rest/v1/chat_participants?conversation_id=eq.<cid>&select=user_id
func (c *Client) GetConversationParticipants(ctx context.Context, conversationID uuid.UUID) ([]uuid.UUID, error) {
    u := fmt.Sprintf(
        "%s/rest/v1/chat_participants?conversation_id=eq.%s&select=user_id",
        c.baseURL,
        conversationID.String(),
    )
    req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
    if err != nil {
        return nil, fmt.Errorf("supabase get_participants request: %w", err)
    }
    req.Header.Set("apikey", c.serviceRoleKey)
    req.Header.Set("Authorization", "Bearer "+c.serviceRoleKey)
    req.Header.Set("Accept", "application/json")

    resp, err := c.http.Do(req)
    if err != nil {
        return nil, fmt.Errorf("supabase get_participants: %w", err)
    }
    defer resp.Body.Close()

    body, err := io.ReadAll(resp.Body)
    if err != nil {
        return nil, fmt.Errorf("supabase get_participants read body: %w", err)
    }

    if resp.StatusCode >= 400 {
        return nil, fmt.Errorf("supabase get_participants: status %d", resp.StatusCode)
    }

    var rows []struct {
        UserID uuid.UUID `json:"user_id"`
    }
    if err := json.Unmarshal(body, &rows); err != nil {
        return nil, fmt.Errorf("supabase get_participants decode: %w", err)
    }

    out := make([]uuid.UUID, 0, len(rows))
    for _, r := range rows {
        out = append(out, r.UserID)
    }
    return out, nil
}
```

New imports for `client.go`: `"encoding/json"` (already imported? — check; if not, add it).

---

### Group 5: Wiring

---

#### `internal/config/config.go`

Add three new fields to the `Supabase` sub-struct and load them in `Load()`:

```go
// In Config.Supabase struct — add three fields:
WebhookSecret string // SUPABASE_WEBHOOK_SECRET — required; HMAC key
WebhookURL    string // SUPABASE_WEBHOOK_URL    — required; URL for cmd/supabase-setup
DBUrl         string // SUPABASE_DB_URL         — required; direct PG wire URL
```

```go
// In Load() — add after existing Supabase block:

cfg.Supabase.WebhookSecret = getEnv("SUPABASE_WEBHOOK_SECRET", "")
if cfg.Supabase.WebhookSecret == "" {
    return nil, fmt.Errorf("SUPABASE_WEBHOOK_SECRET is required")
}

cfg.Supabase.WebhookURL = getEnv("SUPABASE_WEBHOOK_URL", "")
if cfg.Supabase.WebhookURL == "" {
    return nil, fmt.Errorf("SUPABASE_WEBHOOK_URL is required")
}

cfg.Supabase.DBUrl = getEnv("SUPABASE_DB_URL", "")
if cfg.Supabase.DBUrl == "" {
    return nil, fmt.Errorf("SUPABASE_DB_URL is required")
}
```

**Forge note on startup:** making all three required means `docker compose up` will fail to start if `.env` is missing these keys. This is intentional and desirable — any deployment without the webhook configured should fail loudly rather than silently skip pushes.

---

#### `.env.example`

Append after the existing Supabase block:

```
# --- Phase 5 B3: Webhook (pg_net + HMAC + Vault) ---
# HMAC key for Supabase → Go webhook signature validation. Must match the value
# pushed to Vault by cmd/supabase-setup. Generate with: openssl rand -hex 32
SUPABASE_WEBHOOK_SECRET=change-me-to-a-random-64-char-hex-string

# Public URL the Supabase trigger POSTs to. Pushed to Vault by cmd/supabase-setup.
# Local dev: use ngrok or similar reverse tunnel.
# Example: https://api.pairly.fit/internal/webhooks/supabase/new-message
SUPABASE_WEBHOOK_URL=https://your-api-host/internal/webhooks/supabase/new-message

# Direct Postgres wire URL for cmd/supabase-setup (vault.secrets is NOT accessible
# via PostgREST). Format: postgres://postgres:<password>@db.<project>.supabase.co:5432/postgres
SUPABASE_DB_URL=postgres://postgres:your-db-password@db.your-project.supabase.co:5432/postgres
```

---

#### `cmd/api/main.go`

Three changes:

**1. Construct the idempotency cache and pass to `notification.NewService`:**

```go
// After the existing notificationRepo construction:
idCache := notification.NewMessageIDCache(2048)
notifSvc := notification.NewService(notificationRepo, pusher, supabaseClient, idCache, slogger)
```

**2. Update `notification.NewHandler` call:**

```go
notificationH := notification.NewHandler(notifSvc, []byte(cfg.Supabase.WebhookSecret))
```

**3. Mount webhook on `webhookPublic` group in `wireRoutes`:**

Update `wireRoutes` signature to accept `notificationH *notification.Handler` (already a parameter) and call its new `RegisterWebhook`:

```go
// In wireRoutes, immediately after the subscriptionH.RegisterPublic(webhookPublic) line:
notificationH.RegisterWebhook(webhookPublic)
```

No change to the `webhookPublic` group construction — it already exists at line ~267 as `webhookPublic := rg.Group("")` with no rate-limit middleware. The Supabase webhook joins the Stripe webhook on the same un-throttled group.

---

## 3. Migration SQL Summary

| File | What it creates | Rollback |
|---|---|---|
| `supabase/migrations/20260526000001_webhook_vault_placeholders.sql` | 2 rows in `vault.secrets` (`pairly_webhook_secret`, `pairly_webhook_url`) with placeholder values | `DELETE FROM vault.secrets WHERE name IN (...)` |
| `supabase/migrations/20260526000002_message_webhook_trigger.sql` | `pgcrypto` extension, `pg_net` extension, `fn_notify_new_message` PL/pgSQL function, `trg_new_message_webhook` AFTER INSERT trigger | `DROP TRIGGER`, `DROP FUNCTION` |

No App PG migrations in B3. The next App PG migration would be `000014_*` (reserved for B8 legacy chat removal).

---

## 4. New Environment Variables

| Variable | Required | Default | Description |
|---|---|---|---|
| `SUPABASE_WEBHOOK_SECRET` | Yes | (none — fails startup) | HMAC-SHA256 key; shared between Go API (validation) and Supabase Vault (trigger signing). Generate: `openssl rand -hex 32`. |
| `SUPABASE_WEBHOOK_URL` | Yes | (none — fails startup) | Full URL Supabase POSTs to. Stored in Vault by `cmd/supabase-setup`. |
| `SUPABASE_DB_URL` | Yes | (none — fails startup) | Direct PG wire URL to Supabase Postgres. Used only by `cmd/supabase-setup`. |

All three must be added to `.env.example`. All three cause `config.Load()` to fail if absent — no silent degradation.

---

## 5. Acceptance Criteria

**HMAC validation:**
- [ ] `POST /internal/webhooks/supabase/new-message` with a valid HMAC-SHA256 signature and `X-Pairly-Event: message.new` returns `200`.
- [ ] Same request with an invalid HMAC returns `401` with `{"error":{"code":"unauthorized","message":"invalid signature"}}`.
- [ ] Request with `X-Pairly-Signature` header entirely absent returns `401`.
- [ ] Request with correct HMAC but wrong `X-Pairly-Event` header returns `400`.
- [ ] Request with correct HMAC and correct event header but malformed JSON body returns `400`.
- [ ] Body exceeding 64KB is rejected (handler reads at most 64KB via `io.LimitReader`).

**Idempotency:**
- [ ] Second identical POST (same `message_id`) returns `200` without dispatching a second FCM push. Verified by a test that calls `HandleNewMessageWebhook` twice and asserts the fake pusher's `SendToTokens` is called at most once.

**Decision tree:**
- [ ] When `IsPresent` returns `true` for the recipient, `HandleNewMessageWebhook` returns `nil` and FCM is not dispatched.
- [ ] When `IsPresent` returns `false` but `GetLastSeenAt` returns a timestamp within 90 seconds, FCM is not dispatched.
- [ ] When both checks pass (not present, not recently active), and `TokensForUser` returns an empty slice, FCM is not dispatched.
- [ ] When both checks pass and tokens exist, `SendToTokens` is called with the correct deeplink `pairly://chat/<conv_id>?message_id=<msg_id>`.
- [ ] When `IsPresent` returns an error, the handler logs a warning and falls through to the `last_seen_at` check (fail-open).

**Supabase client:**
- [ ] `IsPresent` builds the correct PostgREST URL with `user_id=eq.`, `conversation_id=eq.`, and `joined_at=gte.` query params.
- [ ] `IsPresent` returns `false` for an empty array response, `true` for a non-empty array.
- [ ] `GetConversationParticipants` returns a `[]uuid.UUID` of length 2 for a DM conversation.

**Vault / migrations:**
- [ ] `supabase db push --linked` applies both migrations cleanly (zero SQL errors).
- [ ] Running `supabase db push` a second time is idempotent (vault placeholder INSERT uses `WHERE NOT EXISTS`).
- [ ] After `cmd/supabase-setup` runs with valid env vars: `SELECT decrypted_secret FROM vault.decrypted_secrets WHERE name = 'pairly_webhook_secret'` returns the value of `SUPABASE_WEBHOOK_SECRET`.
- [ ] Running `cmd/supabase-setup` twice exits `0` both times and leaves Vault unchanged after the second run.
- [ ] `cmd/supabase-setup` with a missing `SUPABASE_WEBHOOK_SECRET` env var exits non-zero immediately.

**Route wiring:**
- [ ] `POST /internal/webhooks/supabase/new-message` resolves (204 or 401, not 404) when `docker compose up` is running.
- [ ] The route is NOT under the JWT middleware — a request with no `Authorization` header and a valid HMAC signature returns `200`, not `401`.
- [ ] The route is NOT under `AuthRateLimit()` middleware — confirmed by reading `wireRoutes` in `cmd/api/main.go`.

**Config:**
- [ ] `SUPABASE_WEBHOOK_SECRET=""` causes `config.Load()` to return a non-nil error and the API fails to start.
- [ ] Same for `SUPABASE_WEBHOOK_URL=""` and `SUPABASE_DB_URL=""`.

**End-to-end (smoke):**
- [ ] INSERT a `messages` row via service_role psql → Go receives the webhook within ~1s → handler returns 200 → `slog` shows the decision-tree outcome.
- [ ] Duplicate INSERT (same UUID via psql COPY or a repeated `INSERT ... ON CONFLICT DO NOTHING`) replayed to the handler returns 200 without a second FCM dispatch.

---

## 6. Test Strategy

### Unit tests (new files)

#### `internal/notification/webhook_test.go` (new)

Test `verifyWebhookSignature` (package-level function):

| Test | Description |
|---|---|
| `TestVerifyWebhookSignature_Valid` | Compute correct HMAC manually; assert returns `true`. |
| `TestVerifyWebhookSignature_WrongSecret` | Compute HMAC with different key; assert `false`. |
| `TestVerifyWebhookSignature_TamperedBody` | Correct key, body differs by one byte; assert `false`. |
| `TestVerifyWebhookSignature_EmptySecret` | Empty key; non-panicking; returns `false` for any non-empty signature. |
| `TestVerifyWebhookSignature_ConstantTime` | Trivially asserts the function doesn't short-circuit on first-byte mismatch (structural test: two HMAC values that share a prefix but differ — function must return `false`). |

Test `MessageIDCache`:

| Test | Description |
|---|---|
| `TestMessageIDCache_ContainsAfterAdd` | Add then Contains → `true`. |
| `TestMessageIDCache_NotContainsBefore` | Contains on empty cache → `false`. |
| `TestMessageIDCache_EvictionHalf` | Fill to cap+1; oldest entries are evicted; newest entries still present. |
| `TestMessageIDCache_Concurrent` | 10 goroutines Add + Contains concurrently; no data race (run with `-race`). |

Test `HandleNewMessageWebhook` with a fake presence checker and fake repo:

| Test | Description |
|---|---|
| `TestHandleWebhook_IdempotentReplay` | Pre-seed cache; call twice; `pusher.SendToTokens` called 0 times. |
| `TestHandleWebhook_PresenceTrue_SkipFCM` | `fakePresence.IsPresent = true`; assert pusher not called. |
| `TestHandleWebhook_LastSeenRecent_SkipFCM` | `IsPresent=false`; `repo.GetLastSeenAt = now-30s`; assert pusher not called. |
| `TestHandleWebhook_NoTokens_SkipFCM` | `IsPresent=false`, `last_seen=zero`, `TokensForUser=[]`; assert pusher not called. |
| `TestHandleWebhook_Dispatch` | All checks pass, tokens=["tok1"]; assert `pusher.SendToTokens` called with deeplink containing `conversation_id` and `message_id`. |
| `TestHandleWebhook_PresenceError_FailOpen` | `IsPresent` returns error; assert FCM still dispatched (fail-open). |

#### `internal/supabase/client_test.go` additions

Following the existing pattern in the B2 test file (httptest server + fake response):

| Test | Description |
|---|---|
| `TestIsPresent_True` | Fake server returns `[{"joined_at":"..."}]`; assert `true, nil`. |
| `TestIsPresent_False` | Fake server returns `[]`; assert `false, nil`. |
| `TestIsPresent_ServerError` | Fake server returns 500; assert `false, err`. |
| `TestIsPresent_Headers` | Assert `apikey`, `Authorization: Bearer`, and `Accept: application/json` headers sent. |
| `TestIsPresent_URLParams` | Assert `user_id=eq.`, `conversation_id=eq.`, `joined_at=gte.` in request URL. |
| `TestGetConversationParticipants_TwoRows` | Fake server returns 2 rows; assert length 2 and correct UUIDs. |
| `TestGetConversationParticipants_Empty` | Fake server returns `[]`; assert length 0, nil error. |

#### `cmd/supabase-setup/main_test.go` (new, minimal)

A single unit test that verifies `updateVaultSecret` returns the correct error when the named row is missing (`sql.ErrNoRows` path), using a `sqlmock` or an in-process test database stub. If `sqlmock` is not in `go.sum`, use the `lib/pq` internal test pattern of connecting to a locally-available PG via `DATABASE_URL` env and skipping if absent. Mark with `t.Skip("requires SUPABASE_DB_URL")` so CI doesn't fail when the var is absent.

### Integration tests

Repository methods (`PGRepository.GetLastSeenAt`) stay integration-level — no `dockertest` in `go.sum`. Coverage lives in the docker smoke (step 7 below).

### Existing tests must remain green

`go test ./internal/{auth,user,admin,outbox,notification,supabase}/... -race -count=1` must pass after the `notification.NewService` and `notification.NewHandler` signature changes. The `Service` mock/fakes used in other packages (if any) need the new `PresenceChecker` and `*MessageIDCache` args. A `fakePresenceChecker` (implements `IsPresent` returning `false, nil`) must be provided where needed.

---

## 7. Smoke Test

All commands run against `docker compose up --build`. Supabase migrations must have been applied (`supabase db push --linked`) and `cmd/supabase-setup` must have run before the smoke.

### Step 0: Pre-smoke setup

```bash
# 1. Apply Supabase migrations (from repo root, with SUPABASE_ACCESS_TOKEN set):
supabase link --project-ref zhuqlquisogwhnlpnrwx
supabase db push --linked

# 2. Run supabase-setup to push real Vault values:
SUPABASE_DB_URL="postgres://postgres:$DB_PASS@db.zhuqlquisogwhnlpnrwx.supabase.co:5432/postgres" \
SUPABASE_WEBHOOK_SECRET="$WEBHOOK_SECRET" \
SUPABASE_WEBHOOK_URL="https://<ngrok-or-api-host>/internal/webhooks/supabase/new-message" \
go run ./cmd/supabase-setup

# Verify Vault values written:
psql "$SUPABASE_DB_URL" -c \
  "SELECT name, length(decrypted_secret) AS secret_len FROM vault.decrypted_secrets WHERE name LIKE 'pairly_%';"
# Expected: two rows with secret_len > 0 and != length('PLACEHOLDER_REPLACE_VIA_SUPABASE_SETUP')

# 3. Start the API with the new env vars:
docker compose up --build -d api
```

### Step 1: Verify route exists and HMAC is enforced

```bash
# Should return 401 (no signature):
curl -s -o /dev/null -w "%{http_code}" \
  -X POST http://localhost:8080/internal/webhooks/supabase/new-message \
  -H "Content-Type: application/json" \
  -d '{"event":"message.new"}'
# Expected: 401

# Should return 200 (valid HMAC).
# Compute the HMAC outside Go for test purposes:
BODY='{"event":"message.new","message_id":"00000000-0000-0000-0000-000000000001","conversation_id":"00000000-0000-0000-0000-000000000002","sender_id":"00000000-0000-0000-0000-000000000003","recipient_id":"00000000-0000-0000-0000-000000000004","kind":"text","created_at":"2026-05-26T12:00:00Z"}'
SIG=$(echo -n "$BODY" | openssl dgst -sha256 -hmac "$WEBHOOK_SECRET" | awk '{print $2}')
curl -s -o /dev/null -w "%{http_code}" \
  -X POST http://localhost:8080/internal/webhooks/supabase/new-message \
  -H "Content-Type: application/json" \
  -H "X-Pairly-Signature: $SIG" \
  -H "X-Pairly-Event: message.new" \
  -d "$BODY"
# Expected: 200
```

### Step 2: Trigger-driven end-to-end

```bash
# Note: the messages INSERT predicate is still WITH CHECK (false) for authenticated users
# (B5 replaces it). Service_role bypasses RLS entirely. Use service_role psql.

# a) Ensure at least one conversation and two chat_participants rows exist.
#    (Either from an earlier B2 smoke or insert manually.)
CONV_ID="11111111-1111-1111-1111-111111111111"
USER_A="aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"
USER_B="bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"

# Insert prerequisite rows via service_role (psql or PostgREST service_role header):
psql "$SUPABASE_DB_URL" <<SQL
  INSERT INTO chat_users (id, display_name, verified_gender)
  VALUES ('$USER_A', 'Smoke A', 'unverified'), ('$USER_B', 'Smoke B', 'unverified')
  ON CONFLICT (id) DO NOTHING;

  INSERT INTO conversations (id, kind, source_id)
  VALUES ('$CONV_ID', 'dm', gen_random_uuid())
  ON CONFLICT (id) DO NOTHING;

  INSERT INTO chat_participants (conversation_id, user_id)
  VALUES ('$CONV_ID', '$USER_A'), ('$CONV_ID', '$USER_B')
  ON CONFLICT DO NOTHING;
SQL

# b) Insert a messages row via service_role. Trigger fires automatically.
MSG_ID=$(uuidgen | tr '[:upper:]' '[:lower:]')
psql "$SUPABASE_DB_URL" <<SQL
  INSERT INTO messages (id, conversation_id, sender_id, kind, body)
  VALUES ('$MSG_ID', '$CONV_ID', '$USER_A', 'text', 'b3-smoke-test');
SQL

# c) Observe Go API logs (within ~2s):
docker compose logs api --tail=20 | grep -E "webhook|message_id|recipient|FCM|push"
# Expected log lines (order varies):
#   level=INFO ... msg="webhook" message_id=<uuid> ...
#   OR msg="recipient has no device tokens, skipping FCM" (expected for smoke users with no tokens)
# Either way, no "HMAC mismatch" or "500" in logs.
```

### Step 3: Idempotency test

```bash
# POST the same message_id twice via curl (reuses $BODY and $SIG from Step 1).
for i in 1 2; do
  curl -s -o /dev/null -w "attempt $i: %{http_code}\n" \
    -X POST http://localhost:8080/internal/webhooks/supabase/new-message \
    -H "Content-Type: application/json" \
    -H "X-Pairly-Signature: $SIG" \
    -H "X-Pairly-Event: message.new" \
    -d "$BODY"
done
# Expected:
#   attempt 1: 200
#   attempt 2: 200
# Logs show "idempotency cache hit" on attempt 2.
```

### Step 4: `cmd/supabase-setup` idempotency

```bash
# Run supabase-setup twice; second run must exit 0:
for i in 1 2; do
  SUPABASE_DB_URL="$SUPABASE_DB_URL" \
  SUPABASE_WEBHOOK_SECRET="$WEBHOOK_SECRET" \
  SUPABASE_WEBHOOK_URL="$WEBHOOK_URL" \
  go run ./cmd/supabase-setup
  echo "Run $i exit code: $?"
done
# Expected: both exits 0, second run logs "vault secret updated" with same secret_len.
```

### Step 5: Cleanup

```bash
psql "$SUPABASE_DB_URL" <<SQL
  DELETE FROM messages WHERE conversation_id = '$CONV_ID';
  DELETE FROM chat_participants WHERE conversation_id = '$CONV_ID';
  DELETE FROM conversations WHERE id = '$CONV_ID';
  DELETE FROM chat_users WHERE id IN ('$USER_A', '$USER_B');
SQL
```

---

## 8. Open Questions

### OQ-1: `vault.update_secret` API availability (resolved by spec choice)

The design §G.3 shows raw `UPDATE vault.secrets SET secret = $1 WHERE name = ?`. Supabase's actual Vault API exposes a PL/pgSQL helper `vault.update_secret(secret_id uuid, new_secret text)`. This spec uses the helper (Step 1: lookup id by name; Step 2: call `vault.update_secret`). **Forge must verify this function exists** by running `\df vault.update_secret` in `psql "$SUPABASE_DB_URL"` before implementing. If it does not exist (older Supabase project), fall back to:

```sql
UPDATE vault.secrets
SET secret = pgsodium.crypto_aead_det_encrypt(
    convert_to($newValue, 'utf8'),
    convert_to($name, 'utf8'),  -- additional data = name
    (SELECT key_id FROM pgsodium.valid_key LIMIT 1),
    NULL
)
WHERE name = $name;
```

### OQ-2: `pg_net.http_post` signature on hosted Supabase

The SQL trigger uses `net.http_post(url, body, headers, timeout_milliseconds)`. The schema prefix `net.` is correct for the hosted Supabase `pg_net` extension (verified by published Supabase docs). If Forge sees `ERROR: function net.http_post does not exist`, the extension may need `SET search_path = net, public;` inside the function. The `CREATE EXTENSION IF NOT EXISTS pg_net` in the migration ensures the extension is present; the schema search path is the only variable.

### OQ-3: Idempotency LRU — multi-instance gap

The in-memory `MessageIDCache` is per-process. If two Go API instances run concurrently (not the v1 deployment profile), both receive the same webhook and both deliver FCM — double push. This is acknowledged in design §J.1 (row 9) and the deferred ledger. Forge does NOT need to fix this; the spec calls it out for completeness.

### OQ-4: `last_seen_at` threshold (90s vs 30s)

The design §E.6 step 4 says "90 seconds". The B3 scope description in the prompt says "30s". The authoritative source is the design doc (§E.6 is the canonical decision). **This spec uses 90 seconds.** Forge should not use 30s.

### OQ-5: Notification feed row on push-skip branches

The spec inserts a `notifications` feed row (step 5 of `HandleNewMessageWebhook`) only on the dispatch path. On skip paths (presence, last_seen, no tokens), the in-app feed row is NOT written. This is intentional: if the recipient is present or recently active, they see the message via Realtime and don't need a redundant feed row. If they have no device tokens, writing a feed row is still useful (they'll see it next time they open the notifications screen). Forge should clarify: **feed row is written on the no-tokens path even though FCM is skipped**. The spec above handles this correctly (step 4 `return nil` without creating a feed row — but Forge should reconsider and add the `Create` call before the token count check, returning before FCM but after the feed row write). This is the only place the spec is deliberately left as a judgment call for Forge.

### OQ-6: `json_build_object` vs `jsonb_build_object` in trigger

The trigger uses `json_build_object(...)::text` to produce the webhook body. PostgREST expects `jsonb` in `net.http_post(body := ...)`. The trigger casts `v_body::jsonb` for the `net.http_post` body argument. However, the HMAC is computed on `v_body::text` (the compact JSON string). The string produced by `json_build_object` may include spaces; using `jsonb_build_object(...)::text` removes whitespace. **Forge must use `jsonb_build_object(...)::text` for `v_body` to ensure compact output**. The spec shows `json_build_object` for readability but Forge must substitute `jsonb_build_object`.

---

## 9. Handoff to Forge

**Implement in this order** (topological; earlier steps unblock later ones):

1. **Config** — `internal/config/config.go` + `.env.example` (three new vars, all required).
2. **Supabase migrations** — both `.sql` files in `supabase/migrations/` and their down counterparts in `supabase/down-migrations/`.
3. **`cmd/supabase-setup/main.go`** — new binary; verify `vault.update_secret` function exists first (OQ-1).
4. **`internal/notification/model.go`** — add `SupabaseMessageWebhookPayload` + `MessageIDCache` (no external dep; hand-rolled).
5. **`internal/notification/repository.go`** — add `GetLastSeenAt` to interface + `PGRepository` impl.
6. **`internal/supabase/client.go`** — add `IsPresent` + `GetConversationParticipants`.
7. **`internal/notification/service.go`** — update `NewService` signature (add `PresenceChecker` + `*MessageIDCache`); add `HandleNewMessageWebhook`.
8. **`internal/notification/handler.go`** — update `NewHandler` (add `webhookSecret`); add `RegisterWebhook` + `supabaseNewMessageWebhook` + `verifyWebhookSignature`.
9. **`cmd/api/main.go`** — update `notification.NewService` call + `notification.NewHandler` call + `wireRoutes` call.
10. **Tests** — `internal/notification/webhook_test.go`, additions to `internal/supabase/client_test.go`.
11. **Verify** — `go build ./... && go vet ./... && go test ./internal/{notification,supabase}/... -race -count=1`.
12. **Apply migrations + run supabase-setup** — `supabase db push --linked` then `go run ./cmd/supabase-setup`.
13. **Docker smoke** — steps 1–5 from §7.

**Files to change / create:**

| File | Action |
|---|---|
| `supabase/migrations/20260526000001_webhook_vault_placeholders.sql` | Create |
| `supabase/migrations/20260526000002_message_webhook_trigger.sql` | Create |
| `supabase/down-migrations/20260526000001_webhook_vault_placeholders_down.sql` | Create |
| `supabase/down-migrations/20260526000002_message_webhook_trigger_down.sql` | Create |
| `cmd/supabase-setup/main.go` | Create |
| `internal/config/config.go` | Modify (3 new fields + load logic) |
| `.env.example` | Modify (3 new vars) |
| `internal/notification/model.go` | Modify (add DTO + MessageIDCache) |
| `internal/notification/repository.go` | Modify (add GetLastSeenAt to interface + impl) |
| `internal/notification/service.go` | Modify (new constructor signature + HandleNewMessageWebhook) |
| `internal/notification/handler.go` | Modify (new constructor arg + RegisterWebhook + webhook handler) |
| `internal/supabase/client.go` | Modify (IsPresent + GetConversationParticipants) |
| `cmd/api/main.go` | Modify (NewService + NewHandler + RegisterWebhook wiring) |
| `internal/notification/webhook_test.go` | Create |
| `internal/supabase/client_test.go` | Modify (add IsPresent + GetConversationParticipants tests) |

**No new Go module dependencies required.** `lib/pq` is already in `go.mod`. All crypto packages (`crypto/hmac`, `crypto/sha256`, `crypto/subtle`, `encoding/hex`) are Go stdlib.
