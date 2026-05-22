# Phase 4.1 — `internal/notification` Domain Design

**Author:** atlas, 2026-05-16
**Status:** Design. Awaiting @quill implementation plan.
**Prereq:** Phase 3 closed (9 domains wired, composition root live, docker verified).
**Scope source:** `docs/phase4-plan.md` section 4.1. This doc is the source of truth for 4.1; PLAN.md is aspirational.

---

## Goal

Build `internal/notification` from scratch (currently an empty directory). It is the Phase 4 dependency root: chat push, match push, booking confirmations, and the real upgrade notifier all depend on it.

Three responsibilities:

1. **In-app feed** over the `notifications` table — list (paginated), mark-one-read, mark-all-read.
2. **Push token registry** over the `push_tokens` table — register (POST), delete (DELETE /:id).
3. **Outbound push** — `SendToTokens(ctx, []string, push.PushPayload) error`, structurally satisfying `upgrade.NotificationService` so the inline `pusher` argument to `upgrade.NewService` can later be replaced by `notification.Service`. Push fires non-blocking via a goroutine with a timeout context.

Non-goals (explicit, from PLAN.md "out of scope"): notification preferences / mute-by-kind, write-path for creating feed rows from other domains (chat/match/booking will call `notification.Service` methods in their own phases — 4.1 only needs the read/mark surface plus the outbound `SendToTokens` and a `Create` for internal callers).

---

## Current architecture (relevant slice)

- **Composition root** `cmd/api/main.go`: linear sequence — config → logger → db → `checkMigrations` → blob → `push.New` → supabase → jwt → faceVerif → repos → cross-domain adapters → services → handlers → `server.New` → `srv.RegisterV1Routes(wireRoutes)` → signal handling. `wireRoutes` takes every handler as an explicit parameter and mounts under three groups: `authPublic` (rate-limited, no JWT), `authed` (`RequireAuth(jwt)`), `admin` (`authed.Group("/admin", RequireRole(RoleAdmin))`).
- **`internal/push/push.go`**: `Pusher` interface = `SendToTokens(ctx, tokens []string, payload PushPayload) error`. `PushPayload{Title, Body, Data map[string]string, Badge int}`. `push.New(credPath)` returns `*StubPusher` (empty path) or `*FirebasePusher`. FCM batches at 500, applies its own 10s timeout per batch, logs and swallows send errors (returns nil).
- **`internal/upgrade/service.go`**: `NotificationService interface { SendToTokens(ctx, tokens []string, payload push.PushPayload) error }`. `upgrade.NewService(repo, userRepo, coachRepo, nutRepo, cfg, notifSvc, log)` — `notifSvc` is currently the raw `pusher` from `push.New` (main.go:125). `*notification.Service` must satisfy this interface so the line becomes `upgrade.NewService(..., notif, slogger)`.
- **`internal/moderation/`** — the small-CRUD reference pattern: `model.go` (GORM structs + `TableName()`), `dto.go` (request/response structs, `json` + `validate` tags), `repository.go` (`XxxRepository` interface + `PGRepository` struct + `NewPGRepository(*gorm.DB)` + `var _ XxxRepository = (*PGRepository)(nil)` + `ErrNotFound`), `service.go` (`Service` struct, `NewService`, business methods), `handler.go` (`Handler` struct, `NewHandler(*Service)`, `Register(rg *gin.RouterGroup)`, private `getUserID` helper, `ShouldBindJSON` → `validator.Validate` → `httpx.*`).
- **`internal/middleware/auth.go`**: `RequireAuth` sets `c.Set("userID", string)` (the JWT subject as a string). `UserIDKey = "userID"`.
- **`internal/platform/httpx/`**: `OK/Created/NoContent/Paginated(c, data, PaginationMeta{NextCursor,HasMore,Total})`; `WriteError(c, err)` maps sentinels (`ErrNotFound`→404, `ErrForbidden`→403, `ErrUnauthorized`→401, `ErrBadRequest`→400, …); `BadRequest/ValidationError/Unauthorized/Forbidden/NotFound`.
- **`internal/platform/validator`**: `validator.Validate(s any) error` (go-playground/validator/v10).
- **`migrations/000010_create_notification_tables.up.sql`** (authoritative, no new migrations):
  - `notifications(id uuid pk, user_id uuid not null FK, kind text not null, payload jsonb, read_at timestamptz null, created_at timestamptz not null default now())`. Indexes: `(user_id, created_at DESC)`, partial `(user_id) WHERE read_at IS NULL`.
  - `push_tokens(id uuid pk, user_id uuid not null FK, platform text not null CHECK in ('ios','android'), token text UNIQUE not null, last_used_at timestamptz null, created_at timestamptz not null default now())`. Index: `(user_id)`.
