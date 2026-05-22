# Phase 4.4 — `internal/booking` System Design

**Author:** atlas, 2026-05-17
**Status:** Design — ready for @quill
**Scope:** Build `internal/booking` from scratch (5-file domain), wire into `cmd/api/main.go`, satisfy `nutritionist.BookingAccessChecker`. No new migrations.

---

## Goal

Coach-session and diet-plan bookings with a small status machine, provider-side
inbox, Jitsi meeting links for online coach sessions, non-blocking notifications,
and a cross-domain seam that lets `internal/nutritionist` gate purchase-protected
diet-plan content on a paid booking.

Boring, idiomatic, mirrors `internal/subscription` + `internal/chat` exactly.
No new packages, no new migrations, no circular imports, build/vet stay exit 0.

---

## Current architecture (verified)

### The `bookings` table — `migrations/000009_create_booking_subscription_tables.up.sql:1-21`

```sql
id UUID PK default gen_random_uuid()
client_id UUID NOT NULL REFERENCES users(id)
provider_id UUID NOT NULL REFERENCES users(id)
kind TEXT NOT NULL CHECK (kind IN ('coach_session_online','coach_session_offline','diet_plan'))
diet_plan_id UUID REFERENCES diet_plans(id)            -- nullable
scheduled_at TIMESTAMPTZ                               -- nullable
duration_minutes INT                                   -- nullable
location_address TEXT                                  -- nullable
meeting_url TEXT                                       -- nullable
status TEXT NOT NULL DEFAULT 'pending'
  CHECK (status IN ('pending','confirmed','completed','cancelled','refunded'))
price_cents INT NOT NULL DEFAULT 0
currency TEXT NOT NULL DEFAULT 'USD'
payment_provider_ref TEXT                              -- nullable
created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
```

Indexes: `idx_bookings_client(client_id)`, `idx_bookings_provider(provider_id)`,
`idx_bookings_status(status)`. **No new migration needed** (see "No-migration confirmation").

### The nutritionist seam — `internal/nutritionist/service.go:25-46, 257-273`

```go
type BookingAccessChecker interface {
    HasConfirmedDietPlanAccess(ctx context.Context, clientID, nutritionistID uuid.UUID) (bool, error)
}
func NewService(repo Repository, userRepo UserRepository,
    bookingRepo BookingAccessChecker, log *slog.Logger) *Service
```

`GetDietPlanContent` (`service.go:267`) calls
`s.bookingRepo.HasConfirmedDietPlanAccess(ctx, userID, plan.NutritionistID)` — the
second arg is the **plan's nutritionist (= provider_id)**, NOT the plan id.

**Important blast-radius finding:** `nutritionist.NewService` is **never called in
`cmd/api/main.go` today**. Only `nutritionist.NewPGRepository` is constructed
(`main.go:108`), feeding the `upgradeNut` adapter. The nutritionist service/handler
wire-up is Phase 4.5 (deferred). So booking introduces **zero ripple to any wired
`nutritionist.NewService` call** — the seam is net-new code added when 4.5 wires
nutritionist. Booking's job in 4.4 is only to *provide a type that satisfies the
interface*; the constructor signature does not change.

### Established 5-file pattern (mirror targets)

`internal/subscription/{model,dto,repository,service,handler}.go` and
`internal/chat/service.go`. Confirmed idioms reused verbatim:

- `getUserID(c)` helper copied per-handler (`subscription/handler.go:31`).
- `writeXErr` sentinel→httpx switch at handler edge (`subscription/handler.go:41`).
- `var _ Repository = (*PGRepository)(nil)` compile check (`subscription/repository.go:39`).
- `db.WithContext(ctx).Transaction(func(tx *gorm.DB) error{...})` for multi-write
  (`subscription/repository.go:60`).
- Raw `Exec(... ON CONFLICT ...)` for idempotent upserts (`subscription/repository.go:131`)
  — **not needed here**, booking has no upsert path.
- Detached `context.Background()`+timeout goroutine with `recover()` for
  non-blocking push (`chat/service.go:152-167`).
- Consumer-owned structural interface + `main.go` adapter (the
  `discoveryQuotaAdapter` / `chat.ChatNotifier` precedent).

---

## Proposed design

A thin CRUD+state-machine domain. One model 1:1 with the table, request/response
DTOs, a repository with ~6 methods, a service holding the transition rules and the
Jitsi/notification side-effects, a Gin handler with 7 routes. The
`HasConfirmedDietPlanAccess` method lives on the booking **repository** (it is a
pure read) and is exposed to nutritionist via a one-line `main.go` adapter.

