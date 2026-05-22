# Phase 3 Design — Wire, Docs, Verify

**Author:** atlas
**Date:** 2026-05-15
**Status:** Design (no code)
**Audience:** @quill (turns this into a file-by-file plan), @forge (implements)

---

## Goal

Wire the existing domain packages into `cmd/api/main.go`, finalize the middleware chain in `internal/server/server.go`, trim `/readyz` to DB-only, regenerate Swagger, and verify the whole thing boots cleanly under `docker compose up --build`. **No new business logic.** Phase 3 is glue + docs + verification.

---

## Reality check vs Phase 2 memory

The memory file `memory/project_pairlyfit.md` claims Phase 2 is complete with 75 files. The actual codebase has fewer wired domains than the memory and PLAN.md imply. @quill and @forge MUST scope around this — Phase 3 wires what exists, not what was promised.

| Memory / PLAN claim | Actual state on disk | Phase 3 impact |
| --- | --- | --- |
| `internal/chat/` complete | Only `model.go`, `dto.go`, `repository.go`. **No `handler.go`, no `service.go`.** `repository.go` defines `GormChatRepository` with a stub `DB` struct and a constructor returning `&GormChatRepository{}` with no fields set. | **Cannot wire chat in Phase 3.** Skip route registration entirely. Document as "deferred to Phase 4". |
| `internal/notification/` complete | **Directory does not exist.** | Skip. No routes to register. |
| `internal/booking/` complete | **Directory does not exist.** | Skip. No routes to register. |
| `internal/subscription/` complete | **Directory does not exist.** | Skip. No routes to register. |
| `internal/nutritionist/` complete | `model.go`, `repository.go`, `service.go` exist. **No `handler.go`, no `dto.go`.** | Skip route registration. Service compiles but is unreachable. |
| `internal/admin/` complete | `service.go`, `repository.go`, `dto.go`. **No `handler.go`.** Note: `internal/upgrade/handler.go` already mounts `/admin/upgrade-requests/*` under the same `Register(rg)`. | Admin user/report routes deferred. Upgrade admin routes will be reachable (see RequireRole note below). |
| `internal/push/` factory | Present and correct (`push.New(credentialsPath)`). | Wire as-is. |
| `internal/storage/` factory | Present and correct (`storage.New(cfg)`). | Wire as-is. |
| Supabase ping in `/readyz` | Already implemented in `server.go:115-121`. | Per brief: **drop it** — keep DB ping only. |

**Domains that WILL be wired in Phase 3** (handler.go exists, Register(rg) defined):
`auth`, `user`, `discovery`, `match`, `event`, `qr`, `upgrade` (includes admin sub-routes), `coach`, `moderation` — 9 packages.

**Domains deferred to Phase 4** (no handler):
`chat`, `nutritionist`, `admin` (standalone), plus the entirely-missing `notification`, `booking`, `subscription`.

**Endpoints in PLAN.md that will NOT exist after Phase 3:** all of `/conversations/*`, `/nutritionists/*`, `/diet-plans/*`, `/bookings/*`, `/subscriptions/*`, `/notifications/*`, `/push-tokens/*`, `/admin/users/*`, `/admin/reports/*`. These should be removed from Swagger annotations or marked deferred so the generated `docs/` doesn't promise routes that 404.

### Pre-existing code issues @forge should fix while wiring