- **`internal/domain/types.go`**: `NotificationKind` already defined — `NotifMatch`, `NotifMessage`, `NotifEventJoin`, `NotifMeetupVerified`, `NotifUpgradeApproved`, `NotifBoostExpiring`, `NotifBookingNew`, `NotifBookingConfirmed`. The model stores `kind` as `string`; callers pass `string(domain.NotifMatch)`.

---

## Proposed system design

A single new package `internal/notification`, five files, matching moderation exactly. No new packages, no new migrations, no new dependencies.

### File layout

| File | Contents |
| --- | --- |
| `model.go` | `Notification` and `PushToken` GORM structs + `TableName()` each. |
| `dto.go` | `RegisterPushTokenRequest`, `NotificationResponse`, `PushTokenResponse`. |
| `repository.go` | `Repository` interface + `PGRepository` GORM impl + `NewPGRepository` + `ErrNotFound` + compile-time check. |
| `service.go` | `Service` struct, `NewService(repo, pusher, log)`, feed/token/outbound methods. |
| `handler.go` | `Handler`, `NewHandler(*Service)`, `Register(authed *gin.RouterGroup)`, `getUserID` helper. |

### model.go

`Notification` maps columns exactly to the migration. `payload` is JSONB — store as `json.RawMessage` with `gorm:"type:jsonb"` (avoids a hard datatypes dependency; the column is nullable so the field is `json.RawMessage` and may be nil/`null`). `ReadAt *time.Time` (nullable). `PushToken` maps the push_tokens columns; `LastUsedAt *time.Time` nullable.