### Components / responsibilities (5-file layout)

| File | Responsibility |
|---|---|
| `model.go` | `Booking` gorm struct (1:1 with `bookings`), `TableName()`, domain sentinels (`ErrBookingNotFound`, `ErrForbidden`, `ErrInvalidTransition`, `ErrInvalidProvider`, `ErrPlanNotFound`, `ErrNotOnlineKind`). |
| `dto.go` | `CreateBookingRequest`, `BookingResponse`, `MeetingLinkResponse`. `toResponse(*Booking)`. |
| `repository.go` | `Repository` interface + `PGRepository`. Methods: `Create`, `GetByID`, `ListByClient`, `ListByProvider`, `UpdateStatus` (TX), `HasConfirmedDietPlanAccess`. Plus read helpers for provider/plan validation (`CoachExists`, `GetDietPlan`). |
| `service.go` | `Service` with `repo`, `notifier`, `log`. Transition rules, authorization (participant check), provider validation, Jitsi URL, non-blocking notifications. `BookingNotifier` consumer interface declared here. |
| `handler.go` | `Handler`, `getUserID`, `writeBookingErr`, 7 routes, swagger blocks in subscription style. |

---

## The BookingAccessChecker seam decision (the critical one)

### Decision: structural satisfaction on the **repository**, adapter in `main.go`

`HasConfirmedDietPlanAccess(ctx, clientID, nutritionistID) (bool, error)` is a
pure DB read with no business rules. It belongs on `booking.PGRepository`, not the
service. We add the method to the booking repository so its signature *exactly
matches* `nutritionist.BookingAccessChecker` structurally — no booking→nutritionist
import, no nutritionist→booking import. Mirrors the precedent: the consumer
(`nutritionist`) owns the interface; booking satisfies it by shape; the wiring
adapter lives at the composition root.

**Query semantics** (this is the load-bearing part):

```sql
SELECT EXISTS (
  SELECT 1 FROM bookings
  WHERE client_id = ? AND provider_id = ?      -- nutritionistID == provider_id
    AND kind = 'diet_plan'
    AND status IN ('confirmed','completed')
)
```

