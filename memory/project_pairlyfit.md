---
name: pairly.fit backend project state
description: Current phase, stack decisions, and build state of the pairly.fit Go backend
type: project
---

**Why:** User is building a Tinder/Bumble-style gym-buddy matching mobile app backend in Go. Module: `github.com/pairly/fit-backend`.

**Stack:** Go 1.23 + Gin + GORM + PostgreSQL + Supabase Realtime (chat) + JWT (HS256) + Firebase FCM + swaggo/swag + Docker + golang-migrate.

**Docker:** `docker compose up --build` starts: postgres + one-shot migrate + api on port 8080 + swagger at /swagger/index.html.

**Build status (2026-05-15):** `go build ./...` ✅ and `go vet ./...` ✅ both clean.

---

## Ground truth as of 2026-05-15 (corrected from prior overstated memory)

**How to apply:** trust this file over PLAN.md when deciding what's wireable. PLAN.md describes the target spec; this file describes what's actually built.

### Wireable — full domain layer present (handler + service + repo)
9 domains: `auth`, `user`, `discovery`, `match`, `event`, `qr`, `upgrade`, `coach`, `moderation`.

### Partial — deferred to Phase 4
- `chat/` — only `model.go`, `dto.go`, `repository.go`. **`NewGormChatRepository` is broken** — it returns `&GormChatRepository{}` with an empty placeholder DB; methods will nil-panic. No service, no handler.
- `nutritionist/` — `model.go`, `repository.go`, `service.go`. No `dto.go`, no handler.
- `admin/` — `dto.go`, `repository.go`, `service.go`. No handler. (But `internal/upgrade/handler.go` already mounts `/admin/upgrade-requests/*`, so that admin surface ships in Phase 3.)

### Empty — directory exists but no files
- `internal/booking/`
- `internal/notification/`
- `internal/subscription/`

### Known bugs to fix while wiring
- `internal/server/server.go:70` — `gin.Logger()` duplicates slog output. Replace with slog request logger middleware. **PENDING.**
- `cmd/api/main.go:68-71` — `RegisterV1Routes(func(rg){ _ = rg })` is a no-op. Central Phase 3 change. **PENDING.**
- `internal/moderation/handler.go` — route reads `/blocks/:userId` correctly on disk. Atlas flagged this incorrectly; verified, no action.
- `internal/discovery/handler.go:227` and `internal/auth/handler.go:281` — dead `var _ = http.StatusOK`. **FIXED 2026-05-15** by @forge.

### Workaround for upgrade's notification dependency
`upgrade.Service` needs a `NotificationService`. Since `internal/notification/` is empty, pass an inline ~5-line adapter in `main.go` that wraps `push.Pusher` directly. No new package needed for Phase 3.

### Adapter risks already resolved by inline verification
- `auth.PGRepository` exposes `FindUserByID(ctx, uuid.UUID) (*auth.User, error)` at `internal/auth/repository.go:67` and `UpdateUser(ctx, *auth.User) error` at line 95 — `upgradeUserAdapter` builds against these directly.
- `user.PGRepository` has no generic `FindByID`. Closest: `GetProfile(ctx, uuid.UUID) (*user.Profile, error)` at `internal/user/repository.go:51` and `GetPublicProfile` at line 247. `discoveryUserAdapter` maps `*user.Profile` → `*discovery.UserProfile`; shallow but non-panicking.

---

## Phase 3 — COMPLETE & verified (2026-05-15)

**Status:** narrow scope (9 domains) wired, built, and docker-smoke-verified end to end. `go build ./...` ✅ `go vet ./...` ✅ swagger regenerated ✅.

### Verification result (docker compose, 2026-05-15)
All green: postgres healthy, migrate exited 0, api healthy. `/healthz` 200, `/readyz` `{"checks":{"database":"ok"},"status":"ok"}` (DB-only trim confirmed), `/swagger/index.html` 200, signup→login→me 201→200→200, admin gate 403, unauth discovery 401, logs are structured slog JSON only (no duplicate gin plaintext). Auth response envelope is `{"data":{access_token,refresh_token,expires_in,user}}` via `httpx.Created`.

### Infra fixes made during verification (pre-existing bugs, not wire-up)
- `Dockerfile` — was `golang:1.23-alpine` (failed: go.mod needs go 1.24) → `golang:1.26-alpine` builder + `alpine:3.21` runtime (was `debian:bookworm-slim`). Static `CGO_ENABLED=0` binary needs no glibc; Alpine cuts CVE surface (resolved the 1C/16H + 4H image-vuln warnings). `useradd`→`adduser`. busybox wget keeps the compose healthcheck working.
- `docker-compose.yml` — removed obsolete top-level `version: "3.9"` key.
- `docker-compose.override.yml` — NEW, local-dev only: `postgres.ports: !reset []` drops the host port so the bundled PG never clashes with a host Postgres on 5432 (api/migrate reach it via the compose network as `postgres:5432`).
- `.env` — NEW, dev throwaway secrets for local `docker compose` (real DB/port/env come from compose `environment:`).
- `swag` CLI v1.16.3 installed to `$GOPATH/bin` (host tool, not in repo).