1. **`internal/chat/repository.go:34`** — `NewGormChatRepository` accepts an `interface { SelectContext(...) }` (sqlx-style) but returns `&GormChatRepository{}` with no fields populated. `GormChatRepository.db` is a custom empty `DB` struct, not `*gorm.DB`. This will compile but every method will nil-panic. Either (a) gut chat from the build until Phase 4, or (b) leave it untouched and never construct it from main. **Recommendation: option (b)** — chat is not wired, so the broken repo is dormant.
2. **`internal/discovery/handler.go:227`** — trailing `var _ = http.StatusOK` and `internal/auth/handler.go:281` `var _ = http.StatusOK` are dead-code placeholders. Harmless, but @forge can drop them while editing those files for any other reason.
3. **`internal/moderation/handler.go:26`** — `rg.DELETE("/blocks:userId", ...)` is missing the `/` before `:userId`. Should be `/blocks/:userId`. **Fix during wiring.**
4. **`internal/server/server.go:70`** — `gin.Logger()` is registered alongside our structured `slog` setup. This produces duplicate stdout logging. Replace with a slog-bridge or drop it (see Middleware Order below).
5. **`cmd/api/main.go:68-71`** — `RegisterV1Routes(func(rg) { _ = rg })` is a no-op placeholder. Phase 3 replaces it with real domain wiring.
6. **`internal/upgrade/handler.go:30-35`** — admin routes are mounted under the same `Register(rg)` as user routes. This means `RequireRole(RoleAdmin)` cannot be applied at the group level for upgrade-admin routes the way it can for a separate admin group. See "Route grouping strategy" for the resolution.

---

## Current architecture (as observed)

```
cmd/api/main.go
  └─ config.Load() → logger.New() → db.New() → supabase.New() → server.New() → srv.Start()

internal/server/server.go
  Server.New(Options{Config, DB, Log, Supabase})
    ├─ registerMiddleware()  // Recovery, RequestID, CORS, gin.Logger
    ├─ registerBaseRoutes()  // /healthz, /readyz, /swagger/*any
    └─ RegisterV1Routes(fn)  // fn(rg) — currently a no-op

internal/<domain>/handler.go
  Handler.Register(rg *gin.RouterGroup) {
      g := rg.Group("/<prefix>")
      g.GET/POST/...
  }
```

Constructor pattern (from grep):
- Repositories: `NewPGRepository(db *gorm.DB) *PGRepository` — uniform across domains.
- Services: `NewService(repo, [other deps]...) *Service` — variable arity; see "Service constructors" table below.
- Handlers: `NewHandler(svc *Service) *Handler` (or `NewHandler(svc ServiceI)` for `upgrade` and `coach`).
- Routes: `(*Handler).Register(rg *gin.RouterGroup)` — uniform.

Service constructor dependencies (from `grep ^func NewService`):

| Domain | NewService signature |
| --- | --- |
| `auth` | `(repo AuthRepository, jwt *JWTService, cfg *config.Config, faceVerif Verifier)` |
| `user` | `(repo UserRepository, storage storage.BlobStore, cfg *config.Config)` |
| `discovery` | `(repo DiscoveryRepository, userRepo UserRepository, matchRepo MatchNotifier, cfg *config.Config)` |
| `match` | `(repo MatchRepository)` |
| `event` | `(repo EventRepository, qrHMACSecret string)` |
| `qr` | `(repo QRRepository, qrHMACSecret string)` |
| `upgrade` | `(repo, userRepo, coachRepo, nutRepo, cfg, notifSvc NotificationService, log *slog.Logger)` |
| `coach` | `(repo, userRepo, log *slog.Logger)` |
| `moderation` | `(repo ModerationRepository)` |

Cross-domain dependencies @forge must satisfy:
- `discovery` needs `user.UserRepository` and a `match.MatchNotifier`. Pass the concrete `*user.PGRepository` and `*match.PGRepository` — Go's structural interface satisfaction will accept them, provided the methods line up. If they don't, @forge defines small local interfaces in `discovery` per "interfaces belong to consumers".
- `upgrade` needs a `NotificationService` (`SendToTokens(ctx, tokens, payload)`). Since `internal/notification` doesn't exist, **pass a thin inline adapter that wraps `push.Pusher` directly** in `main.go`. The adapter is ~5 lines and lives at the composition root. No new package needed.
- `upgrade` needs `coachRepo` and `nutRepo` — both `*coach.PGRepository` and `*nutritionist.PGRepository` exist and can be passed directly.

---

## 1. Composition root — order of operations in `cmd/api/main.go`

