# Phase 4.2 — `internal/chat` Implementation Spec

**Author:** quill, session 2026-05-16
**Status:** Ready for @forge.
**Authoritative design:** `docs/phase4.2-chat-design.md` (final). Companion: `docs/phase4-plan.md` §4.2, `memory/phase4_resume.md`.
**Scope rule:** This spec translates the design into an executable plan. It does NOT redesign. Every Atlas decision (alias, offset pagination, no migration, no moderation dep, detached push) is carried verbatim.

---

## Goal

Repair the broken `internal/chat` repository and complete the domain (service + handler) so the 5 conversation/message endpoints work under the `authed` JWT group. Sending a message is a plain Postgres `INSERT`; Supabase Realtime broadcasts it via the `supabase_realtime` publication already configured in migration `000006` (lines 33-34). No WebSocket server in Go. Unread push to the other participant fires non-blocking through the existing `notification.Service`.

Hard gates: `go build ./...` and `go vet ./...` stay exit 0 after every step; the 9 Phase-3 domains + notification do not regress; **no new migrations**.

---

## Current state (verified against code, line-cited)

| File | State | Evidence |
| --- | --- | --- |
| `internal/chat/model.go` | KEEP. `Message`, `MessageRead`, `ConversationPreview` correct. `type Conversation = match.Conversation` is a true alias at line 58. `Message.ToResponse()` at lines 43-56 copies `Body` even when `DeletedAt != nil` (the leak Atlas flagged). | model.go:11-58 |
| `internal/chat/dto.go` | KEEP AS-IS. `MessageResponse`, `SendMessageRequest` (`binding:"required,oneof=text image gif"` + `Body required`), `MarkReadRequest` (`UpToMessageID uuid.UUID binding:"required"`), `ConversationResponse`, `UploadURLResponse{URL,Key,Host}` all present and usable. | dto.go:1-45 |
| `internal/chat/repository.go` | **BROKEN — REWRITE.** `GormChatRepository` holds `db *DB` where `DB` is an empty placeholder struct (lines 27-32). `NewGormChatRepository` (lines 34-36) takes a bogus `interface{ SelectContext(...) }` arg, returns `&GormChatRepository{}` with no db, zero method implementations. `ChatRepository` interface (lines 12-20) is the contract to keep, with `GetMessages` retargeted to offset (Decision 4). | repository.go:1-36 |
| `internal/chat/service.go` | DOES NOT EXIST — CREATE. | — |
| `internal/chat/handler.go` | DOES NOT EXIST — CREATE. | — |
| `internal/match/model.go` | `Match{ID, UserAID, UserBID, CreatedAt, UnmatchedAt *time.Time, UnmatchedBy}` (lines 10-17). `Conversation{ID, MatchID, LastMessageAt *time.Time, CreatedAt}` (lines 20-25). Aliased by chat. `match` does NOT import `chat` (no cycle). | match/model.go:10-25 |
| `internal/notification/service.go` | `Notify(ctx context.Context, userID uuid.UUID, kind string, payload any) error` at line 128. `SendToTokens` detached-goroutine pattern at lines 110-124 (`go func(){ defer recover; ctx,cancel := context.WithTimeout(context.Background(), 10s); ... }`). This is the exact shape to mirror for the chat push. | notification/service.go:110-153 |
| `internal/notification/repository.go` | House repo pattern: `PGRepository struct{ db *gorm.DB }` (line 29), `NewPGRepository(db *gorm.DB) *PGRepository` (line 32), `var _ Repository = (*PGRepository)(nil)` (line 35), `r.db.WithContext(ctx)...`, errors wrapped `fmt.Errorf("...: %w", err)`, local `ErrNotFound = errors.New("not found")` (line 15). Mirror exactly. | notification/repository.go:14-123 |
| `internal/notification/handler.go` | 5-file domain pattern: `Handler struct{ svc *Service }`, `NewHandler`, `Register(authed *gin.RouterGroup)`, `getUserID(c)` (lines 28-35), swagger annotation block shape, sentinel-translation idiom `if errors.Is(err, ErrNotFound) { httpx.WriteError(c, httpx.ErrNotFound); return }` (lines 191-194). | notification/handler.go:14-199 |
| `internal/moderation/handler.go` | Confirms `getUserID(c)` idiom (lines 28-35) and `c.Get("userID")` string convention identical to notification. | moderation/handler.go:28-35 |
| `cmd/api/main.go` | Repos block: `notificationRepo` at L108. Services: `notifSvc := notification.NewService(...)` at L127; `blob` in scope from L80 (`blob, err := storage.New(cfg)`). Handlers: `notificationH` at L140. `wireRoutes` signature L177-190; call site L150; body registers `notificationH.Register(authed)` at L207. Import block L36-56. | main.go:80,108,127,140,150,177-190,207 |
| `internal/storage/storage.go` | `BlobStore.PresignedUpload(ctx context.Context, key string, contentType string, ttl time.Duration) (UploadResult, error)` (line 20); `UploadResult{URL, Key, Fields}` (lines 11-15); `PublicURL(key string) string` (line 21). | storage.go:11-25 |
| `migrations/000006_create_chat_tables.up.sql` | `conversations(id, match_id, last_message_at, created_at)`; `messages(id, conversation_id, sender_id, kind, body, created_at, deleted_at)`; `message_reads(message_id, user_id, read_at, PK(message_id,user_id))`. Lines 31-36 add `messages, message_reads` to `supabase_realtime` publication (guarded by `IF EXISTS`). **NO NEW MIGRATION.** | 000006:1-36 |
| `internal/platform/httpx/response.go` | `OK/Created/NoContent/Paginated`; `PaginationMeta{NextCursor, HasMore, Total}`. | response.go:10-30 |
| `internal/platform/httpx/errors.go` | `WriteError` maps `ErrNotFound/ErrForbidden/ErrBadRequest/...`; `BadRequest(c, msg, details)`, `ValidationError(c, details)`, `Unauthorized`, `Forbidden`. Sentinels `ErrNotFound`, `ErrForbidden`, `ErrUnauthorized`, `ErrBadRequest`. | errors.go:11-75 |
| `internal/middleware/auth.go` | `RequireAuth(verifier)` sets `c.Set("userID", userID)` as a **string** (line 37). `getUserID` parses it via `uuid.Parse(userIDStr.(string))`. | auth.go:22-43 |

