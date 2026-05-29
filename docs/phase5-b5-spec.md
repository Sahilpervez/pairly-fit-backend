# Phase 5 — B5 Match → Conversation Provisioning (DM): Implementation Spec

**Status:** ready for Forge
**Design source:** `docs/phase5-supabase-chat-design.md` §B.3 (event catalogue), §B.6.1 (call site map), §C.2 (RLS), §C.3 (Realtime), §H (file map), §I.2 seq diagrams 5 + 8, §J.2 #3 (v2 RLS predicate), §K-B5
**Author:** Quill
**Date:** 2026-05-28

---

## 1. Purpose and Scope

B5 closes the loop between a mutual swipe and an active Supabase chat conversation. When two users match, the Go API must atomically enqueue a `conversation.create.dm` outbox event; the worker turns that event into a live Supabase `conversations` row + two `chat_participants` rows. When a user unmatches, a `conversation.archive` event propagates the soft-delete to Supabase.

B5 also flips the single remaining `WITH CHECK (false)` placeholder — the `messages` INSERT RLS policy — to the full v2 (group-chat-ready) `NOT EXISTS` predicate, and adds `messages` to the `supabase_realtime` publication so Realtime delivery actually works.

Deliverable groups:

1. **Supabase client methods** — `CreateConversationDM` and `ArchiveConversation` on `*supabase.Client`.
2. **Supabase migration: Postgres RPC** — `provision_dm_conversation(conv_id, match_id, user_a, user_b)` SECURITY DEFINER function; called by the worker to INSERT `conversations` + 2 `chat_participants` atomically.
3. **Supabase migration: Realtime publication** — adds `messages` to `supabase_realtime` publication.
4. **Supabase migration: messages INSERT RLS** — replaces `messages_insert_placeholder` with the v2 `NOT EXISTS` predicate.
5. **Outbox dispatchers** — `ConversationCreateDMPayload`, `ConversationArchivePayload`, `NewConversationCreateDMHandler`, `NewConversationArchiveHandler`; extend `SupabaseRestClient` interface.
6. **Discovery producer** — consumer-local `OutboxEnqueuer` interface; `CreateMatchWithOutbox` transactional repo method; `Swipe` enqueues `conversation.create.dm`; `SwipeResponse` gains `ConversationID *uuid.UUID`.
7. **Match producer** — consumer-local `OutboxEnqueuer` interface; `NewService` gains the enqueuer; `Unmatch` becomes transactional and enqueues `conversation.archive`.
8. **Wiring** — `cmd/api/main.go` injects `outboxSvc` + `database` into `discovery.NewService` and `match.NewService`; `cmd/worker/main.go` registers the two new handlers.

**Out of scope for B5:**
- B6 `conversation.create.coach_dm` and `booking.Service` wiring.
- B7 `chat_presence` table and FCM presence filter.
- B8 legacy `internal/chat/` removal.
- Booking-close → archive (`§J.2 #1` resolved for B6; `§J open question` explicitly deferred).
- Group chats, mute, message editing, message soft-deletion.
- Block/unblock outbox events (`block.upsert`, `block.delete`) — separate later sub-phase.

---

## 2. File-by-File Spec

---

### Group 1: Supabase Migrations

Migration timestamp prefix: `20260528`. Three separate SQL files, each paired with a down migration under `supabase/down-migrations/`.

---

#### `supabase/migrations/20260528000001_provision_dm_rpc.sql` (new)

**Purpose:** Create the `provision_dm_conversation` Postgres RPC function. This is the atomic mechanism the worker uses to INSERT one `conversations` row and two `chat_participants` rows in a single network round-trip to Supabase PostgREST.

**Why an RPC instead of sequenced REST calls:**
PostgREST does not expose multi-statement transactions over REST. Three sequenced `POST /rest/v1/...` calls are not atomic — if the process crashes between the `conversations` INSERT and one of the `chat_participants` INSERTs, the conversation is partially provisioned. A SECURITY DEFINER Postgres function executes inside a single database transaction, giving us atomicity with one network round-trip. The function is also idempotent: `ON CONFLICT DO NOTHING` on both target tables means replaying the event is a no-op.

**FK ordering dependency (self-healing via retry — do NOT swallow the error):**
`chat_participants.user_id` has an FK to `chat_users(id)` (see `20260525000001_chat_schema_baseline.sql:68`). Both users must already be mirrored into `chat_users` before this RPC can insert their participant rows. In practice both `user.upsert` events are enqueued at login (before either user can swipe), and the outbox drains FIFO, so by the time `conversation.create.dm` is processed both mirror rows exist. But if a mirror row is still pending, the RPC fails with a foreign-key violation. This is the CORRECT behavior: `NewConversationCreateDMHandler` must **return** that error so the outbox marks the row for retry — the exponential backoff will re-attempt after the `user.upsert` drains, and idempotency makes the eventual success clean. The handler must NOT swallow/ignore the FK error, and Forge must NOT weaken or drop the FK to "fix" it.

