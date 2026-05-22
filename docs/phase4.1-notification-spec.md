# Phase 4.1 — `internal/notification` Implementation Spec

**Author:** quill, 2026-05-16
**Status:** Ready for @forge. Translates `docs/phase4.1-notification-design.md` (final, atlas) into a file-by-file executable plan.
**Authoritative design:** `docs/phase4.1-notification-design.md`. **Companion:** `docs/phase4-plan.md` §4.1.
**This is a translation, not a redesign.** Where this spec and the design disagree, the design wins — report it instead of diverging.

---

## Goal

Create the `internal/notification` package (5 files) and wire it into `cmd/api/main.go` (1 file, 6 edits), so that:

- 5 endpoints are live under the `authed` group: list feed, mark-one-read, mark-all-read, register push token, delete push token.
- `*notification.Service` is injected into `upgrade.NewService` as the 6th arg in place of the raw `pusher` — zero signature change to `upgrade`.
- Outbound push is non-blocking (detached-context goroutine, panic-safe).
- `Create` / `Notify` / `TokensForUser` ship now (dependency-root completeness for chat/match/booking later phases) even though no 4.1 endpoint exercises them.

No new migrations. No new packages. No new direct dependencies. No unit tests (verification is @trace docker + curl).

---

## Current state (verified against code, 2026-05-16)

- `internal/notification/` is an **empty directory** (no `.go` files — confirmed via glob).
- `migrations/000010_create_notification_tables.up.sql` already creates `notifications` and `push_tokens` with the exact columns the model must mirror (see model.go section).
- `internal/moderation/{model,dto,repository,service,handler}.go` is the structural template — verbatim patterns reused below (`getUserID`, `var _ Interface = (*PGRepository)(nil)`, `db.WithContext(ctx)`, `fmt.Errorf("...: %w", err)`, `ErrNotFound = errors.New("not found")`, `ShouldBindJSON`→`validator.Validate`→`httpx.*`).
- `internal/push/push.go`: `Pusher interface { SendToTokens(ctx context.Context, tokens []string, payload PushPayload) error }` (line 22-24); `PushPayload{Title, Body string; Data map[string]string; Badge int}` (line 14-19); `push.New(credentialsPath string) (Pusher, error)` (line 84).
- `internal/upgrade/service.go`: `NotificationService interface { SendToTokens(ctx context.Context, tokens []string, payload push.PushPayload) error }` (line 70-72); `NewService(repo, userRepo, coachRepo, nutRepo, cfg, notifSvc NotificationService, log)` (line 86-94). `notifSvc` is the 6th positional arg.
- `cmd/api/main.go`: `pusher, err := push.New(cfg.FCM.CredentialsPath)` at line 85-89; `moderationRepo := moderation.NewPGRepository(database)` at line 106; `upgradeSvc := upgrade.NewService(upgradeRepo, upgradeUsers, upgradeCoach, upgradeNut, cfg, pusher, slogger)` at line 125; `moderationSvc := moderation.NewService(moderationRepo)` at line 119; `moderationH := moderation.NewHandler(moderationSvc)` at line 136; `wireRoutes(...)` call at line 146; `wireRoutes` signature line 173-185 (last param `moderationH *moderation.Handler`); `moderationH.Register(authed)` at line 201.
- `internal/platform/httpx/response.go`: `OK(c, data)`, `Created(c, data)`, `NoContent(c)`, `Paginated(c, data, PaginationMeta{NextCursor string; HasMore bool; Total int64})` — all confirmed.
- `internal/platform/httpx/errors.go`: `WriteError(c, err)` maps `ErrNotFound`→404, `ErrUnauthorized`→401, `ErrForbidden`→403, `ErrConflict`→409, `ErrValidation`→422, `ErrBadRequest`→400, default→500. `BadRequest(c, msg, details)`, `ValidationError(c, details)`, `Unauthorized(c, msg)`, `ErrUnauthorized`, `ErrNotFound` sentinels confirmed.
- `internal/middleware/auth.go`: `RequireAuth` sets `c.Set("userID", userID)` where `userID` is a **string** (JWT subject), `UserIDKey = "userID"`. Mirror moderation's `getUserID`: `c.Get("userID")` → `uuid.Parse(v.(string))`.
- `internal/domain/types.go:126-136`: `NotificationKind` constants (`NotifMatch="match"`, `NotifMessage="message"`, …). Model stores `kind` as `string`; callers pass `string(domain.NotifMatch)`. **Not imported by 4.1 code** — these are for future callers; the package stores raw `string`.
- `gorm.io/gorm v1.25.12` is in go.mod. `gorm.io/gorm/clause` is a **subpackage of that same module** — importing it adds **no** go.mod / go.sum entry.
- No existing route mounts `/notifications` or `/push-tokens` (grepped `internal/` — zero matches). No Gin wildcard conflict.