Strictly sequential. Each step depends on the previous; fail-fast on any error.

```
1.  godotenv.Load()                    // best-effort; log if missing
2.  cfg := config.Load()               // env → typed config; fatal on missing required vars
3.  log := logger.New(cfg)             // slog handler keyed on cfg.App.Env + cfg.Log.Level
    slog.SetDefault(log)
4.  db := db.New(cfg.DB.URL, log)      // gorm + pgx connection pool
5.  migrations preflight (NEW)         // see "Migrations check" below
6.  blob := storage.New(cfg)           // BlobStore (S3 or Supabase per cfg.BlobStore)
7.  pusher := push.New(cfg.FCM.CredentialsPath)  // Pusher (Firebase or Stub)
8.  sb := supabase.New(cfg.Supabase.URL, cfg.Supabase.ServiceRoleKey)
9.  jwt := auth.NewJWTService(cfg)     // signs + verifies access tokens
10. faceVerif := auth.NewFaceScanVerifier(cfg)  // stub or provider per cfg.FaceScan.Provider
11. Build repositories (all *gorm.DB):
       authRepo, userRepo, discoveryRepo, matchRepo, eventRepo, qrRepo,
       upgradeRepo, coachRepo, nutritionistRepo, moderationRepo, adminRepo
12. Build domain services (in dependency order — see table below)
13. Build handlers (NewHandler(svc) for each domain with a handler)
14. Build notification adapter for upgrade.NotificationService (inline, 5 lines)
15. srv := server.New(server.Options{Config, DB, Log, Supabase, JWT})
       // Options grows by one field: JWT auth.TokenVerifier
16. srv.RegisterV1Routes(func(rg *gin.RouterGroup) {
       wireRoutes(rg, jwt, handlers...)   // see "Route grouping strategy"
    })
17. Start server in goroutine; block on signal channel (SIGINT|SIGTERM)
18. Graceful shutdown:
       ctx, cancel := context.WithTimeout(context.Background(), 30s)
       srv.Shutdown(ctx)
       db.Close()  // get *sql.DB from gorm and close; logged on error
       Pusher cleanup is a no-op (FirebasePusher holds no closer)
```

### Service build order (step 12)

Services must be constructed in topological order to satisfy their constructors:

```
match.NewService(matchRepo)
coach.NewService(coachRepo, userRepo, log)
moderation.NewService(moderationRepo)
auth.NewService(authRepo, jwt, cfg, faceVerif)
user.NewService(userRepo, blob, cfg)
event.NewService(eventRepo, cfg.QR.HMACSecret)
qr.NewService(qrRepo, cfg.QR.HMACSecret)
discovery.NewService(discoveryRepo, userRepo, matchSvc /* or matchRepo */, cfg)
upgrade.NewService(upgradeRepo, userRepo, coachRepo, nutritionistRepo, cfg, notifAdapter, log)
```

Note: `discovery` declares `MatchNotifier` — @forge confirms whether it expects the repo or the service. Today's `match.Service` has only `(repo)` so passing `matchRepo` directly is the path of least resistance.

### Migrations check (step 5)

The brief lists "migrations check" between DB and blob factory. Two reasonable options:

- **A. Lightweight schema_migrations probe.** Query `SELECT MAX(version), MAX(dirty) FROM schema_migrations` via the existing `*gorm.DB`. If `dirty` is true → fatal. If the table doesn't exist → log a warning (treat as "no migrations run yet" — acceptable in dev, but log loudly).
- **B. No-op.** Trust `cmd/migrate` to have run (docker-compose has `migrate` as a dependency of `api` with `condition: service_completed_successfully`). The startup never bypasses it in production.

**Recommendation: A.** It's ~10 lines, catches the "forgot to run migrate / migration is dirty" foot-gun, and runs in <5ms. Use the gorm `.Raw(...)` API, not raw `database/sql`.

---

## 2. Route grouping strategy