```sql
-- supabase/migrations/20260528000001_provision_dm_rpc.sql
-- Creates provision_dm_conversation(), a SECURITY DEFINER RPC called by the
-- outbox worker to atomically insert one conversations row + two chat_participants
-- rows for a DM conversation. Called via PostgREST RPC:
--   POST /rest/v1/rpc/provision_dm_conversation
--   Headers: apikey: service_role, Authorization: Bearer service_role
--   Body: { "p_conv_id": uuid, "p_match_id": uuid, "p_user_a": uuid, "p_user_b": uuid }
--
-- Idempotency: both INSERTs use ON CONFLICT DO NOTHING, keyed on the PRIMARY KEY /
-- UNIQUE constraints established in 20260525000001_chat_schema_baseline.sql.
--   conversations: PRIMARY KEY (id) + UNIQUE (kind, source_id)
--   chat_participants: PRIMARY KEY (conversation_id, user_id)
-- Re-applying the same event is a no-op. See §B.3 idempotency strategy.

CREATE OR REPLACE FUNCTION provision_dm_conversation(
  p_conv_id  UUID,
  p_match_id UUID,
  p_user_a   UUID,
  p_user_b   UUID
) RETURNS VOID
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = public
AS $$
BEGIN
  -- Insert the conversation row. ON CONFLICT on (id) means retries are no-ops.
  -- The UNIQUE (kind, source_id) constraint provides a second idempotency guard.
  INSERT INTO conversations (id, kind, source_id)
  VALUES (p_conv_id, 'dm', p_match_id)
  ON CONFLICT DO NOTHING;

  -- Insert participant A.
  INSERT INTO chat_participants (conversation_id, user_id)
  VALUES (p_conv_id, p_user_a)
  ON CONFLICT DO NOTHING;

  -- Insert participant B.
  INSERT INTO chat_participants (conversation_id, user_id)
  VALUES (p_conv_id, p_user_b)
  ON CONFLICT DO NOTHING;
END;
$$;

-- Lock the RPC to service_role ONLY. The function is SECURITY DEFINER, so it
-- runs with the owner's full access to conversations + chat_participants and
-- bypasses RLS. The ONLY caller is cmd/worker, which authenticates with the
-- service_role key. Granting authenticated/anon would let any user with a valid
-- Supabase JWT forge conversations or insert themselves as a participant in any
-- conversation — a privilege-escalation hole.
--
-- IMPORTANT (verified empirically on the hosted project during B5 smoke):
-- REVOKE … FROM PUBLIC is NOT sufficient on Supabase. Supabase ships
-- ALTER DEFAULT PRIVILEGES that explicitly GRANT EXECUTE to `anon` and
-- `authenticated` on every function created in the public schema. Those are
-- direct role grants, not part of PUBLIC, so they survive a REVOKE FROM PUBLIC.
-- They must be revoked by name.
REVOKE EXECUTE ON FUNCTION provision_dm_conversation(UUID, UUID, UUID, UUID) FROM PUBLIC, anon, authenticated;
GRANT EXECUTE ON FUNCTION provision_dm_conversation(UUID, UUID, UUID, UUID) TO service_role;
```

**Down migration** (`supabase/down-migrations/20260528000001_provision_dm_rpc_down.sql`):
```sql
DROP FUNCTION IF EXISTS provision_dm_conversation(UUID, UUID, UUID, UUID);
```

---

#### `supabase/migrations/20260528000002_realtime_publication.sql` (new)

**Purpose:** Add `messages` to the `supabase_realtime` publication so Realtime WebSocket subscribers receive INSERT events. Without this, `mobile → INSERT messages → Realtime` is completely silent; the B5 end-to-end smoke test cannot pass.

Note: `message_reads` and `chat_presence` are referenced in the design (§C.3) but `chat_presence` is a B7 deliverable and `message_reads` can also be added here. The design §C.3 text adds all three at once. However, the B5 design §K only requires `messages`. To keep blast radius small, add only `messages` now; `message_reads` and `chat_presence` join in B7.

```sql
-- supabase/migrations/20260528000002_realtime_publication.sql
-- Adds `messages` to the supabase_realtime publication so Realtime WS
-- subscribers receive row-change events for new messages.
--
-- Design §C.3: messages, message_reads, chat_presence all belong in the
-- publication. messages is the B5 prerequisite; the other two land in B7.

ALTER PUBLICATION supabase_realtime ADD TABLE messages;
```

**Down migration** (`supabase/down-migrations/20260528000002_realtime_publication_down.sql`):
```sql
ALTER PUBLICATION supabase_realtime DROP TABLE messages;
```

---

#### `supabase/migrations/20260528000003_messages_insert_rls_v2.sql` (new)

**Purpose:** Replace the `messages_insert_placeholder` policy (which blocks all inserts) with the full v2 (group-chat-ready) `NOT EXISTS` predicate per §J.2 #3.