```go
type Notification struct {
    ID        uuid.UUID       `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
    UserID    uuid.UUID       `gorm:"column:user_id;not null"`
    Kind      string          `gorm:"not null"`
    Payload   json.RawMessage `gorm:"column:payload;type:jsonb"`
    ReadAt    *time.Time      `gorm:"column:read_at"`
    CreatedAt time.Time       `gorm:"column:created_at;not null;default:now()"`
}
func (Notification) TableName() string { return "notifications" }
```

`PushToken` follows the same shape (`Platform string`, `Token string`, `LastUsedAt *time.Time`).

### dto.go

- `RegisterPushTokenRequest{ Platform string json:"platform" validate:"required,oneof=ios android"; Token string json:"token" validate:"required" }` — `oneof` mirrors the DB CHECK so we reject before hitting the constraint.
- `NotificationResponse{ ID uuid; Kind string; Payload json.RawMessage; Read bool; CreatedAt string }` — `Read` is a derived bool (`ReadAt != nil`), simpler for clients than exposing a nullable timestamp; `CreatedAt` as RFC3339 string to match moderation's `ReportResponse.CreatedAt string`.
- `PushTokenResponse{ ID uuid; Platform string; CreatedAt string }`.

### repository.go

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

GORM impl notes (all methods `db.WithContext(ctx)`, errors wrapped `fmt.Errorf("...: %w", err)`, mirroring moderation):

- **`ListByUser`**: `Model(&Notification{}).Where("user_id = ?", userID)` → `Count(&total)` then `Order("created_at DESC").Limit(limit).Offset(offset).Find(&rows)`. Hits the `(user_id, created_at DESC)` index. Returns `([]Notification, total, error)` so the handler can build `PaginationMeta`.
- **`MarkRead`**: `Model(&Notification{}).Where("id = ? AND user_id = ?", notificationID, userID).Where("read_at IS NULL").Update("read_at", time.Now())`. Returns `result.RowsAffected` — **ownership + idempotency in one query**: 0 rows means either not yours or already read; the service maps 0→`ErrNotFound` only when the row doesn't exist for this user (see service note). No `SELECT`-then-`UPDATE` race.
- **`MarkAllRead`**: `Where("user_id = ? AND read_at IS NULL", userID).Update("read_at", now)`. Idempotent; 0 rows is success.
- **`Create`**: `Create(n)` — used by future internal callers (chat/match/booking) and by `Notify` below. Part of the interface now so the dependency root is complete.
- **`UpsertToken`**: dedupe-on-insert. `token` has a UNIQUE constraint. Use GORM `clause.OnConflict{Columns: [{Name:"token"}], DoUpdates: clause.AssignmentColumns([]string{"user_id","platform","last_used_at"})}` so re-registering the same device token (common: app reinstall, token refresh) updates ownership/last_used instead of erroring on the unique violation. Set `LastUsedAt = now()` on write.
- **`DeleteToken`**: `Where("id = ? AND user_id = ?", tokenID, userID).Delete(&PushToken{})` → return `RowsAffected` for ownership check (0 → `ErrNotFound`).
- **`TokensForUser`**: `Table("push_tokens").Where("user_id = ?", userID).Pluck("token", &tokens)` — used by the write-path/outbound when a domain wants "notify this user on all their devices" (e.g. `Notify`).

### service.go — responsibilities + push dependency

```go
type Service struct {
    repo   Repository
    pusher push.Pusher   // accept the interface, not *FirebasePusher
    log    *slog.Logger
}
func NewService(repo Repository, pusher push.Pusher, log *slog.Logger) *Service
var _ upgrade.NotificationService = (*Service)(nil)  // see note on import direction
```

Methods:

- `List(ctx, userID, limit, offset) ([]NotificationResponse, int64, error)` — clamps limit (default 20, max 100), delegates to repo, maps rows→DTO (`Read = row.ReadAt != nil`).
- `MarkRead(ctx, userID, id) error` — calls `repo.MarkRead`; if `RowsAffected == 0`, do a cheap existence probe (`repo` returns rows affected; service treats 0 as success for "already read" but returns `httpx`-mapped `ErrNotFound` only if the notification truly isn't the user's). **Decision: keep it simple — 0 rows affected → return `nil` (idempotent mark-read; marking an already-read or absent notification is a no-op success, HTTP 204).** This avoids a second query and matches REST idempotency expectations. Ownership is still enforced because the `UPDATE` is scoped by `user_id`; a notification belonging to someone else simply isn't touched and the caller learns nothing about it.
- `MarkAllRead(ctx, userID) error`.
- `RegisterToken(ctx, userID, req) (PushTokenResponse, error)` — builds `PushToken{ID: uuid.New(), UserID, Platform, Token, LastUsedAt: now}`, `repo.UpsertToken`. Returns the token's API view.
- `DeleteToken(ctx, userID, tokenID) error` — `repo.DeleteToken`; 0 rows → `ErrNotFound` (here we DO 404, because DELETE of a non-existent/foreign resource should not report success — distinguishes from mark-read which is state-convergent).
- **`SendToTokens(ctx, tokens []string, payload push.PushPayload) error`** — satisfies `upgrade.NotificationService`. **Fires the FCM call in a goroutine with its own `context.WithTimeout(context.Background(), 10s)` (detached from the request ctx so handler return / request cancel doesn't kill the in-flight push — per PLAN.md rule 10), returns `nil` immediately.** Errors from `pusher.SendToTokens` are logged inside the goroutine (the underlying `FirebasePusher` already logs+swallows; the goroutine wrapper logs any transport error and recovers from panic so a bad token batch can't crash the process). This makes the method non-blocking for callers like `upgrade.Service.Submit`.
- **`Notify(ctx, userID uuid.UUID, kind string, payload any) error`** — convenience for future internal callers (chat/match/booking, their phases): marshals `payload`→JSON, `repo.Create` the feed row (synchronous, so the in-app feed is consistent), then `repo.TokensForUser` + non-blocking `SendToTokens` for the device push. 4.1 ships this method but only `SendToTokens` and the feed/token endpoints are exercised now; `Notify` is the seam later phases plug into without touching this package again.

**Goroutine discipline (golang-concurrency skill):** the detached push goroutine has a clear exit (timeout context), recovers from panic, and logs (never both logs-and-returns since it returns nothing). No `WaitGroup` needed — fire-and-forget is acceptable here because push delivery is best-effort and the FCM client is already resilient; this matches the existing `matchNotifierAdapter` fire-and-forget posture. Trace/forge should add a `defer recover()` in the goroutine.

**Import-direction note (blocker-adjacent — see Risks):** `var _ upgrade.NotificationService = (*Service)(nil)` would make `notification` import `upgrade`, and `upgrade` already imports... nothing from notification (it defines its own local `NotificationService` interface — Go structural typing). **Do NOT add the compile-time assertion against `upgrade.NotificationService`.** Instead assert against `push.Pusher` (same method set, no cycle risk): `var _ push.Pusher = (*Service)(nil)`. The structural satisfaction of `upgrade.NotificationService` is then automatic and verified at the main.go call site when `notif` is passed to `upgrade.NewService`. This keeps `notification` free of an `upgrade` import (notification is the dependency root; it must not depend on a leaf).

### handler.go — exact `Register` shape

Matches moderation's handler precisely (same `getUserID`, same `ShouldBindJSON`→`validator.Validate`→`httpx` flow, same Swagger annotation style as event/upgrade handlers).

```go
type Handler struct{ svc *Service }
func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

