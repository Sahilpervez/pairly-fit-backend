# Phase 4.2 — `internal/chat` System Design

**Author:** atlas, session 2026-05-16
**Status:** Draft for @quill. Phase 4.1 (`internal/notification`) is DONE & verified.
**Prereq:** Phase 3 closed (9 domains wired, docker-verified). `notifSvc` exists in `cmd/api/main.go`.
**Source of truth:** `docs/phase4-plan.md` §4.2, this document. PLAN.md endpoint matrix is aspirational.

---

## Goal

Repair the broken `internal/chat` repository and complete the domain (service + handler) so the
5 PLAN.md conversation/message endpoints work under the `authed` JWT group. Sending a message is
a plain Postgres `INSERT`; Supabase Realtime broadcasts it to subscribed clients via logical
replication (already configured in migration `000006`). No WebSocket server in Go. Unread-message
push to the other participant is fired non-blocking through the existing `notification.Service`.

Hard gates unchanged: `go build ./...` and `go vet ./...` stay exit 0; the 9 Phase-3 domains and
notification do not regress; no new migrations.

---

## Current architecture (verified, not assumed)

- **`internal/chat/model.go`** — `Message`, `MessageRead`, `ConversationPreview` are correct and
  match the migration. `type Conversation = match.Conversation` is a **type alias** to
  `match.Conversation` (not a new type). `Message.ToResponse()` already exists and drops `Body`
  copy correctly; it copies `DeletedAt` straight through (see edge cases — this is a leak).
- **`internal/chat/dto.go`** — complete and usable as-is: `MessageResponse`, `SendMessageRequest`
  (`binding:"required,oneof=text image gif"`), `MarkReadRequest` (`up_to_message_id` required),
  `ConversationResponse`, `UploadURLResponse{URL,Key,Host}`.
- **`internal/chat/repository.go`** — **BROKEN**. `GormChatRepository` holds a `db *DB` where `DB`
  is an empty placeholder struct (lines 27-32). `NewGormChatRepository` takes a bogus
  `interface{ SelectContext(...) }` arg and returns `&GormChatRepository{}` with **no db set**.
  Every method would nil-panic. There are also **zero method implementations** on
  `GormChatRepository` — only the constructor exists. The `ChatRepository` interface (7 methods)
  is fine and the contract we keep.
- **No `service.go`, no `handler.go`.** `internal/chat` is never imported by `cmd/api/main.go`.
- **`internal/match`** — `Match{UserAID, UserBID, UnmatchedAt}`, `Conversation{ID, MatchID,
  LastMessageAt}`. `match.PGRepository` has `GetConversationByMatchID` and `GetMatch` but those
  take `matchID`, and chat addresses conversations by their own `id`. Chat needs its own queries.
- **`internal/notification/service.go`** — `Notify(ctx, userID, kind, payload any) error`
  (persists feed row sync + fires push best-effort) and `SendToTokens` (detached goroutine,
  10s timeout, panic-recovered). This is the seam chat calls.
- **`internal/storage/storage.go`** — `BlobStore.PresignedUpload(ctx, key, contentType, ttl)
  (UploadResult{URL,Key,Fields}, error)` and `PublicURL(key)`. Used for the upload endpoint.
- **`internal/supabase/client.go`** — only a `Ping`. No publish/broadcast API, by design.
- **`migrations/000006_create_chat_tables.up.sql`** — `conversations`, `messages`,
  `message_reads` with the exact columns the model uses. **Critically**, lines 31-36 already run:
  `ALTER PUBLICATION supabase_realtime ADD TABLE messages, message_reads` (guarded by a
  `pg_publication` existence check). **The realtime publication is already set up.**
- **`cmd/api/main.go`** — composition root. 4.1 pattern: `notificationRepo :=
  notification.NewPGRepository(database)` → `notifSvc := notification.NewService(...)` →
  `notificationH := notification.NewHandler(notifSvc)` → `notificationH.Register(authed)` inside
  `wireRoutes`. `notifSvc` is in scope and reusable for chat injection.