The v1 form would use `other_participant_id(conv_id, me)` — a LIMIT-1 lookup that assumes exactly 2 participants. This is explicitly ruled out (§J.2 #3 resolved). The v2 form uses `NOT EXISTS (SELECT 1 FROM chat_participants p WHERE ...)`, which works for N participants without a future migration.

```sql
-- supabase/migrations/20260528000003_messages_insert_rls_v2.sql
-- Replaces the B1 placeholder messages INSERT policy (WITH CHECK (false)) with
-- the full v2 group-chat-ready predicate per §J.2 #3 (resolved 2026-05-25).
--
-- v2 predicate (NOT EXISTS form):
--   sender_id = auth.uid()                                   -- caller is the sender
--   AND chat_is_participant(conversation_id, auth.uid())     -- caller is a participant
--   AND chat_user_active(auth.uid())                         -- caller not banned/deleted
--   AND NOT EXISTS (                                         -- no blocked pair
--       SELECT 1 FROM chat_participants p
--       WHERE p.conversation_id = messages.conversation_id
--         AND p.user_id <> auth.uid()::uuid
--         AND chat_blocked_either(auth.uid()::uuid, p.user_id)
--   )
--
-- NOTE: RLS WITH CHECK expressions have NO access to NEW/OLD (that is trigger /
-- rule syntax). The proposed row's columns are referenced by the table name:
-- `messages.conversation_id`. Inside the subquery a bare `conversation_id` would
-- bind to the inner alias `p`, so it MUST be qualified as `messages.conversation_id`.
--
-- The NOT EXISTS form handles N participants natively; no migration required
-- when group chats land. The other_participant_id() helper (created in
-- 20260525000001_chat_schema_baseline.sql) is retained for non-RLS uses
-- (e.g. webhook SQL: fn_notify_new_message resolves the recipient via a
-- similar inline query). See design §C.2 and §J.2 #3.

-- Drop the placeholder installed in B1.
DROP POLICY IF EXISTS "messages_insert_placeholder" ON messages;

-- Create the production INSERT policy.
CREATE POLICY "messages_insert_v2" ON messages
  FOR INSERT WITH CHECK (
    sender_id = auth.uid()::uuid
    AND chat_is_participant(conversation_id, auth.uid()::uuid)
    AND chat_user_active(auth.uid()::uuid)
    AND NOT EXISTS (
      SELECT 1
      FROM chat_participants p
      WHERE p.conversation_id = messages.conversation_id
        AND p.user_id <> auth.uid()::uuid
        AND chat_blocked_either(auth.uid()::uuid, p.user_id)
    )
  );
```

**Down migration** (`supabase/down-migrations/20260528000003_messages_insert_rls_v2_down.sql`):
```sql
-- Restore the B1 placeholder so messages go back to being unwriteable.
DROP POLICY IF EXISTS "messages_insert_v2" ON messages;
CREATE POLICY "messages_insert_placeholder" ON messages
  FOR INSERT WITH CHECK (false);
```

---

### Group 2: Supabase Client Methods

---

#### `internal/supabase/client.go` (modify)

Add two new methods: `CreateConversationDM` and `ArchiveConversation`.

**`CreateConversationDM(ctx context.Context, payload ConversationCreateDMPayload) error`**

Calls the PostgREST RPC endpoint for `provision_dm_conversation`. This gives atomicity: one HTTP round-trip, one Postgres transaction, three INSERTs.

```
POST {baseURL}/rest/v1/rpc/provision_dm_conversation
Headers:
  apikey: service_role
  Authorization: Bearer service_role
  Content-Type: application/json
Body:
  {
    "p_conv_id":  "<conversation_id>",
    "p_match_id": "<match_id>",
    "p_user_a":   "<user_a_id>",
    "p_user_b":   "<user_b_id>"
  }
```

The function returns VOID; PostgREST returns HTTP 204. Treat any `2xx` as success. `4xx` and `5xx` are errors; the outbox will retry.

Note: the payload type `ConversationCreateDMPayload` is defined in `internal/outbox/dispatchers.go` (consumer-local to outbox). The supabase client does NOT import internal/outbox. Instead, the worker dispatcher passes the payload fields as individual arguments, OR the dispatcher calls a method on `SupabaseRestClient` whose signature takes the outbox-local payload type. Looking at the existing pattern: `UpsertChatUser` accepts `outbox.UserUpsertPayload` — the supabase package already imports internal/outbox for that. Maintain the same pattern: `CreateConversationDM` accepts `outbox.ConversationCreateDMPayload` (defined in Group 3 below). The import already exists.

**`ArchiveConversation(ctx context.Context, conversationID uuid.UUID) error`**

PATCH `conversations` where `id=eq.<uuid>`, setting `deleted_at=NOW()`.

```
PATCH {baseURL}/rest/v1/conversations?id=eq.<conversationID>
Headers:
  apikey: service_role
  Authorization: Bearer service_role
  Content-Type: application/json
  Prefer: return=minimal
Body:
  { "deleted_at": "<now UTC>" }
```

Idempotent: a row that already has `deleted_at` set just gets the same value written again. Returns `204` on success. Error handling same as `SoftDeleteChatUser`.

---

### Group 3: Outbox Dispatchers

---

#### `internal/outbox/dispatchers.go` (modify)

**Payload structs (add after `UserDeletePayload`):**

```go
// ConversationCreateDMPayload is the payload for conversation.create.dm.
// Producer: discovery.Service mutual-match path (Swipe).
// Worker action: call provision_dm_conversation() RPC on Supabase.
type ConversationCreateDMPayload struct {
    ConversationID uuid.UUID `json:"conversation_id"`
    MatchID        uuid.UUID `json:"match_id"`
    UserAID        uuid.UUID `json:"user_a_id"`
    UserBID        uuid.UUID `json:"user_b_id"`
    CreatedAt      time.Time `json:"created_at"`
}

// ConversationArchivePayload is the payload for conversation.archive.
// Producer: match.Service.Unmatch.
// Worker action: PATCH conversations SET deleted_at=now() WHERE id=?
type ConversationArchivePayload struct {
    ConversationID uuid.UUID `json:"conversation_id"`
    Reason         string    `json:"reason"` // "unmatched" | "booking_closed"
}
```

**Handler constructors (add after `NewUserDeleteHandler`):**

```go
// NewConversationCreateDMHandler returns an EventHandler that provisions a DM
// conversation in Supabase via the provision_dm_conversation() RPC. The operation
// is idempotent: ON CONFLICT DO NOTHING inside the RPC means retries are no-ops.
func NewConversationCreateDMHandler(client SupabaseRestClient) EventHandler {
    return func(ctx context.Context, event Outbox) error {
        var payload ConversationCreateDMPayload
        if err := UnmarshalPayload(event.Payload, &payload); err != nil {
            return fmt.Errorf("conversation.create.dm unmarshal: %w", err)
        }
        return client.CreateConversationDM(ctx, payload)
    }
}

// NewConversationArchiveHandler returns an EventHandler that archives a conversation
// in Supabase by setting deleted_at. The operation is naturally idempotent —
// updating deleted_at on an already-archived row is a no-op semantically.
func NewConversationArchiveHandler(client SupabaseRestClient) EventHandler {
    return func(ctx context.Context, event Outbox) error {
        var payload ConversationArchivePayload
        if err := UnmarshalPayload(event.Payload, &payload); err != nil {
            return fmt.Errorf("conversation.archive unmarshal: %w", err)
        }
        return client.ArchiveConversation(ctx, payload.ConversationID)
    }
}
```

**`SupabaseRestClient` interface extension (extend existing interface):**

Add two methods to the interface that currently has `UpsertChatUser` and `SoftDeleteChatUser`:

```go
type SupabaseRestClient interface {
    UpsertChatUser(ctx context.Context, payload UserUpsertPayload) error
    SoftDeleteChatUser(ctx context.Context, userID uuid.UUID) error
    CreateConversationDM(ctx context.Context, payload ConversationCreateDMPayload) error
    ArchiveConversation(ctx context.Context, conversationID uuid.UUID) error
}
```

`*supabase.Client` satisfies this interface structurally (no explicit assertion needed — the pattern matches existing code). The compile-time guard `var _ SupabaseRestClient = (*supabase.Client)(nil)` would create an import cycle, so omit it, consistent with B4 pattern.

---

### Group 4: Discovery Producer

---

#### `internal/discovery/service.go` (modify)

**Add consumer-local `OutboxEnqueuer` interface** (at package level, near the top, alongside `UserRepository` and `MatchNotifier`):

```go
// OutboxEnqueuer is the consumer-local interface for enqueueing outbox events
// atomically within an existing database transaction.
// *outbox.Service satisfies this interface structurally.
type OutboxEnqueuer interface {
    Enqueue(ctx context.Context, tx *gorm.DB, eventType string, aggregateID uuid.UUID, payload any) error
}
```

Import `gorm.io/gorm` (already a transitive dependency of the package via `repository.go`; confirm it's in the file-level imports).

**Extend `Service` struct:** add `enqueuer OutboxEnqueuer` field.

**Extend `NewService` signature:**

```go
func NewService(
    repo      DiscoveryRepository,
    userRepo  UserRepository,
    matchRepo MatchNotifier,
    enqueuer  OutboxEnqueuer,
    cfg       *config.Config,
) *Service
```

The existing call sites in `cmd/api/main.go` pass a `*outbox.Service` (which satisfies `OutboxEnqueuer` structurally).

**Modify `Swipe` mutual-match block (currently lines 300–338):**

Replace the existing `CreateMatch` + `CreateConversation` sequence with a call to the new `CreateMatchWithOutbox` repo method, then notify. The `conversation_id` is allocated BEFORE the transaction (same allocation point as today — line 326 `conv.ID = uuid.New()`). The `SwipeResponse` gains `ConversationID`.

The rewritten mutual-match block (conceptual; Forge writes the exact code):

```
1. convID := uuid.New()  // allocate before the txn — same as today
2. err := s.repo.CreateMatchWithOutbox(ctx, match, conv, ConversationCreateDMPayload{...}, s.enqueuer)
3. if err != nil { return nil, err }
4. s.matchRepo.NotifyMatch(...)
5. return &SwipeResponse{Matched: true, MatchID: &match.ID, ConversationID: &convID}, nil
```

The `conv.ID` is set to `convID` before passing to `CreateMatchWithOutbox`.

**Nil-enqueuer guard:** If `s.enqueuer == nil`, Swipe falls back to the original non-transactional path (no outbox row). This is the same soft-fail pattern used by `s.matchRepo` (checked at line 333 today). Acceptable for tests that don't inject an enqueuer.

---

#### `internal/discovery/repository.go` (modify)

**Add `CreateMatchWithOutbox` to `DiscoveryRepository` interface:**

```go
CreateMatchWithOutbox(
    ctx      context.Context,
    match    *Match,
    conv     *Conversation,
    payload  ConversationCreateDMPayload,
    enqueuer OutboxEnqueuer,
) error
```

Note: `ConversationCreateDMPayload` is defined in `internal/outbox/dispatchers.go`. The discovery package already has no import of outbox. To avoid a new import, define the payload inline — but that creates a type-duplication risk. Preferred approach: define a minimal `DMConvPayload` type locally in `internal/discovery/repository.go` that mirrors only the fields needed (same fields as `outbox.ConversationCreateDMPayload`). This is consistent with the consumer-local interface pattern used everywhere in the repo. The dispatcher's `NewConversationCreateDMHandler` accepts `outbox.ConversationCreateDMPayload`; the discovery repo constructs an `outbox.ConversationCreateDMPayload` when it calls `enqueuer.Enqueue`, marshalling the fields at the boundary.

Actually: `enqueuer.Enqueue` accepts `payload any` — the outbox service marshals it to JSON. So the discovery repo calls:

```go
enqueuer.Enqueue(ctx, tx, "conversation.create.dm", conv.ID, outbox.ConversationCreateDMPayload{...})
```

This DOES require `internal/discovery` to import `internal/outbox`. That is a new import. Check for cycles: `outbox` imports nothing from `discovery` (verified — outbox only imports standard lib + uuid + gorm). The import is safe. Use `outbox.ConversationCreateDMPayload` directly in the `PGRepository.CreateMatchWithOutbox` body. The `DiscoveryRepository` interface method signature takes `payload any` to avoid leaking the concrete type into the interface, and calls enqueuer inline.

Revised interface signature (cleaner, no outbox import in the interface):

```go
CreateMatchWithOutbox(
    ctx      context.Context,
    match    *Match,
    conv     *Conversation,
    enqueuer OutboxEnqueuer,
    userAID  uuid.UUID,
    userBID  uuid.UUID,
) error
```

The implementation constructs the payload internally from `match.ID`, `conv.ID`, `userAID`, `userBID`, `time.Now()`.

**`PGRepository.CreateMatchWithOutbox` implementation:**

```go
func (r *PGRepository) CreateMatchWithOutbox(
    ctx      context.Context,
    match    *Match,
    conv     *Conversation,
    enqueuer OutboxEnqueuer,
    userAID  uuid.UUID,
    userBID  uuid.UUID,
) error {
    return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
        // 1. Insert match row.
        if err := tx.Create(match).Error; err != nil {
            return err
        }
        // 2. Insert legacy local conversations row (kept until B8).
        if err := tx.Create(conv).Error; err != nil {
            return err
        }
        // 3. Enqueue conversation.create.dm atomically.
        return enqueuer.Enqueue(ctx, tx, "conversation.create.dm", conv.ID,
            outbox.ConversationCreateDMPayload{
                ConversationID: conv.ID,
                MatchID:        match.ID,
                UserAID:        userAID,
                UserBID:        userBID,
                CreatedAt:      time.Now().UTC(),
            })
    })
}
```

Import `github.com/pairly/fit-backend/internal/outbox` in `repository.go`.

---

#### `internal/discovery/dto.go` (modify)

Add `ConversationID` to `SwipeResponse`:

```go
type SwipeResponse struct {
    Matched        bool       `json:"matched"`
    MatchID        *uuid.UUID `json:"match_id,omitempty"`
    ConversationID *uuid.UUID `json:"conversation_id,omitempty"` // set only when Matched==true
}
```

`omitempty` ensures the field is absent in non-match responses — zero mobile contract breakage.

---

### Group 5: Match Producer

---

#### `internal/match/service.go` (modify)

**Add consumer-local `OutboxEnqueuer` interface** (package level):

```go
// OutboxEnqueuer is the consumer-local interface for enqueueing outbox events
// atomically within an existing database transaction.
// *outbox.Service satisfies this interface structurally.
type OutboxEnqueuer interface {
    Enqueue(ctx context.Context, tx *gorm.DB, eventType string, aggregateID uuid.UUID, payload any) error
}
```

**Extend `Service` struct:** add `enqueuer OutboxEnqueuer` field and `db *gorm.DB` field. The `db` handle is needed to start the transaction that wraps the match update + outbox enqueue. The existing `Unmatch` just calls `repo.Unmatch` which owns no transaction today; B5 needs the service to own the transaction boundary.

**Extend `NewService` signature:**

```go
func NewService(repo MatchRepository, enqueuer OutboxEnqueuer, db *gorm.DB) *Service
```

**Rewrite `Unmatch`:**

```go
func (s *Service) Unmatch(ctx context.Context, matchID, userID uuid.UUID) error {
    m, err := s.repo.GetMatch(ctx, matchID)
    if err != nil {
        return err
    }
    if m == nil {
        return ErrMatchNotFound
    }
    if m.UserAID != userID && m.UserBID != userID {
        return ErrNotAuthorized
    }

    // Resolve conversation_id BEFORE opening the transaction (read-only query).
    conv, err := s.repo.GetConversationByMatchID(ctx, matchID)
    if err != nil {
        return err
    }
    // conv may be nil if the conversation row doesn't exist yet (race or legacy data).
    // In that case, skip the archive event — there is nothing to archive in Supabase.

    return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
        // 1. Update match row (unmatched_at + unmatched_by).
        if err := s.repo.UnmatchTx(ctx, tx, matchID, userID); err != nil {
            return err
        }
        // 2. Enqueue conversation.archive if a conversation exists.
        if conv != nil && s.enqueuer != nil {
            return s.enqueuer.Enqueue(ctx, tx, "conversation.archive", conv.ID,
                ConversationArchivePayload{
                    ConversationID: conv.ID,
                    Reason:         "unmatched",
                })
        }
        return nil
    })
}
```

`ConversationArchivePayload` is defined locally in `service.go` (or imported from outbox — see note below). Prefer the consumer-local definition since `match.Service` does not otherwise import outbox:

```go
// ConversationArchivePayload is the outbox payload shape for conversation.archive.
// Mirrors outbox.ConversationArchivePayload to avoid a cross-package import.
type ConversationArchivePayload struct {
    ConversationID uuid.UUID `json:"conversation_id"`
    Reason         string    `json:"reason"`
}
```

**`GetConversationByMatchID` already exists** in `MatchRepository` interface (line 16 of `repository.go`) and `PGRepository` (line 91). No new repo method needed for the read side.

---

#### `internal/match/repository.go` (modify)

**Add `UnmatchTx` to `MatchRepository` interface:**

```go
UnmatchTx(ctx context.Context, tx *gorm.DB, matchID uuid.UUID, by uuid.UUID) error
```

This is the transactional variant of `Unmatch`. The existing `Unmatch` method is kept (for any caller that doesn't need the outbox) but the service no longer calls it — it calls `UnmatchTx` inside the service-owned transaction.

**`PGRepository.UnmatchTx` implementation:**

```go
func (r *PGRepository) UnmatchTx(ctx context.Context, tx *gorm.DB, matchID uuid.UUID, by uuid.UUID) error {
    return tx.WithContext(ctx).
        Model(&Match{}).
        Where("id = ?", matchID).
        Updates(map[string]interface{}{
            "unmatched_at": gorm.Expr("NOW()"),
            "unmatched_by": by,
        }).Error
}
```

The existing `Unmatch` delegates to `UnmatchTx` with the repo's own `db` so external callers continue to work:

```go
func (r *PGRepository) Unmatch(ctx context.Context, matchID uuid.UUID, by uuid.UUID) error {
    return r.UnmatchTx(ctx, r.db, matchID, by)
}
```

---

### Group 6: Wiring

---

#### `cmd/api/main.go` (modify)

**Discovery service:** `NewService` gains two new positional args (`enqueuer` and `cfg` already there; insert `enqueuer` before `cfg`):

Current (line 185–188):
```go
discoverySvc := discovery.NewService(
    &discoveryQuotaAdapter{PGRepository: discoveryRepo, sub: subscriptionSvc},
    discoveryUsers, matchNotifier, cfg,
)
```

New:
```go
discoverySvc := discovery.NewService(
    &discoveryQuotaAdapter{PGRepository: discoveryRepo, sub: subscriptionSvc},
    discoveryUsers, matchNotifier, outboxSvc, cfg,
)
```

`outboxSvc` is already constructed above (line 134–142). `*outbox.Service` satisfies `discovery.OutboxEnqueuer` structurally.

**Match service:** `NewService` gains `outboxSvc` and `database`:

Current (line 175):
```go
matchSvc := match.NewService(matchRepo)
```

New:
```go
matchSvc := match.NewService(matchRepo, outboxSvc, database)
```

No other changes to `cmd/api/main.go`.

---

#### `cmd/worker/main.go` (modify)

Register the two new handlers after the existing `user.upsert` and `user.delete` registrations (after line 54):

```go
registry.Register("conversation.create.dm",  outbox.NewConversationCreateDMHandler(supaClient))
registry.Register("conversation.archive",     outbox.NewConversationArchiveHandler(supaClient))
```

`supaClient` is already in scope (`*supabase.Client`, line 49). `*supabase.Client` satisfies `outbox.SupabaseRestClient` structurally after the Group 2 methods are added.

---

## 3. Acceptance Criteria

1. **Mutual swipe → conversation provisioning:**
   - A `SwipeResponse` for a match includes a non-nil `conversation_id` field.
   - The `supabase_outbox` table gains a `conversation.create.dm` row with `status=pending` atomically with the `matches` row insertion; if the match INSERT fails, no outbox row exists.
   - Within ≤3s (worker poll interval), a `conversations` row with `kind='dm'` and `source_id=match.id` appears in Supabase.
   - Two `chat_participants` rows appear for that `conversation_id`, one per user.
   - Replaying the outbox event (manual `UPDATE supabase_outbox SET status='pending' WHERE ...`) results in no duplicate rows (idempotent).

2. **Unmatch → conversation archive:**
   - `DELETE /matches/:id` updates `matches.unmatched_at` and `supabase_outbox` gains a `conversation.archive` row in the same transaction; if the `unmatched_at` UPDATE fails, no outbox row exists.
   - Within ≤3s, `conversations.deleted_at` is set in Supabase.
   - The `conversations` SELECT RLS (`deleted_at IS NULL` predicate) makes the conversation invisible to both participants.
   - Replaying `conversation.archive` is idempotent (UPDATE sets `deleted_at`; already-set row accepts the update without error).

3. **Unmatch with no local conversation (defensive skip):**
   - If `GetConversationByMatchID` returns `nil`, `Unmatch` succeeds (returns nil error) and no outbox row is written. No crash.

4. **messages INSERT RLS:**
   - A user whose `chat_users` row has `deleted_at IS NOT NULL` or `is_banned=true` cannot INSERT a message (HTTP 403 / RLS error from PostgREST).
   - A user who is not a `chat_participants` member of the conversation cannot INSERT a message.
   - A user who has a `chat_blocks` row pairing with another participant cannot INSERT a message.
   - An active, unblocked participant can INSERT a message.

5. **Realtime publication:**
   - A Supabase Realtime subscriber to the `messages` channel receives the INSERT event within the normal Realtime latency.

6. **SwipeResponse additive field:**
   - Existing non-match swipes return `{"matched":false}` with no `conversation_id` field (omitempty in effect).
   - Non-match paths are unaffected by the new service constructor signature.

7. **Build and test:**
   - `go build ./...` clean.
   - `go vet ./...` clean.
   - `go test ./internal/{discovery,match,outbox,supabase}/... -race -count=1` all pass.

---

## 4. Test Plan

### Unit tests (hand-written fakes — no testify/mock, consistent with B1–B4 pattern)

#### `internal/outbox/dispatchers_test.go` (modify — extend existing)

Add test cases for the two new handlers:

- `TestConversationCreateDMHandler_HappyPath`: fake `SupabaseRestClient` returns nil; verify handler calls `CreateConversationDM` with the decoded payload.
- `TestConversationCreateDMHandler_MalformedJSON`: `event.Payload = []byte("not json")`; verify `fmt.Errorf("conversation.create.dm unmarshal: ...")` returned.
- `TestConversationCreateDMHandler_ClientError`: client returns an error; handler returns it.
- `TestConversationArchiveHandler_HappyPath`: verify `ArchiveConversation` called with correct `conversation_id`.
- `TestConversationArchiveHandler_MalformedJSON`: malformed payload returns an error.

Fake for the extended interface:

```go
type fakeSupabaseClient struct {
    upsertChatUserFn       func(ctx context.Context, p outbox.UserUpsertPayload) error
    softDeleteChatUserFn   func(ctx context.Context, userID uuid.UUID) error
    createConversationDMFn func(ctx context.Context, p outbox.ConversationCreateDMPayload) error
    archiveConversationFn  func(ctx context.Context, conversationID uuid.UUID) error
}
// implement all four methods; default nil fns return nil
```

#### `internal/supabase/client_test.go` (modify — extend existing)

Add httptest-backed tests for the two new methods (consistent with the B2/B3/B4 style already in the file):

- `TestCreateConversationDM_Success`: verify the request hits `/rest/v1/rpc/provision_dm_conversation`, method=POST, headers include `apikey` + `Authorization` + `Content-Type`, body decodes to a struct with `p_conv_id`/`p_match_id`/`p_user_a`/`p_user_b` keys, server returns 204 → nil error.
- `TestCreateConversationDM_ServerError`: server returns 500 → error returned.
- `TestArchiveConversation_Success`: verify PATCH to `/rest/v1/conversations?id=eq.<uuid>`, body has `deleted_at`, server returns 204 → nil error.
- `TestArchiveConversation_ServerError`: server returns 500 → error returned.

#### `internal/discovery/service_swipe_test.go` (new)

Tests for the B5 mutation path in `Swipe`:

- `TestSwipe_MutualMatch_EnqueuesConversationCreateDM`: fake `DiscoveryRepository` that returns a reverse swipe; fake `OutboxEnqueuer` captures calls; verify exactly one `Enqueue` call with `eventType="conversation.create.dm"` and that `SwipeResponse.ConversationID != nil`.
- `TestSwipe_NoMatch_NoEnqueue`: `FindReverseSwipe` returns nil; verify enqueuer not called; `SwipeResponse.ConversationID == nil`.
- `TestSwipe_NilEnqueuer_DoesNotPanic`: `NewService(..., nil, cfg)`; mutual match path completes without panic (soft-fail).
- `TestSwipe_MatchRepoError_Propagates`: `CreateMatchWithOutbox` returns an error; verify `Swipe` returns the error and enqueuer was not called (the error comes from inside the txn closure).

Fakes needed:
- `fakeDiscoveryRepo` (hand-written, implements `DiscoveryRepository`)
- `fakeOutboxEnqueuer` (hand-written, records calls)

#### `internal/match/service_test.go` (new or extend existing)

- `TestUnmatch_HappyPath_EnqueuesArchive`: fake repo returns a match + a conversation; fake enqueuer; verify `Enqueue` called with `eventType="conversation.archive"` and `reason="unmatched"`.
- `TestUnmatch_NoConversation_SkipsEnqueue`: `GetConversationByMatchID` returns nil; verify `Enqueue` NOT called; `Unmatch` returns nil.
- `TestUnmatch_NotFound_ReturnsError`: `GetMatch` returns nil; verify `ErrMatchNotFound`.
- `TestUnmatch_NotAuthorized_ReturnsError`: match exists but caller not a participant.
- `TestUnmatch_UnmatchTxError_Propagates`: `UnmatchTx` returns an error; verify it's returned.

Fakes needed:
- `fakeMatchRepo` (implements `MatchRepository`)
- `fakeOutboxEnqueuer`
- `fakeGormDB` — note: `s.db.WithContext(ctx).Transaction(...)` requires a real `*gorm.DB` to call `Transaction`. In unit tests, use a nil-safe approach: guard `if s.db != nil` exactly like `auth.Service.issueTokens` (B2 precedent, `service.go:~170`). When `db == nil`, fall back to calling `repo.UnmatchTx` directly without a wrapping transaction (test-only path; production always has a real db). Document this in the test and in the code comment.

---

## 5. Design Decisions Resolved in This Spec

### D1 — Atomic Supabase write: RPC approach

**Decision:** Use a `SECURITY DEFINER` Postgres function `provision_dm_conversation(p_conv_id, p_match_id, p_user_a, p_user_b)` called via PostgREST RPC (`POST /rest/v1/rpc/provision_dm_conversation`).

**Rejected alternative:** Three sequenced REST calls (`POST /conversations`, `POST /chat_participants` × 2). Not atomic — partial failure leaves orphan rows. Idempotency is harder to guarantee across three separate requests.

**Idempotency:** `ON CONFLICT DO NOTHING` inside the function body, keyed on `conversations.id` (PK) and `chat_participants.(conversation_id, user_id)` (PK). Safe to replay.

### D2 — Archive conversation_id resolution

**Decision:** `match.Service.Unmatch` calls `repo.GetConversationByMatchID(ctx, matchID)` to resolve the conversation before opening the transaction. If no local conversation row exists (e.g. match pre-dates B5 or the conversation was never created), the archive event is silently skipped — no outbox row is written, no error is returned. The Unmatch itself still succeeds.

**Rationale:** The conversation may not exist in legacy data. A hard error would block users from unmatching. The conversation will not exist in Supabase either (no `conversation.create.dm` was ever enqueued), so there is nothing to archive. Silently skipping is the correct behavior.

**What to log:** `slog.Warn` in service when skipping: `"unmatch: no conversation found for match, skipping archive"` with `match_id`. This makes the skip observable without alarming callers.

### D3 — SwipeResponse additive field

**Decision:** Name the field `ConversationID *uuid.UUID` (Go) / `conversation_id` (JSON). The field is `omitempty`-tagged; non-match responses are unaffected. The `discovery.Handler.swipe` function already maps `SwipeResponse` to JSON — no handler changes needed, the struct marshals correctly.

### D4 — outbox import in discovery/repository.go

**Decision:** `internal/discovery/repository.go` imports `internal/outbox` to construct the `outbox.ConversationCreateDMPayload` literal. No import cycle exists: `outbox` does not import `discovery`. The `DiscoveryRepository` interface method `CreateMatchWithOutbox` uses `any` for the payload so the interface itself does not force the outbox import on callers. The import is in the `*PGRepository` implementation only.

### D5 — db handle in match.Service

**Decision:** `match.NewService` gains a `*gorm.DB` parameter. The service starts the wrapping transaction itself (consistent with B2's auth/user/admin service-owned txn pattern). The `db` handle is nil-safe for unit tests (same guard pattern as `auth.Service.issueTokens`).

---

## 6. Risks and Open Questions

### R1 — `provision_dm_conversation` GRANT scope (RESOLVED: service_role only)

The function is `SECURITY DEFINER`, so it runs as the owner with full access to `conversations` + `chat_participants` and bypasses RLS. If `EXECUTE` were granted to `authenticated`/`anon`, any client holding a valid Supabase JWT (or just the anon key) could call the RPC directly and forge arbitrary conversations or insert themselves as a participant in any conversation — a privilege-escalation hole.

**Decision:** the ONLY caller is `cmd/worker`, which authenticates with the `service_role` key. PostgREST requires the *calling* role to hold `EXECUTE`; service_role does once granted. So the migration must revoke EXECUTE from everyone else and grant it to `service_role` only — never `authenticated`/`anon`.

**Empirical correction (B5 smoke):** `REVOKE … FROM PUBLIC` alone is INSUFFICIENT on Supabase. The hosted project ships `ALTER DEFAULT PRIVILEGES` that explicitly grant `EXECUTE` to `anon` and `authenticated` on every function created in the `public` schema. Those are direct per-role grants, not part of `PUBLIC`, so a `REVOKE FROM PUBLIC` leaves them intact — verified via `aclexplode(proacl)` showing `{postgres, anon, authenticated, service_role}` after the original migration ran. The migration must `REVOKE EXECUTE … FROM PUBLIC, anon, authenticated` explicitly (now reflected in the Group 1 body above); post-fix the grant set is `{postgres, service_role}`. The down-migration drops the function, so no grant cleanup is needed there, but its comment must note that re-widening this grant is a security regression.

### R2 — `CREATE OR REPLACE FUNCTION` on live Supabase

`CREATE OR REPLACE FUNCTION` is safe even if the function already exists (from a prior partial deploy). No separate guard needed.

### R3 — `ALTER PUBLICATION supabase_realtime ADD TABLE messages` idempotency

Running this twice on a Postgres version that does NOT support `IF NOT EXISTS` on `ALTER PUBLICATION ... ADD TABLE` will fail with "relation already exists in publication". Wrap in a `DO $$ BEGIN ... EXCEPTION WHEN duplicate_object THEN NULL; END $$` block or check `pg_publication_tables` first. The B3 migration used a similar pattern for extensions (`CREATE EXTENSION IF NOT EXISTS`). Use:

```sql
DO $$
BEGIN
  IF NOT EXISTS (
    SELECT 1 FROM pg_publication_tables
    WHERE pubname = 'supabase_realtime' AND tablename = 'messages'
  ) THEN
    ALTER PUBLICATION supabase_realtime ADD TABLE messages;
  END IF;
END;
$$;
```

### R4 — messages_insert_v2 RLS: row reference inside the sub-query (RESOLVED)

The `NOT EXISTS` sub-query must reference the conversation_id of the row being inserted. **`NEW`/`OLD` are NOT available in RLS `USING`/`WITH CHECK` expressions** — that syntax belongs to triggers and rules only. In an RLS policy the proposed row's columns are referenced by the table name, so the correct reference is `messages.conversation_id`. A bare `conversation_id` inside the sub-query would bind to the inner `chat_participants p` alias (wrong row), hence the explicit `messages.` qualification. The Group 1 migration body above uses `messages.conversation_id`. (An earlier draft used `NEW.conversation_id`, which would have failed to apply — corrected.)

### R5 — `discovery.OutboxEnqueuer` requires `gorm.io/gorm` import in service.go

`service.go` currently does not import `gorm.io/gorm`. The `OutboxEnqueuer` interface has a `tx *gorm.DB` parameter. Adding the interface forces the import. This is clean and consistent with other service files in the repo (e.g. `internal/auth/service.go`). The import is already present transitively in the package but must be explicit in the file.

---

## 7. Files to Create vs. Modify

| File | Action | Notes |
|------|--------|-------|
| `supabase/migrations/20260528000001_provision_dm_rpc.sql` | CREATE | RPC function |
| `supabase/migrations/20260528000002_realtime_publication.sql` | CREATE | messages → publication |
| `supabase/migrations/20260528000003_messages_insert_rls_v2.sql` | CREATE | Drop placeholder, add v2 policy |
| `supabase/down-migrations/20260528000001_provision_dm_rpc_down.sql` | CREATE | DROP FUNCTION |
| `supabase/down-migrations/20260528000002_realtime_publication_down.sql` | CREATE | DROP TABLE from publication |
| `supabase/down-migrations/20260528000003_messages_insert_rls_v2_down.sql` | CREATE | Restore placeholder policy |
| `internal/supabase/client.go` | MODIFY | Add `CreateConversationDM`, `ArchiveConversation` |
| `internal/outbox/dispatchers.go` | MODIFY | Add payload types, handler constructors, extend interface |
| `internal/discovery/service.go` | MODIFY | Add `OutboxEnqueuer` interface, extend `Service` struct and `NewService`, rewrite mutual-match block |
| `internal/discovery/repository.go` | MODIFY | Add `CreateMatchWithOutbox` to interface + `PGRepository` impl |
| `internal/discovery/dto.go` | MODIFY | Add `ConversationID *uuid.UUID` to `SwipeResponse` |
| `internal/match/service.go` | MODIFY | Add `OutboxEnqueuer` interface + `ConversationArchivePayload` type, extend `Service` struct and `NewService`, rewrite `Unmatch` |
| `internal/match/repository.go` | MODIFY | Add `UnmatchTx` to interface + `PGRepository` impl; update existing `Unmatch` to delegate |
| `cmd/api/main.go` | MODIFY | Pass `outboxSvc` to `discovery.NewService`; pass `outboxSvc, database` to `match.NewService` |
| `cmd/worker/main.go` | MODIFY | Register `conversation.create.dm` + `conversation.archive` handlers |
| `internal/outbox/dispatchers_test.go` | MODIFY | Add 5 new test cases for new handlers; extend fake client |
| `internal/supabase/client_test.go` | MODIFY | Add 4 new httptest-backed tests |
| `internal/discovery/service_swipe_test.go` | CREATE | 4 unit tests for mutual-match outbox path |
| `internal/match/service_test.go` | CREATE | 5 unit tests for Unmatch + archive |

**Total: 6 SQL files created, 8 Go files modified, 2 Go test files created, 2 Go test files modified.**

---

## 8. Out of Scope (Explicit)

The following are NOT deliverables for B5 and must not appear in Forge's implementation:

- `conversation.create.coach_dm` dispatcher, payload type, or handler — B6.
- `booking.Service.Confirm` wiring — B6.
- `booking.Service.Cancel` → archive — B6.
- `chat_presence` table, RLS, or `supabase_realtime` addition for that table — B7.
- Legacy `internal/chat/` package removal — B8.
- `match.Service.Unmatch` → archive for bookings (booking-close-→-archive) — B6 per §J.2 #1.
- Group chat anything.
- Block/unblock outbox events.
- Per-conversation mute.
- GDPR cascade delete.

---

## 9. Handoff to Forge

Implement the spec exactly as written above, in this order:

1. **SQL migrations first** (Groups 1a/1b/1c + down files): Forge can verify these compile/lint in isolation.
2. **Supabase client methods** (Group 2): extend `internal/supabase/client.go`; extend `internal/supabase/client_test.go` with 4 new tests.
3. **Outbox dispatchers** (Group 3): extend `internal/outbox/dispatchers.go`; extend `internal/outbox/dispatchers_test.go` with 5 new tests.
4. **Discovery producer** (Group 4): modify `service.go`, `repository.go`, `dto.go`; create `service_swipe_test.go`.
5. **Match producer** (Group 5): modify `service.go`, `repository.go`; create `service_test.go`.
6. **Wiring** (Group 6): modify `cmd/api/main.go` and `cmd/worker/main.go`.

After each group, run `go build ./... && go vet ./...` before proceeding. Run `go test ./internal/{discovery,match,outbox,supabase}/... -race -count=1` after step 5.

Hard constraints to carry:
- Outbox row MUST commit in the same transaction as the domain mutation. No exceptions.
- `conversation_id` is allocated in Go (`uuid.New()`) before the transaction opens; it is the SAME UUID for the legacy local `conversations` row AND the Supabase `conversations` row.
- Do NOT remove the `discovery.repo.CreateConversation` legacy write. B5 keeps it alongside the new outbox enqueue. B8 removes it.
- All test fakes are hand-written structs. No testify/mock.
- `SwipeResponse.ConversationID` is `*uuid.UUID` with `json:"conversation_id,omitempty"`.
- The `provision_dm_conversation` function GRANT is to `service_role` only (see R1).
- The `ALTER PUBLICATION` migration is idempotent (see R3 DO-block guard).