// Register mounts notification routes under the authenticated group.
func (h *Handler) Register(authed *gin.RouterGroup) {
    authed.GET("/notifications", h.list)
    authed.POST("/notifications/:id/read", h.markRead)
    authed.POST("/notifications/read-all", h.markAllRead)
    authed.POST("/push-tokens", h.registerToken)
    authed.DELETE("/push-tokens/:id", h.deleteToken)
}
```

- `getUserID(c)` — copy moderation's verbatim: `c.Get("userID")` → `uuid.Parse(v.(string))` → `httpx.ErrUnauthorized` on failure.
- `list`: parse `limit`/`offset` from `c.Query` (strconv.Atoi with defaults 20/0, clamp), call `svc.List`, respond `httpx.Paginated(c, data, httpx.PaginationMeta{HasMore: offset+len < total, Total: total})`. (Offset pagination — matches `internal/event` `?limit=&offset=`; no cursor type exists in the codebase, `PaginationMeta.NextCursor` is left empty. Boring and consistent beats inventing a cursor.)
- `markRead`: `uuid.Parse(c.Param("id"))` (400 on bad id), `svc.MarkRead` → `httpx.NoContent(c)` (idempotent).
- `markAllRead`: `svc.MarkAllRead` → `httpx.NoContent(c)`.
- `registerToken`: bind+validate `RegisterPushTokenRequest`, `svc.RegisterToken` → `httpx.Created(c, resp)`.
- `deleteToken`: `uuid.Parse(c.Param("id"))`, `svc.DeleteToken`; service `ErrNotFound`→`httpx.WriteError` (404) → else `httpx.NoContent(c)`.

Route param is `:id` for both `/notifications/:id/read` and `/push-tokens/:id`. Gin allows this (different path prefixes), no wildcard conflict with existing routes — verified none of the 9 wired domains mount `/notifications` or `/push-tokens`.

---

## Data flow

**Read feed:** client `GET /api/v1/notifications?limit=20&offset=0` → `RequireAuth` sets `userID` → `handler.list` parses paging, `getUserID` → `svc.List` clamps limit → `repo.ListByUser` (indexed scan + count) → DTO map → `httpx.Paginated`.

**Mark read:** `POST /notifications/:id/read` → `svc.MarkRead` → `repo.MarkRead` single scoped `UPDATE ... WHERE id=? AND user_id=? AND read_at IS NULL` → 204 regardless of rows affected (idempotent).

**Register token:** `POST /push-tokens` → bind/validate → `svc.RegisterToken` → `repo.UpsertToken` (`ON CONFLICT (token) DO UPDATE`) → 201 with `PushTokenResponse`.

**Outbound push (the upgrade seam):** `upgrade.Service.Submit` → `s.notifSvc.SendToTokens(ctx, tokens, payload)` → `notification.Service.SendToTokens` spawns detached-ctx goroutine → `push.Pusher.SendToTokens` (FCM batch) ; caller returns immediately.

**Future internal notify (later phases, seam shipped now):** chat/match/booking → `notification.Service.Notify(ctx, userID, kind, payload)` → synchronous `repo.Create` (feed row) + `repo.TokensForUser` + non-blocking `SendToTokens`.

---

## Interfaces / contracts

- **Consumed:** `push.Pusher` (injected into `NewService`), `*gorm.DB` (into `NewPGRepository`), `*slog.Logger`.
- **Provided:** `*notification.Service` structurally satisfies `upgrade.NotificationService` (`SendToTokens(ctx, []string, push.PushPayload) error`). Verified by the main.go call site, asserted locally only against `push.Pusher` to avoid an `upgrade` import.
- **HTTP contract:** 5 endpoints under `authed` (JWT required). Bodies/queries validated via `validator.Validate`. Responses via `httpx` envelope (`{data, meta}`). Errors via `httpx.WriteError`/`BadRequest`/`ValidationError`.
- **`Register(authed *gin.RouterGroup)`** — single method, mirrors `moderationH.Register(authed)`; no public/admin split needed (all 5 endpoints are user-authed).

---

## Composition root wiring (no break to the 9 wired domains)

Three additive edits to `cmd/api/main.go`, plus one replacement. All other lines untouched.

1. **Import:** add `"github.com/pairly/fit-backend/internal/notification"` to the import block.
2. **Repo (after `moderationRepo`, ~line 106):** `notificationRepo := notification.NewPGRepository(database)`.
3. **Service (in the Services block, BEFORE `upgradeSvc` so `notif` exists):**
   ```go
   notifSvc := notification.NewService(notificationRepo, pusher, slogger)
   ```
4. **Replace the upgrade construction (line 125):** `pusher` → `notifSvc`:
   ```go
   upgradeSvc := upgrade.NewService(upgradeRepo, upgradeUsers, upgradeCoach, upgradeNut, cfg, notifSvc, slogger)
   ```
   This is the "swap the inline adapter" — there is no separate adapter struct (the inline adapter is just `pusher` passed directly). No backwards-compat shim (PLAN.md hard gate 5); just rewire the caller. `pusher` is still used by `push.New` and now indirectly via `notifSvc`, so no unused-variable issue.
5. **Handler (after `moderationH`, ~line 136):** `notificationH := notification.NewHandler(notifSvc)`.
6. **`wireRoutes` signature + body:** add `notificationH *notification.Handler` parameter (after `moderationH`), and `notificationH.Register(authed)` in the `authed` block (alongside `moderationH.Register(authed)`). Update the `wireRoutes(...)` call inside `srv.RegisterV1Routes` to pass `notificationH`.

The 9 wired domains are unaffected: only `upgradeSvc`'s 6th arg changes (interface-compatible: `*notification.Service` has the same `SendToTokens` signature `pusher` had, since `Service` wraps a `push.Pusher`). `go build ./...` / `go vet ./...` stay exit 0 because the swap is type-preserving and `notification` introduces no cycle (it imports only `push`, `gorm`, `httpx`, `validator`, `domain`, `uuid` — all leaves or platform).

---

## Risks / tradeoffs

| Risk | Severity | Mitigation |
| --- | --- | --- |
| Import cycle if `notification` asserts `var _ upgrade.NotificationService` | Medium (would break build) | Do NOT import `upgrade`. Assert `var _ push.Pusher = (*Service)(nil)` instead; structural satisfaction of `upgrade.NotificationService` is verified at the main.go call site. Documented above. |
| Fire-and-forget push goroutine could panic on a bad batch and crash process | Medium | `defer recover()` + log inside the goroutine; detached `context.WithTimeout(Background(), 10s)`. FCM client already logs+swallows transport errors. |
| Detached ctx loses request trace correlation | Low | Acceptable for best-effort push; matches existing `matchNotifierAdapter` posture. Log includes `userID`/token count. |
| `payload` JSONB via `json.RawMessage` + `gorm:"type:jsonb"` — does the driver bind it? | Low | pgx/gorm bind `[]byte`/`json.RawMessage` to `jsonb` fine; column is nullable so nil → SQL NULL. If forge hits a bind issue, fallback is `datatypes.JSON` (gorm.io/datatypes is already an indirect dep via gorm — confirm in go.mod; prefer `json.RawMessage` to avoid a new direct dep). |
| Offset pagination on a growing feed (deep offsets slow) | Low | Feed is per-user and small; `(user_id, created_at DESC)` index covers it. Matches `internal/event` convention. Cursor is a Phase 5+ optimization, not 4.1 scope. |
| mark-read idempotency (0 rows = success vs 404) | Low | Deliberate: mark-read is state-convergent → 204 always. delete-token is resource-mutating → 404 on 0 rows. Documented; @quill should encode this asymmetry in the plan. |
| Token UNIQUE collision across users (same device, new account) | Low | `ON CONFLICT (token) DO UPDATE` reassigns `user_id` — last writer wins, correct for "this device now belongs to this login". |

**Tradeoff accepted:** offset pagination over cursor (consistency with existing code > theoretical scale). **Tradeoff accepted:** `Notify`/`Create` ship in 4.1 unused by endpoints (dependency-root completeness > minimal surface — chat/match/booking phases must not have to reopen this package).

---

## Migration / rollout plan

No migrations (PLAN.md hard gate; tables exist in `000010`). Sequence, each step independently `go build`/`go vet` clean:

1. `model.go` + `dto.go` (pure types, compiles standalone).
2. `repository.go` (`Repository` + `PGRepository`; compile-time `var _ Repository`).
3. `service.go` (`NewService`, methods, `var _ push.Pusher` assertion).
4. `handler.go` (`Register`, 5 handlers, Swagger annotations matching event/upgrade style).
5. main.go wiring (6 edits above) — revert-friendly: only main.go changes; reverting restores the inline `pusher` arg.
6. `make swagger` regen (Phase 4 closes swagger; 4.1 just adds annotations so the eventual regen picks them up).

**Verification (PLAN.md hard gates):** after step 5, `go build ./... && go vet ./...` exit 0; @trace curls against the live container: `POST /push-tokens` (201, then re-POST same token → still 201, one row), `GET /notifications?limit=5` (200 paginated envelope), `POST /notifications/<id>/read` (204), `POST /notifications/read-all` (204), `DELETE /push-tokens/<id>` (204, then again → 404), and confirm `/api/v1/upgrade` submit still fires push (now through `notifSvc`, non-blocking — handler latency unchanged).

**Rollback:** revert main.go's 6 edits (restore `pusher` as `upgrade.NewService` arg 6, drop the 5 notification lines + import). The `internal/notification` package can stay on disk unreferenced without affecting the build.

---

## Acceptance criteria

1. All 5 endpoints reachable through the `authed` group (JWT required; no public/admin variant).
2. `POST /push-tokens` with a previously-seen `token` does not error and does not create a duplicate row (dedupe on insert via `ON CONFLICT (token)`).
3. `SendToTokens` returns to its caller without waiting for FCM (non-blocking; goroutine + 10s detached-ctx timeout); a panicking batch does not crash the process.
4. `*notification.Service` is accepted by `upgrade.NewService` in place of the inline `pusher` with zero signature changes to `upgrade`; upgrade submit still pushes.
5. `markRead`/`deleteToken` enforce ownership (scoped by `user_id`); mark-read is idempotent (204 even if already read/absent), delete-token 404s on absent/foreign id.
6. `go build ./...` and `go vet ./...` exit 0 at every rollout step; the 9 Phase-3 domains remain wired and unbroken.
7. Five files only, matching `internal/moderation` structure; no new packages, no new migrations, no new direct dependencies.

---

## Handoff to @quill

Write the implementation plan for the 5 files + 6 main.go edits in the rollout order above. Key constraints to encode in the plan:

- **No `upgrade` import in `notification`.** Compile-time assertion is `var _ push.Pusher = (*Service)(nil)` only. Structural satisfaction of `upgrade.NotificationService` is verified at the main.go call site.
- `SendToTokens` must be non-blocking: detached `context.WithTimeout(context.Background(), 10*time.Second)` goroutine with `defer recover()` + error log; returns `nil` synchronously.
- `UpsertToken` uses GORM `clause.OnConflict` on the `token` column (dedupe-on-insert). Confirm `gorm.io/gorm/clause` is importable (it ships with gorm — no go.mod change).
- mark-read = idempotent 204; delete-token = 404 on 0 rows. Encode the asymmetry.
- Offset pagination (`?limit=&offset=`, default 20 / max 100), `httpx.Paginated` with `Total` + `HasMore`; leave `NextCursor` empty.
- Copy moderation's `getUserID` helper verbatim; Swagger annotations in event/upgrade handler style.
- Ship `Create`/`Notify`/`TokensForUser` on the repo+service (dependency-root completeness) even though 4.1 endpoints don't exercise them.