Three concentric groups under `/api/v1`. The Gin idiom is to apply group-level middleware once; each handler's `Register(rg)` plugs into the right group.

```
/api/v1                                ← v1 := router.Group("/api/v1")
├── /api/v1/auth/{signup,login,refresh,oauth/...}   public, rate-limited
├── /api/v1/<everything else>          authed := v1.Group("", RequireAuth(jwt))
└── /api/v1/admin/<everything>         admin  := authed.Group("/admin", RequireRole(RoleAdmin))
```

### How each `Register(rg)` plugs in

Each handler's `Register` takes a `*gin.RouterGroup` and adds its own subgroup (e.g. `rg.Group("/discovery")`). The caller (`wireRoutes` in `main.go`) decides which parent group to hand it.

| Domain handler | Parent group | Why |
| --- | --- | --- |
| `auth.Handler.Register` | `public` (split, see below) | Signup/login/refresh/oauth are public; logout/me/face-scan/verify need auth. |
| `user.Handler.Register` | `authed` | All profile + onboarding routes need a user. |
| `discovery.Handler.Register` | `authed` | All discovery routes need a viewer. |
| `match.Handler.Register` | `authed` | Match list/unmatch needs the user. |
| `event.Handler.Register` | `authed` | All event + meetup creation needs auth. |
| `qr.Handler.Register` | `authed` | `/meetups/:id/qr` and `/meetups/verify` need auth. |
| `upgrade.Handler.Register` | `authed` (with caveat) | User routes need auth; admin sub-routes need admin role. See caveat below. |
| `coach.Handler.Register` | `authed` | List/get coaches is authed (premium-style discoverability). |
| `moderation.Handler.Register` | `authed` | Reports/blocks need a user identity. |

### The auth split

`auth.Handler.Register` today mounts **all 8 endpoints** under one group. Three of them (`/logout`, `/me`, `/face-scan/verify`) require auth; five are public. Two clean options:

- **Option 1 (preferred — no handler edit):** Leave `auth.Handler.Register` mounting on `public`; have those three handlers internally re-extract `userID` via the `RequireAuth` middleware applied to the whole group. But this conflicts with our "public vs authed" split.
- **Option 2 (small handler refactor):** Split `auth.Handler.Register` into `RegisterPublic(rg)` and `RegisterAuthed(rg)`. main.go calls `auth.Register Public(public)` and `auth.RegisterAuthed(authed)`. Cleaner; ~10 lines moved.

**Recommendation: Option 2.** Phase 3 already touches `internal/auth/handler.go` for swagger annotations; folding the split in is cheap.

### The upgrade admin caveat

`upgrade.Handler.Register` mounts both `/upgrade-requests` (user) and `/admin/upgrade-requests` (admin) in one call. Three options:

- **A.** Split into `RegisterUser(rg)` and `RegisterAdmin(rg)` — mirrors the auth split. **Preferred.**
- **B.** Call `upgrade.Register(authed)` and rely on `RequireRole` being applied inside each `/admin/*` handler. Inconsistent with how admin routes will work once `internal/admin/` is wired in Phase 4.
- **C.** Apply `RequireRole` per-route inside the handler. Couples auth concerns to domain handlers.

**Recommendation: A.** Match the auth pattern. It also matches what the future `admin.Handler.Register` will need.

### `wireRoutes` shape (~25 lines)

Pseudocode — @quill/@forge to translate:

```
public := rg            // rg is already /api/v1 from server.RegisterV1Routes
authed := rg.Group("", middleware.RequireAuth(jwt))
admin  := authed.Group("/admin", middleware.RequireRole(domain.RoleAdmin))

// Auth rate limit applies to public auth surface only.
authPublic := public.Group("", middleware.AuthRateLimit())
authh.RegisterPublic(authPublic)
authh.RegisterAuthed(authed)

userH.Register(authed)
discoveryH.Register(authed)
matchH.Register(authed)
eventH.Register(authed)
qrH.Register(authed)
coachH.Register(authed)
moderationH.Register(authed)
upgradeH.RegisterUser(authed)
upgradeH.RegisterAdmin(admin)
```

