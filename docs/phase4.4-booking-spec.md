# Phase 4.4 — `internal/booking` Implementation Spec

**Author:** quill, 2026-05-17
**Status:** Spec — ready for @forge
**Authoritative design:** `docs/phase4.4-booking-design.md` (read fully; this spec is the executable translation, no redesign)
**Mirror targets:** `internal/subscription/{model,dto,repository,service,handler}.go`, `internal/chat/service.go`

---

## Goal

Build `internal/booking` from scratch as an idiomatic 5-file domain: coach-session
and diet-plan bookings, a small status machine, provider inbox, Jitsi links for
online coach sessions, non-blocking notifications, and a structural seam
(`HasConfirmedDietPlanAccess`) that `internal/nutritionist` will consume in Phase
4.5. Wire it additively into `cmd/api/main.go`. No new migration, no new deps, no
circular imports, `go build ./... && go vet ./...` exit 0 at every step.

---

## Current state

- `internal/booking/` is **empty** — greenfield, 5-file pattern.
- `bookings` table already exists: `migrations/000009_create_booking_subscription_tables.up.sql:1-21` (DDL re-read; mapped 1:1 below). **No migration work.**
- `diet_plans` table already exists: `migrations/000008_create_upgrade_coach_tables.up.sql:55-65` (id, nutritionist_id, title, description, price_cents, content_url, is_published, created_at, updated_at). Read directly via raw select by booking — no `internal/nutritionist` import.
- `internal/domain/types.go:83-99` defines `BookingKind` + `BookingStatus` constants; `:135-136` defines `NotifBookingNew` / `NotifBookingConfirmed`. Use these constants verbatim.
- `internal/nutritionist/service.go:25-28` declares the consumer-owned `BookingAccessChecker` interface: `HasConfirmedDietPlanAccess(ctx context.Context, clientID, nutritionistID uuid.UUID) (bool, error)`. `nutritionist.NewService` is **not called** in `main.go` today (only `nutritionist.NewPGRepository` at `main.go:108`, feeding `upgradeNut`). Zero blast radius; 4.5 wires the consumer.
- **Notifier resolution (the flagged open detail) — RESOLVED:** `*notification.Service` already exposes `func (s *Service) Notify(ctx context.Context, userID uuid.UUID, kind string, payload any) error` at `internal/notification/service.go:128`. This is **structurally identical** to the design's `BookingNotifier` interface. Precedent: `chatSvc := chat.NewService(chatRepo, notifSvc, blob, slogger)` at `main.go:137` already passes `notifSvc` directly into the byte-identical `chat.ChatNotifier` (`internal/chat/service.go:21-23`). **Decision: pass `notifSvc` directly. NO adapter struct.** (Design's preferred branch.)

---

## Proposed approach

Thin CRUD + state-machine domain mirroring subscription/chat idioms verbatim:

- One gorm model 1:1 with `bookings` (nullable cols → pointer fields, per `subscription/model.go:17-19`).
- Request/response DTOs + a `toResponse` mapper.
- `Repository` interface + `PGRepository` with 8 methods; `var _ Repository = (*PGRepository)(nil)` compile check (`subscription/repository.go:39`); `UpdateStatus` as a conditional-UPDATE inside `db.WithContext(ctx).Transaction(...)` (`subscription/repository.go:60`) returning `ErrInvalidTransition` on `RowsAffected != 1`; `HasConfirmedDietPlanAccess` as a single `EXISTS` raw read.
- `Service` holding transition rules, participant/role authz, provider validation, create-time Jitsi URL, and detached-goroutine notifications copying `chat/service.go:152-167`.
- `Handler` with `getUserID` (`subscription/handler.go:31-38`) + `writeBookingErr` (`subscription/handler.go:41-50` shape) + 7 authed routes + swagger blocks in subscription style.

Cross-domain seam: `HasConfirmedDietPlanAccess` lives on `PGRepository` (pure read), structurally satisfying `nutritionist.BookingAccessChecker` — no import either direction.

---