**Structural-satisfaction confirmation (Atlas claim re-verified):** `notification.Service.Notify` signature at `internal/notification/service.go:128` is exactly `func (s *Service) Notify(ctx context.Context, userID uuid.UUID, kind string, payload any) error`. The `chat.ChatNotifier` interface below has the identical method set, so `*notification.Service` satisfies it structurally. **No adapter in `main.go`.** Verified, not assumed.

---

## Proposed approach

5-file domain, mirror `internal/notification` exactly. Keep `model.go`/`dto.go` untouched. Rewrite `repository.go` (real `*gorm.DB`, `PGRepository`, all interface methods + 2 additions). Add `service.go` (authorize + 5 methods + detached push + tombstoning). Add `handler.go` (5 routes, swagger, sentinel translation). Wire additively into `main.go`. Per Atlas Decision 4, **adopt Option A**: change `GetMessages` to an offset signature (zero blast radius — no other implementer, chat unwired).

---

## Files to change

### File 1 — `internal/chat/model.go` (MODIFY, minimal)

**Responsibility:** Fix the soft-delete body leak at the model edge AND keep service-layer tombstoning (defense in depth; Atlas wants the leak closed — model fix is the minimal, central place).

**Change — exactly one method body, lines 43-56.** Replace `Message.ToResponse()` so that when `m.DeletedAt != nil` the response carries no original content:

```go
func (m *Message) ToResponse() MessageResponse {
    if m.DeletedAt != nil {
        return MessageResponse{
            ID:             m.ID,
            ConversationID: m.ConversationID,
            SenderID:       m.SenderID,
            Kind:           "deleted",
            Body:           "",
            CreatedAt:      m.CreatedAt,
            DeletedAt:      m.DeletedAt,
        }
    }
    return MessageResponse{
        ID:             m.ID,
        ConversationID: m.ConversationID,
        SenderID:       m.SenderID,
        Kind:           m.Kind,
        Body:           m.Body,
        CreatedAt:      m.CreatedAt,
    }
}
```

Do NOT touch `Message`, `MessageRead`, `ConversationPreview`, `TableName()`, or the `type Conversation = match.Conversation` alias at line 58. No struct/field changes. No import changes.

**Acceptance:** `GET /messages` never returns `body`/original `kind` for a row with `deleted_at` set; `kind == "deleted"`, `body == ""`, `deleted_at` present. `go build ./...` exit 0.

---

### File 2 — `internal/chat/repository.go` (REWRITE)

**Responsibility:** Real GORM-backed data access. Delete the placeholder `DB` struct and the broken constructor. Mirror `notification.PGRepository` precisely.

**Delete:** lines 22-36 in full — `GormChatRepository` struct, the `DB` placeholder struct (27-32), `NewGormChatRepository` (34-36). `NewGormChatRepository` / `GormChatRepository` / `DB` are referenced nowhere (chat unwired) — confirmed; no shim, no backward-compat (Phase 4 hard gate).

**Keep + retarget the interface (lines 12-20).** New `ChatRepository`:

```go
type ChatRepository interface {
    ListConversations(ctx context.Context, userID uuid.UUID) ([]ConversationPreview, error)
    GetConversationByID(ctx context.Context, conversationID uuid.UUID) (*match.Conversation, error)
    GetMatchByID(ctx context.Context, matchID uuid.UUID) (*match.Match, error)
    GetMessages(ctx context.Context, conversationID uuid.UUID, limit, offset int) ([]Message, int64, error)
    SendMessage(ctx context.Context, msg *Message) error
    UpdateConversationLastMessage(ctx context.Context, conversationID uuid.UUID, t time.Time) error
    MarkRead(ctx context.Context, conversationID, userID, upToMessageID uuid.UUID) error
    GetOtherUserID(ctx context.Context, matchID, userID uuid.UUID) (uuid.UUID, error)
}
```