Keyed by `(client_id, provider_id, kind='diet_plan')` because the nutritionist
caller passes `plan.NutritionistID` (= the booking's `provider_id`), not a plan id.
Access is "any confirmed/completed diet_plan booking between this client and this
nutritionist" — matches how `nutritionist.GetDietPlanContent` calls it.

### Exact `main.go` wiring change

Booking is constructed after `notifSvc` (it depends on it) and after
`subscriptionRepo` (no dep, just ordering). The nutritionist wire-up is Phase 4.5;
in 4.4 we add the booking construction and the adapter type. When 4.5 lands it
consumes `bookingRepo` directly (the repo already satisfies the interface
structurally, so an explicit adapter struct is optional — a direct pass works).

```go
// 4.4 additions (Repositories block, after subscriptionRepo line 112):
bookingRepo := booking.NewPGRepository(database)

// (Services block, after notifSvc line 136 — booking needs the notifier):
bookingNotifier := &bookingNotifierAdapter{inner: notifSvc}
bookingSvc := booking.NewService(bookingRepo, bookingNotifier, slogger)

// (Handlers block):
bookingH := booking.NewHandler(bookingSvc)

// wireRoutes signature gains bookingH *booking.Handler; mount on authed:
bookingH.Register(authed)
```

```go
// Cross-domain adapter (bottom of main.go, mirrors matchNotifierAdapter):
type bookingNotifierAdapter struct{ inner *notification.Service }

func (a *bookingNotifierAdapter) Notify(
    ctx context.Context, userID uuid.UUID, kind string, payload any,
) error {
    return a.inner.SendToTokens(ctx, ... )   // see "Notification seam" below
}
```

**Phase 4.5 forward note (not 4.4 work):** when nutritionist is wired,
`nutritionist.NewService(nutritionistRepo, nutUsersAdapter, bookingRepo, slogger)`
— `*booking.PGRepository` satisfies `nutritionist.BookingAccessChecker` directly
because the method signature matches. **No `nutritionist.NewService` signature
change. Zero blast radius to existing wired code.**

### Why repository, not service

`HasConfirmedDietPlanAccess` has no transition logic, no notification, no Jitsi —
it is one `EXISTS` query. Putting it on the service would force booking's service
to be importable by the nutritionist wiring and add an indirection with no value.
Repository placement keeps the seam a pure data question (a little copying over a
little coupling).

---

## Status machine + per-endpoint authorization

States: `pending → confirmed → completed`; `pending|confirmed → cancelled`.
`refunded` is terminal and **out of scope for 4.4** (no payment provider; only
reachable via a future webhook — booking never sets it). `completed`,
`cancelled`, `refunded` are terminal.

Participant = `client_id` OR `provider_id`. Anyone else → `ErrBookingNotFound`
(404, hides existence — same pattern as `chat.authorize` at `chat/service.go:60`).

| Endpoint | Method | Who | Allowed from-state | Effect |
|---|---|---|---|---|
| `POST /bookings` | create | client (caller = client_id) | — | inserts `pending`; provider validated; Jitsi set if online |
| `GET /bookings/me` | list | client | — | `ListByClient(caller)` |
| `GET /bookings/incoming` | list | provider | — | `ListByProvider(caller)` |
| `POST /bookings/:id/confirm` | confirm | **provider only** | `pending` | → `confirmed`; notify client |
| `POST /bookings/:id/cancel` | cancel | **client OR provider** | `pending`,`confirmed` | → `cancelled` |
| `POST /bookings/:id/complete` | complete | **provider only** | `confirmed` | → `completed` |
| `GET /bookings/:id/meeting-link` | read | client OR provider | any (online kind only) | returns Jitsi URL |

Authorization codes:

- Not a participant (and not 404-by-design) → `ErrBookingNotFound` → **404**.
- Participant but wrong role for the action (e.g. client tries `confirm`) →
  `ErrForbidden` → **403**.
- Right role, illegal from-state (double-confirm, complete-a-pending,
  cancel-after-complete) → `ErrInvalidTransition` → **409 Conflict**.
- `meeting-link` on a non-online kind → `ErrNotOnlineKind` → **400**.

Transition write is TX-safe: `UpdateStatus(ctx, id, from, to)` runs inside
`Transaction(...)` doing `UPDATE bookings SET status=?, updated_at=now()
WHERE id=? AND status=?` and checks `RowsAffected==1`. A 0-row result means the
state moved under us (concurrent transition) → `ErrInvalidTransition` (409). This
makes double-confirm safe without `SELECT ... FOR UPDATE` (single conditional
UPDATE is atomic and sufficient here).

---

## Provider validation on create (minimal but safe)

Decided pragmatically — validate the cheap, security-relevant invariants; trust
the client for schedule fields.

- `kind ∈ {coach_session_online, coach_session_offline}`:
  - `provider_id` must be a user with `role='coach'` → `CoachExists(provider_id)`
    (read `users.role`). Fail → `ErrInvalidProvider` (400). `diet_plan_id` must be
    NULL (reject if supplied — 400).
- `kind == diet_plan`:
  - `diet_plan_id` required. `GetDietPlan(diet_plan_id)` must exist
    (→ `ErrPlanNotFound`, 404) and be `is_published = true`.
  - `provider_id` is **derived server-side** = `plan.nutritionist_id`. The
    request's `provider_id` is ignored/overwritten (prevents a client pointing a
    diet_plan booking at an arbitrary user). `price_cents` defaults from
    `plan.price_cents` when the request omits it.
- Self-booking: reject `client_id == provider_id` → `ErrInvalidProvider` (400).
- `scheduled_at`/`duration_minutes`/`location_address` are trusted as supplied
  (no calendar/conflict engine in v1 — explicitly out of scope, matches PLAN.md).

Out of scope (Phase 5): availability/conflict checks, real payment, refund flow.

---

## Jitsi rule

Per PLAN.md rule 13: `meeting_url = https://meet.jit.si/pairlyfit-<bookingID>`.

**When:** set at **create time**, but only for `kind == coach_session_online`.
The booking id is generated app-side (`uuid.New()`, like
`nutritionist.CreateDietPlan` at `service.go:153`) so the URL is deterministic and
known before insert — no second write, no lazy GET branch. Offline coach sessions
and diet_plan bookings get `meeting_url = NULL`.

**`GET /bookings/:id/meeting-link`:** returns the stored `meeting_url` for online
bookings; for `coach_session_offline`/`diet_plan` returns `ErrNotOnlineKind`
(400). It does not lazily generate — generation is create-time only, keeping a
single source of truth.

---

## Notification seam

Booking fires two non-blocking notifications, mirroring `chat/service.go:152-167`
(detached `context.Background()` + 5s timeout + `recover()` goroutine, never
blocks the request, logs on failure):