---

## 3. Middleware order

Order matters: Gin executes middleware in registration order; the recovery handler must be first so a panic anywhere downstream is caught. Request ID must come before any logger so logs carry it.

### Global (registered in `server.registerMiddleware`)

```
1. Recovery(log)        // catches panics, logs structured error, returns 500
2. RequestID()          // sets X-Request-ID, stores in gin.Context for handlers/logger
3. CORS()               // permissive in dev, strict-allowlist in prod (cfg-driven)
4. SlogRequestLogger    // NEW: replaces gin.Logger(); logs method/path/status/duration/req_id
                        //      uses slog.Default(), respects cfg.Log.Level
```

**Drop `gin.Logger()`** — it writes plaintext to stdout in parallel with our slog handler, producing duplicate noise. @forge writes a ~20-line middleware that calls `c.Next()` and emits one `slog.Info` per request.

### Per-group

| Middleware | Where | Why |
| --- | --- | --- |
| `AuthRateLimit()` | `authPublic` group (signup/login/refresh/oauth) | Throttle credential-stuffing. Already implemented; 10 req/min per IP. |
| `RequireAuth(jwt)` | `authed` group | Parses Bearer JWT, sets `userID`, `userRole`, etc. in context. |
| `RequireRole(RoleAdmin)` | `admin` group | Layered on top of `authed`; checks role from context set by `RequireAuth`. |

### Notably NOT global

- **`AuthRateLimit`** is *not* global. Brief-style rate limiting on `/discovery/feed` or `/messages` would use different limits; per-group is the right granularity. Phase 3 only enforces it on the auth surface.
- **`RequireAuth`** is *not* global. It's group-level so the public auth surface stays public.

---

## 4. `/readyz` finalization

Current state (`server.go:104-128`): pings DB **and** Supabase, returns 503 if either fails.

Per brief: **drop the Supabase ping; keep DB ping.** The Supabase REST endpoint going down doesn't make our API "not ready" — Realtime is a frontend concern (clients connect directly to Supabase). Our liveness on Supabase is irrelevant to whether we can serve writes.

New shape:

```
GET /readyz
  1. sqlDB, err := s.db.DB()                       // gorm → *sql.DB
  2. err = sqlDB.PingContext(c.Request.Context())  // 2s timeout via context
  3. on err → 503 {"status": "unhealthy", "checks": {"database": "unhealthy"}}
     else   → 200 {"status": "ok",        "checks": {"database": "ok"}}
```

Implementation notes:
- Keep the `checks` map — operators and uptime monitors expect a stable shape.
- Use `context.WithTimeout(c.Request.Context(), 2*time.Second)` so a stuck DB doesn't hang the probe.
- Remove the `s.supabase` field entirely from `Server` if it has no other consumer (grep first). If something else uses it, leave the field but drop the ping branch.
- `/healthz` remains a pure liveness probe (always 200 if the goroutine is running).

---

## 5. Swagger pipeline

`swag` is already in `go.mod` (`github.com/swaggo/swag v1.16.3`) and the `swagger` Make target exists:

```
make swagger  →  swag init -g cmd/api/main.go -o docs/ --parseDependency --parseInternal
```

### Annotation placement (already mostly done)

- **Global metadata** (title, version, host, securityDefinitions, BasePath) lives at the top of `cmd/api/main.go` — already present and correct.
- **Per-endpoint annotations** live as godoc comments on each handler method (`@Summary`, `@Tags`, `@Security BearerAuth`, `@Router`, `@Success`, `@Failure`). Existing handlers (auth, discovery, match, event, qr, user, upgrade, coach, moderation) already have these.
- **Models referenced by `@Success`/`@Param body`** must be exported types in the handler's package. Already the case (e.g. `discovery.SwipeRequest`, `auth.AuthResponse`).

