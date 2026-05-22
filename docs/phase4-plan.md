# Phase 4 Plan — Complete the deferred surface

**Author:** session 2026-05-15
**Status:** Draft. Awaiting Phase 3 close before kickoff.
**Prereq:** Phase 3 finished (composition root wired, /api/v1 mounted, swagger generated, docker verified).

---

## Goal

Build out the six domains that Phase 3 left out, fold them into the same composition root, and bring Swagger to ~100% PLAN.md coverage.

**Deliverables at Phase 4 close:**
- `internal/notification`, `internal/booking`, `internal/subscription` — built from scratch (currently empty dirs)
- `internal/chat` — fixed (broken repo) and completed (service + handler + Supabase realtime broadcast)
- `internal/nutritionist` — `dto.go` + `handler.go` added
- `internal/admin` — `handler.go` added
- Inline `notification` adapter in `main.go` replaced with the real `notification.Service`
- All new handlers registered into `wireRoutes`
- `swag init` covers full PLAN.md endpoint surface
- `docker compose up --build` lands clean
- Build + vet remain exit 0 throughout

---

## Sequencing

The order is dictated by dependencies, not endpoint priority.

```
1. notification   (no deps; unblocks chat push, match push, upgrade real notif, booking confirmations)
2. chat           (depends on notification for unread push)
3. subscription   (no deps; gates discovery quotas + boost — must precede booking checkout)
4. booking        (depends on coach, nutritionist, subscription, notification)
5. nutritionist   (handler only — depends on booking for purchase-gated content access)
6. admin          (handler only — no deps)
7. swagger regen + wire-up sweep
```

Each domain follows the same 4-agent loop already proven in Phase 3: **atlas → quill → forge → trace**.

---

## Domain plans

### 4.1 — `internal/notification`

**Scope:**
- In-app feed (notifications table) — list, mark-read, mark-all-read
- Push token registration (push_tokens table) — POST + DELETE
- Outbound: `SendToTokens(ctx, tokens, push.PushPayload)` (satisfies `upgrade.NotificationService` so the inline adapter can be removed)
- Non-blocking push: goroutine with timeout context

**Endpoints (per PLAN.md):**
- GET /api/v1/notifications
- POST /api/v1/notifications/:id/read
- POST /api/v1/notifications/read-all
- POST /api/v1/push-tokens
- DELETE /api/v1/push-tokens/:id

**Files to create:** `model.go`, `dto.go`, `repository.go`, `service.go`, `handler.go`.

**Wire change:** in `main.go`, drop the inline `notification` adapter and inject `notification.Service` into `upgrade.NewService` instead.

**Acceptance:** all 5 endpoints reachable through `authed` group; FCM push fires asynchronously without blocking the handler; tokens deduped on insert.

---

### 4.2 — `internal/chat`

**Current state (broken):**
- `internal/chat/repository.go:34` — `NewGormChatRepository` returns `&GormChatRepository{}` with an empty placeholder `DB` struct. Every method nil-panics.
- No `service.go`, no `handler.go`.

**Scope:**
- Repair `NewGormChatRepository` to take `*gorm.DB` and store it properly. Drop the placeholder `DB` struct.
- Add `service.go`: list conversations, page messages (cursor), send message (DB insert → Supabase Realtime broadcast is automatic via Postgres replication), mark read, presigned upload URL via `storage.BlobStore`.
- Add `handler.go` with the 5 PLAN.md endpoints.
- Hook unread-message push notification into `notification.Service` (non-blocking).

**Endpoints:**
- GET /api/v1/conversations
- GET /api/v1/conversations/:id/messages
- POST /api/v1/conversations/:id/messages
- POST /api/v1/conversations/:id/read
- POST /api/v1/conversations/:id/upload

**Acceptance:** sending a message inserts the row, returns immediately; a subscribed Supabase Realtime client receives the broadcast; recipient's unread push fires within 1s; cursor pagination works in both directions.

**Risk:** repository interface already declares a method that returns `*match.Conversation` (cross-package coupling). Atlas should validate this boundary before quill writes the spec.

---

### 4.3 — `internal/subscription`

**Scope:**
- Tier management (free/plus/gold)
- Daily quota tracking (swipes_used, superlikes_used) — already a table, needs the service
- Checkout stub returning a mock provider session
- Webhook stub validating signature, updating tier
- Quota check exposed as a method `CheckQuota(ctx, userID, kind) (used int, limit int, err error)` for discovery to call

**Endpoints:**
- GET /api/v1/subscriptions/me
- POST /api/v1/subscriptions/checkout
- POST /api/v1/subscriptions/webhook
- GET /api/v1/subscriptions/quota/today

**Files to create:** `model.go`, `dto.go`, `repository.go`, `service.go`, `handler.go`.

**Wire change:** `discovery.Service` gains a `SubscriptionService` dependency; current quota stubs in discovery are replaced. Boost endpoint becomes premium-gated.