- **`internal/platform/httpx`** — `Paginated(c, data, PaginationMeta{NextCursor, HasMore,
  Total})`, `OK/Created/NoContent`, `WriteError` (maps `httpx.Err*` sentinels), `BadRequest`,
  `ValidationError`. notification/event use **offset** pagination via `?limit&?offset` +
  `PaginationMeta{HasMore, Total}`.

---

## Key decisions

### 1. Keep the `match.Conversation` alias — do NOT introduce a chat-owned Conversation type

`internal/chat/model.go:58` declares `type Conversation = match.Conversation` (a true alias).
The `ChatRepository` interface returns `*match.Conversation` directly. Migration `000006` shows
`conversations` is a single physical table owned conceptually by the match lifecycle (1:1 with
`matches`, `ON DELETE CASCADE` from `matches`). Two domains modelling the same row with two
structs is the classic drift hazard.

**Decision:** chat keeps importing `match` and keeps the alias. Chat's repository runs its own
SQL/GORM queries against the `conversations` table (it does not call `match.PGRepository`), but
the *type* stays `match.Conversation`. This is the lightest coupling: a compile-time import of a
plain data struct with no behaviour, no circular dependency (`match` does not import `chat`).
"A little copying is better than a little dependency" does **not** apply here — a duplicated
struct over a shared physical table is a *worse* coupling (silent schema drift) than an explicit
import. Rationale recorded so @quill/@forge do not "clean it up" into a parallel type.

### 2. Repair the repository: real `*gorm.DB`, mirror `notification.PGRepository` exactly

Drop the placeholder `DB` struct and the bogus `interface{ SelectContext... }` constructor arg.
Rename the implementation to follow the established house pattern:

- `type PGRepository struct{ db *gorm.DB }`
- `func NewPGRepository(db *gorm.DB) *PGRepository`
- `var _ ChatRepository = (*PGRepository)(nil)` compile-time check
- Implement all 7 interface methods with `r.db.WithContext(ctx)`, GORM query builder, errors
  wrapped `fmt.Errorf("...: %w", err)`, `gorm.ErrRecordNotFound` translated to a domain
  sentinel (mirror `match.GetMatch` returning `nil, nil` vs notification's `ErrNotFound`).

`NewGormChatRepository` is referenced nowhere (chat is unwired), so renaming to `NewPGRepository`
is free and aligns with every other domain. No backwards-compat shim (Phase 4 hard gate #5).

### 3. The Supabase-realtime boundary: our job is the INSERT, nothing else

PLAN.md "just insert the row — Postgres replication handles the rest" is literally true here.
The flow:

```
POST /conversations/:id/messages
  → authz check (participant of the conversation)
  → INSERT INTO messages (...)            ← our only realtime responsibility
  → UPDATE conversations.last_message_at
  → return 201 with MessageResponse immediately
  ─────────────────────────────────────────
  Supabase Realtime (logical replication on the supabase_realtime publication,
  added in migration 000006) streams the new `messages` row to any client
  subscribed to that conversation. We do NOT call supabase.Client. We do NOT
  run a WebSocket server. RLS / channel auth is enforced Supabase-side, outside
  this codebase.
```

**Explicitly NOT in scope:** no `gorilla/websocket`, no SSE, no `supabase.Client` publish call
(it has none — only `Ping`), no realtime presence. The Go service is a pure writer.

### 4. Pagination: offset-based, matching notification/event

The `ChatRepository.GetMessages` signature is `(ctx, conversationID, cursor string, limit int)
([]Message, string, error)` — it *looks* cursor-shaped. But every wired domain
(notification, event, discovery) uses `?limit&?offset` + `httpx.PaginationMeta{HasMore, Total}`,
and `httpx.Paginated` already carries both `NextCursor` and `HasMore`.

**Decision:** implement **offset pagination** for messages, consistent with the rest of the
codebase, and have the service translate to the repo. Two clean options for @quill to pick — the
design recommends **Option A**:

- **Option A (recommended): change the interface to offset.** Edit `GetMessages` to
  `(ctx, conversationID uuid.UUID, limit, offset int) ([]Message, int64, error)` returning rows +
  total count, exactly like `notification.ListByUser`. The interface has no other implementers
  and no callers (chat is unwired), so this is a zero-blast-radius signature change and removes
  the misleading `cursor string` that would otherwise force a bespoke pattern. Handler reads
  `?limit&?offset`, service clamps `limit` (default 30, max 100) like `notification.List`.
- Option B (fallback): keep the `cursor string` signature, treat the cursor as an opaque
  base64 of `created_at|id` for keyset pagination. More correct for a high-write chat feed but
  introduces a pattern no other domain uses — rejected for Phase 4 (boring > clever; the brief
  says "match what notification/event chose").

Messages are ordered `created_at DESC, id DESC` (matches `idx_messages_conversation`). Newest
page first; client walks back with increasing `offset`. `HasMore = offset+len(rows) < total`.

### 5. Participant authorization derived through `match`, enforced in the service

A conversation is reachable only by the two users of its backing match. The check, spelled out:

```
authorize(ctx, conversationID, userID):
  conv  := repo.GetConversationByID(ctx, conversationID)      // conversations.id = ?
  if conv == nil            -> ErrConversationNotFound (404)
  m     := repo.GetMatchByID(ctx, conv.MatchID)               // matches.id = conv.match_id
  if m == nil               -> ErrConversationNotFound (404)   // dangling, treat as not found
  if m.UnmatchedAt != nil   -> ErrForbidden (403)              // unmatched: thread frozen
  if userID != m.UserAID && userID != m.UserBID
                            -> ErrForbidden (403)              // not a participant
  otherUserID := the-other-of(m.UserAID, m.UserBID, userID)
  return conv, otherUserID, nil
```

Every conversation-scoped endpoint (`messages` GET/POST, `read`, `upload`) calls `authorize`
first. List (`GET /conversations`) is inherently scoped: the query only returns conversations
whose match contains `userID` with `unmatched_at IS NULL`. Returning **404 (not 403)** for a
conversation the user is not part of avoids leaking conversation existence — matches the
discovery/match codebase's privacy posture. Genuine "you were unmatched" is a 403 because the
user *did* legitimately know this thread.

`repo.GetMatchByID` is a new chat-repo method (chat owns its `matches` read; it does not depend
on `match.Service`). It is a 1-line `WHERE id = ?` GORM `First`.

---

## File layout (5-file domain pattern, mirrors notification)

```
internal/chat/
  model.go        EXISTS — keep. Maybe add a deleted-message tombstone helper (edge cases).
  dto.go          EXISTS — keep as-is. Add OtherUserID/conversation list fields only if needed.
  repository.go   REWRITE — drop placeholder DB struct; PGRepository{db *gorm.DB};
                  implement ChatRepository (offset GetMessages) + GetConversationByID +
                  GetMatchByID; domain sentinels ErrConversationNotFound, ErrForbidden(local).
  service.go      NEW — Service{repo, notifier ChatNotifier, blob storage.BlobStore, log};
                  ListConversations, GetMessages, SendMessage, MarkRead, PresignUpload;
                  authorize() helper; non-blocking unread push.
  handler.go      NEW — Handler{svc}; Register(authed *gin.RouterGroup); 5 endpoints;
                  getUserID(c) idiom copied from notification.Handler.
```

No new packages (hard gate #4). Imports: `gorm.io/gorm`, `google/uuid`, `internal/match`,
`internal/storage`, `internal/platform/httpx`, `internal/platform/validator`, `gin`.

---

## Components / responsibilities

### `chat.PGRepository` (data access)

| Method | Query |
| --- | --- |
| `ListConversations(ctx, userID)` | `conversations` JOIN `matches` JOIN latest `messages`; only matches containing `userID` with `unmatched_at IS NULL`; project `ConversationPreview` (conv id, match id, last message, last_message_at, other_user_id). Order `last_message_at DESC NULLS LAST` (uses `idx_conversations_last_msg`). |
| `GetConversationByID(ctx, convID)` | `conversations WHERE id = ?` → `*match.Conversation`; `nil, ErrConversationNotFound` on `gorm.ErrRecordNotFound`. |
| `GetMatchByID(ctx, matchID)` | `matches WHERE id = ?` → `*match.Match`. |
| `GetMessages(ctx, convID, limit, offset)` | `messages WHERE conversation_id = ? ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?` + `COUNT(*)` for total. Soft-deleted rows included but tombstoned by service (edge cases). |
| `SendMessage(ctx, *Message)` | `INSERT` (GORM `Create`). The realtime trigger row. |
| `UpdateConversationLastMessage(ctx, convID, t)` | `UPDATE conversations SET last_message_at = ? WHERE id = ?`. |
| `MarkRead(ctx, convID, userID, upToMessageID)` | Insert `message_reads` rows for messages in `convID` with `created_at <= (SELECT created_at FROM messages WHERE id = upToMessageID)` not already read by `userID`. `ON CONFLICT (message_id,user_id) DO NOTHING` (PK exists). Idempotent. |
| `GetOtherUserID(ctx, matchID, userID)` | Derivable from `GetMatchByID`; keep on the interface for the contract but implement via the match row. |

`SendMessage` + `UpdateConversationLastMessage` SHOULD run in one GORM transaction so a crash
between them can't leave `last_message_at` stale. Single short transaction, no `FOR UPDATE`
needed (last-write-wins on `last_message_at` is acceptable for a chat thread).

### `chat.Service` (business logic + seams)

- `ListConversations(ctx, userID) ([]ConversationResponse, error)` — map previews to DTOs.
- `GetMessages(ctx, userID, convID, limit, offset) ([]MessageResponse, int64, error)` —
  `authorize` then page; clamp `limit` (default 30, max 100), `offset >= 0`; tombstone deleted.
- `SendMessage(ctx, userID, convID, req) (MessageResponse, error)` — `authorize`; build
  `Message{ID: uuid.New(), ConversationID, SenderID: userID, Kind, Body, CreatedAt: now}`;
  repo `SendMessage` + `UpdateConversationLastMessage` (txn); **return immediately**; then fire
  unread push to `otherUserID` non-blocking via the notification seam.
- `MarkRead(ctx, userID, convID, upToMessageID) error` — `authorize` then `repo.MarkRead`.
- `PresignUpload(ctx, userID, convID, contentType) (UploadURLResponse, error)` — `authorize`;
  validate `contentType` is an image (`image/jpeg|png|webp|gif`); key =
  `chat/{convID}/{uuid}{ext}`; `blob.PresignedUpload(ctx, key, contentType, 10*time.Minute)`;
  return `UploadURLResponse{URL, Key, Host: blob.PublicURL(key)}`. Upload is a presigned-URL
  handshake only — the client PUTs bytes directly to storage, then sends a `kind:"image"`
  message whose `body` is the returned key/URL. The server never proxies file bytes.

#### Notification seam (non-blocking, mirrors `notification.SendToTokens`)

`chat.Service` depends on a **narrow consumer-defined interface**, not the concrete
`*notification.Service` (accept interfaces / define-where-consumed):

```go
// in chat/service.go
type ChatNotifier interface {
    Notify(ctx context.Context, userID uuid.UUID, kind string, payload any) error
}
```

`*notification.Service` already satisfies this structurally (`Notify` signature matches exactly
— verified in service.go:128). Wiring passes `notifSvc` directly in `main.go`; no adapter
needed. `Notify` itself already persists the feed row synchronously and fires the FCM push in a
detached, panic-recovered goroutine, so `chat.SendMessage` just calls it after the DB write and
the goroutine boundary is owned by notification. To keep `SendMessage` latency flat even against
the synchronous feed-row insert inside `Notify`, chat wraps the call in its own detached
goroutine with `context.Background()` + recover (same shape as `notification.SendToTokens`):

```
go func() {
    defer recover-and-log
    nctx, cancel := context.WithTimeout(context.Background(), 5*time.Second); defer cancel()
    _ = notifier.Notify(nctx, otherUserID, "chat_message", map[string]any{
        "conversation_id": convID, "message_id": msg.ID, "sender_id": userID,
    })
}()
```

Detached context (not the request ctx) so the push survives the HTTP response, exactly like the
notification domain. Push failure never fails the send (best-effort, already logged inside
notification).

### `chat.Handler` (HTTP)

`Handler{svc *Service}`, `NewHandler(svc)`, `getUserID(c)` copied verbatim from
`notification.Handler` (the established idiom; do not invent a new one). `Register(authed
*gin.RouterGroup)`:

| Method | Route | Body | Success | Failures |
| --- | --- | --- | --- | --- |
| GET | `/conversations` | — | 200 `Paginated`/`OK` list of `ConversationResponse` | 401 |
| GET | `/conversations/:id/messages` | `?limit&?offset` | 200 `Paginated` `[]MessageResponse` + `PaginationMeta{HasMore,Total}` | 401, 404, 403 |
| POST | `/conversations/:id/messages` | `SendMessageRequest` | 201 `Created` `MessageResponse` | 400, 401, 403, 404, 422 |
| POST | `/conversations/:id/read` | `MarkReadRequest` | 204 `NoContent` | 400, 401, 403, 404 |
| POST | `/conversations/:id/upload` | `{content_type}` (or `?content_type`) | 200 `OK` `UploadURLResponse` | 400, 401, 403, 404 |

Each conversation-scoped handler: `getUserID` → parse `:id` UUID (`BadRequest` on parse fail) →
`ShouldBindJSON` + `validator.Validate` for bodied routes → call service → translate domain
sentinels to `httpx` sentinels (the notification `errors.Is(err, ErrNotFound) →
httpx.WriteError(c, httpx.ErrNotFound)` pattern) → `httpx` write helper. Swagger annotations on
every handler (Phase 4 closes with `swag init`); copy the annotation block shape from
`notification.Handler`.

---

## Data flow

**Send message (the realtime path):**

```
client ──POST /conversations/:id/messages──▶ chat.Handler.send
  Handler: getUserID, parse :id, bind+validate SendMessageRequest
  Service.SendMessage:
    authorize(ctx, convID, userID) ──reads conversations + matches──▶ (conv, otherUserID)
    txn{ repo.SendMessage(INSERT messages); repo.UpdateConversationLastMessage }
    return MessageResponse                       ─────▶ 201 to client (fast path ends)
    go: notifier.Notify(bg-ctx, otherUserID, "chat_message", {...})  (detached, ≤5s, recover)
                                                         │
Supabase Realtime (logical replication, supabase_realtime publication)
  streams new `messages` row ──▶ other participant's subscribed client (no Go involvement)
                                                         │
notification.Notify ──▶ feed row (sync) + FCM push (detached goroutine inside notification)
                    ──▶ recipient device push within ~1s
```

**Read messages:** `authorize` → `repo.GetMessages(limit,offset)` → tombstone soft-deleted →
`httpx.Paginated`. **Mark read:** `authorize` → `repo.MarkRead(upTo)` → 204. **Upload:**
`authorize` → validate content-type → `blob.PresignedUpload` → 200 with URL/key/host.

---

## Interfaces / contracts

- **`ChatRepository`** (kept, `GetMessages` retargeted to offset per Decision 4; add
  `GetConversationByID`, `GetMatchByID`). Implemented by `chat.PGRepository`. Compile check
  `var _ ChatRepository = (*PGRepository)(nil)`.
- **`ChatNotifier`** (new, defined in `chat/service.go`, 1 method). Satisfied structurally by
  `*notification.Service`. No adapter in `main.go`.
- **`storage.BlobStore`** (existing, unchanged) — injected into `chat.Service`.
- **Domain sentinels** in `chat/repository.go`: `ErrConversationNotFound`, `ErrForbidden`
  (local), translated at the handler edge to `httpx.ErrNotFound` / `httpx.ErrForbidden`.
- HTTP envelope/pagination: existing `httpx` helpers, no changes.

---

## main.go wiring (mirror 4.1, additive only)

Repos block, after `notificationRepo`:

```
chatRepo := chat.NewPGRepository(database)
```

Services block, after `notifSvc`:

```
chatSvc := chat.NewService(chatRepo, notifSvc, blob, slogger)
```

Handlers block, after `notificationH`:

```
chatH := chat.NewHandler(chatSvc)
```

`wireRoutes`: add `chatH *chat.Handler` to the signature and the `main` call site, then one line
beside `notificationH.Register(authed)`:

```
chatH.Register(authed)
```

Add `"github.com/pairly/fit-backend/internal/chat"` to the import block. `blob` and `notifSvc`
are already in scope (used by `userSvc` / `upgradeSvc`). No adapter structs (unlike discovery /
upgrade) because `ChatNotifier` is structurally satisfied and `storage.BlobStore` is already an
interface. Revert is a 5-line diff confined to `main.go` + the new chat files.

---

## The migration question — answered definitively

**No new migration is required.** Migration `000006_create_chat_tables.up.sql` lines 31-36
already execute:

```sql
DO $$ BEGIN
  IF EXISTS (SELECT 1 FROM pg_publication WHERE pubname = 'supabase_realtime') THEN
    ALTER PUBLICATION supabase_realtime ADD TABLE messages, message_reads;
  END IF;
END $$;
```

`messages` and `message_reads` are already members of the `supabase_realtime` publication, so a
plain `INSERT` is replicated to subscribed clients with zero extra Go or SQL. The Phase-4 plan's
"one-off migration if realtime needs a trigger" exception is **not triggered** — Phase 0 already
handled it. Chat introduces **zero migrations**, satisfying hard gate ("Phase 4 should NOT add
migrations").

Caveat for @trace, not a code change: the publication add is guarded by
`IF EXISTS (... supabase_realtime ...)`. On a vanilla local Postgres (docker compose) without
Supabase, the publication does not exist, the `ALTER` is skipped, and `INSERT` still works — only
the realtime *broadcast* is absent locally. Smoke tests must assert the row is inserted and the
API responds 201; live realtime fan-out is only observable against an actual Supabase project and
is out of scope for the docker smoke.

---

## Edge cases

- **Message to an unmatched user:** `m.UnmatchedAt != nil` → 403 in `authorize`. Send, read,
  mark-read, upload all blocked. The thread is frozen, history is not deleted (no migration to
  purge; matches existing unmatch semantics in `match.Service`).
- **Message to a blocked user:** blocking lives in `internal/moderation`. Chat does **not** add a
  moderation dependency in Phase 4 (scope discipline — not in §4.2). Blocking typically also
  unmatches; if a "blocked but still matched" state exists it is a known Phase-5 gap. Flag for
  @quill; do not pull moderation in.
- **Soft-deleted messages (`deleted_at` set):** PLAN says messages soft-delete. There is no
  delete endpoint in Phase 4 scope, so nothing *sets* `deleted_at` yet, but `GetMessages` must
  still handle pre-existing tombstones gracefully: the service replaces `Body` with `""` and
  `Kind` with `"deleted"` (or sets only `DeletedAt`) when `DeletedAt != nil`, rather than leaking
  original content. **Fix the existing leak:** `Message.ToResponse()` currently copies `Body`
  even when `DeletedAt != nil` — service-layer tombstoning closes that. Soft-deleted rows are
  still counted in `total` and still occupy an offset slot (no compaction) to keep pagination
  stable; acceptable for v1.
- **Conversation that does not exist / belongs to another user:** 404 (not 403) to avoid
  existence disclosure.
- **`up_to_message_id` not in this conversation:** `MarkRead` scopes by `conversation_id`, so a
  foreign message id simply marks nothing (idempotent no-op), not an error.
- **Empty conversation list:** return `[]` not `null` (slice initialized in service —
  `make([]ConversationResponse, 0, n)`), consistent with house style.
- **Upload with non-image content-type:** 400 `bad_request` before hitting storage.
- **Concurrent sends to same conversation:** independent INSERTs; `last_message_at` is
  last-write-wins. Acceptable; no locking.

---

## Risks / tradeoffs

- **Offset pagination on a high-write feed (Decision 4):** under heavy concurrent inserts a
  client paging with `offset` can see a shifted/duplicated boundary row. Accepted: matches the
  rest of the codebase, simplest, chat volume in v1 is low. Keyset pagination is a clean future
  swap behind the same handler since the repo signature is the only thing that changes.
- **Soft-deleted rows consume offset slots:** mild pagination inefficiency, no correctness issue;
  revisit only if a delete endpoint lands and tombstone density grows.
- **No moderation/block awareness:** intentional scope cut; documented gap.
- **Local docker has no realtime broadcast:** expected (no Supabase locally); smoke tests assert
  the INSERT + 201 contract only.
- **`match.Conversation` import coupling:** accepted as the lesser evil vs schema-drift from a
  duplicate struct (Decision 1).

---

## Migration / rollout plan

1. **Repository repair** — rewrite `internal/chat/repository.go` (`PGRepository`, real
   `*gorm.DB`, all methods, sentinels). `go build ./...` exit 0. Independently compilable; chat
   still unwired so zero runtime risk.
2. **Service** — add `internal/chat/service.go` (`ChatNotifier`, `authorize`, 5 methods,
   detached push). Build + vet exit 0.
3. **Handler** — add `internal/chat/handler.go` (5 routes, swagger annotations, getUserID idiom).
   Build + vet exit 0.
4. **Wire** — additive edits to `cmd/api/main.go` (1 import, 3 construction lines, 1 signature
   arg, 1 `Register` line). Build + vet exit 0.
5. **Swagger** — folded into the Phase-4 closing `swag init` sweep, not per-domain.
6. **@trace docker smoke** before moving to 4.3.

Each step is independently buildable and revert-friendly (steps 1-3 touch only new chat files;
step 4 is a confined main.go diff). No change to the 9 Phase-3 domains or notification.

---

## Acceptance criteria

1. `go build ./...` and `go vet ./...` exit 0 after every step; 9 Phase-3 domains + notification
   unaffected.
2. `GET /api/v1/conversations` (JWT) returns only the caller's non-unmatched conversations,
   newest activity first, `[]` when none.
3. `GET /api/v1/conversations/:id/messages?limit&offset` returns the caller's messages newest
   first with `PaginationMeta{HasMore,Total}`; non-participant → 404; unmatched → 403.
4. `POST /api/v1/conversations/:id/messages` inserts a `messages` row, updates
   `conversations.last_message_at`, returns 201 `MessageResponse` immediately; recipient's
   notification feed row + FCM push fire without blocking the response.
5. `POST /api/v1/conversations/:id/read` is idempotent, returns 204, writes `message_reads` up to
   and including `up_to_message_id`.
6. `POST /api/v1/conversations/:id/upload` returns a presigned URL + key + host for image
   content-types; rejects non-image with 400; never proxies bytes.
7. Soft-deleted messages do not leak `body`/original `kind` in `GET messages`.
8. No new migration files; `messages`/`message_reads` already on `supabase_realtime` publication.
9. Participant auth enforced on all conversation-scoped endpoints; 404 hides existence,
   403 only for legitimately-known-but-unmatched threads.

---

## @trace docker smoke checklist

Run against `docker compose up --build` after step 4 (vanilla Postgres, no Supabase — realtime
broadcast not asserted locally):

1. `go build ./... && go vet ./...` → exit 0.
2. `docker compose up --build` → API healthy, `/readyz` 200, migrations preflight ok.
3. Two test users A and B; create a match between them (via discovery swipe path) so a
   `conversations` row exists; capture `conversation_id`.
4. `GET /api/v1/conversations` as A (JWT) → 200, contains the conversation, `other_user_id` = B.
5. `GET /api/v1/conversations` as an unrelated user C → conversation absent from list.
6. `GET /api/v1/conversations/:id/messages` as C → 404 (existence hidden).
7. `POST /api/v1/conversations/:id/messages` as A `{kind:"text",body:"hi"}` → 201
   `MessageResponse`; latency well under push timeout (push is detached).
8. Verify in DB: 1 new `messages` row, `conversations.last_message_at` updated; a
   `notifications` feed row for B with kind `chat_message`.
9. `GET /api/v1/conversations/:id/messages` as B → 200, message present, newest-first;
   `?limit=1&offset=0` then `offset=1` paginates correctly, `HasMore` accurate.
10. `POST /api/v1/conversations/:id/read` as B `{up_to_message_id:<id>}` → 204; repeat → 204
    (idempotent); `message_reads` row present, not duplicated.
11. `POST /api/v1/conversations/:id/upload` as A `{content_type:"image/jpeg"}` → 200 with
    `url/key/host`; with `content_type:"application/pdf"` → 400.
12. Unmatch A↔B (match unmatch endpoint), then `POST .../messages` as A → 403; `GET .../messages`
    as A → 403.
13. Invalid `:id` (non-UUID) on any route → 400; missing/invalid JWT → 401.
14. Confirm the 9 Phase-3 domains + notification endpoints still pass their existing smokes
    (no regression).

---

## Handoff to @quill

Write the implementation plan for `internal/chat` from this design. Key constraints to carry:

- 5-file domain pattern, mirror `internal/notification` exactly (constructor names
  `NewPGRepository`/`NewService`/`NewHandler`, `getUserID(c)` idiom, swagger annotation shape,
  sentinel-to-`httpx` translation at the handler edge).
- **Repository repair:** delete the placeholder `DB` struct and the bogus
  `NewGormChatRepository` interface arg; `PGRepository{db *gorm.DB}` + `NewPGRepository`;
  implement all 7 `ChatRepository` methods + add `GetConversationByID` + `GetMatchByID`.
- **Decision 4 — change `GetMessages` to offset signature** `(ctx, convID, limit, offset)
  ([]Message, int64, error)`; the interface has no other implementers/callers so this is safe.
- Keep `type Conversation = match.Conversation` and the `match` import (Decision 1) — do not
  introduce a parallel chat Conversation type.
- `ChatNotifier` interface defined in `chat/service.go`, satisfied structurally by
  `*notification.Service`; no adapter in `main.go`; detached `context.Background()` + recover
  goroutine for the unread push (mirror `notification.SendToTokens`).
- Service-layer tombstoning of `DeletedAt != nil` messages (fixes the existing
  `Message.ToResponse()` body leak).
- No new migrations. No moderation dependency. No WebSocket/SSE/supabase publish.
- `main.go` changes are additive (1 import, 3 lines, 1 signature arg, 1 register call).
- Every step must keep `go build ./...` and `go vet ./...` at exit 0 and not regress the 9
  Phase-3 domains or notification.
```