### What @forge must do

1. **Audit annotations on wired domains** — every handler that will be reachable in Phase 3 needs:
   - `@Router` path matching the actual mount point (`/api/v1/...`).
   - `@Security BearerAuth` on every authed route.
   - `@Tags` consistent with the domain (one tag per package).
2. **Strip or annotate-as-deferred** any handlers for routes that won't exist after Phase 3 (chat, notification, booking, subscription, admin, nutritionist) — they're already non-wired, but if any annotations exist in those files they'll generate phantom routes. Quick grep confirms whether to act.
3. **Run `make swagger`** locally. It overwrites `docs/docs.go`, `docs/swagger.json`, `docs/swagger.yaml`.
4. **Commit `docs/`** to the repo. The blank import `_ "github.com/pairly/fit-backend/docs"` in `server.go:15` already pulls in the generated package.

### What `docs/` looks like after `swag init`

```
docs/
├── docs.go         // generated; contains the embedded swagger spec as a Go string
├── swagger.json    // generated; raw JSON for tooling/clients
└── swagger.yaml    // generated; raw YAML, easier for humans
```

`docs.go` registers the spec with `swag.Register("swagger", ...)`. The `ginSwagger.WrapHandler(swaggerFiles.Handler)` already mounted at `/swagger/*any` reads from this registration.

### Gin serving

Already wired in `server.go:77`: `s.router.GET("/swagger/*any", ginSwagger.WrapHandler(swaggerFiles.Handler))`. **No change needed.** UI is reachable at `GET /swagger/index.html`.

---

## 6. docker-compose verification checklist

`docker-compose.yml` already defines postgres + migrate + api with healthchecks and `depends_on: service_completed_successfully` on migrate. The chain is correct. Phase 3 verification is:

```
[ ] docker compose down -v           // clean slate (drop volume)
[ ] docker compose up --build        // builds api image, runs migrate, starts api
[ ] docker compose ps                // expect: postgres healthy, migrate exited 0, api healthy
[ ] curl -sf http://localhost:8080/healthz
        → {"status":"ok"}                                            200
[ ] curl -sf http://localhost:8080/readyz
        → {"status":"ok","checks":{"database":"ok"}}                 200
[ ] open http://localhost:8080/swagger/index.html
        → Swagger UI loads, all 9 wired domains visible in the tag list
[ ] curl -X POST http://localhost:8080/api/v1/auth/signup \
        -H 'Content-Type: application/json' \
        -d '{"email":"test@pairly.fit","password":"hunter2hunter2"}'
        → 201 with {access_token, refresh_token, user{...}}
[ ] curl http://localhost:8080/api/v1/auth/me \
        -H "Authorization: Bearer $ACCESS"
        → 200 with user payload (proves RequireAuth + JWT verify works end-to-end)
[ ] curl http://localhost:8080/api/v1/admin/upgrade-requests \
        -H "Authorization: Bearer $ACCESS"
        → 403 forbidden (proves RequireRole gate)
[ ] docker compose logs api | grep "structured" or similar
        → confirms slog JSON output, no duplicate gin.Logger plaintext lines
[ ] docker compose down -v
```

Any of these failing rolls back to the previous task and re-evaluates. Don't proceed past a red check.

### Pre-flight (before running compose)

```
[ ] go build ./...                    // must pass clean
[ ] go vet ./...                      // must pass clean
[ ] make swagger                      // regenerates docs/, must succeed
[ ] cp .env.example .env              // ensure all required env vars present (JWT secrets, QR secret)
```

---

## 7. Rollout order (each step independently testable)

Phase 3 is sequenced so each step produces a green build and a meaningful smoke test before the next.