## Files to change

### Summary

| # | Path | Action |
|---|---|---|
| 1 | `internal/booking/model.go` | **create** |
| 2 | `internal/booking/dto.go` | **create** |
| 3 | `internal/booking/repository.go` | **create** |
| 4 | `internal/booking/service.go` | **create** |
| 5 | `internal/booking/handler.go` | **create** |
| 6 | `cmd/api/main.go` | **modify** (5 additive edits) |

**5 creates, 1 modify.**

---

### File 1 (create) — `internal/booking/model.go`

**Responsibilities:** gorm struct 1:1 with `bookings`; `TableName()`; domain sentinels; `DietPlanRef` read struct.

**Booking struct** — map every column from `migrations/000009...up.sql:1-21`. Nullable columns → pointer fields (mirror `subscription/model.go:17-19`):

```go
type Booking struct {
    ID                 uuid.UUID  `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
    ClientID           uuid.UUID  `gorm:"column:client_id;not null"`
    ProviderID         uuid.UUID  `gorm:"column:provider_id;not null"`
    Kind               string     `gorm:"column:kind;not null"`
    DietPlanID         *uuid.UUID `gorm:"column:diet_plan_id"`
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

func (Booking) TableName() string { return "bookings" }
```

`Kind`/`Status` stored as plain `string`; service layer compares against `domain.BookingKind`/`domain.BookingStatus` constants (cast with `string(...)`).

**`DietPlanRef`** — tiny read struct booking owns for the create-path plan lookup (booking does NOT import `internal/nutritionist`):

```go
type DietPlanRef struct {
    ID            uuid.UUID
    NutritionistID uuid.UUID
    PriceCents    int
    IsPublished   bool
}
```

**Sentinels** (mirror `subscription/model.go:54-58` `var (...)` block):

```go
var (
    ErrBookingNotFound   = errors.New("booking not found")
    ErrForbidden         = errors.New("forbidden")
    ErrInvalidTransition = errors.New("invalid status transition")
    ErrInvalidProvider   = errors.New("invalid provider")
    ErrPlanNotFound      = errors.New("diet plan not found")
    ErrNotOnlineKind     = errors.New("booking is not an online session")
)
```

**Acceptance:** struct fields ↔ all 16 columns 1:1; nullable cols are pointers; `go build` exit 0.

---

### File 2 (create) — `internal/booking/dto.go`

**Responsibilities:** request/response DTOs + `toResponse(*Booking) BookingResponse`. Mirror `subscription/dto.go` (binding tags, `json` tags, top-of-file doc comments).

```go
type CreateBookingRequest struct {
    Kind            string  `json:"kind" binding:"required,oneof=coach_session_online coach_session_offline diet_plan"`
    ProviderID      string  `json:"provider_id" binding:"omitempty,uuid"`   // ignored for diet_plan (server-derived)
    DietPlanID      string  `json:"diet_plan_id" binding:"omitempty,uuid"`  // required for diet_plan
    ScheduledAt     *string `json:"scheduled_at"`                            // RFC3339, trusted as supplied
    DurationMinutes *int    `json:"duration_minutes"`
    LocationAddress string  `json:"location_address"`
    PriceCents      *int    `json:"price_cents"`                             // optional; diet_plan defaults from plan
}

type BookingResponse struct {
    ID              string  `json:"id"`
    ClientID        string  `json:"client_id"`
    ProviderID      string  `json:"provider_id"`
    Kind            string  `json:"kind"`
    Status          string  `json:"status"`
    DietPlanID      *string `json:"diet_plan_id,omitempty"`
    ScheduledAt     *string `json:"scheduled_at,omitempty"`
    DurationMinutes *int    `json:"duration_minutes,omitempty"`
    LocationAddress *string `json:"location_address,omitempty"`
    MeetingURL      *string `json:"meeting_url,omitempty"`
    PriceCents      int     `json:"price_cents"`
    Currency        string  `json:"currency"`
    CreatedAt       string  `json:"created_at"`
}