### Tooling note
Host Go is `go1.26.0` (current — not updated; the vuln warnings were Docker base images, not the host toolchain).

**Decision (confirmed by user):** ship narrow Phase 3 now. Defer chat/notification/booking/subscription + nutritionist/admin completion to Phase 4.

**Implemented directly (not via @forge — it truncated 3× producing only trivial deletions).**

### Artifacts
- `docs/phase3-design.md` (@atlas), `docs/phase3-spec.md` (@quill), `docs/phase4-plan.md`

### Files changed
- `internal/middleware/request_logger.go` — NEW, `SlogRequestLogger` middleware
- `internal/server/server.go` — `gin.Logger()` → `SlogRequestLogger`; `/readyz` trimmed to DB-only with 2s timeout
- `internal/auth/handler.go` — `Register` split into `RegisterPublic` (signup/login/refresh/oauth) + `RegisterAuthed` (logout/face-scan/me); fixed swagger `@Param ... struct{}` → `RefreshRequest`
- `internal/upgrade/handler.go` — `Register` split into `RegisterUser` + `RegisterAdmin`; removed type-broken `role != "admin"` in-handler checks (compared `domain.Role` to string `"admin"` → always 403; `RequireRole` guards the group now); dropped unused `net/http` import
- `cmd/api/main.go` — full composition root: config → logger → DB → `checkMigrations` (schema_migrations probe) → blob/push factories → supabase → JWT → `&auth.StubVerifier{}` → 10 repos → 6 inline adapters → 9 services → 9 handlers → server → `wireRoutes` → SIGINT/SIGTERM shutdown
- `docs/docs.go` + `docs/swagger.json` + `docs/swagger.yaml` — regenerated via `swag init` (swag v1.16.3 installed to GOPATH/bin)

### Key implementation facts (non-obvious)
- `middleware.RequireAuth` takes a `TokenVerifier` interface; `*auth.JWTService` satisfies it structurally — passed directly.
- 6 inline adapters in main.go: `discoveryUserAdapter` (user.Profile→discovery.UserProfile, shallow: no VerifiedGender/Interests/Photos, IsPremium=false), `matchNotifierAdapter` (logging no-op), `upgradeUserAdapter` (auth.PGRepo FindUserByID/UpdateUser → FindByID/Update), `upgradeCoachAdapter` + `upgradeNutAdapter` (field-copy identical structs), `coachUserAdapter` (user.Profile→coach.UserInfo).
- `pusher` (push.Pusher) satisfies `upgrade.NotificationService` structurally — passed directly, no notification package needed.
- Swagger covers auth/discovery/events/matches/meetups only (user/coach/moderation/upgrade handlers lack @Router annotations — routes wired & functional, just undocumented). No deferred-domain leakage. Annotation paths use full `/api/v1/...` while basePath is also `/api/v1` → double-prefix in UI; pre-existing, Phase 4 annotation cleanup.

### Deviations from spec
- Spec said keep upgrade's `role != "admin"` checks for defense-in-depth; removed instead because they were type-broken and would 403 real admins.
- Spec claimed dead `var _ = http.StatusOK` lines in auth(281)/upgrade(171) — already gone (forge's earlier partial run). Only the Register splits remained.

### Next
- Phase 3 done. Next is Phase 4 per `docs/phase4-plan.md` (notification → chat → subscription → booking → nutritionist → admin).
- Uncommitted: all Phase 3 source changes + Dockerfile/compose/.env/override + regenerated `docs/`. Not yet committed to git (repo is not a git repo per env, or commit not requested).

---

## Phase 4 — Planned (build out deferred surface)

Plan doc: `docs/phase4-plan.md` (to be written 2026-05-15).

Order of work:
1. `notification/` — build from scratch (in-app feed + FCM push). Needed by `chat`, `match` push-on-match, `upgrade` admin notification, real `MatchNotifier`.
2. `chat/` — fix broken `NewGormChatRepository`, add service, handler, Supabase realtime broadcast.
3. `booking/` — build from scratch. Depends on `coach` + `nutritionist` surfaces.
4. `subscription/` — build from scratch. Tier guards plug into discovery quotas + boost.
5. `nutritionist/` — add dto, add handler. (Service + repo already there.)
6. `admin/` — add handler. (Service + repo already there. `upgrade-admin` already mounted.)
7. Re-run swagger to cover full PLAN.md endpoint surface.
8. Replace inline `notification` adapter in `main.go` with real `notification.Service`.

---

## Phase 0/1/2 summary (historical)
Phase 0: scaffolding, 11 migrations (25 tables), platform layer, config, Gin engine, middleware, Supabase ping, `cmd/api` + `cmd/migrate`.
Phase 1: `auth`, `storage`, `push`.
Phase 2 (partial — see ground-truth section): the 9 wireable domains plus partials.