---

## Files to change

| # | Path | Action |
| - | --- | --- |
| 1 | `internal/notification/model.go` | **create** |
| 2 | `internal/notification/dto.go` | **create** |
| 3 | `internal/notification/repository.go` | **create** |
| 4 | `internal/notification/service.go` | **create** |
| 5 | `internal/notification/handler.go` | **create** |
| 6 | `cmd/api/main.go` | **modify** (6 edits) |

**Total: 5 creates, 1 modify.**

---

## File 1 (create) — `internal/notification/model.go`

**Responsibilities:** GORM structs mapping `notifications` + `push_tokens` exactly to migration `000010`, each with `TableName()`.

**Imports:** `encoding/json`, `time`, `github.com/google/uuid`.

**Contracts:**

```go
type Notification struct {
    ID        uuid.UUID       `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
    UserID    uuid.UUID       `gorm:"column:user_id;not null"`
    Kind      string          `gorm:"column:kind;not null"`
    Payload   json.RawMessage `gorm:"column:payload;type:jsonb"`
    ReadAt    *time.Time      `gorm:"column:read_at"`
    CreatedAt time.Time       `gorm:"column:created_at;not null;default:now()"`
}
func (Notification) TableName() string { return "notifications" }

type PushToken struct {
    ID         uuid.UUID  `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
    UserID     uuid.UUID  `gorm:"column:user_id;not null"`
    Platform   string     `gorm:"column:platform;not null"`
    Token      string     `gorm:"column:token;not null"`
    LastUsedAt *time.Time `gorm:"column:last_used_at"`
    CreatedAt  time.Time  `gorm:"column:created_at;not null;default:now()"`
}
func (PushToken) TableName() string { return "push_tokens" }
```

**Notes:**
- `Payload` is `json.RawMessage` + `gorm:"type:jsonb"` (nullable column → nil → SQL NULL). Do NOT introduce `gorm.io/datatypes` — design's accepted tradeoff to avoid a new direct dep. Fallback only if forge hits a bind error (see Risks).
- `Token` UNIQUE constraint is in the migration; do not re-declare `uniqueIndex` in the tag (dedupe handled by `clause.OnConflict` in repo).

**Acceptance:** `go build ./...` compiles standalone; column names/types match `000010` byte-for-byte.

---

## File 2 (create) — `internal/notification/dto.go`

**Responsibilities:** request/response DTOs with `json` + `validate` tags, mirroring `moderation/dto.go` style (`CreatedAt` as RFC3339 `string`).

**Imports:** `encoding/json`, `github.com/google/uuid`.

**Contracts:**

```go
type RegisterPushTokenRequest struct {
    Platform string `json:"platform" validate:"required,oneof=ios android"`
    Token    string `json:"token" validate:"required"`
}

type NotificationResponse struct {
    ID        uuid.UUID       `json:"id"`
    Kind      string          `json:"kind"`
    Payload   json.RawMessage `json:"payload,omitempty"`
    Read      bool            `json:"read"`
    CreatedAt string          `json:"created_at"`
}

type PushTokenResponse struct {
    ID        uuid.UUID `json:"id"`
    Platform  string    `json:"platform"`
    CreatedAt string    `json:"created_at"`
}
```

**Notes:**
- `oneof=ios android` mirrors the DB `CHECK (platform IN ('ios','android'))` — reject at validation before hitting the constraint.
- `Read` is derived (`row.ReadAt != nil`) — simpler for clients than a nullable timestamp (design decision).

**Acceptance:** compiles standalone with model.go.

---

## File 3 (create) — `internal/notification/repository.go`

**Responsibilities:** `Repository` interface + `PGRepository` GORM impl + `NewPGRepository` + `ErrNotFound` + compile-time check. Mirror `moderation/repository.go` exactly: every method `db.WithContext(ctx)`, errors wrapped `fmt.Errorf("...: %w", err)`.

**Imports:** `context`, `errors`, `fmt`, `time`, `github.com/google/uuid`, `gorm.io/gorm`, `gorm.io/gorm/clause`.

**Contracts:**

```go
var ErrNotFound = errors.New("not found")

type Repository interface {
    ListByUser(ctx context.Context, userID uuid.UUID, limit, offset int) ([]Notification, int64, error)
    MarkRead(ctx context.Context, userID, notificationID uuid.UUID) (int64, error)
    MarkAllRead(ctx context.Context, userID uuid.UUID) error
    Create(ctx context.Context, n *Notification) error
    UpsertToken(ctx context.Context, t *PushToken) error
    DeleteToken(ctx context.Context, userID, tokenID uuid.UUID) (int64, error)
    TokensForUser(ctx context.Context, userID uuid.UUID) ([]string, error)
}

type PGRepository struct{ db *gorm.DB }
func NewPGRepository(db *gorm.DB) *PGRepository { return &PGRepository{db: db} }
var _ Repository = (*PGRepository)(nil)
```

**Method implementations (exact behavior):**

- **`ListByUser`**: 
  - `var total int64`
  - `r.db.WithContext(ctx).Model(&Notification{}).Where("user_id = ?", userID).Count(&total)` (error-wrap `"counting notifications: %w"`).
  - `var rows []Notification`
  - `r.db.WithContext(ctx).Where("user_id = ?", userID).Order("created_at DESC").Limit(limit).Offset(offset).Find(&rows)` (error-wrap `"listing notifications: %w"`).
  - return `rows, total, nil`. Hits the `(user_id, created_at DESC)` index.

- **`MarkRead`** — single scoped idempotent UPDATE, returns rows affected:
  ```go
  res := r.db.WithContext(ctx).Model(&Notification{}).
      Where("id = ? AND user_id = ? AND read_at IS NULL", notificationID, userID).
      Update("read_at", time.Now())
  if res.Error != nil { return 0, fmt.Errorf("marking notification read: %w", res.Error) }
  return res.RowsAffected, nil
  ```
  Ownership + idempotency in one query (no SELECT-then-UPDATE race). 0 rows = not-yours OR already-read; the service treats both as success (see service note).

- **`MarkAllRead`**:
  ```go
  err := r.db.WithContext(ctx).Model(&Notification{}).
      Where("user_id = ? AND read_at IS NULL", userID).
      Update("read_at", time.Now()).Error
  ```
  Wrap `"marking all read: %w"`. 0 rows is success (idempotent).

- **`Create`**: `r.db.WithContext(ctx).Create(n).Error`, wrap `"creating notification: %w"`. (Future internal callers + `Notify`.)

- **`UpsertToken`** — dedupe-on-insert via `clause.OnConflict`:
  ```go
  err := r.db.WithContext(ctx).
      Clauses(clause.OnConflict{
          Columns:   []clause.Column{{Name: "token"}},
          DoUpdates: clause.AssignmentColumns([]string{"user_id", "platform", "last_used_at"}),
      }).
      Create(t).Error
  ```
  Wrap `"upserting push token: %w"`. Re-registering an existing device token updates ownership/platform/last_used instead of erroring on the UNIQUE violation. (Service sets `t.LastUsedAt = now` before calling.)

- **`DeleteToken`** — returns rows affected for ownership 404:
  ```go
  res := r.db.WithContext(ctx).
      Where("id = ? AND user_id = ?", tokenID, userID).
      Delete(&PushToken{})
  if res.Error != nil { return 0, fmt.Errorf("deleting push token: %w", res.Error) }
  return res.RowsAffected, nil
  ```

- **`TokensForUser`**:
  ```go
  var tokens []string
  err := r.db.WithContext(ctx).Table("push_tokens").
      Where("user_id = ?", userID).Pluck("token", &tokens).Error
  ```
  Wrap `"getting tokens for user: %w"`. (Used by `Notify`.)

**Notes:**
- `gorm.io/gorm/clause` ships inside the `gorm.io/gorm v1.25.12` module — **no go.mod / go.sum change**. If forge sees a "missing go.sum entry" it means the wrong module path; the correct import is exactly `gorm.io/gorm/clause`.

**Acceptance:** `var _ Repository = (*PGRepository)(nil)` compiles; `go build ./... && go vet ./...` exit 0.

---

## File 4 (create) — `internal/notification/service.go`

**Responsibilities:** business logic, limit clamp, DTO mapping, the non-blocking push, and the `Notify` seam.

**Imports:** `context`, `encoding/json`, `log/slog`, `time`, `github.com/google/uuid`, `github.com/pairly/fit-backend/internal/push`.
**Do NOT import `github.com/pairly/fit-backend/internal/upgrade`** (atlas non-negotiable — notification is the dependency root, must not depend on a leaf; would risk a cycle).

**Contracts:**

```go
type Service struct {
    repo   Repository
    pusher push.Pusher
    log    *slog.Logger
}

func NewService(repo Repository, pusher push.Pusher, log *slog.Logger) *Service {
    return &Service{repo: repo, pusher: pusher, log: log}
}

// Compile-time check: same method set as upgrade.NotificationService.
// We assert against push.Pusher (NOT upgrade.NotificationService) to keep
// notification free of an upgrade import. Structural satisfaction of
// upgrade.NotificationService is verified at the cmd/api/main.go call site.
var _ push.Pusher = (*Service)(nil)
```

**Methods:**

- **`List(ctx, userID uuid.UUID, limit, offset int) ([]NotificationResponse, int64, error)`**
  - Clamp: `if limit <= 0 { limit = 20 }; if limit > 100 { limit = 100 }; if offset < 0 { offset = 0 }`.
  - `rows, total, err := s.repo.ListByUser(ctx, userID, limit, offset)`; on err return `nil, 0, err`.
  - Map each row → `NotificationResponse{ID, Kind, Payload, Read: row.ReadAt != nil, CreatedAt: row.CreatedAt.Format(time.RFC3339)}`.
  - Return `out, total, nil` (where `out` is a non-nil empty slice when no rows, so JSON is `[]` not `null`).

- **`MarkRead(ctx, userID, id uuid.UUID) error`**
  - `_, err := s.repo.MarkRead(ctx, userID, id)`; return `err`.
  - **Deliberate asymmetry (design-mandated):** ignore `RowsAffected`. 0 rows → return `nil` (idempotent; marking an already-read OR absent-for-this-user notification is a no-op success → HTTP 204). Ownership is still enforced because the UPDATE is scoped by `user_id`; a foreign notification is simply untouched and the caller learns nothing. No second existence query.

- **`MarkAllRead(ctx, userID uuid.UUID) error`** — `return s.repo.MarkAllRead(ctx, userID)`.

- **`RegisterToken(ctx, userID uuid.UUID, req RegisterPushTokenRequest) (PushTokenResponse, error)`**
  - `now := time.Now()`
  - `t := &PushToken{ID: uuid.New(), UserID: userID, Platform: req.Platform, Token: req.Token, LastUsedAt: &now}`
  - `if err := s.repo.UpsertToken(ctx, t); err != nil { return PushTokenResponse{}, err }`
  - return `PushTokenResponse{ID: t.ID, Platform: t.Platform, CreatedAt: now.Format(time.RFC3339)}, nil`.
  - Note: on an ON CONFLICT update path the persisted row's `id`/`created_at` may differ from the in-memory struct; returning the in-memory view is acceptable for 4.1 (design returns "the token's API view"; no read-back required).

- **`DeleteToken(ctx, userID, tokenID uuid.UUID) error`**
  - `rows, err := s.repo.DeleteToken(ctx, userID, tokenID)`; on err return err.
  - **Asymmetry (design-mandated):** `if rows == 0 { return ErrNotFound }`. DELETE of an absent/foreign resource must NOT report success (distinct from mark-read). Handler maps `ErrNotFound` → 404.

- **`SendToTokens(ctx context.Context, tokens []string, payload push.PushPayload) error`** — satisfies `upgrade.NotificationService` structurally; **non-blocking**:
  ```go
  func (s *Service) SendToTokens(_ context.Context, tokens []string, payload push.PushPayload) error {
      go func() {
          defer func() {
              if r := recover(); r != nil {
                  s.log.Error("push goroutine panic", "recover", r, "tokens", len(tokens))
              }
          }()
          pctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
          defer cancel()
          if err := s.pusher.SendToTokens(pctx, tokens, payload); err != nil {
              s.log.Error("push send error", "tokens", len(tokens), "error", err)
          }
      }()
      return nil
  }
  ```
  - Detached `context.Background()` (NOT the request ctx) so handler return / request cancel does not kill the in-flight push (PLAN.md rule 10).
  - `defer recover()` so a bad batch cannot crash the process.
  - Returns `nil` synchronously — caller (`upgrade.Service.Submit`) never blocks on FCM.
  - The request `ctx` arg is intentionally unused (named `_`); the underlying `FirebasePusher` already logs+swallows transport errors, the wrapper logs anything that still surfaces.

- **`Notify(ctx context.Context, userID uuid.UUID, kind string, payload any) error`** — seam for chat/match/booking later phases (shipped now, unexercised by 4.1 endpoints):
  - `b, err := json.Marshal(payload)`; on err `return fmt.Errorf("marshaling notify payload: %w", err)` (add `fmt` import — adjust import list).
  - `n := &Notification{ID: uuid.New(), UserID: userID, Kind: kind, Payload: b}`
  - `if err := s.repo.Create(ctx, n); err != nil { return err }` — **synchronous** so the in-app feed is immediately consistent.
  - `tokens, err := s.repo.TokensForUser(ctx, userID)`; on err **log and continue** (feed row already persisted; push is best-effort) — do not fail the call.
  - `_ = s.SendToTokens(ctx, tokens, push.PushPayload{Title: ..., Body: ...})` — non-blocking. For 4.1, payload Title/Body can be a minimal generic (`Title: kind`); later phases refine. `return nil`.
  - **Import adjustment:** `Notify` needs `fmt`; add it to the import list (kept out of the contract block above for clarity).

**Goroutine discipline (golang-concurrency):** single fire-and-forget goroutine, clear exit (10s timeout ctx), `defer recover()`, logs (returns nothing so never logs-and-returns). No `WaitGroup` — matches existing `matchNotifierAdapter` fire-and-forget posture; push is best-effort and the FCM client is already resilient.

**Acceptance:** `var _ push.Pusher = (*Service)(nil)` compiles; **no `upgrade` import**; `go build ./... && go vet ./...` exit 0.

---

## File 5 (create) — `internal/notification/handler.go`

**Responsibilities:** Gin handler mirroring `moderation/handler.go` precisely — same `getUserID`, same `ShouldBindJSON`→`validator.Validate`→`httpx` flow, Swagger annotations in event/upgrade style.

**Imports:** `net/http` (not needed — httpx wraps status), `strconv`, `github.com/gin-gonic/gin`, `github.com/google/uuid`, `github.com/pairly/fit-backend/internal/platform/httpx`, `github.com/pairly/fit-backend/internal/platform/validator`. (Use `strconv` for limit/offset parse; drop `net/http` — httpx handles codes.)

**Contracts:**

```go
type Handler struct{ svc *Service }
func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

func (h *Handler) Register(authed *gin.RouterGroup) {
    authed.GET("/notifications", h.list)
    authed.POST("/notifications/:id/read", h.markRead)
    authed.POST("/notifications/read-all", h.markAllRead)
    authed.POST("/push-tokens", h.registerToken)
    authed.DELETE("/push-tokens/:id", h.deleteToken)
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
(`getUserID` is copied **verbatim** from `moderation/handler.go:28-35`.)

**Route registration order matters:** register `/notifications/read-all` is a distinct static path; Gin handles `/notifications/:id/read` vs `/notifications/read-all` without conflict (different segment structure — `read-all` has no `:id` segment). No change needed; just register all five as listed.

**Handler bodies:**

- **`list`** (`GET /notifications`):
  - `userID, err := h.getUserID(c)`; on err `httpx.WriteError(c, err); return`.
  - `limit, _ := strconv.Atoi(c.Query("limit"))` (0 if absent/invalid → service clamps to 20).
  - `offset, _ := strconv.Atoi(c.Query("offset"))` (0 if absent/invalid).
  - `data, total, err := h.svc.List(c.Request.Context(), userID, limit, offset)`; on err `httpx.WriteError(c, err); return`.
  - Recompute effective limit/offset for `HasMore` (service clamped them, but handler can compute from returned slice): `hasMore := int64(offset+len(data)) < total`.
  - `httpx.Paginated(c, data, httpx.PaginationMeta{HasMore: hasMore, Total: total})` — leave `NextCursor` empty (offset pagination; matches `internal/event` `?limit=&offset=`; no cursor type in codebase).

- **`markRead`** (`POST /notifications/:id/read`):
  - `getUserID`; on err WriteError.
  - `id, err := uuid.Parse(c.Param("id"))`; on err `httpx.BadRequest(c, "invalid notification id", nil); return`.
  - `if err := h.svc.MarkRead(c.Request.Context(), userID, id); err != nil { httpx.WriteError(c, err); return }`.
  - `httpx.NoContent(c)` — idempotent 204 (success even if already-read/absent).

- **`markAllRead`** (`POST /notifications/read-all`):
  - `getUserID`; on err WriteError.
  - `if err := h.svc.MarkAllRead(c.Request.Context(), userID); err != nil { httpx.WriteError(c, err); return }`.
  - `httpx.NoContent(c)`.

- **`registerToken`** (`POST /push-tokens`):
  - `getUserID`; on err WriteError.
  - `var req RegisterPushTokenRequest`; `if err := c.ShouldBindJSON(&req); err != nil { httpx.BadRequest(c, "invalid request body", nil); return }`.
  - `if err := validator.Validate(req); err != nil { httpx.ValidationError(c, err.Error()); return }`.
  - `resp, err := h.svc.RegisterToken(c.Request.Context(), userID, req)`; on err `httpx.WriteError(c, err); return`.
  - `httpx.Created(c, resp)` — 201. (Re-POST same token → still 201, one row, dedupe in repo.)

- **`deleteToken`** (`DELETE /push-tokens/:id`):
  - `getUserID`; on err WriteError.
  - `id, err := uuid.Parse(c.Param("id"))`; on err `httpx.BadRequest(c, "invalid token id", nil); return`.
  - `if err := h.svc.DeleteToken(c.Request.Context(), userID, id); err != nil { httpx.WriteError(c, err); return }` — `svc` returns `notification.ErrNotFound` for 0 rows; **`httpx.WriteError` maps the local `ErrNotFound` only if it `errors.Is` the httpx sentinel**. The local `notification.ErrNotFound = errors.New("not found")` is NOT `httpx.ErrNotFound`. **Therefore the handler MUST translate**: `if errors.Is(err, ErrNotFound) { httpx.WriteError(c, httpx.ErrNotFound); return }` before the generic WriteError. Add `errors` import. (Mirrors how other domains bridge their local sentinel to the httpx sentinel — confirm against an existing domain if unsure; the rule is: local ErrNotFound → httpx.ErrNotFound → 404.)
  - else `httpx.NoContent(c)` — 204.

**Swagger annotations:** each handler gets a doc comment block in event/upgrade style — `@Summary`, `@Description`, `@Tags notifications`, `@Produce json`, `@Security BearerAuth`, `@Param`, `@Success`, `@Failure`, `@Router /api/v1/... [method]`. (Phase 4 close runs `make swagger`; 4.1 just lands the annotations.)

**Acceptance:** all 5 routes registered under `authed`; `go build ./... && go vet ./...` exit 0.

> **@forge note (judgment call — verify before relying):** `httpx.WriteError` switches on `errors.Is(err, httpx.ErrNotFound)` where `httpx.ErrNotFound = errors.New("not_found")`. The package-local `notification.ErrNotFound = errors.New("not found")` is a **different** error value and will fall through to 500. The handler MUST explicitly translate local `ErrNotFound` → `httpx.ErrNotFound` (spec'd above in `deleteToken`). Grep an existing domain that returns a local `ErrNotFound` (e.g. coach/event) for the established translation idiom and copy it; do not assume `WriteError` unwraps the local sentinel.

---

## File 6 (modify) — `cmd/api/main.go` (6 edits, exact)

All other lines untouched. The 9 Phase-3 domains are unaffected — only `upgradeSvc`'s 6th arg changes (interface-compatible: `*notification.Service` has the same `SendToTokens` signature `pusher` had).

**Edit 1 — import (in the `internal/...` import block, alphabetical, after `moderation` line 44):**
```go
	"github.com/pairly/fit-backend/internal/notification"
```

**Edit 2 — repository (after line 106 `moderationRepo := moderation.NewPGRepository(database)`):**
```go
	notificationRepo := notification.NewPGRepository(database)
```

**Edit 3 — service (in the Services block; MUST be BEFORE the `upgradeSvc` line 125 so `notifSvc` exists; place it right after line 124 `discoverySvc := ...` / before line 125):**
```go
	notifSvc := notification.NewService(notificationRepo, pusher, slogger)
```

**Edit 4 — rewire upgrade (replace line 125 exactly):**
- FROM: `	upgradeSvc := upgrade.NewService(upgradeRepo, upgradeUsers, upgradeCoach, upgradeNut, cfg, pusher, slogger)`
- TO:   `	upgradeSvc := upgrade.NewService(upgradeRepo, upgradeUsers, upgradeCoach, upgradeNut, cfg, notifSvc, slogger)`
- This is the inline-adapter swap (there is no separate adapter struct — the inline adapter was just `pusher` passed directly). No backwards-compat shim (PLAN.md hard gate 5). **`pusher` remains in use** (still constructed at line 85 via `push.New`, still passed into `notification.NewService` at Edit 3) → no unused-variable error, no need to remove the `push` import or the `pusher` construction.

**Edit 5 — handler (after line 136 `moderationH := moderation.NewHandler(moderationSvc)`):**
```go
	notificationH := notification.NewHandler(notifSvc)
```

**Edit 6 — wireRoutes signature + call + body:**
- 6a. Add param to `wireRoutes` signature (after `moderationH *moderation.Handler` at line 184):
  ```go
	notificationH *notification.Handler,
  ```
- 6b. Update the `wireRoutes(...)` call at line 146 — append `notificationH` as the last arg:
  ```go
		wireRoutes(rg, jwt, authH, userH, discoveryH, matchH, eventH, qrH, upgradeH, coachH, moderationH, notificationH)
  ```
- 6c. In the `authed` block, after `moderationH.Register(authed)` (line 201):
  ```go
	notificationH.Register(authed)
  ```

**Acceptance:** `go build ./... && go vet ./...` exit 0; `*notification.Service` accepted by `upgrade.NewService` with zero `upgrade` signature change; structural satisfaction of `upgrade.NotificationService` proven at this call site (Edit 4). No new import cycle (`notification` imports only `push`, `gorm`, `gorm/clause`, `httpx`, `validator`, `uuid` — all leaves/platform; it does NOT import `upgrade`, `domain`).

---

## @forge implementation order

Each step ends with `go build ./... && go vet ./...` → **exit 0** before proceeding.

1. **Create `model.go` + `dto.go`** (pure types). `go build ./... && go vet ./...`.
2. **Create `repository.go`** (`Repository` + `PGRepository` + `var _ Repository = (*PGRepository)(nil)` + `ErrNotFound`; import `gorm.io/gorm/clause`). `go build ./... && go vet ./...`.
3. **Create `service.go`** (`NewService`, all methods, `var _ push.Pusher = (*Service)(nil)`, non-blocking `SendToTokens`, `Notify`; **no `upgrade` import**). `go build ./... && go vet ./...`.
4. **Create `handler.go`** (`Register`, 5 handlers, verbatim `getUserID`, local-`ErrNotFound`→`httpx.ErrNotFound` translation in `deleteToken`, Swagger annotations). `go build ./... && go vet ./...`.
5. **Modify `cmd/api/main.go`** (6 edits in order; Edit 3 before Edit 4). `go build ./... && go vet ./...`. Revert-friendly: only main.go changed; reverting these 6 edits restores the inline `pusher` arg and the package can stay on disk unreferenced.
6. (Phase 4 close, not 4.1) `make swagger` regen picks up the annotations — out of 4.1 scope, do not run now.

If any step fails build/vet: **stop**, report the exact compiler/vet output, do not proceed to the next file.

---

## @trace docker smoke checklist (curl against live container — no unit tests)

Run after step 5, `docker compose up --build` clean. Expected per design Acceptance Criteria.

1. **Signup → token:** `POST /api/v1/auth/...` signup/login flow → capture JWT. (Use the existing auth smoke path Phase 3 used.)
2. **Unauth 401:** `GET /api/v1/notifications` with **no** `Authorization` header → **401** (`RequireAuth`).
3. **Register push-token:** `POST /api/v1/push-tokens` `{"platform":"ios","token":"tok-abc"}` + Bearer → **201**, body has `id`/`platform`/`created_at`.
4. **Dedupe:** re-POST the **same** `{"platform":"ios","token":"tok-abc"}` → **201** again, and DB has **exactly one** `push_tokens` row for `token='tok-abc'` (`ON CONFLICT (token) DO UPDATE`). Optionally re-POST with `platform:"android"` → still one row, platform updated.
5. **Validation:** `POST /api/v1/push-tokens` `{"platform":"web","token":"x"}` → **422** (oneof rejects before DB CHECK).
6. **List feed:** `GET /api/v1/notifications?limit=5&offset=0` + Bearer → **200**, envelope `{data:[...], meta:{has_more:bool,total:int}}` (no `next_cursor`).
7. **Mark one read (idempotent):** if a notification row exists, `POST /api/v1/notifications/<id>/read` → **204**; repeat → **204** again. With a random UUID `POST /api/v1/notifications/<random-uuid>/read` → **204** (idempotent, no 404). Bad UUID → **400**.
8. **Mark all read:** `POST /api/v1/notifications/read-all` → **204**; repeat → **204**.
9. **Delete token (404 asymmetry):** `DELETE /api/v1/push-tokens/<id-from-step-3>` → **204**; repeat same id → **404**; random UUID → **404**; bad UUID → **400**.
10. **Upgrade seam still pushes (non-blocking):** `POST /api/v1/upgrade/...` submit (auto-approve env) → succeeds with **unchanged handler latency** (push now routed through `notifSvc.SendToTokens` → detached goroutine; FCM stub logs `push notification`). Confirm server log shows the push attempt and the request returned before/independent of it; no panic, process stays up.
11. **Regression:** spot-check 2-3 Phase-3 endpoints (e.g. `GET /api/v1/events`, a discovery/match call) still 200 — confirms the 9 wired domains unbroken.

---

## Risks / open questions

| Risk | Severity | Mitigation / status |
| --- | --- | --- |
| Local `notification.ErrNotFound` ≠ `httpx.ErrNotFound`; `WriteError` falls through to 500 on delete-token 404 | **Medium** (would break AC5) | Handler MUST translate local→httpx sentinel in `deleteToken` (spec'd). @forge: grep an existing domain for the established idiom and mirror it. **Open question flagged for @forge to confirm the repo's canonical translation pattern.** |
| `json.RawMessage` + `gorm:"type:jsonb"` bind on nullable column | Low | pgx/gorm bind `[]byte`/`json.RawMessage` to `jsonb`; nil → SQL NULL. Fallback (only if forge hits a real bind error): `gorm.io/datatypes` JSON — but that's a new direct dep; design prefers `json.RawMessage`. Do not pre-emptively switch. |
| `gorm.io/gorm/clause` thought to need go.mod entry | Low | It is a subpackage of `gorm.io/gorm v1.25.12` (already in go.mod). No go.mod/go.sum change. If `go build` complains, the import path is wrong, not a missing dep. |
| `RegisterToken` returns in-memory `id`/`created_at`, which may differ from the persisted row on ON CONFLICT update | Low | Accepted per design ("returns the token's API view"); 4.1 needs no read-back. Note for later phases if a client needs the canonical id. |
| Deep offset pagination on a growing feed | Low | Per-user feed is small; `(user_id, created_at DESC)` index covers it. Cursor is Phase 5+, explicitly out of 4.1 scope. |
| Detached push ctx loses request trace correlation | Low | Accepted (best-effort push, matches `matchNotifierAdapter`). Log includes token count. |

**No open questions block @forge from starting.** The one item needing in-flight confirmation (sentinel translation idiom) is self-contained to `handler.go` step 4 and has a concrete spec'd fallback.

---

## Handoff to @forge

Implement files 1-5 then the 6 main.go edits in the order above. Hard constraints (atlas non-negotiable):

1. **`notification` MUST NOT import `upgrade`.** Compile-time assertion is `var _ push.Pusher = (*Service)(nil)` **only**. Structural satisfaction of `upgrade.NotificationService` is verified at the `cmd/api/main.go` Edit 4 call site.
2. **`SendToTokens` non-blocking:** detached `context.WithTimeout(context.Background(), 10*time.Second)` goroutine + `defer recover()` + error log; returns `nil` synchronously. Request ctx arg unused (`_`).
3. **`UpsertToken`** uses `clause.OnConflict` on the `token` column — `gorm.io/gorm/clause`, no go.mod change.
4. **Asymmetry:** mark-read = idempotent 204 (ignore rows affected); delete-token = `ErrNotFound`→404 on 0 rows.
5. **Offset pagination** `?limit=&offset=` (default 20 / max 100, clamp in service), `httpx.Paginated` with `Total`+`HasMore`, empty `NextCursor`. Match `internal/event`.
6. Copy moderation's `getUserID` verbatim. Swagger annotations in event/upgrade style.
7. Ship `Create`/`Notify`/`TokensForUser` (dependency-root completeness) even though no 4.1 endpoint exercises them.
8. Translate local `notification.ErrNotFound` → `httpx.ErrNotFound` in the handler before `WriteError` (deleteToken) — confirm the repo's canonical idiom.
9. No new migrations, no new packages, no new direct deps, no unit tests. Build+vet exit 0 at every step. Then hand to @trace for the docker smoke checklist.