| Step | Change | How to verify |
| --- | --- | --- |
| 0 | Pre-flight: fix the moderation `/blocks:userId` typo, drop dead `var _ = http.StatusOK` lines, audit Supabase usage. | `go build ./...` clean, `go vet ./...` clean. |
| 1 | Add `auth.Handler.RegisterPublic` + `RegisterAuthed` split. Add `upgrade.Handler.RegisterUser` + `RegisterAdmin` split. **No wiring yet.** | `go build ./...` clean, `go vet ./...` clean. |
| 2 | Trim `/readyz` to DB-only in `server.go`. Add `slog` request logger middleware, drop `gin.Logger()`. Add `JWT auth.TokenVerifier` to `server.Options` (optional — could stay in main only). | `go run ./cmd/api`, `curl /healthz` → 200, `curl /readyz` → 200. Logs are JSON. |
| 3 | Wire repositories + services + handlers + notification adapter in `main.go`. Replace the no-op `RegisterV1Routes` lambda with the real `wireRoutes`. | `go build ./...` clean. App starts. `curl /api/v1/auth/signup` → 201. |
| 4 | Add migrations preflight in `main.go` (gorm `.Raw(...)` against `schema_migrations`). | Restart with dirty migration set manually → app refuses to start with a clear error. Clean DB → app starts. |
| 5 | Run `make swagger`, commit `docs/swagger.json`, `docs/swagger.yaml`, `docs/docs.go`. | `curl /swagger/doc.json` → JSON; open `/swagger/index.html` → UI lists 9 domain tag groups, no chat/booking/etc. |
| 6 | docker-compose verification per checklist above. | All boxes ticked. |
| 7 | Update `memory/project_pairlyfit.md` to reflect actual state (chat/notification/booking/subscription/admin/nutritionist deferred to Phase 4). | Doc change only. |

Steps 0-2 can land as one PR (no functional change to routing). Step 3 is the big one; revert-friendly because it only touches `main.go` and the two handler splits. Steps 4-7 are independent follow-ups.

---

## Components & responsibilities (summary)

| Component | File | Responsibility |
| --- | --- | --- |
| Composition root | `cmd/api/main.go` | Config → deps → server → signal handling. No business logic. |
| HTTP server shell | `internal/server/server.go` | Gin engine, base routes (/healthz, /readyz, /swagger), middleware registration, `RegisterV1Routes` callback. |
| Auth gate | `internal/middleware/auth.go` | `RequireAuth(verifier)` extracts JWT and populates context; `RequireRole(roles...)` reads from context. |
| Rate limiter | `internal/middleware/rate_limit.go` | Per-IP throttle on auth surface. |
| Request logger | `internal/middleware/request_logger.go` (NEW) | Replaces `gin.Logger()`; emits structured slog per request. |
| Notification adapter | inline in `main.go` (~5 lines) | Implements `upgrade.NotificationService` against `push.Pusher`. |
| Domain handlers | `internal/<domain>/handler.go` | One `Register(rg)` per package; mounts routes on the provided group. |

---

## Data flow (request lifecycle)

```
Client → :8080
  → Gin engine
    → Recovery → RequestID → CORS → SlogRequestLogger          (global)
      → /api/v1/* router group
        → [public path] direct handler  (e.g. POST /auth/login)
        → [authed path] RequireAuth → handler  (e.g. POST /discovery/swipe)
        → [admin path]  RequireAuth → RequireRole(admin) → handler
      → handler validates DTO via platform/validator
      → handler calls service.Method(ctx, ...)
        → service calls repository.Method(ctx, ...)
          → gorm → postgres
        → service returns DTO + error
      → handler maps to httpx.OK / httpx.WriteError
    → SlogRequestLogger writes one log line on c.Next() return
  → response
```

Context flow: `c.Request.Context()` is the only request-scoped context. Handlers MUST pass it down to services and repos — already the established pattern in the existing handlers.

---

## Interfaces / contracts

No new exported interfaces are introduced in Phase 3. Existing contracts:

- `middleware.TokenVerifier` — satisfied by `*auth.JWTService` (`var _ TokenVerifier = (*JWTService)(nil)` is already declared at `auth/jwt.go:16`).
- `upgrade.NotificationService` — satisfied by an inline adapter in `main.go` wrapping `push.Pusher`. The adapter does **not** become a new package; it's 5 lines at the composition root.
- `storage.BlobStore` — already implemented by `*S3Store` and `*SupabaseStore`; chosen via `storage.New(cfg)`.
- `push.Pusher` — already implemented by `*FirebasePusher` and `*StubPusher`; chosen via `push.New(cfg.FCM.CredentialsPath)`.

Two handler-side changes (small, internal):

- `auth.Handler` gains `RegisterPublic(rg)` + `RegisterAuthed(rg)`; `Register(rg)` either is deleted or kept as a deprecated convenience that calls both.
- `upgrade.Handler` gains `RegisterUser(rg)` + `RegisterAdmin(rg)`; same deprecation pattern.

---

## Risks / tradeoffs

| Risk | Severity | Mitigation |
| --- | --- | --- |
| Memory file claims domains exist that don't. @forge wires non-existent packages → compile fail. | High | Reality-check section above; @quill produces a wire list explicitly limited to the 9 verified handlers. |
| Cross-domain interface mismatch (discovery expects MatchNotifier shape from match). | Medium | @forge runs `go build ./...` after step 3; if interface fails, declare a small local consumer-side interface in `discovery` (already a pattern in this codebase). |
| Swagger phantom routes from un-wired handlers' annotations. | Low | Audit before `swag init`; either delete annotations from un-wired files or accept that they're orphaned in the spec. Recommendation: leave them but file a Phase 4 cleanup task. |
| Migrations preflight (option A) couples startup to the `schema_migrations` table managed by golang-migrate. | Low | The table is part of golang-migrate's stable contract. Tolerate "table not found" gracefully. |
| Dropping `gin.Logger()` removes a fallback log stream. If our slog middleware has a bug, requests log to nothing. | Low | Add a `defer recover()` inside the slog middleware that, on panic, falls back to `log.Print`. |
| Replacing `RegisterV1Routes(func(rg){})` with real wiring is a large diff in a single file. | Low | Sequential rollout (step 1 → 3) keeps each commit small. `main.go` is the right place for this regardless. |

---

## Migration / rollout plan

This is a greenfield service — no live deployment, no users. "Rollout" means **safe local incremental landing**:

- Each step (0-7) is its own commit. CI runs `go build` and `go vet` per commit.
- No feature flags needed.
- If any step fails verification, revert that commit. The previous step's state is always runnable.
- Step 7 (memory update) is the only doc-only change; it can land after verification.

Once Phase 3 lands, the service is `docker compose up`-able and exposes 9 working domains plus health endpoints and Swagger UI. Phase 4 will wire chat, notification, booking, subscription, nutritionist, and standalone admin.

---

## Handoff to Quill

@quill — please produce a file-by-file plan from this design. Specifically:

1. List of files to create (e.g. `internal/middleware/request_logger.go`).
2. List of files to modify, with the specific function/method being added or changed:
   - `cmd/api/main.go` — full rewrite from skeleton to composition root per section 1.
   - `internal/server/server.go` — drop Supabase ping from `/readyz`, drop `gin.Logger()`, register `SlogRequestLogger`.
   - `internal/auth/handler.go` — split `Register` into `RegisterPublic` + `RegisterAuthed`.
   - `internal/upgrade/handler.go` — split `Register` into `RegisterUser` + `RegisterAdmin`.
   - `internal/moderation/handler.go` — fix `/blocks:userId` → `/blocks/:userId` typo.
3. The exact `wireRoutes` sketch with concrete handler/service variable names.
4. The migrations preflight gorm `.Raw(...)` snippet.
5. A `make swagger` checklist verifying which annotations need adjustment.
6. The smoke-test curl sequence with concrete payloads.

Do **not** plan work on chat, notification, booking, subscription, standalone admin, or nutritionist. Those are Phase 4. The reality-check section above is the source of truth for Phase 3 scope.
