---
name: project-pairlyfit-phase2-actual
description: Actual state of pairly.fit Phase 2 packages as of 2026-05-15 — corrects memory/project_pairlyfit.md which overstates completeness
metadata:
  type: project
---

`memory/project_pairlyfit.md` claims Phase 2 is complete with 75 files covering chat, notification, booking, subscription, admin (standalone), and nutritionist. The actual codebase at 2026-05-15 contradicts this.

**Why:** Verified by globbing `internal/*/handler.go` and reading the affected packages while preparing the Phase 3 design.

**How to apply:** When @quill or @forge ask which domains can be wired into `cmd/api/main.go`, only the 9 below are real. The rest are deferred to Phase 4.

## Domains with handler.go (wireable in Phase 3)
auth, user, discovery, match, event, qr, upgrade (includes admin sub-routes for upgrade), coach, moderation.

## Domains missing handler.go (or entirely missing)
- `internal/chat/` — has model/dto/repository only. `repository.go` is broken: `NewGormChatRepository` returns `&GormChatRepository{}` with no `db` populated, and its custom `DB` struct is an empty placeholder. Every method will nil-panic if called. **Do not construct it from main until Phase 4.**
- `internal/nutritionist/` — model, repository, service exist; no handler, no dto.
- `internal/admin/` — service, repository, dto exist; no handler. Note: upgrade admin routes are mounted via `internal/upgrade/handler.go`, so `/admin/upgrade-requests/*` works without `internal/admin/`.
- `internal/notification/` — directory does not exist.
- `internal/booking/` — directory does not exist.
- `internal/subscription/` — directory does not exist.

## Other pre-existing code issues found while wiring
- `internal/moderation/handler.go:26` — `rg.DELETE("/blocks:userId", ...)` missing `/` before `:userId`. Should be `/blocks/:userId`.
- `internal/discovery/handler.go:227` and `internal/auth/handler.go:281` — dead `var _ = http.StatusOK` placeholders; harmless but droppable.
- `internal/server/server.go:70` — registers `gin.Logger()` alongside the structured slog handler, producing duplicate stdout logs. Replace with a slog request logger middleware.
- `cmd/api/main.go:68-71` — `RegisterV1Routes` is currently a no-op `func(rg){ _ = rg }`. Phase 3 replaces this with real domain wiring.

## Upgrade NotificationService dep
`upgrade.NewService` requires a `NotificationService` (`SendToTokens`). Because `internal/notification` doesn't exist, the right answer in Phase 3 is a ~5-line inline adapter in `main.go` that wraps `push.Pusher` directly — no new package.
