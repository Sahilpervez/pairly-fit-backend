# Phase 5 — B8: Legacy Chat Removal

**Status:** Ready for implementation  
**Depends on:** B5 (match→DM), B6 (booking→coach_DM), B7 (presence) — all committed and smoke-verified  
**Migration baseline:** 000014 is `add_booking_conversation_id` (B6); next available numbers are 000015 and 000016  
**Design doc:** `docs/phase5-supabase-chat-design.md` §B8 (lines 1439–1450) — understates scope; this spec is authoritative

---

## Goal

Hard-cut the legacy local-Postgres chat system. After B8:

- `conversations`, `messages`, `message_reads` tables do not exist in the App PG database.
- `internal/chat/` package does not exist; no import of it survives anywhere.
- Match creation still provisions a Supabase DM conversation via outbox and now also stores the allocated `conversation_id` on the `matches` row.
- Unmatch still emits `conversation.archive` for the correct conversation_id, resolved from `matches.conversation_id` rather than the deleted `conversations` table, with a nil-guard for pre-B8 matches.
- Match-list endpoint continues to work; `last_message_at` preview is dropped from the response (mobile sources previews from Supabase Realtime).
- `go build ./...`, `go vet ./...`, `go test ./...` are green.

---

## Current State

### App PG tables (created in `migrations/000006_create_chat_tables.up.sql`)

| Table | Key columns |
|---|---|
| `conversations` | `id UUID PK`, `match_id UUID UNIQUE NOT NULL REFERENCES matches(id) ON DELETE CASCADE`, `last_message_at TIMESTAMPTZ` |
| `messages` | `id UUID PK`, `conversation_id UUID NOT NULL REFERENCES conversations(id) ON DELETE CASCADE`, `sender_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE` |
| `message_reads` | `(message_id UUID, user_id UUID) PK`, FKs to `messages` and `users` |

### Packages to remove

`internal/chat/` — five files (`dto.go`, `handler.go`, `model.go`, `repository.go`, `service.go`). The repository imports `internal/match` for `match.Conversation{}` and `match.Match{}`. The handler is the only caller of the REST chat API.

### Live cross-package dependencies on the `conversations` table

**`internal/discovery`** (`repository.go` `CreateMatchWithOutbox`, line ~224):  
Inserts a legacy `conversations` row inside the match+outbox transaction. The allocated `convID` is the same UUID used in the outbox payload and in Supabase. The repository interface (`DiscoveryRepository`) also exposes `CreateConversation`. The `Conversation` model is defined in `internal/discovery/model.go`.

**`internal/match`** (`repository.go`):  
- `GetConversationByMatchID` (line 102): reads `conversations WHERE match_id = ?`.  
- `GetMatches` (line 45): `LEFT JOIN conversations ON conversations.match_id = matches.id` to pull `last_message_at`.  
- `Conversation` GORM model defined in `internal/match/model.go`.

**`internal/match`** (`service.go`):  
- `Unmatch` (line 93): calls `repo.GetConversationByMatchID` to resolve `conv.ID` before the archive enqueue transaction.

### What `matches` table currently holds

The `matches` table has no `conversation_id` column (confirmed: no migration adds it; only `bookings` has `conversation_id` from migration 000014). The conversation UUID is only available in the `conversations.id` column (keyed by `match_id`).

### `cmd/api/main.go` wiring

Lines to remove:
- `chatRepo := chat.NewPGRepository(database)` (line ~158)
- `chatSvc := chat.NewService(chatRepo, notifSvc, blob, slogger)` (line ~189)
- `chatH := chat.NewHandler(chatSvc)` (line ~207)
- `chatH` parameter in `wireRoutes(...)` call (line ~222)
- `chatH *chat.Handler` in `wireRoutes` function signature (line ~266)
- `chatH.Register(authed)` in `wireRoutes` body (line ~297)
- `import "github.com/pairly/fit-backend/internal/chat"` in the import block

`blob` must be KEPT — it is also consumed by `user.NewService` (line ~179). `internal/chatadmin` must be KEPT — it is independent of `internal/chat` and owns the B4 presign endpoint.

---

## Proposed Approach

### Step 1 — Migration 000015: add `matches.conversation_id` + backfill