- On create → notify **provider**, kind `booking_new` (`domain.NotifBookingNew`,
  `domain/types.go:135`).
- On confirm → notify **client**, kind `booking_confirmed`
  (`domain.NotifBookingConfirmed`, `domain/types.go:136`).

Consumer-owned interface declared in booking's `service.go` (so booking does not
import `notification`):

```go
type BookingNotifier interface {
    Notify(ctx context.Context, userID uuid.UUID, kind string, payload any) error
}
```

This is the **same shape as `chat.ChatNotifier`** (`chat/service.go:21`).
`*notification.Service` does not expose a method named `Notify` — it exposes
`SendToTokens` / `Notify`-equivalent feed insert. The `bookingNotifierAdapter` in
`main.go` bridges the shape (mirrors how `chatSvc := chat.NewService(chatRepo,
notifSvc, ...)` passes `notifSvc` directly because chat's interface matches
`notification.Service` structurally). **@quill must confirm the exact
`notification.Service` method name to call inside the adapter** (candidates:
`SendToTokens`, an in-app feed `Create`/`Notify`); if `notification.Service`
already has a structurally-matching `Notify(ctx, userID, kind, payload)` method,
pass `notifSvc` directly with no adapter (preferred — least code). Booking design
does not depend on which: it only depends on the `BookingNotifier` shape.

---

## Data flow

**Create (POST /bookings):**

1. `getUserID(c)` → client.
2. Bind+validate `CreateBookingRequest`.
3. Service: self-booking check; branch on `kind`:
   - coach\_\* → `CoachExists(provider_id)`; reject `diet_plan_id`.
   - diet_plan → `GetDietPlan(diet_plan_id)`; derive `provider_id`,
     `price_cents`, default currency.
4. `id := uuid.New()`; if online → `meeting_url = jitsi(id)`.
5. `repo.Create(ctx, &Booking{... status:"pending"})`.
6. Return `BookingResponse` (201) immediately.
7. Detached goroutine: notify provider `booking_new`.

**Confirm/Cancel/Complete:** `getUserID` → `repo.GetByID` (404 if absent) →
participant check (404 if not participant) → role check (403) →
`repo.UpdateStatus(id, from, to)` TX (409 if 0 rows) → 200 + updated response →
(confirm only) detached goroutine notify client `booking_confirmed`.

**Meeting-link:** `getUserID` → `GetByID` → participant check (404) → kind check
(400 if not online) → `MeetingLinkResponse{url}` 200.

**Nutritionist gate (cross-domain, Phase 4.5 consumer):**
`nutritionist.GetDietPlanContent` → `bookingRepo.HasConfirmedDietPlanAccess(ctx,
userID, plan.NutritionistID)` → `EXISTS` query → bool flips 403→200 in nutritionist.

---

## Interfaces / contracts

```go
// repository.go
type Repository interface {
    Create(ctx context.Context, b *Booking) error
    GetByID(ctx context.Context, id uuid.UUID) (*Booking, error)          // ErrBookingNotFound
    ListByClient(ctx context.Context, clientID uuid.UUID) ([]Booking, error)
    ListByProvider(ctx context.Context, providerID uuid.UUID) ([]Booking, error)
    UpdateStatus(ctx context.Context, id uuid.UUID, from, to domain.BookingStatus) error // TX, 0-row→ErrInvalidTransition
    HasConfirmedDietPlanAccess(ctx context.Context, clientID, nutritionistID uuid.UUID) (bool, error)
    CoachExists(ctx context.Context, userID uuid.UUID) (bool, error)      // users.role='coach'
    GetDietPlan(ctx context.Context, planID uuid.UUID) (*DietPlanRef, error) // id,nutritionist_id,price_cents,is_published
}

// service.go (consumer-owned, structural — no notification import)
type BookingNotifier interface {
    Notify(ctx context.Context, userID uuid.UUID, kind string, payload any) error
}
```

`DietPlanRef` is a tiny read struct booking owns (id, nutritionist_id,
price_cents, is_published) read from the existing `diet_plans` table via raw
select — booking does **not** import `internal/nutritionist` (no circular import;
nutritionist will import nothing from booking either — it only depends on the
structural `BookingAccessChecker`).

DTOs:

```go
type CreateBookingRequest struct {
    Kind            string  `json:"kind" binding:"required,oneof=coach_session_online coach_session_offline diet_plan"`
    ProviderID      string  `json:"provider_id" binding:"omitempty,uuid"`   // ignored for diet_plan
    DietPlanID      string  `json:"diet_plan_id" binding:"omitempty,uuid"`  // required for diet_plan
    ScheduledAt     *string `json:"scheduled_at"`                            // RFC3339, trusted
    DurationMinutes *int    `json:"duration_minutes"`
    LocationAddress string  `json:"location_address"`
}
type BookingResponse struct {
    ID, ClientID, ProviderID, Kind, Status, Currency string
    DietPlanID, MeetingURL, LocationAddress, ScheduledAt *string
    DurationMinutes *int
    PriceCents int
    CreatedAt string
}
type MeetingLinkResponse struct{ URL string `json:"url"` }
```

---

## No-migration confirmation (column refs)

`Booking` maps 1:1 to `bookings` (migration 000009, lines cited above). Every
struct field ↔ existing column; nullable columns (`diet_plan_id`,
`scheduled_at`, `duration_minutes`, `location_address`, `meeting_url`,
`payment_provider_ref`) → pointer fields, exactly as `subscription/model.go`
handles `current_period_end`/`provider`/`provider_ref` (`subscription/model.go:17-19`).
`status`/`kind` stored as TEXT, typed via `domain.BookingStatus`/`domain.BookingKind`
(`domain/types.go:83-99`). The seam reads `users.role` and `diet_plans` — both
exist (migrations 000001, 000008). **No DDL. No migration file.** Confirms
PLAN.md "Phase 4 should NOT add migrations" gate (`phase4-plan.md:201`).

---

## Edge cases

| Case | Behavior |
|---|---|
| Double-confirm | 2nd `confirm`: `UpdateStatus(pending→confirmed)` 0 rows → `ErrInvalidTransition` 409 |
| Cancel after complete | from-state `completed` ∉ {pending,confirmed} → 0-row UPDATE → 409 |
| Complete a pending (skip confirm) | `UpdateStatus(confirmed→completed)` 0 rows (status=pending) → 409 |
| Non-participant access (any endpoint) | participant check fails → `ErrBookingNotFound` 404 (hide existence) |
| Participant, wrong role (client confirms/completes) | 403 `ErrForbidden` |
| `diet_plan` with bad/missing plan id | `GetDietPlan` not found → `ErrPlanNotFound` 404 |
| `diet_plan` with unpublished plan | treated as not bookable → `ErrPlanNotFound` 404 |
| `diet_plan` with client-supplied provider_id | ignored; provider_id := plan.nutritionist_id |
| `coach_session_*` provider not a coach | `CoachExists` false → `ErrInvalidProvider` 400 |
| `coach_session_*` with diet_plan_id supplied | reject → `ErrInvalidProvider`/400 |
| Self-booking (client==provider) | `ErrInvalidProvider` 400 |
| meeting-link for offline/diet_plan kind | `ErrNotOnlineKind` 400 |
| meeting-link on online booking before confirm | returns URL (set at create) — allowed |
| Notification provider/client lookup fails | logged in detached goroutine, request unaffected (best-effort, chat precedent) |
| `:id` not a UUID | parse fail at handler → `ErrBadRequest` 400 |
| Concurrent confirm + cancel | single conditional UPDATE; whichever commits first wins, other gets 0-row → 409 |

---

## Acceptance criteria

1. `go build ./...` and `go vet ./...` exit 0 with `internal/booking` added & wired.
2. 7 routes mounted under `authed` via `bookingH.Register(authed)`; all JWT-gated.
3. Client create → `pending`; online coach booking has
   `meeting_url=https://meet.jit.si/pairlyfit-<id>`; offline/diet_plan have null.
4. Provider sees the booking in `GET /bookings/incoming`; client in `/bookings/me`.
5. Provider confirm → `confirmed`; client gets a `booking_confirmed` notification
   row; second confirm → 409.
6. Provider complete (from confirmed) → `completed`; complete-from-pending → 409.
7. Client or provider cancel from pending/confirmed → `cancelled`;
   cancel-after-complete → 409.
8. Non-participant on any `:id` route → 404.
9. `diet_plan` booking with a real published plan: after it is `confirmed`,
   `nutritionist.HasConfirmedDietPlanAccess(client, plan.nutritionist_id)` returns
   true (verified via the seam, not directly callable in 4.4 until 4.5 wires it —
   tested through repository unit/integration or by a temporary curl once 4.5 lands).
