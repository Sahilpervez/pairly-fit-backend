---
name: project-pairlyfit-phase3-design
description: Phase 3 design decisions for pairly.fit backend — composition root, route grouping, middleware order, /readyz trim, swagger pipeline
metadata:
  type: project
---

Phase 3 design lives at `docs/phase3-design.md`. Authored 2026-05-15.

**Why:** Phases 0-2 left the codebase with 75 Go files but a no-op `RegisterV1Routes` in main and an over-stated memory file. Phase 3 is glue (wiring + middleware + Swagger + docker-compose verification), not new business logic.

**How to apply:** When the user asks about Phase 3 or anything downstream (Phase 4 wiring of the deferred domains, route grouping changes, middleware tweaks, `/readyz` behavior), this design doc is the source of truth — not PLAN.md, which lists endpoints that don't exist yet.

## Key decisions baked into the design
- **Composition root order:** config → logger → db → migrations preflight (gorm `.Raw` on schema_migrations) → blob store → push → supabase → JWT → face-scan verifier → repos → services → handlers → notification adapter (inline ~5 lines in main) → server → wireRoutes → signal handling.
- **Route groups:** three tiers under `/api/v1` — `public` (auth signup/login/oauth/refresh, rate-limited), `authed = v1.Group("", RequireAuth(jwt))`, `admin = authed.Group("/admin", RequireRole(RoleAdmin))`.
- **Handler split required:** `auth.Handler` and `upgrade.Handler` currently mount mixed public+authed and user+admin routes in a single `Register`. Split each into `RegisterPublic/RegisterAuthed` and `RegisterUser/RegisterAdmin` respectively so middleware can be applied at the group level instead of per-route.
- **Middleware order (global):** Recovery → RequestID → CORS → SlogRequestLogger (new, replaces `gin.Logger()`). Per-group: `AuthRateLimit` on public auth surface only, `RequireAuth` on `authed`, `RequireRole(admin)` layered on `admin`.
- **/readyz trim:** drop Supabase ping (per brief — clients connect to Supabase directly; our liveness on it doesn't gate readiness). Keep DB ping with a 2s context timeout.
- **Swagger:** annotations already exist on all 9 wireable handlers. `make swagger` (`swag init -g cmd/api/main.go -o docs/ --parseDependency --parseInternal`) regenerates `docs/docs.go|swagger.json|swagger.yaml`. Blank import already present in `server.go`. UI at `/swagger/index.html`.
- **Rollout:** 7 sequential steps, each independently buildable and curl-testable. Step 3 (the big wire-up in main.go) is revert-friendly because only main.go + two handler splits change.

## Scope boundary (do not violate)
Phase 3 wires **only** these 9 domains: auth, user, discovery, match, event, qr, upgrade (with admin sub-routes), coach, moderation. The PLAN.md endpoint matrix is aspirational; chat/notification/booking/subscription/nutritionist/standalone-admin are Phase 4.