Changes vs old interface, justified by Decision 4 and Decision 5:
- `GetConversation(matchID)` → **`GetConversationByID(conversationID)`** returning `*match.Conversation` — chat addresses conversations by their own id, not match id.
- Added **`GetMatchByID(matchID)`** returning `*match.Match` — needed by `authorize` (Decision 5). 1-line `WHERE id = ?`.
- `GetMessages(... cursor string, limit int) ([]Message, string, error)` → **`GetMessages(... limit, offset int) ([]Message, int64, error)`** (Option A). Zero callers/implementers — safe signature change.
- `SendMessage`, `UpdateConversationLastMessage`, `MarkRead`, `GetOtherUserID`, `ListConversations` retained as-is in shape.

**Implementation — mirror notification.PGRepository:**

```go
type PGRepository struct{ db *gorm.DB }
func NewPGRepository(db *gorm.DB) *PGRepository { return &PGRepository{db: db} }
var _ ChatRepository = (*PGRepository)(nil)
```

Domain sentinels at package scope (mirror `notification.ErrNotFound`):

```go
var (
    ErrConversationNotFound = errors.New("conversation not found")
    ErrForbidden            = errors.New("forbidden")
)
```

`ErrForbidden` is a chat-local sentinel returned by the service `authorize` path (it lives in `repository.go` per the design's "domain sentinels in chat/repository.go"). It is translated at the handler edge to `httpx.ErrForbidden`.

**Methods (all use `r.db.WithContext(ctx)`, wrap errors `fmt.Errorf("...: %w", err)`):**

| Method | Implementation contract |
| --- | --- |
| `ListConversations(ctx, userID)` | Query `conversations` joined to `matches` on `conversations.match_id = matches.id`, filtered `(matches.user_a_id = ? OR matches.user_b_id = ?)` AND `matches.unmatched_at IS NULL`. For each, project `ConversationPreview{ConversationID=conversations.id, MatchID=matches.id, LastMessageAt=conversations.last_message_at, OtherUserID = CASE WHEN matches.user_a_id = userID THEN matches.user_b_id ELSE matches.user_a_id END}`. Optionally hydrate `LastMessage` via a per-conversation latest non-deleted message lookup (a correlated subquery or a follow-up batched query keyed by conversation_id). Order `conversations.last_message_at DESC NULLS LAST` (uses `idx_conversations_last_msg`). Return `make([]ConversationPreview, 0, n)` — never nil. Use `Table("conversations")` + `Select`/`Joins` + `Scan` into a flat row struct, then map. |
| `GetConversationByID(ctx, convID)` | `r.db.WithContext(ctx).Where("id = ?", convID).First(&conv)` into `match.Conversation`. On `errors.Is(err, gorm.ErrRecordNotFound)` return `nil, ErrConversationNotFound`. Other err → wrapped. Else `&conv, nil`. |
| `GetMatchByID(ctx, matchID)` | `... .Where("id = ?", matchID).First(&m)` into `match.Match`. On `gorm.ErrRecordNotFound` return `nil, ErrConversationNotFound` (a dangling conversation → treat as not found, per Decision 5). Other err → wrapped. |
| `GetMessages(ctx, convID, limit, offset)` | `Count(&total)` of `messages WHERE conversation_id = ?` (soft-deleted **included** in total — Atlas: stable offset, no compaction). Then `Where("conversation_id = ?", convID).Order("created_at DESC, id DESC").Limit(limit).Offset(offset).Find(&rows)`. Return `rows, total, nil`. Soft-deleted rows are returned raw; the service tombstones them. |
| `SendMessage(ctx, msg)` | `r.db.WithContext(ctx).Create(msg)` — the realtime trigger row. |
| `UpdateConversationLastMessage(ctx, convID, t)` | `r.db.WithContext(ctx).Model(&match.Conversation{}).Where("id = ?", convID).Update("last_message_at", t)`. |
| `MarkRead(ctx, convID, userID, upToMessageID)` | Resolve cutoff: subquery `SELECT created_at FROM messages WHERE id = upToMessageID`. Insert `message_reads(message_id, user_id, read_at)` rows: `SELECT m.id, ?, now() FROM messages m WHERE m.conversation_id = ? AND m.created_at <= (subquery)` — combined with GORM `Clauses(clause.OnConflict{Columns:[{message_id},{user_id}], DoNothing:true})` (PK `(message_id,user_id)` exists). If `upToMessageID` is not in this conversation the subquery yields no cutoff → zero rows inserted (idempotent no-op, NOT an error — Atlas edge case). Implement via `r.db.WithContext(ctx).Exec(...)` raw SQL `INSERT ... SELECT ... ON CONFLICT DO NOTHING` scoped by `conversation_id` (cleanest; mirrors notification's `clause.OnConflict` intent). |
| `GetOtherUserID(ctx, matchID, userID)` | Load match via `GetMatchByID`-equivalent; return the non-`userID` participant. If match missing → return `uuid.Nil, ErrConversationNotFound`. |

`SendMessage` + `UpdateConversationLastMessage` MUST run inside one GORM transaction (`r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error { ... })`). Expose this as the contract: the **service** calls a single repo method or wraps both calls; the design says repo SHOULD own the txn. **Decision (quill, carry-through):** add the transaction inside the repository by having `SendMessage` accept the message and, in the same `Transaction` closure, also bump `last_message_at` — but the interface keeps both methods for clarity. Concretely: `SendMessage` does `tx.Create(msg)` then `tx.Model(&match.Conversation{}).Where("id = ?", msg.ConversationID).Update("last_message_at", msg.CreatedAt)` in one `Transaction`. `UpdateConversationLastMessage` remains on the interface (contract completeness) but the service does NOT call it separately for the send path. No `FOR UPDATE` (last-write-wins acceptable, Atlas).

**Imports:** `context`, `errors`, `fmt`, `time`, `github.com/google/uuid`, `gorm.io/gorm`, `gorm.io/gorm/clause`, `github.com/pairly/fit-backend/internal/match`. (`match` import retained — Decision 1, do not remove.)

**Acceptance:**
- Placeholder `DB` struct and `NewGormChatRepository` gone; grep for `GormChatRepository`/`NewGormChatRepository`/`type DB ` in `internal/chat` returns nothing.
- `var _ ChatRepository = (*PGRepository)(nil)` compiles.
- `go build ./... && go vet ./...` exit 0 (chat still unwired — zero runtime risk).

---

### File 3 — `internal/chat/service.go` (CREATE)

**Responsibility:** Business logic, participant authorization, the detached non-blocking unread push, soft-delete tombstoning, limit clamping.

**Types:**

```go
type ChatNotifier interface {
    Notify(ctx context.Context, userID uuid.UUID, kind string, payload any) error
}

type Service struct {
    repo     ChatRepository
    notifier ChatNotifier
    blob     storage.BlobStore
    log      *slog.Logger
}

func NewService(repo ChatRepository, notifier ChatNotifier, blob storage.BlobStore, log *slog.Logger) *Service {
    return &Service{repo: repo, notifier: notifier, blob: blob, log: log}
}
```

`ChatNotifier` is consumer-defined here (accept-interfaces idiom). `*notification.Service` satisfies it structurally (verified above) — no adapter.

**`authorize` helper (private), Decision 5 spelled out exactly:**

```
func (s *Service) authorize(ctx, conversationID, userID uuid.UUID) (*match.Conversation, uuid.UUID, error):
    conv, err := s.repo.GetConversationByID(ctx, conversationID)
        err != nil  -> return nil, uuid.Nil, err       // ErrConversationNotFound bubbles
    m, err := s.repo.GetMatchByID(ctx, conv.MatchID)
        err != nil  -> return nil, uuid.Nil, err       // dangling -> ErrConversationNotFound
    if m.UnmatchedAt != nil
                    -> return nil, uuid.Nil, ErrForbidden        // 403: thread frozen (legitimately known)
    if userID != m.UserAID && userID != m.UserBID
                    -> return nil, uuid.Nil, ErrConversationNotFound  // 404: hide existence
    other := m.UserBID; if userID == m.UserBID { other = m.UserAID }
    return conv, other, nil
```

Note the privacy posture: non-participant → `ErrConversationNotFound` (handler maps to 404, hides existence); unmatched participant → `ErrForbidden` (handler maps to 403, the user legitimately knew this thread). This is exactly Atlas Decision 5 and edge cases.

**Methods:**

| Method | Contract |
| --- | --- |
| `ListConversations(ctx, userID) ([]ConversationResponse, error)` | `s.repo.ListConversations(ctx, userID)` → map each `ConversationPreview` to `ConversationResponse{ID, MatchID, LastMessageAt, OtherUserID, LastMessage: preview.LastMessage.ToResponse() if non-nil (pointer)}`. `make([]ConversationResponse, 0, len(rows))` — return `[]` not nil (Atlas edge case). No authorize call (query is inherently scoped). |
| `GetMessages(ctx, userID, convID, limit, offset) ([]MessageResponse, int64, error)` | `authorize(ctx, convID, userID)`; on err return `nil, 0, err`. Clamp: `if limit <= 0 { limit = 30 }; if limit > 100 { limit = 100 }; if offset < 0 { offset = 0 }` (mirror `notification.List`, default per Atlas = 30). `rows, total, err := s.repo.GetMessages(...)`. Map each via `row.ToResponse()` (model now tombstones `DeletedAt != nil`). Return `out, total, nil`, `out` = `make([]MessageResponse,0,len(rows))`. |
| `SendMessage(ctx, userID, convID, req SendMessageRequest) (MessageResponse, error)` | `conv, other, err := authorize(...)`; on err return `MessageResponse{}, err`. Build `msg := &Message{ID: uuid.New(), ConversationID: convID, SenderID: userID, Kind: req.Kind, Body: req.Body, CreatedAt: time.Now()}`. `s.repo.SendMessage(ctx, msg)` (txn inside repo also bumps `last_message_at`). On err return wrapped. **Return `msg.ToResponse(), nil` immediately**, then BEFORE returning fire the detached push (goroutine started, function returns without waiting). |
| `MarkRead(ctx, userID, convID, upToMessageID) error` | `authorize(...)`; on err return err. `return s.repo.MarkRead(ctx, convID, userID, upToMessageID)`. |
| `PresignUpload(ctx, userID, convID, contentType string) (UploadURLResponse, error)` | `authorize(...)`; on err return `UploadURLResponse{}, err`. Validate `contentType` ∈ {`image/jpeg`,`image/png`,`image/webp`,`image/gif`}; else return a chat-local bad-request sentinel (use `ErrForbidden`? NO — needs 400). **Add a local sentinel** `var ErrInvalidContentType = errors.New("unsupported content type")` in `service.go`, translated at handler to `httpx.ErrBadRequest`. Key = `chat/<convID>/<uuid.New()><ext>` where ext derived from content-type (`.jpg/.png/.webp/.gif`). `res, err := s.blob.PresignedUpload(ctx, key, contentType, 10*time.Minute)`. Return `UploadURLResponse{URL: res.URL, Key: res.Key, Host: s.blob.PublicURL(key)}`. Server never proxies bytes. |

**Detached non-blocking unread push (mirror `notification.SendToTokens` lines 110-124 exactly):**

```go
go func() {
    defer func() {
        if r := recover(); r != nil {
            s.log.Error("chat push goroutine panic", "recover", r, "conversation_id", convID)
        }
    }()
    nctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
    defer cancel()
    if err := s.notifier.Notify(nctx, other, "chat_message", map[string]any{
        "conversation_id": convID,
        "message_id":      msg.ID,
        "sender_id":       userID,
    }); err != nil {
        s.log.Error("chat unread notify failed", "conversation_id", convID, "recipient", other, "error", err)
    }
}()
```

Detached `context.Background()` with its own 5s timeout (NOT the request ctx — Atlas constraint). Push failure never fails the send. Fired only after the DB write succeeds.

**Imports:** `context`, `errors`, `fmt`, `log/slog`, `time`, `github.com/google/uuid`, `github.com/pairly/fit-backend/internal/match`, `github.com/pairly/fit-backend/internal/storage`. No `internal/notification` import (consumer-defined interface — keeps chat free of a notification import, mirroring notification's own `push.Pusher` discipline).

**Acceptance:**
- `var _ ChatNotifier = (*notification.Service)(nil)` is NOT placed in chat (would re-introduce the import) — structural satisfaction is asserted at the `main.go` call site by passing `notifSvc` directly (compile fails there if drifted).
- Send returns before the push goroutine completes (push detached). No request-ctx use in the push.
- Non-participant access yields `ErrConversationNotFound`; unmatched yields `ErrForbidden`.
- `go build ./... && go vet ./...` exit 0.

---

### File 4 — `internal/chat/handler.go` (CREATE)

**Responsibility:** HTTP edge. 5 routes under `authed`. `getUserID` idiom copied verbatim from `notification.Handler` lines 28-35. Sentinel translation at the edge. Swagger annotations mirroring notification's block shape.

```go
type Handler struct{ svc *Service }
func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

func (h *Handler) Register(authed *gin.RouterGroup) {
    authed.GET("/conversations", h.listConversations)
    authed.GET("/conversations/:id/messages", h.listMessages)
    authed.POST("/conversations/:id/messages", h.sendMessage)
    authed.POST("/conversations/:id/read", h.markRead)
    authed.POST("/conversations/:id/upload", h.presignUpload)
}

func (h *Handler) getUserID(c *gin.Context) (uuid.UUID, error) {
    userIDStr, _ := c.Get("userID")
    userID, err := uuid.Parse(userIDStr.(string))
    if err != nil {
        return uuid.Nil, httpx.ErrUnauthorized
    }
    return userID, nil
}
```

**Sentinel translation helper (mirror notification handler.go:191-194), used by every conversation-scoped handler before `WriteError`:**

```go
func writeChatError(c *gin.Context, err error) {
    switch {
    case errors.Is(err, ErrConversationNotFound):
        httpx.WriteError(c, httpx.ErrNotFound)       // 404 — hides existence
    case errors.Is(err, ErrForbidden):
        httpx.WriteError(c, httpx.ErrForbidden)      // 403 — frozen/unmatched
    case errors.Is(err, ErrInvalidContentType):
        httpx.WriteError(c, httpx.ErrBadRequest)     // 400 — non-image upload
    default:
        httpx.WriteError(c, err)                     // 500 default
    }
}
```

**Endpoint contracts:**

| Handler | Route | Steps | Success | Failures |
| --- | --- | --- | --- | --- |
| `listConversations` | `GET /conversations` | getUserID → `svc.ListConversations` | `httpx.OK(c, data)` 200 (list; non-paginated — no offset/limit on this route per Atlas table) | 401 |
| `listMessages` | `GET /conversations/:id/messages` | getUserID → parse `:id` UUID (`httpx.BadRequest` on fail) → `limit,_ := strconv.Atoi(c.Query("limit"))`, `offset,_ := strconv.Atoi(c.Query("offset"))` → `svc.GetMessages` → `hasMore := int64(offset+len(data)) < total` → `httpx.Paginated(c, data, httpx.PaginationMeta{HasMore: hasMore, Total: total})` | 200 Paginated | 400, 401, 403, 404 |
| `sendMessage` | `POST /conversations/:id/messages` | getUserID → parse `:id` → `ShouldBindJSON(&SendMessageRequest)` (`httpx.BadRequest` on bind fail) → `validator.Validate(req)` (`httpx.ValidationError` on fail) → `svc.SendMessage` → `httpx.Created(c, resp)` | 201 Created `MessageResponse` | 400, 401, 403, 404, 422 |
| `markRead` | `POST /conversations/:id/read` | getUserID → parse `:id` → `ShouldBindJSON(&MarkReadRequest)` → `validator.Validate` → `svc.MarkRead` → `httpx.NoContent(c)` | 204 | 400, 401, 403, 404 |
| `presignUpload` | `POST /conversations/:id/upload` | getUserID → parse `:id` → bind `{content_type}` from JSON body (struct `uploadReq{ContentType string `json:"content_type" binding:"required"`}`) → `svc.PresignUpload` → `httpx.OK(c, resp)` | 200 `UploadURLResponse` | 400, 401, 403, 404 |

All service-error returns go through `writeChatError`. Bind failures → `httpx.BadRequest(c, "invalid request body", nil)`; validation failures → `httpx.ValidationError(c, err.Error())` (mirror notification/moderation). UUID parse failure → `httpx.BadRequest(c, "invalid conversation id", nil)`.

**Swagger:** each handler gets the `@Summary/@Description/@Tags chat/@Produce/@Security BearerAuth/@Param/@Success/@Failure/@Router` block in the exact shape of `notification.Handler` (e.g. `@Router /conversations/{id}/messages [post]`). Folded into the Phase-4 closing `swag init` sweep — annotations only, no per-domain swag run.

**Imports:** `errors`, `strconv`, `github.com/gin-gonic/gin`, `github.com/google/uuid`, `github.com/pairly/fit-backend/internal/platform/httpx`, `github.com/pairly/fit-backend/internal/platform/validator`.

**Acceptance:**
- Non-participant → 404; unmatched → 403; bad UUID → 400; missing/invalid JWT → 401 (RequireAuth, before handler); non-image upload → 400; send happy path → 201; mark-read → 204 idempotent.
- `go build ./... && go vet ./...` exit 0.

---

### File 5 — `cmd/api/main.go` (MODIFY, additive only — 5 edits, numbered, with anchors)

Mirror the 4.1 wiring exactly. Each edit shown with its surrounding anchor line(s).

**Edit 1 — import block (after L45 `"github.com/pairly/fit-backend/internal/notification"`).** Imports are alphabetical within the `internal/...` group; `chat` sorts before `coach`. Insert after L37 `"github.com/pairly/fit-backend/internal/coach"`? No — alphabetically `chat` < `coach`. Anchor lines L37-38:

```
	"github.com/pairly/fit-backend/internal/auth"
	"github.com/pairly/fit-backend/internal/chat"        // <-- ADD (before coach)
	"github.com/pairly/fit-backend/internal/coach"
	"github.com/pairly/fit-backend/internal/config"
```

**Edit 2 — repos block (immediately after L108 `notificationRepo := notification.NewPGRepository(database)`):**

```
	notificationRepo := notification.NewPGRepository(database)
	chatRepo := chat.NewPGRepository(database)            // <-- ADD
```

**Edit 3 — services block (immediately after L127 `notifSvc := notification.NewService(notificationRepo, pusher, slogger)`; place AFTER notifSvc so it is in scope; `blob` already in scope from L80):**

```
	notifSvc := notification.NewService(notificationRepo, pusher, slogger)
	chatSvc := chat.NewService(chatRepo, notifSvc, blob, slogger)   // <-- ADD
	upgradeSvc := upgrade.NewService(upgradeRepo, upgradeUsers, upgradeCoach, upgradeNut, cfg, notifSvc, slogger)
```

(Passing `notifSvc` directly here is where structural satisfaction of `chat.ChatNotifier` by `*notification.Service` is compile-checked. If it ever drifts, this line fails to build — the intended single point of truth.)

**Edit 4 — handlers block (immediately after L140 `notificationH := notification.NewHandler(notifSvc)`):**

```
	notificationH := notification.NewHandler(notifSvc)
	chatH := chat.NewHandler(chatSvc)                     // <-- ADD
```

**Edit 5a — `wireRoutes` call site (L150).** Add `chatH` as the final argument:

```
	srv.RegisterV1Routes(func(rg *gin.RouterGroup) {
		wireRoutes(rg, jwt, authH, userH, discoveryH, matchH, eventH, qrH, upgradeH, coachH, moderationH, notificationH, chatH)
	})
```

**Edit 5b — `wireRoutes` signature (after L189 `notificationH *notification.Handler,`):**

```
	moderationH *moderation.Handler,
	notificationH *notification.Handler,
	chatH *chat.Handler,                                  // <-- ADD
) {
```

**Edit 5c — `wireRoutes` body (immediately after L207 `notificationH.Register(authed)`):**

```
	notificationH.Register(authed)
	chatH.Register(authed)                                // <-- ADD
```

No adapter structs (Atlas: `ChatNotifier` structurally satisfied, `storage.BlobStore` already an interface, `blob`/`notifSvc` already in scope). Revert = remove these 5 edits + delete the 2 new chat files + restore old `repository.go`/`model.go` method.

**Acceptance:** `go build ./... && go vet ./...` exit 0; routes mounted under `/api/v1` `authed` group; 9 Phase-3 domains + notification unaffected (additive only).

---

## @forge implementation order

Each step ends with `go build ./... && go vet ./...` exit 0. Steps 1-3 touch only `internal/chat` (unwired → zero runtime risk); step 4 wires.

1. **`model.go` leak fix** (File 1). Build+vet exit 0.
2. **`repository.go` rewrite** (File 2): delete placeholder/broken constructor; `PGRepository`+`NewPGRepository`+compile check; sentinels; all 8 methods; send/last-message in one `Transaction`. Build+vet exit 0.
3. **`service.go`** (File 3): `ChatNotifier`, `Service`, `NewService`, `authorize`, 5 methods, detached push, `ErrInvalidContentType`. Build+vet exit 0.
4. **`handler.go`** (File 4): `Handler`, `Register`, `getUserID`, `writeChatError`, 5 handlers + swagger. Build+vet exit 0.
5. **`main.go` wiring** (File 5, edits 1-5c). Build+vet exit 0.
6. Swagger annotations validated in the Phase-4 closing `swag init` sweep (not per-domain).
7. Hand to @trace for docker smoke.

---

## Acceptance criteria (spec-level, must all hold)

1. `go build ./...` and `go vet ./...` exit 0 after every step; 9 Phase-3 domains + notification unaffected.
2. Placeholder `DB` struct + `NewGormChatRepository` deleted; `var _ ChatRepository = (*PGRepository)(nil)` compiles.
3. `type Conversation = match.Conversation` alias retained; `match` import kept; no parallel chat Conversation type introduced.
4. `GET /conversations` returns only the caller's non-unmatched conversations, newest activity first, `[]` (not null) when none.
5. `GET /conversations/:id/messages?limit&offset` returns caller's messages newest-first with `PaginationMeta{HasMore,Total}`; non-participant → 404; unmatched → 403.
6. `POST /conversations/:id/messages` inserts a `messages` row + bumps `conversations.last_message_at` in one txn, returns 201 `MessageResponse` immediately; recipient feed row + FCM push fire non-blocking via detached `context.Background()`+recover goroutine (not request ctx).
7. `POST /conversations/:id/read` idempotent → 204; writes `message_reads` up to & including `up_to_message_id`; foreign message id → no-op (not error).
8. `POST /conversations/:id/upload` returns presigned URL+key+host for image content-types; non-image → 400; bytes never proxied.
9. Soft-deleted messages never leak `body`/original `kind` (`kind:"deleted"`, `body:""`).
10. No new migration files; `messages`/`message_reads` already on `supabase_realtime` publication (000006:33-34).
11. Participant auth enforced on all 4 conversation-scoped endpoints; 404 hides existence, 403 only for legitimately-known-but-unmatched threads.

---

## Test plan — @trace docker smoke checklist

Run against `docker compose up --build` after step 5 (vanilla Postgres, no Supabase — realtime broadcast NOT asserted locally; only the INSERT + 201 contract).

1. `go build ./... && go vet ./...` → exit 0.
2. `docker compose up -d --wait --wait-timeout 150`; `curl localhost:8080/healthz` & `/readyz` → 200; migrations preflight ok.
3. Signup users A and B; capture access tokens. Create a match A↔B via the discovery swipe path so a `conversations` row exists; capture `conversation_id`.
4. `GET /api/v1/conversations` as A → 200, contains the conversation, `other_user_id == B`.
5. `GET /api/v1/conversations` as unrelated user C → conversation absent (inherently scoped).
6. **Participant-auth negative:** `GET /api/v1/conversations/:id/messages` as C → **404** (existence hidden, per Decision 5).
7. `POST /api/v1/conversations/:id/messages` as A `{"kind":"text","body":"hi"}` → **201** `MessageResponse`; response latency well under the 5s push timeout (push detached). Confirm no panic in logs.
8. DB assertions: exactly 1 new `messages` row; `conversations.last_message_at` updated to ~the message time; a `notifications` feed row for B with kind `chat_message` (push seam fired non-blocking — log line present).
9. `GET /api/v1/conversations/:id/messages` as B → 200, message present, newest-first; `?limit=1&offset=0` then `?limit=1&offset=1` paginate correctly; `meta.has_more` and `meta.total` accurate.
10. `POST /api/v1/conversations/:id/read` as B `{"up_to_message_id":<id>}` → **204**; repeat → **204** (idempotent); exactly one `message_reads` row for (message,B), not duplicated; a foreign/unknown message-id → 204 no-op.
11. `POST /api/v1/conversations/:id/upload` as A `{"content_type":"image/jpeg"}` → **200** with `url`,`key`,`host`; `{"content_type":"application/pdf"}` → **400**.
12. Soft-delete: directly `UPDATE messages SET deleted_at = now()` for one row, `GET messages` as B → that row has `kind:"deleted"`, `body:""`, `deleted_at` set; `total` still counts it (offset stable).
13. Unmatch A↔B via the match unmatch endpoint, then `POST .../messages` as A → **403**; `GET .../messages` as A → **403** (legitimately-known thread frozen).
14. Invalid `:id` (non-UUID) on any conversation route → **400**; missing/invalid JWT → **401**.
15. Regression spot-check: `GET /api/v1/events` 200; `GET /api/v1/matches` 200; `GET /api/v1/notifications` 200 envelope; push-token register 201. (The 3 pre-existing Phase-3 500s in `memory/phase4_resume.md` lines 62-68 are unrelated — do not attribute to chat.)
16. `docker compose down` (preserves `pg_data`).

---

## Risks / open questions

- **Offset pagination on a high-write feed** (Decision 4, accepted): under heavy concurrent inserts a client paging by `offset` can see a shifted/duplicated boundary row. Matches the rest of the codebase; chat volume low in v1; keyset is a clean future swap (only the repo signature changes).
- **Soft-deleted rows consume offset slots** (accepted): mild pagination inefficiency, no correctness issue. No delete endpoint in Phase 4 so density stays ~0.
- **No moderation/block awareness** (intentional scope cut, Atlas edge case): "blocked but still matched" is a known Phase-5 gap. @forge MUST NOT pull an `internal/moderation` dependency into chat.
- **Local docker has no realtime broadcast** (expected): no Supabase locally; smoke asserts INSERT + 201 only. Live fan-out is out of scope for the docker smoke.
- **`match.Conversation` import coupling** (accepted, Decision 1): the lesser evil vs schema-drift from a duplicate struct. @forge must not "clean it up" into a parallel type.
- **`ListConversations` last-message hydration:** the design lists `LastMessage` in `ConversationPreview` but is non-prescriptive on the query shape. Spec leaves @forge two valid options (correlated subquery vs batched follow-up keyed by conversation_id) — either is acceptable; prefer the simpler correlated subquery for v1 (low conversation counts). Flag if the join proves awkward in GORM — falling back to "preview without `last_message` body, `last_message_at` only" is acceptable for v1 and still satisfies the `ConversationResponse` contract (`last_message` is `omitempty`).
- **`ErrForbidden` lives in `repository.go` per design** but is conceptually a service-authz sentinel. Kept there to honor "domain sentinels in chat/repository.go"; `ErrInvalidContentType` is added in `service.go` (it has no repo provenance). Not a blocker — both translate cleanly at the handler.

## Handoff to @forge

- Mirror `internal/notification` exactly: constructor names `NewPGRepository`/`NewService`/`NewHandler`, `getUserID(c)` verbatim, swagger block shape, sentinel→httpx translation at the handler edge.
- Repository: delete placeholder `DB` struct + broken `NewGormChatRepository` (repository.go:22-36); `PGRepository{db *gorm.DB}` + `NewPGRepository` + compile check; 8 methods; send+last_message in one `Transaction`.
- `GetMessages` offset signature `(ctx, convID, limit, offset int) ([]Message, int64, error)` (Decision 4 / Option A).
- Keep `type Conversation = match.Conversation` and the `match` import (Decision 1) — do not parallelize.
- `ChatNotifier` defined in `chat/service.go`, satisfied structurally by `*notification.Service`; NO adapter in `main.go`; structural check is the `chatSvc := chat.NewService(chatRepo, notifSvc, ...)` line.
- Detached `context.Background()`+5s timeout+recover goroutine for the unread push (mirror `notification.SendToTokens`); request ctx never used for push.
- Model-level tombstoning of `DeletedAt != nil` (closes the `Message.ToResponse()` body leak).
- No new migrations, no moderation dependency, no WebSocket/SSE/supabase publish.
- `main.go` strictly additive: 1 import (alphabetical, before `coach`), 1 repo line, 1 service line, 1 handler line, 1 wireRoutes arg (signature+call site), 1 `Register` line.
- `go build ./... && go vet ./...` exit 0 after every step; do not regress the 9 Phase-3 domains or notification.

**No blockers.** The one judgment call requiring confirmation if it turns awkward (last-message hydration in `ListConversations`) has a documented acceptable fallback; @forge may proceed without escalation.