File: `migrations/000015_add_match_conversation_id.up.sql`

```sql
-- migrations/000015_add_match_conversation_id.up.sql
-- Adds a nullable conversation_id column to matches.
-- Mirrors the pattern of 000014 (bookings.conversation_id from B6).
-- Set by discovery.Service.Swipe atomically with the match create and the
-- conversation.create.dm outbox enqueue. Null for pre-B8 matches that
-- were created before this column existed.
-- Backfilled from the legacy conversations table before that table is
-- dropped in migration 000016.

ALTER TABLE matches ADD COLUMN conversation_id UUID;

-- Backfill: copy conversation IDs from the legacy table while it still exists.
-- Matches with no conversation row (pre-B5 legacy matches) remain NULL.
UPDATE matches
SET conversation_id = c.id
FROM conversations c
WHERE c.match_id = matches.id;
```

File: `migrations/000015_add_match_conversation_id.down.sql`

```sql
ALTER TABLE matches DROP COLUMN IF EXISTS conversation_id;
```

### Step 2 — Migration 000016: drop legacy chat tables

File: `migrations/000016_drop_legacy_chat_tables.up.sql`

```sql
-- migrations/000016_drop_legacy_chat_tables.up.sql
-- approved-destructive
-- Removes the three legacy local-Postgres chat tables now that all chat
-- lives in hosted Supabase (B5 match→DM, B6 booking→coach_DM).
-- conversation_id values have been backfilled to matches (migration 000015)
-- before this runs.
-- FK order: message_reads → messages → conversations.

DROP TABLE IF EXISTS message_reads;
DROP TABLE IF EXISTS messages;
DROP TABLE IF EXISTS conversations;
```

File: `migrations/000016_drop_legacy_chat_tables.down.sql`

Down migration recreates all three tables verbatim from `000006_create_chat_tables.up.sql`, including the indexes and the conditional publication membership block. It does NOT attempt to restore the data (data migration rollback is out of scope for v1).

```sql
-- migrations/000016_drop_legacy_chat_tables.down.sql
-- Recreates the legacy chat tables dropped in 000016.up.
-- Data is NOT restored (rollback only restores schema).

CREATE TABLE conversations (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    match_id UUID UNIQUE NOT NULL REFERENCES matches(id) ON DELETE CASCADE,
    last_message_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_conversations_match ON conversations(match_id);
CREATE INDEX idx_conversations_last_msg ON conversations(last_message_at DESC NULLS LAST);

CREATE TABLE messages (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    conversation_id UUID NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
    sender_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    kind TEXT NOT NULL DEFAULT 'text' CHECK (kind IN ('text', 'image', 'gif')),
    body TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    deleted_at TIMESTAMPTZ
);

CREATE INDEX idx_messages_conversation ON messages(conversation_id, created_at DESC);
CREATE INDEX idx_messages_sender ON messages(sender_id);

CREATE TABLE message_reads (
    message_id UUID REFERENCES messages(id) ON DELETE CASCADE,
    user_id UUID REFERENCES users(id) ON DELETE CASCADE,
    read_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (message_id, user_id)
);

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_publication WHERE pubname = 'supabase_realtime') THEN
        ALTER PUBLICATION supabase_realtime ADD TABLE messages, message_reads;
    END IF;
END $$;
```

### Step 3 — `internal/match`: add `ConversationID` to model, refactor service + repository

#### `internal/match/model.go`

Add `ConversationID *uuid.UUID` to the `Match` struct:

```go
type Match struct {
    ID             uuid.UUID  `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
    UserAID        uuid.UUID  `gorm:"column:user_a_id;not null"`
    UserBID        uuid.UUID  `gorm:"column:user_b_id;not null"`
    ConversationID *uuid.UUID `gorm:"column:conversation_id"`
    CreatedAt      time.Time  `gorm:"not null;default:now()"`
    UnmatchedAt    *time.Time `gorm:"column:unmatched_at"`
    UnmatchedBy    *uuid.UUID `gorm:"column:unmatched_by"`
}
```

Delete the `Conversation` struct entirely from `model.go`. No other package in `internal/match` uses it after the refactor.

#### `internal/match/repository.go`

**Remove:**
- `GetConversationByMatchID` from the `MatchRepository` interface.
- The `PGRepository.GetConversationByMatchID` implementation.
- `conversations` LEFT JOIN from `GetMatches` — remove the `Joins(...)` call and remove `conversations.last_message_at` from the `Select(...)` list.
- `LastMessageAt *string` and `LastMessageText *string` fields from `MatchWithPreview`.

**`GetMatches` after change** selects only match columns and the CASE expression for `other_user_id`. The `OtherUserName`, `OtherUserPhoto`, `OtherUserFit` placeholder strings remain (they are populated by the existing `''` literals already hardcoded in the SELECT — no behaviour change there). The `MatchWithPreview` struct loses its `LastMessageAt` and `LastMessageText` fields.

#### `internal/match/service.go`

**`Unmatch` refactor:** replace the `GetConversationByMatchID` call with a direct read of `m.ConversationID` (already loaded by `GetMatch`):

```
// OLD
conv, err := s.repo.GetConversationByMatchID(ctx, matchID)
if err != nil { return err }
if conv == nil { slog.Warn... }