**Acceptance:** free user can perform ≤ N swipes/day per quota; over-quota returns 402 Payment Required; webhook (with mock signature) flips tier to plus/gold.

---

### 4.4 — `internal/booking`

**Scope:**
- Coach sessions (online/offline) and diet-plan purchases
- Status machine: pending → confirmed → completed | cancelled
- Jitsi URL generation: `https://meet.jit.si/pairlyfit-<bookingID>` (per PLAN.md rule 13)
- Provider-side incoming bookings list
- Confirm/cancel/complete TX-safe

**Endpoints:**
- POST /api/v1/bookings
- GET /api/v1/bookings/me
- GET /api/v1/bookings/incoming
- POST /api/v1/bookings/:id/confirm
- POST /api/v1/bookings/:id/cancel
- POST /api/v1/bookings/:id/complete
- GET /api/v1/bookings/:id/meeting-link

**Wire change:** booking exposes a `HasPaid(ctx, userID, planID) bool` adapter for `nutritionist.BookingAccessChecker` (already declared in `internal/nutritionist/service.go:26`).

**Acceptance:** complete flow exercisable via curl: create booking → coach confirms → status transitions visible → meeting URL returns valid Jitsi link.

---

### 4.5 — `internal/nutritionist` (complete)

**Current state:** `model.go`, `repository.go`, `service.go` present. Service already defines `UserInfo`, `UserRepository`, `BookingAccessChecker`. Missing `dto.go` and `handler.go`.

**Scope:** add request/response DTOs, add handler with PLAN.md endpoints. Wire `BookingAccessChecker` to `internal/booking`.

**Endpoints:**
- GET /api/v1/nutritionists
- GET /api/v1/nutritionists/:id
- PATCH /api/v1/nutritionists/me
- GET /api/v1/diet-plans
- POST /api/v1/diet-plans
- PATCH /api/v1/diet-plans/:id
- DELETE /api/v1/diet-plans/:id
- GET /api/v1/diet-plans/:id/content (purchase-gated)

**Acceptance:** un-purchased user gets 403 on `/content`; purchaser gets the URL.

---

### 4.6 — `internal/admin` (handler only)

**Current state:** `service.go` exposes `ListUsers`, `BanUser`, `UnbanUser`, `ListReports`, `ResolveReport`. Missing `handler.go`. Note: `internal/upgrade/handler.go` already serves `/admin/upgrade-requests/*` — that stays.

**Scope:** thin handler over the existing service, mounted under the `admin` group (RequireRole(admin)).

**Endpoints:**
- GET /api/v1/admin/users
- POST /api/v1/admin/users/:id/ban
- POST /api/v1/admin/users/:id/unban
- GET /api/v1/admin/reports
- POST /api/v1/admin/reports/:id/resolve

**Acceptance:** non-admin caller gets 403; admin can list/ban/resolve.

---

## Composition root changes (Phase 4 close)

After 4.1–4.6 land, `cmd/api/main.go` adds these constructions in order:

```
notif    := notification.NewService(notifRepo, pusher, log)
sub      := subscription.NewService(subRepo, log)
book     := booking.NewService(bookRepo, coachSvc, nutSvc, sub, notif, log)
nutSvc2  := nutritionist.NewService(nutRepo, userRepo, book.AccessChecker(), log)
admSvc   := admin.NewService(admRepo)
```

And `wireRoutes` mounts:
- `authed`: notification, chat, booking, nutritionist (user-facing), subscription
- `admin`: admin handlers
- `public`: subscription webhook

`upgrade.NewService` is reconstructed with `notif` instead of the inline adapter.

---

## Migration sanity check

All 25 PLAN.md tables already exist in migrations (Phase 0). Phase 4 should NOT add migrations. If a domain feels like it needs a new column, that's a Phase 4 scope leak — pause and revisit.

Exception: if `chat` realtime requires a Postgres replication trigger that wasn't created in Phase 0, that's a one-off migration. Atlas verifies during 4.2 design.

---

## Swagger pass

After all handlers land:
- Run `swag init` again
- Confirm `docs/swagger.json` contains every PLAN.md endpoint
- Drop the "phantom-route footnote" from Phase 3 if it was included

---

## Hard gates (every step, every domain)

1. `go build ./...` → exit 0
2. `go vet ./...` → exit 0
3. After each domain completes its forge step, @trace runs curl smoke against the live container before moving to the next domain.
4. No new packages introduced beyond the six listed.
5. No backwards-compat shims for removed inline adapters — just rewire the caller.

---

## Out of scope (Phase 5+ ideas, do not pull in)

- Stripe/RevenueCat real payment provider integration (Phase 4 stubs the webhook)
- Real face-scan provider integration (current stub stays)
- Real-time presence in chat (Supabase Realtime presence channel)
- Geo-search rebuild on PostGIS (current geohash is fine for v1)
- Notification preferences (mute by kind)
- Coach reviews / ratings
- Group events scheduling
- Admin moderation queue UI APIs beyond ban/unban/resolve