type MeetingLinkResponse struct {
    URL string `json:"url"`
}
```

`toResponse(*Booking) BookingResponse` — package-level func (subscription uses a method `ToResponse`; either is acceptable, prefer a free func `toResponse` since service builds responses). Format `ScheduledAt`/`CreatedAt` with `time.RFC3339` (matches `notification/service.go:56`). `DietPlanID`/`ScheduledAt`/`DurationMinutes`/`LocationAddress`/`MeetingURL` stay nil when the model field is nil.

**Acceptance:** binding tags reject unknown `kind`; `toResponse` round-trips a model; `go build` exit 0.

---

### File 3 (create) — `internal/booking/repository.go`

**Responsibilities:** `Repository` interface + `PGRepository` (GORM). Mirror `subscription/repository.go` structure: interface doc comments, `NewPGRepository(db *gorm.DB) *PGRepository`, `var _ Repository = (*PGRepository)(nil)`, `r.db.WithContext(ctx)`, `errors.Is(err, gorm.ErrRecordNotFound)` → sentinel, `fmt.Errorf("...: %w", err)` wrapping.

**Interface (8 methods, exactly the design contract):**

```go
type Repository interface {
    Create(ctx context.Context, b *Booking) error
    GetByID(ctx context.Context, id uuid.UUID) (*Booking, error)               // ErrBookingNotFound on miss
    ListByClient(ctx context.Context, clientID uuid.UUID) ([]Booking, error)   // [] not nil; created_at DESC
    ListByProvider(ctx context.Context, providerID uuid.UUID) ([]Booking, error)
    UpdateStatus(ctx context.Context, id uuid.UUID, from, to domain.BookingStatus) error // TX; 0-row → ErrInvalidTransition
    HasConfirmedDietPlanAccess(ctx context.Context, clientID, nutritionistID uuid.UUID) (bool, error)
    CoachExists(ctx context.Context, userID uuid.UUID) (bool, error)           // users.role='coach'
    GetDietPlan(ctx context.Context, planID uuid.UUID) (*DietPlanRef, error)   // ErrPlanNotFound on miss
}
```

**Method specifics:**

- `Create`: `r.db.WithContext(ctx).Create(b)`; wrap error.
- `GetByID`: `Where("id = ?", id).First(&b)`; `gorm.ErrRecordNotFound` → `ErrBookingNotFound`.
- `ListByClient` / `ListByProvider`: `Where("client_id = ?"/"provider_id = ?", id).Order("created_at DESC").Find(&rows)`; return `[]Booking{}` (never nil — match chat's `make([]..., 0, ...)` empty-slice contract).
- `UpdateStatus` — **TX-safe conditional UPDATE** inside `r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {...})` (idiom `subscription/repository.go:60`):

  ```go
  res := tx.Exec(
      `UPDATE bookings SET status = ?, updated_at = now() WHERE id = ? AND status = ?`,
      string(to), id, string(from),
  )
  if res.Error != nil { return fmt.Errorf("updating booking status: %w", res.Error) }
  if res.RowsAffected != 1 { return ErrInvalidTransition }
  return nil
  ```

  A 0-row result = state moved under us / illegal from-state → `ErrInvalidTransition` (translated to 409 at handler). No `SELECT ... FOR UPDATE` (single conditional UPDATE is atomic — design §Risks).

- `HasConfirmedDietPlanAccess` — single `EXISTS` raw read (the load-bearing seam query, design lines 122-129):

  ```go
  var exists bool
  err := r.db.WithContext(ctx).Raw(
      `SELECT EXISTS (
         SELECT 1 FROM bookings
         WHERE client_id = ? AND provider_id = ?
           AND kind = ?
           AND status IN (?, ?)
       )`,
      clientID, nutritionistID,
      string(domain.BookingDietPlan),
      string(domain.BookingConfirmed), string(domain.BookingCompleted),
  ).Scan(&exists).Error
  ```

  Keyed `(client_id, provider_id, kind='diet_plan')` because the nutritionist caller passes `plan.NutritionistID` (= `provider_id`). Wrap error; return `(false, err)` on failure.

- `CoachExists`: `SELECT EXISTS (SELECT 1 FROM users WHERE id = ? AND role = ?)` with `role` = `string(domain.RoleCoach)` (confirm constant name in `internal/domain/types.go`; design says `users.role='coach'`). Return bool.
- `GetDietPlan`: `SELECT id, nutritionist_id, price_cents, is_published FROM diet_plans WHERE id = ?` → scan into `DietPlanRef`. `gorm.ErrRecordNotFound` → `ErrPlanNotFound`. (Service treats `is_published == false` as `ErrPlanNotFound` — keep that check in the service, not the repo, so the repo stays a pure read.)

**Acceptance:** `var _ Repository = (*PGRepository)(nil)` compiles; signature of `HasConfirmedDietPlanAccess` is byte-identical to `nutritionist.BookingAccessChecker` (`internal/nutritionist/service.go:27`); `go build && go vet` exit 0.

---

### File 4 (create) — `internal/booking/service.go`

**Responsibilities:** `Service{repo, notifier, log}`; `BookingNotifier` consumer interface; transition rules; participant/role authz; provider validation; create-time Jitsi; detached notifications.

**Consumer-owned interface** (declared here so booking does NOT import `notification`; byte-identical to `chat.ChatNotifier` at `chat/service.go:21-23`):

```go
type BookingNotifier interface {
    Notify(ctx context.Context, userID uuid.UUID, kind string, payload any) error
}
```

**Struct + constructor** (mirror `chat.NewService` arg order):

```go
type Service struct {
    repo     Repository
    notifier BookingNotifier
    log      *slog.Logger
}
func NewService(repo Repository, notifier BookingNotifier, log *slog.Logger) *Service
```

**`CreateBooking(ctx, clientID uuid.UUID, req CreateBookingRequest) (BookingResponse, error)`** — data flow (design lines 301-312):

1. Parse `req` UUID/time fields. Reject `client_id == provider_id` (post-derivation too) → `ErrInvalidProvider`.
2. Branch on `req.Kind`:
   - `coach_session_online` / `coach_session_offline`:
     - `req.ProviderID` required (empty → `ErrInvalidProvider`); parse.
     - `req.DietPlanID` MUST be empty — if supplied → `ErrInvalidProvider` (400, per edge-case table line 405).
     - `repo.CoachExists(ctx, providerID)` false → `ErrInvalidProvider`.
   - `diet_plan`:
     - `req.DietPlanID` required (empty → `ErrPlanNotFound`); parse.
     - `plan, err := repo.GetDietPlan(ctx, planID)`; `ErrPlanNotFound` bubbles; if `!plan.IsPublished` → `ErrPlanNotFound` (unpublished treated as not bookable, design line 402).
     - `providerID := plan.NutritionistID` (server-derived; **ignore client `provider_id`**).
     - `priceCents`: `req.PriceCents` if non-nil else `plan.PriceCents`.
3. Self-booking re-check after derivation: `clientID == providerID` → `ErrInvalidProvider`.
4. `id := uuid.New()` (app-side id, mirrors `nutritionist.CreateDietPlan` precedent so the Jitsi URL is known pre-insert).
5. `meetingURL`: only for `coach_session_online` → `ptr("https://meet.jit.si/pairlyfit-" + id.String())`; offline + diet_plan → nil.
6. Build `&Booking{ID:id, ClientID:clientID, ProviderID:providerID, Kind:req.Kind, DietPlanID:<*uuid or nil>, ScheduledAt:<parsed *time or nil>, DurationMinutes:req.DurationMinutes, LocationAddress:<*string or nil>, MeetingURL:meetingURL, Status:string(domain.BookingPending), PriceCents:priceCents, Currency:"USD"}`. `created_at`/`updated_at` default in DB (or set `time.Now()` like subscription — prefer setting both to `time.Now()` for deterministic response).
7. `repo.Create(ctx, b)`; wrap error.
8. Build `resp := toResponse(b)`.
9. **Detached non-blocking notify** provider, kind `string(domain.NotifBookingNew)` — copy `chat/service.go:152-167` shape EXACTLY (goroutine + `defer recover()` logging panic + `context.WithTimeout(context.Background(), 5*time.Second)` + `s.notifier.Notify(nctx, providerID, ...)` + log on error). Payload: `map[string]any{"booking_id": b.ID, "client_id": clientID, "kind": b.Kind}`.
10. Return `resp, nil` (handler emits 201).

**`authorize` helper** (mirror `chat/service.go:44-69`): load `repo.GetByID` (bubbles `ErrBookingNotFound`); if `userID != b.ClientID && userID != b.ProviderID` → `ErrBookingNotFound` (404 hides existence). Returns `(*Booking, error)`.

**`Confirm(ctx, userID, id) (BookingResponse, error)`:** `authorize` → if `userID != b.ProviderID` → `ErrForbidden` (provider-only) → `repo.UpdateStatus(ctx, id, domain.BookingPending, domain.BookingConfirmed)` (0-row → `ErrInvalidTransition`) → re-`GetByID` for fresh response → detached notify **client** kind `string(domain.NotifBookingConfirmed)` (same chat goroutine shape) → return response.

**`Cancel(ctx, userID, id) (BookingResponse, error)`:** `authorize` (client OR provider both allowed — no role check) → must move from `pending` OR `confirmed`. Single conditional UPDATE cannot express "from IN (a,b)" via the two-arg `UpdateStatus`. Implementation: read current `b.Status`; if `b.Status` ∉ {pending, confirmed} → `ErrInvalidTransition`; else `repo.UpdateStatus(ctx, id, domain.BookingStatus(b.Status), domain.BookingCancelled)` (the conditional UPDATE still guards the concurrent-move race → 0-row → `ErrInvalidTransition`). Re-`GetByID`; return. No notification on cancel (design notif table lists only new/confirmed).

**`Complete(ctx, userID, id) (BookingResponse, error)`:** `authorize` → if `userID != b.ProviderID` → `ErrForbidden` → `repo.UpdateStatus(ctx, id, domain.BookingConfirmed, domain.BookingCompleted)` (complete-from-pending → 0-row → `ErrInvalidTransition`) → re-`GetByID`; return. No notification.

**`MeetingLink(ctx, userID, id) (MeetingLinkResponse, error)`:** `authorize` → if `b.Kind != string(domain.BookingCoachOnline)` → `ErrNotOnlineKind` (400) → if `b.MeetingURL == nil` return `ErrNotOnlineKind` defensively (should never happen for online) → return `MeetingLinkResponse{URL: *b.MeetingURL}`.

**`ListMine(ctx, clientID) ([]BookingResponse, error)`** → `repo.ListByClient`; map each via `toResponse`; return `[]BookingResponse{}` not nil (chat precedent).

**`ListIncoming(ctx, providerID) ([]BookingResponse, error)`** → `repo.ListByProvider`; same mapping.

**Acceptance:** transition table matches design lines 196-213 exactly; sentinels returned per edge-case table (lines 394-411); notify goroutines never block the request and `recover()`; `go build && go vet` exit 0.

---

### File 5 (create) — `internal/booking/handler.go`

**Responsibilities:** `Handler{svc}`, `NewHandler`, `Register(authed *gin.RouterGroup)`, per-handler `getUserID`, `writeBookingErr`, 7 handlers, swagger blocks in subscription style.

Copy `getUserID` verbatim from `subscription/handler.go:31-38`. Copy the `writeBookingErr` switch shape from `subscription/handler.go:41-50`:

```go
func writeBookingErr(c *gin.Context, err error) {
    switch {
    case errors.Is(err, ErrBookingNotFound):
        httpx.WriteError(c, httpx.ErrNotFound)              // 404 (also hides existence for non-participants)
    case errors.Is(err, ErrForbidden):
        httpx.WriteError(c, httpx.ErrForbidden)             // 403
    case errors.Is(err, ErrInvalidTransition):
        httpx.WriteError(c, httpx.ErrConflict)              // 409
    case errors.Is(err, ErrPlanNotFound):
        httpx.WriteError(c, httpx.ErrNotFound)              // 404
    case errors.Is(err, ErrInvalidProvider):
        httpx.WriteError(c, httpx.ErrBadRequest)            // 400
    case errors.Is(err, ErrNotOnlineKind):
        httpx.WriteError(c, httpx.ErrBadRequest)            // 400
    default:
        httpx.WriteError(c, err)                            // 500
    }
}
```

> @forge: confirm the exact `httpx` symbols for 403 and 409 (`httpx.ErrForbidden`, `httpx.ErrConflict`) by grepping `internal/platform/httpx` — subscription only used `ErrBadRequest`/`ErrNotFound`. If a 409 sentinel does not exist, use the lowest-level `httpx` constructor that emits status 409 (mirror how subscription maps). This is the one small unknown; resolve by reading `internal/platform/httpx` before writing the switch. Do NOT invent a helper.

**Routes** (`Register(authed *gin.RouterGroup)`, all under JWT `authed` group, design lines 196-204):

```go
authed.POST("/bookings",                 h.create)
authed.GET ("/bookings/me",              h.listMine)
authed.GET ("/bookings/incoming",        h.listIncoming)
authed.POST("/bookings/:id/confirm",     h.confirm)
authed.POST("/bookings/:id/cancel",      h.cancel)
authed.POST("/bookings/:id/complete",    h.complete)
authed.GET ("/bookings/:id/meeting-link", h.meetingLink)
```

Handler bodies follow the `subscription/handler.go` pattern exactly:
- `userID, err := h.getUserID(c)`; on err `httpx.WriteError(c, err); return`.
- create: `c.ShouldBindJSON(&req)` → on err `httpx.BadRequest(c, "invalid request body", nil)`; then `validator.Validate(req)` → on err `httpx.ValidationError(c, err.Error())`; call svc; on err `writeBookingErr`; success `httpx.Created(c, resp)` (201).
- `:id` routes: `id, err := uuid.Parse(c.Param("id"))` → on err `httpx.WriteError(c, httpx.ErrBadRequest)` (400, design line 410); call svc; on err `writeBookingErr`; success `httpx.OK(c, resp)` (200).
- list routes: call svc; on err `writeBookingErr`; success `httpx.OK(c, resp)`.

Each handler gets a swagger doc block in the exact style of `subscription/handler.go:53-62` (`@Summary`, `@Description`, `@Tags booking`, `@Security BearerAuth`, `@Success`, `@Failure` for 400/401/403/404/409 as applicable, `@Router /bookings... [post|get]`).

**Acceptance:** 7 routes register on `authed`; non-UUID `:id` → 400; all error sentinels map to the status codes in the design authz table; `go build && go vet` exit 0.

---

### File 6 (modify) — `cmd/api/main.go` (5 numbered additive edits)

Mirrors the 4.3 subscription wiring exactly. **No existing constructor signature changes.** Pass `notifSvc` directly (resolved: `*notification.Service.Notify` matches `BookingNotifier`; precedent `main.go:137` chat).

**Edit 6.1 — import.** In the import block (`main.go:36-57`), add (keep alphabetical, after `internal/auth`):

```go
"github.com/pairly/fit-backend/internal/booking"
```

**Edit 6.2 — repository.** After `subscriptionRepo := subscription.NewPGRepository(database)` (`main.go:112`), add:

```go
bookingRepo := booking.NewPGRepository(database)
```

**Edit 6.3 — service.** After `chatSvc := chat.NewService(chatRepo, notifSvc, blob, slogger)` (`main.go:137` — booking needs the notifier, which is `notifSvc` constructed at `main.go:136`), add:

```go
bookingSvc := booking.NewService(bookingRepo, notifSvc, slogger)
```

(`notifSvc` passed directly — `*notification.Service` satisfies `booking.BookingNotifier` structurally, identical to the chat call one line above. **No `bookingNotifierAdapter`.**)

**Edit 6.4 — handler.** After `subscriptionH := subscription.NewHandler(subscriptionSvc)` (`main.go:152`), add:

```go
bookingH := booking.NewHandler(bookingSvc)
```

**Edit 6.5 — wireRoutes signature + call + mount.** Three sub-edits, mirroring how `subscriptionH` threads through:

- `main.go:162` — add `bookingH` to the `wireRoutes(...)` call argument list (append after `subscriptionH`):
  `wireRoutes(rg, jwt, authH, userH, discoveryH, matchH, eventH, qrH, upgradeH, coachH, moderationH, notificationH, chatH, subscriptionH, bookingH)`
- `main.go:203` — add parameter to the `wireRoutes` signature after `subscriptionH *subscription.Handler,`:
  `bookingH *booking.Handler,`
- `main.go:224` — after `subscriptionH.Register(authed)`, add:
  `bookingH.Register(authed)`

**Acceptance:** `go build ./... && go vet ./...` exit 0; 7 booking routes mounted under `authed` (JWT-gated); no other domain's wiring touched; no adapter struct added.

> Phase 4.5 forward note (NOT 4.4 work): when nutritionist is wired, pass `bookingRepo` as the `BookingAccessChecker` arg of `nutritionist.NewService` — `*booking.PGRepository.HasConfirmedDietPlanAccess` matches the interface signature directly. No signature change anywhere. Do not add this in 4.4.

---

## @forge implementation order

Package-internal files first (zero risk while unwired — `internal/booking` is not imported until Edit 6.1). main.go wiring last. **Run `go build ./... && go vet ./...` after every step; require exit 0 before proceeding.**

1. **File 1** `model.go` (struct + `TableName` + `DietPlanRef` + sentinels). `go build ./... && go vet ./...` → 0.
2. **File 2** `dto.go` (DTOs + `toResponse`). Build/vet → 0.
3. **File 3** `repository.go` (interface + `PGRepository` + 8 methods + `var _ Repository = (*PGRepository)(nil)`). Before writing `writeBookingErr` later, grep `internal/platform/httpx` for the 403/409 symbols. Build/vet → 0.
4. **File 4** `service.go` (`BookingNotifier`, `Service`, all methods, chat-shaped goroutines). Build/vet → 0.
5. **File 5** `handler.go` (Handler, `getUserID`, `writeBookingErr` resolved against httpx, 7 routes, swagger). Build/vet → 0.
6. **File 6** `cmd/api/main.go` edits 6.1–6.5 in order. Build/vet → 0. (`gofmt`/`goimports` the file.)

Steps 1–5 = package compiles in isolation, not yet reachable from any binary path → zero blast radius. Step 6 is the only step that can affect existing wiring; it is purely additive (one import, four constructor lines, one param, one mount call).

---

## @trace docker smoke checklist (API-native; from design lines 439-466)

Run against live `docker compose up --build`; JWTs from the auth flow.

1. **Coach online happy path:** register/seed client + coach (`users.role='coach'`); `POST /api/v1/bookings {kind:"coach_session_online", provider_id:<coach>}` → 201, `status:"pending"`, `meeting_url` matches `^https://meet\.jit\.si/pairlyfit-<id>$`.
2. `GET /api/v1/bookings/me` (client JWT) contains it; `GET /api/v1/bookings/incoming` (coach JWT) contains it.
3. `POST /bookings/:id/confirm` (coach JWT) → 200 `confirmed`; client got a `booking_confirmed` notification row. Repeat confirm → 409. Client attempts confirm → 403.
4. `GET /bookings/:id/meeting-link` (either participant) → 200 Jitsi URL. Third-party JWT on any `:id` route → 404 (hide existence).
5. `POST /bookings/:id/complete` (coach JWT) → 200 `completed`. `POST /bookings/:id/cancel` now → 409. Complete-from-pending on a fresh booking → 409.
6. **Offline kind:** create `coach_session_offline` → `meeting_url` null; `GET /:id/meeting-link` → 400.
7. **Diet-plan gate (seam):** seed a published `diet_plan` for a nutritionist; `POST /bookings {kind:"diet_plan", diet_plan_id:<plan>}` → 201 (provider derived = plan.nutritionist_id; client-supplied `provider_id` ignored); provider confirms → `confirmed`. **Sequencing caveat (design lines 428-431, 459-461):** the nutritionist 403→200 content flip is only end-to-end testable after Phase 4.5 wires the nutritionist handler. For 4.4, @trace verifies `HasConfirmedDietPlanAccess` via a **direct DB/repo check**: query `SELECT EXISTS(SELECT 1 FROM bookings WHERE client_id=<client> AND provider_id=<plan.nutritionist_id> AND kind='diet_plan' AND status IN ('confirmed','completed'))` returns true after the confirm; false before. Diet_plan with missing/unpublished plan id → 404. `coach_session_*` with `diet_plan_id` supplied → 400. Self-booking → 400.
8. **Regression sweep — no regression across 9 Phase-3 domains + notification + chat + 4.2b discovery + subscription:** smoke one endpoint each — auth login, `GET /users/me`, discovery `GET /feed` (4.2b empty-200), swipe + `/subscriptions/quota/today`, chat send+list, notification list+read, match, event, qr, coach, moderation, upgrade — all unchanged status codes.
9. `go build ./...` / `go vet ./...` exit 0 in-container.