// NEW
if m.ConversationID == nil {
    slog.WarnContext(ctx, "unmatch: match has no conversation_id, skipping archive",
        "match_id", matchID)
}
```

The enqueue block changes from `conv.ID` to `*m.ConversationID`. The nil-guard and warn semantics are identical — legacy matches (pre-B8, `conversation_id IS NULL`) silently skip the archive event. The `Conversation` type reference in the service is deleted.

#### `internal/match/service.go` — `ConversationArchivePayload` enqueue

```go
if m.ConversationID != nil && s.enqueuer != nil {
    return s.enqueuer.Enqueue(ctx, tx, "conversation.archive", *m.ConversationID,
        ConversationArchivePayload{
            ConversationID: *m.ConversationID,
            Reason:         "unmatched",
        })
}
```

### Step 4 — `internal/match/dto.go`: drop `Preview` / `MessagePreview`

`ListMatches` / `ListMatchItem` already do not populate any preview (the service builds `MatchListItem`, not `MatchResponse`). `MatchResponse.Preview` is `omitempty` and currently only exists in the DTO. The `MessagePreview` struct and the `Preview *MessagePreview` field in `MatchResponse` can be deleted in this step. `MatchListItem` is unchanged — it never had a preview field.

This is a minor intentional public-contract change: the `preview` field disappears from `GET /api/v1/matches` response objects. Mobile now sources message previews from Supabase Realtime. Document this in the commit message.

### Step 5 — `internal/match/*_test.go`: update fakes

`fakeMatchRepo` in `service_test.go` currently has a `getConversationByMatch` function field and `GetConversationByMatchID` method. After the interface change, remove both. Tests that previously set up `getConversationByMatch` must instead set up `getMatch` to return a `Match` with `ConversationID` set (or nil for the skip-archive cases).

Affected test cases:
- `TestUnmatch_NilDBFallback_UsesLegacyPath` — remove `getConversationByMatch` setup; set `ConversationID` on the match returned by `getMatch`.
- `TestUnmatch_NoConversation_SkipsEnqueue` — set `ConversationID: nil` on the returned match.
- `TestUnmatch_GetConversationError_Propagates` — this test verified that a `GetConversationByMatchID` error propagates. After removal, this test becomes moot and should be deleted (the error path no longer exists).
- `TestUnmatch_GetMatchError_Propagates` — unchanged.
- `TestUnmatch_NotFound_ReturnsError` — unchanged.
- `TestUnmatch_NotAuthorized_ReturnsError` — unchanged.
- `TestUnmatch_UnmatchTxError_Propagates` — unchanged.

Also remove `buildConversation` helper from the test file (it builds a `*Conversation` which no longer exists in the package).

### Step 6 — `internal/discovery`: remove legacy conv write, thread `conversation_id` through match

#### `internal/discovery/model.go`

Delete the `Conversation` struct.

#### `internal/discovery/repository.go`

**Interface changes:**
- Remove `CreateConversation(ctx context.Context, conv *Conversation) error` from `DiscoveryRepository`.
- Change `CreateMatchWithOutbox` signature — remove the `conv *Conversation` parameter:

```go
CreateMatchWithOutbox(
    ctx      context.Context,
    match    *Match,
    convID   uuid.UUID,
    enqueuer OutboxEnqueuer,
    userAID  uuid.UUID,
    userBID  uuid.UUID,
) error
```

**`PGRepository.CreateMatchWithOutbox` implementation changes:**
- Step 1: `tx.Create(match)` — match already has `ConversationID` set by the caller.
- Step 2: DELETE the `tx.Create(conv)` call (legacy `conversations` row write).
- Step 3: `enqueuer.Enqueue(...)` — passes `convID` directly instead of `conv.ID`. Payload unchanged.

**Remove `PGRepository.CreateConversation`** implementation.

**`internal/discovery/model.go`** — no `Match` struct change needed here because `discovery.Match` is a separate local struct (only `UserAID`, `UserBID`, `ID`, `CreatedAt`). Add `ConversationID *uuid.UUID` to `discovery.Match` so the GORM create sets the column:

```go
type Match struct {
    ID             uuid.UUID  `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
    UserAID        uuid.UUID  `gorm:"column:user_a_id;not null"`
    UserBID        uuid.UUID  `gorm:"column:user_b_id;not null"`
    ConversationID *uuid.UUID `gorm:"column:conversation_id"`
    CreatedAt      time.Time  `gorm:"not null;default:now()"`
}
```

#### `internal/discovery/service.go`

Remove the `conv := &Conversation{...}` construction. Pass `convID` (already allocated) directly to `CreateMatchWithOutbox`:

```go
convID := uuid.New()
match := &Match{
    ID:             uuid.New(),
    UserAID:        userAID,
    UserBID:        userBID,
    ConversationID: &convID,
}

if s.enqueuer != nil {
    if err := s.repo.CreateMatchWithOutbox(
        ctx, match, convID, s.enqueuer, userAID, userBID,
    ); err != nil {
        return nil, err
    }
} else {
    // Soft-fail: no enqueuer (test path). Fall back to match-only create.
    if err := s.repo.CreateMatch(ctx, match); err != nil {
        return nil, err
    }
    // No conversation create — legacy fallback no longer writes to conversations.
}
```

The `else` branch's `CreateConversation` call is also removed.

#### `internal/discovery/service_swipe_test.go`

`fakeDiscoveryRepo` has `createConversation` function field and `CreateConversation` method — delete both. Change `createMatchWithOutbox` field signature to match the updated interface (drop `conv *Conversation` parameter). Update all four test cases that pass `conv` to `createMatchWithOutbox` to use the new signature. Verify the existing assertion `assert.NotNil(t, resp.ConversationID)` still holds (it will, because the service still allocates `convID` and returns it).

### Step 7 — delete `internal/chat/`

Delete all five files:
- `internal/chat/dto.go`
- `internal/chat/handler.go`
- `internal/chat/model.go`
- `internal/chat/repository.go`
- `internal/chat/service.go`

No other package outside `cmd/api/main.go` imports `internal/chat` (verified: `chat/repository.go` imports `internal/match`, not the reverse; `internal/chatadmin` is independent).

### Step 8 — `cmd/api/main.go`: remove chat wiring

Remove:
- `import "github.com/pairly/fit-backend/internal/chat"` from import block.
- `chatRepo := chat.NewPGRepository(database)` (~line 158).
- `chatSvc := chat.NewService(chatRepo, notifSvc, blob, slogger)` (~line 189).
- `chatH := chat.NewHandler(chatSvc)` (~line 207).
- `chatH` from the `wireRoutes(...)` call (~line 222).
- `chatH *chat.Handler` parameter from `wireRoutes` function signature (~line 266).
- `chatH.Register(authed)` from `wireRoutes` body (~line 297).

`blob`, `notifSvc`, and `chatadminH` are unaffected.

### Step 9 — Swagger regen

Run `make swagger` after step 8. The chat REST endpoints (`/conversations`, `/messages`, etc.) disappear from the generated spec. The chatadmin presign endpoint (`/chat/upload-url`) remains. Commit the updated `docs/swagger.json` (or wherever the project outputs swagger artifacts) as part of this PR.

---

## Files to Change

| File | Action | Notes |
|---|---|---|
| `migrations/000015_add_match_conversation_id.up.sql` | CREATE | `ALTER TABLE matches ADD COLUMN conversation_id UUID` + backfill UPDATE |
| `migrations/000015_add_match_conversation_id.down.sql` | CREATE | `ALTER TABLE matches DROP COLUMN IF EXISTS conversation_id` |
| `migrations/000016_drop_legacy_chat_tables.up.sql` | CREATE | `-- approved-destructive` DROP TABLE message_reads, messages, conversations |
| `migrations/000016_drop_legacy_chat_tables.down.sql` | CREATE | Recreate three tables from 000006 verbatim |
| `internal/match/model.go` | EDIT | Add `ConversationID *uuid.UUID` to `Match`; delete `Conversation` struct |
| `internal/match/repository.go` | EDIT | Remove `GetConversationByMatchID` from interface + impl; drop conversations JOIN in `GetMatches`; remove `LastMessageAt`/`LastMessageText` from `MatchWithPreview` |
| `internal/match/service.go` | EDIT | `Unmatch`: read `m.ConversationID` instead of calling `GetConversationByMatchID` |
| `internal/match/dto.go` | EDIT | Delete `MessagePreview` struct and `Preview *MessagePreview` from `MatchResponse` |
| `internal/match/service_test.go` | EDIT | Remove `getConversationByMatch` fake field/method; remove `buildConversation` helper; update affected test cases; delete `TestUnmatch_GetConversationError_Propagates` |
| `internal/discovery/model.go` | EDIT | Delete `Conversation` struct; add `ConversationID *uuid.UUID` to `Match` struct |
| `internal/discovery/repository.go` | EDIT | Remove `CreateConversation` from interface + impl; change `CreateMatchWithOutbox` signature (drop `conv` param); remove legacy conv write from impl body |
| `internal/discovery/service.go` | EDIT | Remove `conv := &Conversation{...}` construction; set `match.ConversationID = &convID`; pass `convID` to updated `CreateMatchWithOutbox`; remove `CreateConversation` from else-branch |
| `internal/discovery/service_swipe_test.go` | EDIT | Remove `createConversation` fake field/method; update `createMatchWithOutbox` fake to new signature; update four test cases using the new signature |
| `internal/chat/dto.go` | DELETE | Entire file |
| `internal/chat/handler.go` | DELETE | Entire file |
| `internal/chat/model.go` | DELETE | Entire file |
| `internal/chat/repository.go` | DELETE | Entire file |
| `internal/chat/service.go` | DELETE | Entire file |
| `cmd/api/main.go` | EDIT | Remove chat import + chatRepo/chatSvc/chatH vars; remove from wireRoutes call + signature + body |
| `docs/swagger.json` (or equiv.) | REGEN | Run `make swagger`; commit output |

---

## Acceptance Criteria

1. **Build clean:** `go build ./...` exits 0. `grep -r "internal/chat"` returns no results outside of `docs/` and `git` history.

2. **Tables gone:** After `migrate up` to 000016 on a fresh App PG, `\dt` shows no `conversations`, `messages`, or `message_reads` tables.

3. **Column present and backfilled:** `matches.conversation_id` exists after migration 000015. All `matches` rows that had a corresponding `conversations` row carry a non-null `conversation_id`. Matches with no `conversations` row (pre-B5 legacy) have `conversation_id IS NULL`.

4. **New match provisions Supabase DM:** Mutual swipe → `matches.conversation_id` is set; outbox table contains exactly one `conversation.create.dm` event for the match; NO row is inserted into `conversations` (table does not exist).

5. **Unmatch archives:** Unmatch on a post-B8 match (with `conversation_id` set) → `outbox_events` table contains a `conversation.archive` event with the correct `conversation_id`.

6. **Unmatch nil-guard:** Unmatch on a legacy match (`conversation_id IS NULL`) → succeeds without error; no `conversation.archive` event enqueued.

7. **Match list works:** `GET /api/v1/matches` returns 200 with match objects that have no `preview` field (or `preview: null`/absent). No 500s.

8. **Down migrations reversible:** Running `migrate down` from 000016 restores the three tables; running `migrate down` from 000015 drops the `conversation_id` column from `matches`.

9. **Tests green:** `go test ./...` exits 0. No new test failures introduced.

10. **Swagger updated:** Chat REST endpoints (`/conversations`, `/messages`) no longer appear in the generated swagger spec.

---

## Test Plan

### Unit tests

**`internal/discovery` (`service_swipe_test.go`)**

All four existing tests must pass with the updated fake signatures:

- `TestSwipe_MutualMatch_EnqueuesConversationCreateDM`: verify the match object passed to `createMatchWithOutbox` has a non-nil `ConversationID` field, and that `resp.ConversationID` is non-nil and equals `match.ConversationID`. Assert `createConversation` is NOT called (it no longer exists — this assertion becomes implicit).
- `TestSwipe_NoMatch_NoEnqueue`: `resp.ConversationID` is nil.
- `TestSwipe_MutualMatch_OutboxEnqueuerNil_NoBlobWrite`: uses else-branch; `CreateMatch` is called; no conversation create.
- `TestSwipe_CreateMatchWithOutbox_Error_Propagates`: error propagates.

Add one new assertion to `TestSwipe_MutualMatch_EnqueuesConversationCreateDM`: the `Match` passed to `createMatchWithOutbox` must have `ConversationID != nil`.

**`internal/match` (`service_test.go`)**

Existing passing tests must remain passing with updated fakes:

- `TestUnmatch_NilDBFallback_UsesLegacyPath`: `getMatch` returns a match with `ConversationID` set to a non-nil UUID. Remove `getConversationByMatch` setup. Assertions unchanged: `unmatchCalled == true`, `enqueuer.calls` is empty (nil-db path).
- `TestUnmatch_NoConversation_SkipsEnqueue`: `getMatch` returns a match with `ConversationID: nil`. Remove `getConversationByMatch` setup. Assertions unchanged.
- `TestUnmatch_NotFound_ReturnsError`: no change.
- `TestUnmatch_NotAuthorized_ReturnsError`: no change.
- `TestUnmatch_GetMatchError_Propagates`: remove `getConversationByMatch` setup (it was asserting `convLookupCalled == false`, which remains trivially true after removal). Assertion on `enqueuer.calls` empty: unchanged.
- `TestUnmatch_UnmatchTxError_Propagates`: no change.
- DELETE `TestUnmatch_GetConversationError_Propagates` — the code path it exercised no longer exists.

### Build and vet

```
go build ./...
go vet ./...
```

Both must exit 0. Run after each step (not only at the end) to catch compile errors early.

### Full test suite

```
go test ./...
```

Must exit 0 before creating the PR.

### Live smoke (to be run by parent agent / developer after migration)

1. Run `migrate up` against a local or staging App PG on the B8 branch.
2. Confirm `\dt` shows no `conversations`, `messages`, `message_reads`.
3. Confirm `\d matches` shows `conversation_id uuid` column.
4. Trigger a mutual swipe via the API. Confirm:
   - `SELECT conversation_id FROM matches WHERE id = '<match_id>'` returns a non-null UUID.
   - `SELECT * FROM outbox_events WHERE event_type = 'conversation.create.dm'` returns the event.
   - Supabase DM conversation is provisioned (check via Supabase dashboard or `service_role` query).
5. Call `DELETE /api/v1/matches/<match_id>`. Confirm:
   - `SELECT * FROM outbox_events WHERE event_type = 'conversation.archive'` returns the event.
6. Create a legacy match directly in the DB (`INSERT INTO matches (id, user_a_id, user_b_id) VALUES (...)` without `conversation_id`). Call `DELETE /api/v1/matches/<id>`. Confirm: 204 returned, no `conversation.archive` event enqueued.
7. Call `GET /api/v1/matches`. Confirm: 200, `preview` key absent or null in response objects.
8. Confirm `GET /openapi.json` (or swagger UI) shows no `/conversations` or `/messages` endpoints.

---

## Migration Ordering Rationale

000015 runs **before** 000016 because:

- 000015 adds `matches.conversation_id` and immediately backfills it by joining `matches` to `conversations` (`UPDATE matches SET conversation_id = c.id FROM conversations c WHERE c.match_id = matches.id`).
- This backfill requires `conversations` to still exist.
- 000016 then drops `conversations` (and `messages`, `message_reads`).

If the order were reversed, the backfill would have nothing to join against and all pre-B8 matches would lose their conversation_id, making Unmatch unable to emit archive events for them.

---

## Risks / Open Questions

### 1. Soft-fail else-branch in `discovery/service.go`

The else-branch (no enqueuer injected) currently calls both `CreateMatch` and `CreateConversation`. After B8, `CreateConversation` is removed. The else-branch should call only `CreateMatch`. Because the `Conversation` table no longer exists, any accidental call to a removed method will panic at test-time, not silently. Verify that no test path exercises this branch with a non-nil enqueuer expectation.

### 2. `match.Conversation{}` reference in `internal/chat/repository.go`

`chat/repository.go` line 80 uses `match.Conversation{}` for GORM scanning. The entire `internal/chat/` package is deleted in step 7, so this reference disappears with it. No separate fix needed. Confirm by checking that `match.Conversation` is not imported anywhere outside `internal/chat` after the delete.

### 3. Pre-B8 matches in production with existing `conversations` rows

The backfill migration (000015) is a `UPDATE ... FROM conversations` with a WHERE join. It runs in a single statement. On large tables this may take a few seconds; it does not lock reads on `matches` (Postgres row-level locking). No advisory lock is needed for a dev/staging environment. If this becomes a staging issue with large data, an explicit `BEGIN; ... COMMIT;` with a timeout can be added — but this is unlikely for a pre-production app.

### 4. `MatchResponse.Preview` vs `MatchListItem`

`ListMatches` already returns `[]MatchListItem` (not `[]MatchResponse`), and `MatchListItem` has no `Preview` field. Removing `Preview *MessagePreview` from `MatchResponse` and deleting `MessagePreview` is a safe internal cleanup with no functional impact on the match-list endpoint. Confirm that no other handler or test uses `MatchResponse.Preview` before deleting it.

### 5. Migration 000016 is marked `-- approved-destructive`

This marker is the repo convention for the CI destructive gate (same as the Supabase baseline down-migration). Confirm with the parent that the CI gate does not block this migration on the B8 branch. The gate exists to catch accidental destructive migrations — this one is intentional.

### 6. Design doc §B8 migration number conflict

The design doc (`docs/phase5-supabase-chat-design.md` line 1444) references `migrations/000014_drop_legacy_chat_tables` — that number is already taken by B6's `add_booking_conversation_id`. This spec uses 000015 and 000016 (the correct next-available numbers). The design doc is stale on this point and should not be followed for numbering.

---

## Handoff to Forge

Implement in this order to keep the build green after each step:

1. Create `migrations/000015_*` and `migrations/000016_*` (no Go changes yet; migrations are inert until applied).
2. Edit `internal/match/model.go` — add `ConversationID`, delete `Conversation` struct.
3. Edit `internal/match/repository.go` — remove `GetConversationByMatchID`, drop conversations JOIN.
4. Edit `internal/match/service.go` — replace `GetConversationByMatchID` call with `m.ConversationID` read.
5. Edit `internal/match/dto.go` — delete `MessagePreview` and `Preview` field.
6. Edit `internal/match/service_test.go` — update fakes and test cases; delete obsolete test.
7. Edit `internal/discovery/model.go` — delete `Conversation` struct; add `ConversationID` to `Match`.
8. Edit `internal/discovery/repository.go` — remove `CreateConversation`; update `CreateMatchWithOutbox` signature and impl.
9. Edit `internal/discovery/service.go` — remove `conv` construction; set `match.ConversationID`; pass `convID` to updated method.
10. Edit `internal/discovery/service_swipe_test.go` — update fakes and test cases.
11. Delete `internal/chat/` (all five files).
12. Edit `cmd/api/main.go` — remove chat import, wiring, and wireRoutes references.
13. Run `make swagger`; commit output.
14. Run `go build ./...`, `go vet ./...`, `go test ./...` — all must be green.

Commit message:
```
feat(chat): phase 5 B8 — legacy chat removal

Drop internal/chat package, conversations/messages/message_reads tables,
and all wiring. Match creation now sets matches.conversation_id directly
(migration 000015 backfills existing rows from conversations before
migration 000016 drops the legacy tables). Unmatch resolves conversation_id
from the match row rather than the deleted conversations table.

BREAKING: GET /api/v1/matches no longer returns a preview field
(last_message_at); mobile sources message previews from Supabase Realtime.
```