10. No new migration file; `bookings` schema untouched.
11. No regression: 9 Phase-3 domains + notification + chat + 4.2b discovery +
    subscription unchanged (no signature changes to any existing constructor;
    only additive `main.go` lines and an additive `wireRoutes` param).

---

## @trace docker smoke checklist (API-native)

Run against the live `docker compose up --build` container, JWTs from the auth flow.

1. **Coach session happy path:** register client + coach (or seed `role='coach'`);
   `POST /api/v1/bookings` `{kind:"coach_session_online", provider_id:<coach>}`
   → 201, status `pending`, `meeting_url` matches `^https://meet\.jit\.si/pairlyfit-<id>$`.
2. `GET /api/v1/bookings/me` (client JWT) → contains it; `GET /bookings/incoming`
   (coach JWT) → contains it.
3. `POST /bookings/:id/confirm` (coach JWT) → 200 `confirmed`. Repeat → 409.
   Client tries confirm → 403.
4. `GET /bookings/:id/meeting-link` (either participant) → 200 Jitsi URL.
   Third-party JWT on any `:id` route → 404.
5. `POST /bookings/:id/complete` (coach JWT) → 200 `completed`.
   `POST /bookings/:id/cancel` now → 409.
6. **Offline kind:** create `coach_session_offline` → `meeting_url` null;
   `GET /:id/meeting-link` → 400.
7. **Diet-plan gate:** seed/create a published `diet_plan` for a nutritionist;
   as client `GET /api/v1/diet-plans/:id/content` → **403** (no booking yet).
   `POST /bookings` `{kind:"diet_plan", diet_plan_id:<plan>}` → 201; provider
   confirms → `confirmed`; re-`GET /diet-plans/:id/content` → **200** (HasPaid
   flipped). *(Requires 4.5 nutritionist handler wired; if 4.4 ships before 4.5,
   verify the `EXISTS` query via repository integration test instead.)*
8. **Regression sweep:** smoke one endpoint per existing surface — auth login,
   `GET /users/me`, discovery `GET /feed` (4.2b empty-200), a swipe + quota
   (`/subscriptions/quota/today`), chat send+list, notification list+read,
   match, event, qr, coach, moderation, upgrade — all unchanged status codes.
9. `go build ./...` / `go vet ./...` exit 0 in-container.

---

## Risks / tradeoffs

- **Seam placement (repo vs service):** chose repository. Tradeoff: a future
  business rule on access (e.g. expiry window) would need to move up to service.
  Acceptable — the current nutritionist contract is a pure boolean read; YAGNI.
- **No `SELECT ... FOR UPDATE`:** conditional single-row UPDATE is atomic and
  sufficient for the state machine. Avoids lock complexity; correct under
  concurrency (0-row → 409). Tradeoff: cannot express multi-row transactional
  invariants, but none exist here.
- **`provider_id` overwrite for diet_plan:** server-derived from plan. Safer
  (prevents spoofing) at the cost of ignoring a client-supplied field — documented
  in the DTO comment and edge-case table.
- **Notification adapter shape:** depends on the exact `notification.Service`
  method name — flagged for @quill. Design is decoupled (`BookingNotifier`
  interface) so this is a wiring detail, not a design risk.
- **`refunded` unimplemented:** intentional — no payment provider in Phase 4
  (`phase4-plan.md:228`). Booking never writes it; a future webhook owns it.

---

## Handoff to @quill

Write the implementation plan for `internal/booking` (5 files) mirroring
`internal/subscription` + `internal/chat` idioms exactly. Key spec points to nail:

1. `Repository` interface (8 methods above) + `PGRepository`; `UpdateStatus` as a
   conditional-UPDATE TX returning `ErrInvalidTransition` on 0 rows;
   `HasConfirmedDietPlanAccess` as the `EXISTS` query (status IN
   confirmed,completed; kind='diet_plan').
2. Service transition table + per-endpoint role/participant authz exactly as the
   table above; sentinel set; Jitsi at create for online only.
3. Non-blocking notifications via detached goroutine (copy chat's
   `service.go:152-167` shape) through the `BookingNotifier` interface.
4. `main.go`: add `bookingRepo`/`bookingSvc`/`bookingH`, `wireRoutes` param +
   `bookingH.Register(authed)`, and resolve the notifier adapter — **first
   confirm the exact `notification.Service` outbound method name** and prefer
   passing `notifSvc` directly if its signature matches `BookingNotifier`
   (no adapter); else add `bookingNotifierAdapter` mirroring `matchNotifierAdapter`.
5. No migration. No change to any existing constructor signature. Build/vet exit 0.
