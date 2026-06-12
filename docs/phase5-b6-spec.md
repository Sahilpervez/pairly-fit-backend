# Phase 5 — B6 Booking → Coach DM Conversation Provisioning: Implementation Spec

**Status:** ready for Forge
**Design source:** `docs/phase5-supabase-chat-design.md` §A.2 (bookings→coach_dm), §B.3 (event catalogue), §J.2 #1 (archive on Cancel, keep open on Complete)
**Author:** Quill
**Date:** 2026-05-29

---

## 1. Purpose and Scope

B6 closes the loop between a confirmed booking and an active Supabase coach_dm conversation. When a booking transitions `pending→confirmed`, the Go API atomically enqueues a `conversation.create.coach_dm` outbox event; the worker provisions a Supabase `conversations (kind='coach_dm')` row + two `chat_participants` rows. When a booking is `cancelled`, a `conversation.archive` outbox event is enqueued — the same handler already registered by B5 soft-deletes the conversation in Supabase. When a booking is `completed`, no event is emitted (conversation stays open per §J.2 #1).

Because the App PG `conversations` table (migration `000006`) is `match_id NOT NULL UNIQUE` — it has no concept of coach_dm and cannot be extended without a schema change — B6 writes **no legacy local conversations row**. Supabase is the sole owner of coach_dm conversation state.

Deliverable groups:

1. **Supabase migration** — `provision_coach_dm_conversation()` SECURITY DEFINER RPC; service_role-only EXECUTE grant.
2. **App PG migration** — `bookings.conversation_id UUID NULL` column; `.up.sql` + `.down.sql`.
3. **`internal/supabase/client.go`** — `CreateConversationCoachDM` method.
4. **`internal/outbox/dispatchers.go`** — `ConversationCreateCoachDMPayload` + `NewConversationCreateCoachDMHandler`; extend `SupabaseRestClient`.
5. **`internal/booking/{model,service,repository,dto}.go`** — `OutboxEnqueuer` interface; `conversation_id` model field; `NewService` signature change; transactional `Confirm` and `Cancel`; `Complete` unchanged.
6. **Wiring** — `cmd/api/main.go` (thread `outboxSvc`+`database` into `booking.NewService`), `cmd/worker/main.go` (register `conversation.create.coach_dm` handler).

**Out of scope for B6:**
- B7 `chat_presence` table and FCM presence filter.
- B8 legacy `internal/chat/` removal.
- `block.upsert` / `block.delete` outbox events.
- Group chats, mute, message editing, message soft-deletion.
- `booking.Complete` → archive (explicitly NO per §J.2 #1).

---

## 2. Resolved Design Decisions

### Decision 1 — Provisioning RPC: additive parallel function (option a)

**Decision:** Add a parallel `provision_coach_dm_conversation(p_conv_id, p_booking_id, p_client, p_provider)` function that is a structural mirror of the B5 `provision_dm_conversation` but hardcodes `kind='coach_dm'` and takes `p_booking_id` as `source_id`. Do NOT generalize `provision_dm_conversation`.

**Rationale:** B5's `provision_dm_conversation` just shipped, is smoke-verified, and is called by a running worker. Touching it — even to generalize — risks a regression on live production events. The `kind` difference (dm vs coach_dm) means a shared function needs a `p_kind` parameter, which increases the risk surface for `kind` mismatches. The DRY gain is one fewer SQL function; the risk is a breaking change to a live worker. Lean toward additive per the brief instruction. The two functions are small (≤20 SQL lines each) — duplication is acceptable.

### Decision 2 — Cancel's conversation_id resolution: bookings.conversation_id column

**Decision:** Add a nullable `conversation_id UUID` column to the `bookings` table via a new golang-migrate App PG migration. The `Confirm` service method sets this column atomically inside the same transaction that updates the booking status and enqueues the outbox event. `Cancel` reads `b.ConversationID` (already loaded by `authorize`) to build the archive payload.

**Rationale:** The App PG legacy `conversations` table has no coach_dm rows (and cannot, given its `match_id NOT NULL` constraint). An alternative — "archive by (kind, source_id)" — would require a new Supabase RPC that accepts a booking_id and resolves the conversation_id server-side, adding a round-trip and a second SECURITY DEFINER function. The column approach is consistent with how B5 resolves conversation_id for the match side (the match already has an implicit FK to conversations via `GetConversationByMatchID`), keeps the conversation_id in the domain's source of truth (App PG bookings), and allows `BookingResponse` to return it to mobile for pre-render.

The column is nullable because:
- Bookings created before B6 (status=pending) have no conversation yet.
- `diet_plan` and `coach_session_offline` kind bookings never get a coach_dm (see §2 note below).

**Note on booking kinds:** The `conversations.create.coach_dm` event is only meaningful for `coach_session_online` and `coach_session_offline` bookings (where a 1:1 channel between client and coach makes sense). `diet_plan` bookings could also benefit from a coach_dm channel, but the design §B.3 entry says `source=booking.id, kind=coach_dm` without restricting to sub-kinds. For B6, provision for ALL confirmed bookings regardless of kind — this is the simplest path and matches the design; if product wants to restrict it later, a kind-filter is a trivial spec change.

### Decision 3 — conversation_id allocation + idempotency

**Decision:** Allocate `conversation_id := uuid.New()` in Go at the start of `Confirm`, before opening the transaction. The `UNIQUE(kind, source_id)` constraint on `conversations` in Supabase (created in `20260525000001_chat_schema_baseline.sql`) plus `ON CONFLICT DO NOTHING` inside the RPC gives replay-safety.

**Idempotency reasoning:** The CAS in `UpdateStatusTx` (`WHERE id=? AND status='pending'`) prevents the second call to `Confirm` from succeeding at the DB level — it returns `ErrInvalidTransition` before any outbox enqueue. So in practice, the outbox event for `conversation.create.coach_dm` is enqueued exactly once per booking confirmation. Even if the worker replays the event (network retry), the RPC's `ON CONFLICT DO NOTHING` makes it a no-op.

### Decision 4 — BookingResponse.ConversationID field

**Decision:** Add `ConversationID *string` (JSON: `conversation_id,omitempty`) to `BookingResponse`. Use `*string` (not `*uuid.UUID`) to match the existing `BookingResponse` convention — all existing fields use `string` for UUIDs (ID, ClientID, ProviderID are all `string`). The field is nil/absent for bookings with no conversation (pending bookings, pre-B6 bookings, cancelled bookings that were never confirmed).

The `toResponse` mapper sets `ConversationID` from `b.ConversationID` if non-nil.

---

## 3. File-by-File Spec

---

### Group 1: Supabase Migration

Migration timestamp: use the next available prefix after `20260528000003`. Next prefix: **`20260529000001`**.

---

#### `supabase/migrations/20260529000001_provision_coach_dm_rpc.sql` (new)

**Purpose:** Create `provision_coach_dm_conversation()`, a structural mirror of B5's `provision_dm_conversation()` but for `kind='coach_dm'`. The function atomically inserts one `conversations` row and two `chat_participants` rows. SECURITY DEFINER, service_role-only EXECUTE.

```sql
-- supabase/migrations/20260529000001_provision_coach_dm_rpc.sql
-- Creates provision_coach_dm_conversation(), a SECURITY DEFINER RPC called by the
-- outbox worker to atomically insert one conversations row + two chat_participants
-- rows for a coach DM conversation. Called via PostgREST RPC:
--   POST /rest/v1/rpc/provision_coach_dm_conversation
--   Headers: apikey: service_role, Authorization: Bearer service_role
--   Body: { "p_conv_id": uuid, "p_booking_id": uuid, "p_client": uuid, "p_provider": uuid }
--
-- Parallel to provision_dm_conversation() (B5) which hardcodes kind='dm'.
-- This function hardcodes kind='coach_dm' and uses p_booking_id as source_id.
-- Both functions are additive: B5's RPC is not modified.
--
-- Idempotency: ON CONFLICT DO NOTHING on PRIMARY KEY (conversations.id) and
-- UNIQUE (kind, source_id) for conversations; PRIMARY KEY (conversation_id, user_id)
-- for chat_participants. Re-applying the same event is a no-op.
--
-- FK ordering: chat_participants.user_id FKs to chat_users(id). Both client and
-- provider must be mirrored into chat_users before this RPC runs. Both are users
-- who log in, so user.upsert events are enqueued at login (before booking can exist).
-- The outbox drains FIFO; if a user.upsert is still pending, the FK violation surfaces
-- as an error which the worker retries (handler returns the error — does NOT swallow).

CREATE OR REPLACE FUNCTION provision_coach_dm_conversation(
  p_conv_id    UUID,
  p_booking_id UUID,
  p_client     UUID,
  p_provider   UUID
) RETURNS VOID
LANGUAGE plpgsql
SECURITY DEFINER
SET search_path = public
AS $$
BEGIN
  -- Insert the conversation row. kind='coach_dm', source_id=booking_id.
  -- ON CONFLICT on (id) and UNIQUE(kind, source_id) — both guards active.
  INSERT INTO conversations (id, kind, source_id)
  VALUES (p_conv_id, 'coach_dm', p_booking_id)
  ON CONFLICT DO NOTHING;

  -- Insert client as participant.
  INSERT INTO chat_participants (conversation_id, user_id)
  VALUES (p_conv_id, p_client)
  ON CONFLICT DO NOTHING;

  -- Insert provider as participant.
  INSERT INTO chat_participants (conversation_id, user_id)
  VALUES (p_conv_id, p_provider)
  ON CONFLICT DO NOTHING;
END;
$$;

-- SECURITY: Lock the RPC to service_role ONLY.
-- The function is SECURITY DEFINER and bypasses RLS. If authenticated/anon could
-- call it, any user with a valid Supabase JWT could forge coach_dm conversations or
-- insert themselves as a participant — a privilege-escalation hole.
--
-- IMPORTANT (empirically verified during B5 smoke on the hosted project):
-- REVOKE ... FROM PUBLIC is NOT sufficient on Supabase. Supabase ships
-- ALTER DEFAULT PRIVILEGES that explicitly GRANT EXECUTE to `anon` and
-- `authenticated` on every function created in the public schema. Those are direct
-- role grants, not part of PUBLIC, so they survive a REVOKE FROM PUBLIC.
-- We MUST revoke them by name. Post-fix grant set must be {postgres, service_role}.
-- Verify with: SELECT grantee FROM aclexplode(proacl) WHERE grantee::text NOT IN
-- ('postgres','service_role') AND privilege_type='EXECUTE'
-- FROM pg_proc WHERE proname='provision_coach_dm_conversation';
REVOKE EXECUTE ON FUNCTION provision_coach_dm_conversation(UUID, UUID, UUID, UUID)
  FROM PUBLIC, anon, authenticated;
GRANT EXECUTE ON FUNCTION provision_coach_dm_conversation(UUID, UUID, UUID, UUID)
  TO service_role;
```

**Down migration** (`supabase/down-migrations/20260529000001_provision_coach_dm_rpc_down.sql`):

```sql
DROP FUNCTION IF EXISTS provision_coach_dm_conversation(UUID, UUID, UUID, UUID);
```

**No new RLS migration needed:** The `messages_insert_v2` policy from B5 (`20260528000003`) uses a `NOT EXISTS` predicate that is group-chat-ready and kind-agnostic — it checks `chat_participants` membership without filtering on conversation `kind`. A coach_dm participant can INSERT messages under the same policy. State this explicitly in the migration header comment (done above implicitly via "parallel to provision_dm_conversation").

**No new Realtime migration needed:** The `messages` table was added to `supabase_realtime` publication in B5 (`20260528000002`). No change required.

---

### Group 2: App PG Migration

Next golang-migrate sequence number: **`000014`** (current highest is `000013_create_supabase_outbox`).

---

#### `migrations/000014_add_booking_conversation_id.up.sql` (new)

```sql
-- migrations/000014_add_booking_conversation_id.up.sql
-- Adds a nullable conversation_id column to bookings.
-- Set by booking.Service.Confirm atomically with the status update and the
-- conversation.create.coach_dm outbox enqueue. Null for bookings that have
-- not been confirmed (pending/cancelled pre-confirmation) and for pre-B6
-- bookings that were confirmed before this column existed.
-- Used by booking.Service.Cancel to resolve the conversation_id for the
-- conversation.archive outbox event without a Supabase round-trip.

ALTER TABLE bookings ADD COLUMN conversation_id UUID;
```

**Down migration** (`migrations/000014_add_booking_conversation_id.down.sql`):

```sql
ALTER TABLE bookings DROP COLUMN IF EXISTS conversation_id;
```

---

### Group 3: `internal/supabase/client.go` (modify)

Add one method: `CreateConversationCoachDM`.

**`CreateConversationCoachDM(ctx context.Context, payload outbox.ConversationCreateCoachDMPayload) error`**

Calls PostgREST RPC `provision_coach_dm_conversation`. Pattern is identical to B5's `CreateConversationDM` — same URL shape, headers, body structure; only the RPC name and payload fields differ.

```
POST {baseURL}/rest/v1/rpc/provision_coach_dm_conversation
Headers:
  apikey: service_role
  Authorization: Bearer service_role
  Content-Type: application/json
Body:
  {
    "p_conv_id":    "<conversation_id>",
    "p_booking_id": "<booking_id>",
    "p_client":     "<client_id>",
    "p_provider":   "<provider_id>"
  }
```

The function returns VOID; PostgREST returns 204. Any `2xx` is success. `4xx` and `5xx` are errors; the outbox will retry.

The `outbox.ConversationCreateCoachDMPayload` type is defined in Group 4. The import `github.com/pairly/fit-backend/internal/outbox` already exists in `client.go` (added in B5 for `ConversationCreateDMPayload`).

Implementation shape mirrors `CreateConversationDM` exactly:

```go
func (c *Client) CreateConversationCoachDM(
    ctx context.Context,
    payload outbox.ConversationCreateCoachDMPayload,
) error {
    body, err := json.Marshal(map[string]any{
        "p_conv_id":    payload.ConversationID.String(),
        "p_booking_id": payload.BookingID.String(),
        "p_client":     payload.ClientID.String(),
        "p_provider":   payload.ProviderID.String(),
    })
    if err != nil {
        return fmt.Errorf("supabase create conversation coach_dm marshal: %w", err)
    }

    url := c.baseURL + "/rest/v1/rpc/provision_coach_dm_conversation"
    req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
    if err != nil {
        return fmt.Errorf("supabase create conversation coach_dm request: %w", err)
    }
    req.Header.Set("apikey", c.serviceRoleKey)
    req.Header.Set("Authorization", "Bearer "+c.serviceRoleKey)
    req.Header.Set("Content-Type", "application/json")

    resp, err := c.http.Do(req)
    if err != nil {
        return fmt.Errorf("supabase create conversation coach_dm: %w", err)
    }
    defer resp.Body.Close()
    _, _ = io.ReadAll(resp.Body)

    if resp.StatusCode >= 500 {
        return fmt.Errorf("supabase create conversation coach_dm: status %d", resp.StatusCode)
    }
    if resp.StatusCode >= 400 {
        return fmt.Errorf("supabase create conversation coach_dm: status %d", resp.StatusCode)
    }
    return nil
}
```

No new imports needed in `client.go`.

---

### Group 4: `internal/outbox/dispatchers.go` (modify)

Add one payload type, one handler constructor, and extend `SupabaseRestClient`.

**Payload type (add after `ConversationArchivePayload`):**

```go
// ConversationCreateCoachDMPayload is the payload for conversation.create.coach_dm.
// Producer: booking.Service.Confirm (only on pending→confirmed transition).
// Worker action: call provision_coach_dm_conversation() RPC on Supabase.
// Fields mirror the B5 ConversationCreateDMPayload but use booking_id/client_id/provider_id
// instead of match_id/user_a_id/user_b_id to reflect the booking domain.
type ConversationCreateCoachDMPayload struct {
    ConversationID uuid.UUID `json:"conversation_id"`
    BookingID      uuid.UUID `json:"booking_id"`
    ClientID       uuid.UUID `json:"client_id"`
    ProviderID     uuid.UUID `json:"provider_id"`
    CreatedAt      time.Time `json:"created_at"`
}
```

**Handler constructor (add after `NewConversationArchiveHandler`):**

```go
// NewConversationCreateCoachDMHandler returns an EventHandler that provisions a
// coach DM conversation in Supabase via the provision_coach_dm_conversation() RPC.
// The operation is idempotent: ON CONFLICT DO NOTHING inside the RPC means retries
// are no-ops.
//
// FK ordering: chat_participants.user_id FKs to chat_users(id). Both client and
// provider must already be mirrored before this handler runs. The handler RETURNS
// the error on FK violation so the outbox retries — do NOT swallow.
func NewConversationCreateCoachDMHandler(client SupabaseRestClient) EventHandler {
    return func(ctx context.Context, event Outbox) error {
        var payload ConversationCreateCoachDMPayload
        if err := UnmarshalPayload(event.Payload, &payload); err != nil {
            return fmt.Errorf("conversation.create.coach_dm unmarshal: %w", err)
        }
        return client.CreateConversationCoachDM(ctx, payload)
    }
}
```

**Extend `SupabaseRestClient` interface:**

```go
type SupabaseRestClient interface {
    UpsertChatUser(ctx context.Context, payload UserUpsertPayload) error
    SoftDeleteChatUser(ctx context.Context, userID uuid.UUID) error
    CreateConversationDM(ctx context.Context, payload ConversationCreateDMPayload) error
    ArchiveConversation(ctx context.Context, conversationID uuid.UUID) error
    CreateConversationCoachDM(ctx context.Context, payload ConversationCreateCoachDMPayload) error
}
```

`*supabase.Client` satisfies this interface structurally after Group 3 is applied. No compile-time assertion (would create import cycle — same rule as B5).

**Update the event catalogue comment** at the bottom of `dispatchers.go` to mark `conversation.create.coach_dm` as `B6` (it currently says `B6` in the comment — confirm it remains accurate with the payload field names, changing the note next to it from a future placeholder to "implemented").

---

### Group 5: `internal/booking/` (modify four files)

---

#### `internal/booking/service.go` (modify)

**Add consumer-local `OutboxEnqueuer` interface** at package level, alongside `BookingNotifier`:

```go
// OutboxEnqueuer is the consumer-local interface for enqueueing outbox events
// atomically within an existing database transaction.
// *outbox.Service satisfies this interface structurally.
type OutboxEnqueuer interface {
    Enqueue(ctx context.Context, tx *gorm.DB, eventType string, aggregateID uuid.UUID, payload any) error
}
```

Import `gorm.io/gorm` in `service.go`. The `gorm` import is already in `repository.go` in the same package. `service.go` currently imports only `context`, `fmt`, `log/slog`, `time`, `github.com/google/uuid`, and `github.com/pairly/fit-backend/internal/domain`. The new import is needed for the interface parameter.

**Extend `Service` struct:**

```go
type Service struct {
    repo     Repository
    notifier BookingNotifier
    log      *slog.Logger
    enqueuer OutboxEnqueuer // may be nil (test-only guard; production always injects)
    db       *gorm.DB       // may be nil (test-only guard; production always injects)
}
```

**Extend `NewService` signature:**

```go
func NewService(
    repo     Repository,
    notifier BookingNotifier,
    log      *slog.Logger,
    enqueuer OutboxEnqueuer,
    db       *gorm.DB,
) *Service {
    return &Service{
        repo:     repo,
        notifier: notifier,
        log:      log,
        enqueuer: enqueuer,
        db:       db,
    }
}
```

**Rewrite `Confirm` (currently lines 185–224):**

The key changes:
1. Allocate `convID := uuid.New()` before the transaction.
2. Replace the single `s.repo.UpdateStatus` call with `s.repo.ConfirmTx` (new transactional repo method — see Group 5 repo section) that wraps the status update + conversation_id write + outbox enqueue in one transaction.
3. After the transaction, refresh and return the booking.
4. The notification goroutine is unchanged.

Conceptual rewrite of the mutation block:

```go
func (s *Service) Confirm(ctx context.Context, userID, id uuid.UUID) (BookingResponse, error) {
    b, err := s.authorize(ctx, id, userID)
    if err != nil {
        return BookingResponse{}, err
    }
    if userID != b.ProviderID {
        return BookingResponse{}, ErrForbidden
    }

    convID := uuid.New() // allocate before the txn — consistent with B5 pattern

    if err := s.repo.ConfirmTx(ctx, id, convID, s.enqueuer, s.db); err != nil {
        return BookingResponse{}, err // ErrInvalidTransition or txn error bubbles
    }

    fresh, err := s.repo.GetByID(ctx, id)
    if err != nil {
        return BookingResponse{}, fmt.Errorf("refreshing booking: %w", err)
    }

    resp := toResponse(fresh)

    // Notification goroutine — unchanged from current Confirm implementation.
    clientID := b.ClientID
    go func() { /* ... identical to existing notify block ... */ }()

    return resp, nil
}
```

**Nil-db / nil-enqueuer guard in `ConfirmTx`:** When `db == nil`, fall back to the non-transactional `UpdateStatus` (test-only path). Documented in both `service.go` and `repository.go`. This mirrors B5's `match.Service.Unmatch` nil-db guard.

**Rewrite `Cancel` (currently lines 228–248):**

The key change: after the status update, if `b.ConversationID != nil` (the booking was confirmed before cancellation), enqueue `conversation.archive`. This must be atomic with the status update.

```go
func (s *Service) Cancel(ctx context.Context, userID, id uuid.UUID) (BookingResponse, error) {
    b, err := s.authorize(ctx, id, userID)
    if err != nil {
        return BookingResponse{}, err
    }

    if b.Status != string(domain.BookingPending) && b.Status != string(domain.BookingConfirmed) {
        return BookingResponse{}, ErrInvalidTransition
    }

    if err := s.repo.CancelTx(ctx, id, domain.BookingStatus(b.Status), b.ConversationID, s.enqueuer, s.db); err != nil {
        return BookingResponse{}, err
    }

    fresh, err := s.repo.GetByID(ctx, id)
    if err != nil {
        return BookingResponse{}, fmt.Errorf("refreshing booking: %w", err)
    }

    return toResponse(fresh), nil
}
```

**`Complete` — NO change.** No outbox event. The existing `Complete` implementation is unchanged (keep conversation open per §J.2 #1). Add an explicit comment:

```go
// Complete transitions a booking from confirmed to completed. Provider only.
// B6: intentionally emits NO conversation.archive event — the coach_dm conversation
// stays open after a completed booking so participants can follow up. See §J.2 #1.
func (s *Service) Complete(ctx context.Context, userID, id uuid.UUID) (BookingResponse, error) {
    // ... existing implementation unchanged ...
}
```

---

#### `internal/booking/repository.go` (modify)

**Add two new methods to the `Repository` interface:**

```go
// ConfirmTx transitions a booking from pending to confirmed, sets conversation_id,
// and enqueues conversation.create.coach_dm — all in a single transaction.
// When db or enqueuer is nil, falls back to non-transactional UpdateStatus only
// (test-only path — production always provides both).
ConfirmTx(ctx context.Context, id, convID uuid.UUID, enqueuer OutboxEnqueuer, db *gorm.DB) error

// CancelTx transitions a booking from its current status to cancelled and,
// if conversationID is non-nil, enqueues conversation.archive — all in a single
// transaction. When db or enqueuer is nil, falls back to non-transactional
// UpdateStatus only (test-only path — production always provides both).
CancelTx(ctx context.Context, id uuid.UUID, from domain.BookingStatus, conversationID *uuid.UUID, enqueuer OutboxEnqueuer, db *gorm.DB) error
```

Note: `OutboxEnqueuer` is defined in `service.go` (same package). The interface and the `PGRepository` implementation are both in the `booking` package, so no cross-package import.

**`PGRepository.ConfirmTx` implementation:**

```go
func (r *PGRepository) ConfirmTx(
    ctx context.Context,
    id, convID uuid.UUID,
    enqueuer OutboxEnqueuer,
    db *gorm.DB,
) error {
    // Nil-db guard: test-only fallback.
    if db == nil || enqueuer == nil {
        return r.UpdateStatus(ctx, id, domain.BookingPending, domain.BookingConfirmed)
    }

    return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
        // 1. CAS status update + set conversation_id.
        res := tx.Exec(
            `UPDATE bookings
             SET status = ?, conversation_id = ?, updated_at = now()
             WHERE id = ? AND status = ?`,
            string(domain.BookingConfirmed), convID, id, string(domain.BookingPending),
        )
        if res.Error != nil {
            return fmt.Errorf("confirming booking: %w", res.Error)
        }
        if res.RowsAffected != 1 {
            return ErrInvalidTransition
        }

        // 2. Enqueue conversation.create.coach_dm atomically.
        // BookingID for aggregate_id so the outbox index is keyed on the booking.
        return enqueuer.Enqueue(ctx, tx, "conversation.create.coach_dm", id,
            coachDMPayload(convID, id /* bookingID */, uuid.Nil, uuid.Nil))
        // Note: client/provider are not directly available here.
        // See the note below about payload construction.
    })
}
```

**Important: payload construction requires client/provider IDs.** `ConfirmTx` needs `clientID` and `providerID` to build `ConversationCreateCoachDMPayload`. These are available in `service.Confirm` (via the loaded `b *Booking`). Two options:

**Option A:** Pass `clientID` and `providerID` as additional parameters to `ConfirmTx`.
**Option B:** Have `ConfirmTx` re-read the booking inside the transaction via `tx.Where("id=?", id).First(&b)`.

**Decision: Option A.** Fewer DB reads; the service already has the booking loaded from `authorize`. The signature becomes:

```go
ConfirmTx(ctx context.Context, id, convID, clientID, providerID uuid.UUID, enqueuer OutboxEnqueuer, db *gorm.DB) error
```

And the service calls it as:
```go
s.repo.ConfirmTx(ctx, id, convID, b.ClientID, b.ProviderID, s.enqueuer, s.db)
```

The payload inside the transaction closure:

```go
return enqueuer.Enqueue(ctx, tx, "conversation.create.coach_dm", id,
    outbox.ConversationCreateCoachDMPayload{
        ConversationID: convID,
        BookingID:      id,
        ClientID:       clientID,
        ProviderID:     providerID,
        CreatedAt:      time.Now().UTC(),
    })
```

This requires `internal/booking/repository.go` to import `github.com/pairly/fit-backend/internal/outbox`. Check for import cycles: `outbox` imports nothing from `booking` — the import is safe. This mirrors the B5 pattern where `internal/discovery/repository.go` imports `internal/outbox`.

**`PGRepository.CancelTx` implementation:**

```go
func (r *PGRepository) CancelTx(
    ctx context.Context,
    id uuid.UUID,
    from domain.BookingStatus,
    conversationID *uuid.UUID,
    enqueuer OutboxEnqueuer,
    db *gorm.DB,
) error {
    // Nil-db guard: test-only fallback.
    if db == nil || enqueuer == nil {
        return r.UpdateStatus(ctx, id, from, domain.BookingCancelled)
    }

    return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
        // 1. CAS status update.
        res := tx.Exec(
            `UPDATE bookings SET status = ?, updated_at = now() WHERE id = ? AND status = ?`,
            string(domain.BookingCancelled), id, string(from),
        )
        if res.Error != nil {
            return fmt.Errorf("cancelling booking: %w", res.Error)
        }
        if res.RowsAffected != 1 {
            return ErrInvalidTransition
        }

        // 2. Enqueue conversation.archive if the booking had been confirmed
        //    (i.e. a coach_dm conversation was provisioned).
        if conversationID == nil {
            // Booking was never confirmed (status was pending) — no conversation exists.
            // Skip the archive event. Cancel still succeeds.
            return nil
        }
        return enqueuer.Enqueue(ctx, tx, "conversation.archive", *conversationID,
            archivePayload(*conversationID, "booking_cancelled"))
    })
}
```

Where `archivePayload` is a package-local helper that builds the JSON-serializable struct:

```go
// archivePayload builds the payload for a conversation.archive event.
// Uses a local struct that mirrors outbox.ConversationArchivePayload (same JSON shape).
// The booking package imports outbox only in repository.go; to avoid a second import
// in a helper function, use the outbox type directly since repository.go already imports it.
func archivePayload(convID uuid.UUID, reason string) outbox.ConversationArchivePayload {
    return outbox.ConversationArchivePayload{
        ConversationID: convID,
        Reason:         reason,
    }
}
```

Since `repository.go` already imports `outbox` (for `ConfirmTx`), using `outbox.ConversationArchivePayload` here adds no new import.

**Keep the existing `UpdateStatus` method unchanged.** It is used by `Complete` and as the nil-db fallback path. Do not remove it.

---

#### `internal/booking/model.go` (modify)

Add the `ConversationID` field to the `Booking` struct:

```go
type Booking struct {
    ID                 uuid.UUID  `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
    ClientID           uuid.UUID  `gorm:"column:client_id;not null"`
    ProviderID         uuid.UUID  `gorm:"column:provider_id;not null"`
    Kind               string     `gorm:"column:kind;not null"`
    DietPlanID         *uuid.UUID `gorm:"column:diet_plan_id"`
    ConversationID     *uuid.UUID `gorm:"column:conversation_id"` // set on Confirm (B6); null before confirmation
    ScheduledAt        *time.Time `gorm:"column:scheduled_at"`
    DurationMinutes    *int       `gorm:"column:duration_minutes"`
    LocationAddress    *string    `gorm:"column:location_address"`
    MeetingURL         *string    `gorm:"column:meeting_url"`
    Status             string     `gorm:"column:status;not null;default:'pending'"`
    PriceCents         int        `gorm:"column:price_cents;not null;default:0"`
    Currency           string     `gorm:"column:currency;not null;default:'USD'"`
    PaymentProviderRef *string    `gorm:"column:payment_provider_ref"`
    CreatedAt          time.Time  `gorm:"column:created_at;not null;default:now()"`
    UpdatedAt          time.Time  `gorm:"column:updated_at;not null;default:now()"`
}
```

No other changes to `model.go`.

---

#### `internal/booking/dto.go` (modify)

**Add `ConversationID` to `BookingResponse`:**

```go
type BookingResponse struct {
    ID              string  `json:"id"`
    ClientID        string  `json:"client_id"`
    ProviderID      string  `json:"provider_id"`
    Kind            string  `json:"kind"`
    Status          string  `json:"status"`
    DietPlanID      *string `json:"diet_plan_id,omitempty"`
    ConversationID  *string `json:"conversation_id,omitempty"` // set after Confirm; absent otherwise
    ScheduledAt     *string `json:"scheduled_at,omitempty"`
    DurationMinutes *int    `json:"duration_minutes,omitempty"`
    LocationAddress *string `json:"location_address,omitempty"`
    MeetingURL      *string `json:"meeting_url,omitempty"`
    PriceCents      int     `json:"price_cents"`
    Currency        string  `json:"currency"`
    CreatedAt       string  `json:"created_at"`
}
```

**Update `toResponse` mapper:**

```go
func toResponse(b *Booking) BookingResponse {
    resp := BookingResponse{
        ID:         b.ID.String(),
        ClientID:   b.ClientID.String(),
        ProviderID: b.ProviderID.String(),
        Kind:       b.Kind,
        Status:     b.Status,
        PriceCents: b.PriceCents,
        Currency:   b.Currency,
        CreatedAt:  b.CreatedAt.Format(time.RFC3339),
    }

    if b.ConversationID != nil {
        s := b.ConversationID.String()
        resp.ConversationID = &s
    }

    // ... existing DietPlanID, ScheduledAt, DurationMinutes, LocationAddress,
    //     MeetingURL mappings unchanged ...

    return resp
}
```

`omitempty` ensures `conversation_id` is absent in pending/cancelled booking responses (zero mobile contract breakage for existing callers).

---

### Group 6: Wiring

---

#### `cmd/api/main.go` (modify)

One change: thread `outboxSvc` and `database` into `booking.NewService`.

Current (line 191):
```go
bookingSvc := booking.NewService(bookingRepo, notifSvc, slogger)
```

New:
```go
bookingSvc := booking.NewService(bookingRepo, notifSvc, slogger, outboxSvc, database)
```

`outboxSvc` is `*outbox.Service` (satisfies `booking.OutboxEnqueuer` structurally). `database` is `*gorm.DB`. Both are already in scope above `bookingSvc`'s construction line. No other changes to `cmd/api/main.go`.

---

#### `cmd/worker/main.go` (modify)

Register the new handler after the existing `conversation.archive` registration (currently line 56):

```go
registry.Register("conversation.create.coach_dm", outbox.NewConversationCreateCoachDMHandler(supaClient))
```

`supaClient` is already in scope (`*supabase.Client`, line 49). `*supabase.Client` satisfies `outbox.SupabaseRestClient` structurally after Group 3 adds `CreateConversationCoachDM`.

---

## 4. Acceptance Criteria

Each criterion is independently checkable.

**Confirm → conversation provisioning:**
- `POST /api/v1/bookings/:id/confirm` (provider JWT) on a pending booking returns HTTP 200 with `conversation_id` set to a non-empty UUID string.
- `supabase_outbox` gains a `conversation.create.coach_dm` row with `status=pending` atomically with the `bookings.status` update to `confirmed` and `bookings.conversation_id` set. If the bookings UPDATE fails, no outbox row exists.
- Within ≤3s (worker poll interval), a `conversations` row with `kind='coach_dm'` and `source_id=booking.id` appears in Supabase.
- Two `chat_participants` rows appear for that `conversation_id`, one for `client_id` and one for `provider_id`.
- Replaying the outbox event (manual `UPDATE supabase_outbox SET status='pending' WHERE ...`) results in no duplicate rows (idempotent via `ON CONFLICT DO NOTHING`).
- A second call to `Confirm` on an already-confirmed booking returns `ErrInvalidTransition` (HTTP 400 or 409 per handler) and no second outbox row is written.

**Cancel → conversation archive (booking was confirmed):**
- `POST /api/v1/bookings/:id/cancel` (either participant JWT) on a confirmed booking returns HTTP 200.
- `supabase_outbox` gains a `conversation.archive` row with `conversation_id` = the value stored in `bookings.conversation_id`. The status update and archive enqueue commit atomically.
- Within ≤3s, `conversations.deleted_at` is set in Supabase.
- The `conversations` SELECT RLS (`deleted_at IS NULL`) makes the conversation invisible to both participants.

**Cancel → no archive (booking was never confirmed):**
- `POST /api/v1/bookings/:id/cancel` on a still-pending booking returns HTTP 200.
- No `conversation.archive` outbox row is written (no conversation was ever provisioned).
- `bookings.conversation_id` remains NULL.

**Complete → no event:**
- `POST /api/v1/bookings/:id/complete` (provider JWT) returns HTTP 200.
- No outbox row of any kind is written.
- The Supabase `conversations` row (if it exists) retains `deleted_at IS NULL` (conversation stays open).

**BookingResponse contract:**
- Pending booking response has no `conversation_id` field (omitempty).
- Confirmed booking response has `conversation_id` set to the provisioned UUID.
- Cancelled booking (was pending) response has no `conversation_id` field.

**Build and test:**
- `go build ./...` clean.
- `go vet ./...` clean.
- `go test ./internal/{booking,outbox,supabase}/... -race -count=1` all pass.

---

## 5. Test Plan

### Unit tests (hand-written fakes — no testify/mock)

#### `internal/outbox/dispatchers_test.go` (modify — extend existing)

Extend the existing `fakeSupabaseClient` struct to add `createConversationCoachDMFn func(ctx context.Context, p outbox.ConversationCreateCoachDMPayload) error`. Update any `var _ SupabaseRestClient = ...` assertion if present.

Add test cases:

- `TestConversationCreateCoachDMHandler_HappyPath`: fake client's `createConversationCoachDMFn` returns nil; verify handler calls `CreateConversationCoachDM` with the decoded payload fields (ConversationID, BookingID, ClientID, ProviderID all match what was enqueued).
- `TestConversationCreateCoachDMHandler_MalformedJSON`: `event.Payload = []byte("not json")`; verify `fmt.Errorf("conversation.create.coach_dm unmarshal: ...")` returned.
- `TestConversationCreateCoachDMHandler_ClientError`: client returns `errors.New("supabase timeout")`; handler returns the error (retry path).

Fake update:
```go
type fakeSupabaseClient struct {
    upsertChatUserFn              func(ctx context.Context, p outbox.UserUpsertPayload) error
    softDeleteChatUserFn          func(ctx context.Context, userID uuid.UUID) error
    createConversationDMFn        func(ctx context.Context, p outbox.ConversationCreateDMPayload) error
    archiveConversationFn         func(ctx context.Context, conversationID uuid.UUID) error
    createConversationCoachDMFn   func(ctx context.Context, p outbox.ConversationCreateCoachDMPayload) error
}
// All five methods; nil fns return nil.
```

#### `internal/supabase/client_test.go` (modify — extend existing)

Add httptest-backed tests for `CreateConversationCoachDM`:

- `TestCreateConversationCoachDM_Success`: server returns 204; verify request hits `/rest/v1/rpc/provision_coach_dm_conversation`, method=POST, headers include `apikey` + `Authorization` + `Content-Type`, body decodes to struct with `p_conv_id`/`p_booking_id`/`p_client`/`p_provider` keys → nil error.
- `TestCreateConversationCoachDM_ServerError`: server returns 500 → error returned.
- `TestCreateConversationCoachDM_ClientError`: server returns 422 → error returned.

#### `internal/booking/service_test.go` (new)

Hand-written fakes only. Use the same pattern as `internal/match/service_test.go`.

Fakes needed:
- `fakeBookingRepo` implementing `booking.Repository` (hand-written; captures calls to `ConfirmTx` and `CancelTx`).
- `fakeOutboxEnqueuer` implementing `booking.OutboxEnqueuer` (records `Enqueue` calls: eventType, aggregateID, payload).
- `fakeBookingNotifier` implementing `booking.BookingNotifier` (returns nil).

**Tests:**

1. `TestConfirm_HappyPath_EnqueuesCreateCoachDM`:
   - Fake repo's `authorize` returns a booking with `ClientID=alice, ProviderID=bob, Status=pending`.
   - Fake `ConfirmTx` returns nil and records the call.
   - Fake enqueuer captures `Enqueue(ctx, tx, "conversation.create.coach_dm", bookingID, payload)`.
   - Assert: `SwipeResponse.ConversationID != nil` (via `BookingResponse.ConversationID`); enqueuer called exactly once with correct event type; payload `ClientID` = alice, `ProviderID` = bob, `BookingID` = booking ID.
   - **Note:** `ConfirmTx` is the DB-txn-bound method. In the unit test the fake `ConfirmTx` records calls and invokes `enqueuer.Enqueue` directly (no actual `gorm.DB`). This mirrors B5's `CreateMatchWithOutbox` unit-test approach — the fake enqueuer captures the call without a real transaction. Document this in test comments.

2. `TestConfirm_NotProvider_ReturnsForbidden`:
   - Caller is `clientID` (not `providerID`) → `ErrForbidden`. No enqueue.

3. `TestConfirm_AlreadyConfirmed_ReturnsInvalidTransition`:
   - Fake `ConfirmTx` returns `ErrInvalidTransition` → service propagates it.

4. `TestConfirm_NilEnqueuer_FallbackSucceeds`:
   - `NewService(..., nil, nil)` — nil db/enqueuer guard active.
   - Fake `ConfirmTx` falls back to `UpdateStatus` (no enqueue).
   - Returns non-error, no panic.

5. `TestCancel_WasConfirmed_EnqueuesArchive`:
   - Booking has `Status=confirmed, ConversationID=&someUUID`.
   - `CancelTx` returns nil; enqueuer receives `conversation.archive` with `payload.ConversationID = someUUID` and `payload.Reason = "booking_cancelled"`.

6. `TestCancel_WasPending_SkipsArchive`:
   - Booking has `Status=pending, ConversationID=nil`.
   - `CancelTx` returns nil; enqueuer called zero times.
   - Returns non-error.

7. `TestCancel_AlreadyCancelled_ReturnsInvalidTransition`:
   - Booking `Status=cancelled` → service returns `ErrInvalidTransition` before calling `CancelTx`.

8. `TestComplete_EmitsNoEvent`:
   - `Complete` (provider JWT, confirmed booking) calls `UpdateStatus` (existing non-transactional path); enqueuer is NOT called at all.

**DB-transaction coverage note:** `ConfirmTx` and `CancelTx` open `db.WithContext(ctx).Transaction(...)`. In unit tests, `db` is nil so the nil-guard triggers and the fake repo's non-transactional path runs. The actual `gorm.DB.Transaction` closure (containing the `UPDATE bookings` + `enqueuer.Enqueue` calls) is only exercised in the lead's live smoke (same precedent as B5: 0% unit coverage on txn closures, no sqlmock driver in go.sum).

---

## 6. Design Decisions Summary

| # | Decision | Rationale |
|---|---|---|
| D1 | Additive `provision_coach_dm_conversation()` RPC (not a generalized function) | B5 RPC just shipped; additive approach avoids regression risk on a live worker path. DRY gain is minimal. |
| D2 | `bookings.conversation_id UUID NULL` column | Only source-of-truth-consistent approach for Cancel to resolve the convID without a Supabase round-trip. Consistent with B5's match→conversations FK idiom. |
| D3 | `uuid.New()` pre-txn + UNIQUE(kind,source_id) idempotency guard | CAS in `ConfirmTx` prevents duplicate Confirms; RPC's ON CONFLICT protects against worker replay. Two-layer idempotency. |
| D4 | `BookingResponse.ConversationID *string` with `omitempty` | Matches existing `BookingResponse` UUID-as-string convention; omitempty avoids mobile contract break for pending bookings. |

---

## 7. Risks and Open Questions

### R1 — SECURITY: service_role-only EXECUTE grant (CRITICAL, NON-NEGOTIABLE)

Same finding as B5: `REVOKE EXECUTE … FROM PUBLIC` alone is insufficient on Supabase (empirically verified). The `provision_coach_dm_conversation` migration MUST do:

```sql
REVOKE EXECUTE ON FUNCTION provision_coach_dm_conversation(UUID, UUID, UUID, UUID)
  FROM PUBLIC, anon, authenticated;
GRANT EXECUTE ON FUNCTION provision_coach_dm_conversation(UUID, UUID, UUID, UUID)
  TO service_role;
```

Post-deploy verification: run `SELECT grantee FROM aclexplode(proacl) WHERE privilege_type='EXECUTE' FROM pg_proc WHERE proname='provision_coach_dm_conversation'` — must show only `postgres` and `service_role`. Any appearance of `anon` or `authenticated` is a security regression.

Forge must NOT omit the explicit revoke-by-name. A SECURITY DEFINER function callable by `authenticated` lets any valid Supabase JWT caller forge coach_dm conversations.

### R2 — FK ordering / retry for coach_dm handler

`chat_participants.user_id` FKs to `chat_users(id)`. Both client and provider must be mirrored (via `user.upsert` outbox events) before `provision_coach_dm_conversation` can insert their participant rows. In practice:
- The coach (provider) logs in → `user.upsert` enqueued → mirrored before the coach can ever accept a booking.
- The client logs in → `user.upsert` enqueued → mirrored before the client can create a booking.

If a `user.upsert` is still pending when `conversation.create.coach_dm` drains, the RPC will fail with a FK violation. `NewConversationCreateCoachDMHandler` MUST return the error (not swallow it) so the outbox retries. The exponential backoff handles the ordering gap. Forge must NOT swallow or `slog.Warn + return nil` the FK error.

### R3 — `bookings.conversation_id` retroactive backfill

Pre-B6 bookings that are already `confirmed` have `conversation_id=NULL`. If a provider/client for such a booking cancels it after B6 deploys, `Cancel` will skip the archive enqueue (correct behavior: no coach_dm conversation was ever provisioned pre-B6). This is silent and correct — log a `slog.Info` in `Cancel` when skipping: `"cancel: booking had no conversation_id, skipping archive"` with `booking_id` field.

### R4 — `bookings.conversation_id` migration timing

Migration `000014` must be applied before the updated API binary starts (otherwise `ConfirmTx`'s `UPDATE bookings SET conversation_id=?` will fail with "column does not exist"). This is the normal golang-migrate ordering contract already enforced by `cmd/migrate` at startup. No special handling needed.

### R5 — `booking.OutboxEnqueuer` requires `gorm.io/gorm` import in `service.go`

`service.go` currently does not import `gorm.io/gorm`. The `OutboxEnqueuer` interface has a `tx *gorm.DB` parameter, and `NewService` accepts `*gorm.DB`. Both force the import. Clean and consistent with `internal/match/service.go`.

### R6 — Import cycle check: `booking` → `outbox`

`internal/booking/repository.go` will import `internal/outbox` (for `ConversationCreateCoachDMPayload` and `ConversationArchivePayload`). Verify no cycle: `outbox` imports `gorm.io/gorm` + `github.com/google/uuid` + stdlib — it does NOT import `booking`. Import is safe.

### R7 — `messages_insert_v2` RLS covers coach_dm (no change needed)

The `messages_insert_v2` policy from B5 checks `chat_is_participant(conversation_id, auth.uid()::uuid)` — the `chat_is_participant` helper queries `chat_participants` without filtering on conversation `kind`. A coach_dm participant is valid under the same policy. No new RLS migration is needed for B6.

### R8 — Realtime publication covers coach_dm (no change needed)

`messages` was added to `supabase_realtime` in B5 (`20260528000002`). Messages in coach_dm conversations are in the same table; they are automatically covered. No migration needed.

---

## 8. Files Table

| File | Action | Notes |
|---|---|---|
| `supabase/migrations/20260529000001_provision_coach_dm_rpc.sql` | CREATE | SECURITY DEFINER RPC; service_role-only EXECUTE grant |
| `supabase/down-migrations/20260529000001_provision_coach_dm_rpc_down.sql` | CREATE | DROP FUNCTION |
| `migrations/000014_add_booking_conversation_id.up.sql` | CREATE | `ALTER TABLE bookings ADD COLUMN conversation_id UUID` |
| `migrations/000014_add_booking_conversation_id.down.sql` | CREATE | `ALTER TABLE bookings DROP COLUMN IF EXISTS conversation_id` |
| `internal/supabase/client.go` | MODIFY | Add `CreateConversationCoachDM`; no new imports |
| `internal/outbox/dispatchers.go` | MODIFY | Add `ConversationCreateCoachDMPayload`, `NewConversationCreateCoachDMHandler`; extend `SupabaseRestClient` |
| `internal/booking/model.go` | MODIFY | Add `ConversationID *uuid.UUID` field to `Booking` struct |
| `internal/booking/service.go` | MODIFY | Add `OutboxEnqueuer` interface; extend `Service` struct + `NewService`; rewrite `Confirm` + `Cancel`; comment `Complete` with explicit "no event" note |
| `internal/booking/repository.go` | MODIFY | Add `ConfirmTx` + `CancelTx` to `Repository` interface + `PGRepository` impl; import `internal/outbox`; keep `UpdateStatus` unchanged |
| `internal/booking/dto.go` | MODIFY | Add `ConversationID *string` to `BookingResponse`; update `toResponse` |
| `cmd/api/main.go` | MODIFY | `booking.NewService(bookingRepo, notifSvc, slogger, outboxSvc, database)` |
| `cmd/worker/main.go` | MODIFY | Register `conversation.create.coach_dm` handler |
| `internal/outbox/dispatchers_test.go` | MODIFY | Extend `fakeSupabaseClient`; add 3 new test cases |
| `internal/supabase/client_test.go` | MODIFY | Add 3 new httptest-backed tests for `CreateConversationCoachDM` |
| `internal/booking/service_test.go` | CREATE | 8 unit tests for Confirm + Cancel + Complete booking outbox paths |

**Total: 4 files created (2 SQL + 2 SQL), 11 files modified, 1 test file created.**

---

## 9. Out of Scope (Explicit)

The following must NOT appear in Forge's implementation:

- `Complete` → `conversation.archive` event. §J.2 #1 is resolved: keep open. Forge must not add this.
- `messages_insert_v2` RLS modification — B5 already covers coach_dm participants.
- `supabase_realtime` publication change — B5 already covers the `messages` table.
- Any write to the App PG `conversations` table for a `coach_dm` row — that table has `match_id NOT NULL`; it cannot represent coach_dm conversations. Supabase-only.
- `chat_presence` table, RLS, or Realtime for presence — B7.
- Legacy `internal/chat/` removal — B8.
- Block/unblock outbox events.
- Per-conversation mute.
- GDPR cascade delete.
- Generalization of `provision_dm_conversation` — additive-only, B5's function is untouched.

---

## 10. Handoff to Forge

Implement in this order:

1. **SQL migrations** (Group 1 + Group 2): Supabase RPC migration + App PG column migration + both down files. Verify SQL lints cleanly.
2. **Supabase client** (Group 3): add `CreateConversationCoachDM` to `internal/supabase/client.go`; extend `internal/supabase/client_test.go` with 3 new tests.
3. **Outbox dispatchers** (Group 4): add payload type + handler + extend interface in `internal/outbox/dispatchers.go`; extend `internal/outbox/dispatchers_test.go` with 3 new tests (including extended `fakeSupabaseClient`).
4. **Booking domain** (Group 5): modify `model.go`, `service.go`, `repository.go`, `dto.go`; create `service_test.go`.
5. **Wiring** (Group 6): modify `cmd/api/main.go` and `cmd/worker/main.go`.

After each group: `go build ./... && go vet ./...`. After step 4: `go test ./internal/{booking,outbox,supabase}/... -race -count=1`.

**Hard constraints to carry:**

- Outbox row MUST commit in the same transaction as the `bookings` status update and `conversation_id` write. No exceptions.
- `conversation_id` is allocated in Go (`uuid.New()`) BEFORE the transaction opens; it is the SAME UUID stored in `bookings.conversation_id` AND used as `conversations.id` in Supabase.
- `NewConversationCreateCoachDMHandler` MUST return FK errors (do NOT swallow).
- `Complete` emits NO outbox event. Do not add one.
- All test fakes are hand-written structs. No testify/mock.
- The `provision_coach_dm_conversation` EXECUTE grant is to `service_role` ONLY — `REVOKE FROM PUBLIC, anon, authenticated` is mandatory (see R1).
- No write to App PG `conversations` table for coach_dm rows.
- `BookingResponse.ConversationID` is `*string` with `json:"conversation_id,omitempty"`.
- `ConfirmTx` and `CancelTx` have nil-db guards (test path) matching `match.Service.Unmatch`'s guard pattern.

**Suggested commit message** (Conventional Commits):

```
feat(chat): phase 5 B6 — booking confirm/cancel → coach_dm conversation provisioning
```