---

## Risks / open questions

- **httpx 403/409 symbols (small, must resolve before File 5):** subscription's `writeSubError` only mapped `ErrBadRequest`/`ErrNotFound`. @forge must grep `internal/platform/httpx` for the exact 403 (`ErrForbidden`?) and 409 (`ErrConflict`?) symbols before writing `writeBookingErr`. If a 409 helper does not exist, use whatever `httpx` primitive emits status 409 consistent with the package's existing API — do not add a new helper. This is a wiring detail, not a design risk.
- **`domain.RoleCoach` constant name:** `CoachExists` filters `users.role='coach'`. @forge should grep `internal/domain/types.go` for the `Role` constant (likely `RoleCoach`) and use it rather than a string literal, consistent with `domain.RoleAdmin` already used at `main.go:212`.
- **`Cancel` from-state set:** `UpdateStatus(from,to)` takes a single `from`. Spec resolves this by reading `b.Status` in the service and gating ∉{pending,confirmed} → `ErrInvalidTransition` *before* calling `UpdateStatus(BookingStatus(b.Status), cancelled)`; the conditional UPDATE still guards the concurrent-move race. This is faithful to design lines 202 + 411 (no `FOR UPDATE`, 0-row → 409).
- **No-migration constraint:** confirmed — `Booking` maps 1:1 to existing `bookings`; `GetDietPlan`/`CoachExists` read existing `diet_plans`/`users`. No DDL.
- **Seam placement (repo vs service):** repository, per design — pure boolean read, YAGNI on future expiry rules.
- **Notifier:** RESOLVED — `notifSvc` passed directly, no adapter (precedent `main.go:137`).

---

## Handoff to @forge

Implement Files 1–5 in `internal/booking/` then the 5 numbered `cmd/api/main.go`
edits, in the order above, `go build ./... && go vet ./...` exit 0 after each step.
Two micro-unknowns to resolve by reading code (not by inventing): the exact
`internal/platform/httpx` 403/409 symbols, and the `domain` coach-role constant
name. No new migration, no new dependency, no circular import, no change to any
existing constructor signature. Mirror `internal/subscription` + `internal/chat`
idioms verbatim (compile checks, TX, detached-goroutine notify, getUserID,
sentinel→httpx switch, swagger blocks). Then @trace runs the docker smoke +
regression sweep above (diet-plan seam verified by direct DB check in 4.4; the
nutritionist 403→200 flip is deferred to post-4.5).
