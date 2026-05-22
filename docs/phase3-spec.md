# Phase 3 Implementation Spec — Wire, Docs, Verify

**Author:** quill
**Date:** 2026-05-15
**Status:** Spec (executable plan)
**Audience:** @forge (implements), @trace (verifies)
**Source design:** `docs/phase3-design.md`

---

## Goal

Wire 9 existing domains into `cmd/api/main.go`, finalize middleware in `internal/server/server.go`, trim `/readyz` to DB-only, regenerate Swagger, and verify the service boots cleanly under `docker compose up --build`. No new business logic. Glue + docs + verification only.

**Narrow Phase 3 scope (locked):** `auth`, `user`, `discovery`, `match`, `event`, `qr`, `upgrade`, `coach`, `moderation` — 9 domains.

**Explicitly deferred to Phase 4:** `chat`, `nutritionist`, `admin` (standalone), `booking`, `notification`, `subscription`. Do NOT touch these.

---

## Current state (verified against working tree)

- `cmd/api/main.go:68-71` — `RegisterV1Routes(func(rg){ _ = rg })` is a no-op placeholder.
- `internal/server/server.go:70` — `gin.Logger()` registered alongside slog (duplicate stdout logging).
- `internal/server/server.go:103-128` — `/readyz` pings both DB and Supabase.
- `internal/moderation/handler.go:26` — already correct on disk: `rg.DELETE("/blocks/:userId", ...)`. **Re-verify before editing; the design doc flagged this but the file currently has the slash.** Confirm with @forge — if the typo really is present, fix; if already fixed, skip.
- `internal/discovery/handler.go:227` and `internal/auth/handler.go:281` — `var _ = http.StatusOK` dead lines present, can be dropped while editing each file.
- `go build ./...` and `go vet ./...` currently pass.

### Verified constructor signatures (do not trust the design doc — these were re-confirmed)

| Symbol | File | Exact signature |
| --- | --- | --- |
| `config.Load` | `internal/config/config.go:65` | `() (*Config, error)` |
| `logger.New` | `internal/platform/logger/logger.go:11` | `(level, env string) *slog.Logger` |
| `db.New` | `internal/platform/db/db.go:13` | `(dsn string, log *slog.Logger) (*gorm.DB, error)` |
| `storage.New` | `internal/storage/storage.go:28` | `(cfg *config.Config) (BlobStore, error)` — **two returns** |
| `push.New` | `internal/push/push.go:84` | `(credentialsPath string) (Pusher, error)` — **two returns** |
| `supabase.New` | (existing) | `(url, key string) *Client` |
| `auth.NewJWTService` | `internal/auth/jwt.go:29` | `(cfg *config.Config) *JWTService` |
| `auth.NewFaceScanVerifier` | **DOES NOT EXIST** | use `&auth.StubVerifier{}` directly (only impl; lives at `internal/auth/facescan.go:28`). See "Judgment call A". |
| All `NewPGRepository` | uniform across 9 domains | `(db *gorm.DB) *PGRepository` |
| All `NewHandler` | uniform across 9 domains | `(svc *Service) *Handler` or `(svc ServiceI) *Handler` for `upgrade` and `coach` |
| `auth.NewService` | `internal/auth/service.go:32` | `(repo AuthRepository, jwt *JWTService, cfg *config.Config, faceVerif Verifier) *Service` |
| `user.NewService` | `internal/user/service.go:28` | `(repo UserRepository, storage storage.BlobStore, cfg *config.Config) *Service` |
| `discovery.NewService` | `internal/discovery/service.go:58` | `(repo DiscoveryRepository, userRepo UserRepository, matchRepo MatchNotifier, cfg *config.Config) *Service` |
| `match.NewService` | `internal/match/service.go:21` | `(repo MatchRepository) *Service` |
| `event.NewService` | `internal/event/service.go:32` | `(repo EventRepository, qrHMACSecret string) *Service` |
| `qr.NewService` | `internal/qr/service.go:25` | `(repo QRRepository, qrHMACSecret string) *Service` |
| `upgrade.NewService` | `internal/upgrade/service.go:86` | `(repo, userRepo, coachRepo, nutRepo, cfg, notifSvc, log) *Service` |
| `coach.NewService` | `internal/coach/service.go:33` | `(repo Repository, userRepo UserRepository, log *slog.Logger) *Service` |
| `moderation.NewService` | `internal/moderation/service.go:16` | `(repo ModerationRepository) *Service` |

### Cross-domain interface contracts that need adapters

The design assumed structural satisfaction would "just work". It will NOT for these three. @forge must write tiny inline adapters in `main.go`:

| Consumer interface | Required method | What satisfies it today | Adapter needed? |
| --- | --- | --- | --- |
| `upgrade.NotificationService` | `SendToTokens(ctx, []string, push.PushPayload) error` | `push.Pusher` interface has the same exact signature | **No** — `pusher` already satisfies it structurally (Go interface satisfaction is structural). Pass `pusher` directly to `upgrade.NewService`. Verified at `internal/push/push.go:22-24` vs `internal/upgrade/service.go:70-72`. |
| `discovery.UserRepository` | `FindUserByID(ctx, uuid) (*UserProfile, error)` | `user.PGRepository` has no such method; the discovery `UserProfile` is a discovery-package type | **Yes** — `discoveryUserAdapter` (~6 lines) wrapping `*user.PGRepository`, OR see "Judgment call B". |
| `discovery.MatchNotifier` | `NotifyMatch(ctx, userAID, userBID, matchID) error` | `match.PGRepository` has no `NotifyMatch` method | **Yes** — `matchNotifierAdapter` (~5 lines). For Phase 3 it can be a no-op that just logs; matches still get created upstream via `discovery.Service.Swipe → DiscoveryRepository`. See "Judgment call C". |
| `upgrade.UserRepository` | `FindByID(ctx, uuid) (*auth.User, error)`, `Update(ctx, *auth.User) error` | `auth.PGRepository` has these on the `auth.User` model | **Likely no** — confirm `auth.PGRepository` exposes both. If method names differ, write a 4-line adapter. |
| `upgrade.CoachRepository` | `UpsertProfile(ctx, *upgrade.CoachProfile) error` | `coach.PGRepository.UpsertProfile` uses `*coach.CoachProfile` (different type!) | **Yes** — `upgradeCoachAdapter` (~6 lines) that field-copies between the two struct types. They are structurally identical. See "Judgment call D". |
| `upgrade.NutritionistRepository` | `UpsertProfile(ctx, *upgrade.NutritionistProfile) error` | `nutritionist.PGRepository.UpsertProfile` uses its own type | **Yes** — same shape as coach adapter. Nutritionist domain is otherwise NOT wired (no handler), but its repo can still be constructed for upgrade's needs. |

Adapter pattern for all of these is the same: inline `type fooAdapter struct { inner *X.PGRepository }` + one or two method implementations. All live in `cmd/api/main.go` next to the composition root.

---

## Files to create

| # | Path | Purpose |
| --- | --- | --- |
| C1 | `internal/middleware/request_logger.go` | Structured slog request logger to replace `gin.Logger()`. ~30 lines. |

That's the only new file. Everything else is an edit.

### C1: `internal/middleware/request_logger.go`

```go
package middleware

import (
    "log/slog"
    "time"

    "github.com/gin-gonic/gin"
)

// SlogRequestLogger emits one structured log per request after c.Next() returns.
// Replaces gin.Logger() so we don't double-log to stdout.
func SlogRequestLogger(log *slog.Logger) gin.HandlerFunc {
    return func(c *gin.Context) {
        start := time.Now()
        c.Next()
        reqID, _ := c.Get(RequestIDKey)
        log.Info("http_request",
            "method", c.Request.Method,
            "path", c.Request.URL.Path,
            "status", c.Writer.Status(),
            "duration_ms", time.Since(start).Milliseconds(),
            "request_id", reqID,
            "client_ip", c.ClientIP(),
        )
    }
}
```

Must be registered AFTER `RequestID()` so `reqID` is populated.

---

## Files to modify

| # | Path | Change summary |
| --- | --- | --- |
| M1 | `cmd/api/main.go` | Full rewrite from skeleton to composition root. Wires 9 domains + 3 inline adapters. ~150 lines. |
| M2 | `internal/server/server.go` | (a) Drop `gin.Logger()`, add `SlogRequestLogger`. (b) Trim `/readyz` to DB-only with 2s timeout. (c) Optionally drop `s.supabase` field if no other consumer. |
| M3 | `internal/auth/handler.go` | Split `Register` into `RegisterPublic` + `RegisterAuthed`. Drop dead `var _ = http.StatusOK` at line 281. |
| M4 | `internal/upgrade/handler.go` | Split `Register` into `RegisterUser` + `RegisterAdmin`. Drop dead `var _ = http.StatusOK` at line 171. |
| M5 | `internal/discovery/handler.go` | Drop dead `var _ = http.StatusOK` at line 227. |
| M6 | `internal/moderation/handler.go` | Confirm `/blocks/:userId` path is correct (line 26). The design doc flagged a typo but the file on disk currently has the slash. If still typo'd at implementation time, fix; else no change. |

**Total: 1 create, 6 modify = 7 files.**

---

## M1: `cmd/api/main.go` — full composition root

### Required imports

```
context, errors, log, log/slog, net/http, os, os/signal, syscall, time
github.com/gin-gonic/gin
github.com/joho/godotenv

internal/auth, internal/coach, internal/config, internal/discovery,
internal/domain, internal/event, internal/match, internal/middleware,
internal/moderation, internal/nutritionist, internal/platform/db,
internal/platform/logger, internal/push, internal/qr, internal/server,
internal/storage, internal/supabase, internal/upgrade, internal/user
```

Note: `internal/nutritionist` is imported (for its repository factory only) to satisfy `upgrade.NutritionistRepository`. No nutritionist handler is wired.

### Composition root sequence (exact order)

```
1.  godotenv.Load()                                        // best-effort
2.  cfg, err := config.Load()                              // fatal on err
3.  slogger := logger.New(cfg.Log.Level, cfg.App.Env)
    slog.SetDefault(slogger)
4.  database, err := db.New(cfg.DB.URL, slogger)           // fatal on err
5.  migrations preflight (see snippet below)               // fatal on dirty
6.  blob, err := storage.New(cfg)                          // fatal on err
7.  pusher, err := push.New(cfg.FCM.CredentialsPath)       // fatal on err
8.  sb := supabase.New(cfg.Supabase.URL, cfg.Supabase.ServiceRoleKey)
9.  jwt := auth.NewJWTService(cfg)
10. var faceVerif auth.Verifier = &auth.StubVerifier{}     // see Judgment A
11. Build repositories (all (*gorm.DB) → *PGRepository):
       authRepo         := auth.NewPGRepository(database)
       userRepo         := user.NewPGRepository(database)
       discoveryRepo    := discovery.NewPGRepository(database)
       matchRepo        := match.NewPGRepository(database)
       eventRepo        := event.NewPGRepository(database)
       qrRepo           := qr.NewPGRepository(database)
       upgradeRepo      := upgrade.NewPGRepository(database)
       coachRepo        := coach.NewPGRepository(database)
       nutritionistRepo := nutritionist.NewPGRepository(database)
       moderationRepo   := moderation.NewPGRepository(database)
12. Build cross-domain adapters (see "Adapters" subsection below):
       discoveryUserAdapter   := &discoveryUserAdapter{inner: userRepo}
       matchNotifier          := &matchNotifierAdapter{log: slogger}
       upgradeUserAdapter     := &upgradeUserAdapter{inner: authRepo}   // or userRepo, see Judgment E
       upgradeCoachAdapter    := &upgradeCoachAdapter{inner: coachRepo}
       upgradeNutAdapter      := &upgradeNutAdapter{inner: nutritionistRepo}
13. Build services (topological order):
       matchSvc      := match.NewService(matchRepo)
       coachSvc      := coach.NewService(coachRepo, /* coachUserAdapter, see Judgment F */, slogger)
       moderationSvc := moderation.NewService(moderationRepo)
       authSvc       := auth.NewService(authRepo, jwt, cfg, faceVerif)
       userSvc       := user.NewService(userRepo, blob, cfg)
       eventSvc      := event.NewService(eventRepo, cfg.QR.HMACSecret)
       qrSvc         := qr.NewService(qrRepo, cfg.QR.HMACSecret)
       discoverySvc  := discovery.NewService(discoveryRepo, discoveryUserAdapter, matchNotifier, cfg)
       upgradeSvc    := upgrade.NewService(upgradeRepo, upgradeUserAdapter, upgradeCoachAdapter, upgradeNutAdapter, cfg, pusher, slogger)
14. Build handlers:
       authH       := auth.NewHandler(authSvc)
       userH       := user.NewHandler(userSvc)
       discoveryH  := discovery.NewHandler(discoverySvc)
       matchH      := match.NewHandler(matchSvc)
       eventH      := event.NewHandler(eventSvc)
       qrH         := qr.NewHandler(qrSvc)
       upgradeH    := upgrade.NewHandler(upgradeSvc)
       coachH      := coach.NewHandler(coachSvc)
       moderationH := moderation.NewHandler(moderationSvc)
15. srv := server.New(server.Options{Config: cfg, DB: database, Log: slogger, Supabase: sb})
       // No Options change needed for Phase 3 — JWT is passed into wireRoutes directly, not server.
16. srv.RegisterV1Routes(func(rg *gin.RouterGroup) {
       wireRoutes(rg, jwt, authH, userH, discoveryH, matchH, eventH, qrH, upgradeH, coachH, moderationH)
    })
17. Start server in goroutine, block on signal.
18. Graceful shutdown: 30s timeout, srv.Shutdown(ctx), then close DB.
```

### `wireRoutes` (~25 lines, defined in `main.go`)

```go
func wireRoutes(
    rg *gin.RouterGroup,
    jwt *auth.JWTService,
    authH *auth.Handler,
    userH *user.Handler,
    discoveryH *discovery.Handler,
    matchH *match.Handler,
    eventH *event.Handler,
    qrH *qr.Handler,
    upgradeH *upgrade.Handler,
    coachH *coach.Handler,
    moderationH *moderation.Handler,
) {
    // rg is already /api/v1 from server.RegisterV1Routes
    authed := rg.Group("", middleware.RequireAuth(jwt))
    admin  := authed.Group("/admin", middleware.RequireRole(domain.RoleAdmin))

    // Public auth surface — rate-limited.
    authPublic := rg.Group("", middleware.AuthRateLimit())
    authH.RegisterPublic(authPublic)

    // Authed auth surface — /me, /logout, /face-scan/verify
    authH.RegisterAuthed(authed)

    userH.Register(authed)
    discoveryH.Register(authed)
    matchH.Register(authed)
    eventH.Register(authed)
    qrH.Register(authed)
    coachH.Register(authed)
    moderationH.Register(authed)
    upgradeH.RegisterUser(authed)
    upgradeH.RegisterAdmin(admin)
}
```

### Adapters (inline at the bottom of `main.go`)

```go
// --- discovery.UserRepository adapter ---
// discovery.UserProfile is a discovery-package type; user.PGRepository returns
// user.User. We project into the shape discovery needs.
type discoveryUserAdapter struct{ inner *user.PGRepository }

func (a *discoveryUserAdapter) FindUserByID(ctx context.Context, id uuid.UUID) (*discovery.UserProfile, error) {
    // @forge: read internal/discovery/service.go:27-XX to see UserProfile fields,
    // then read internal/user/repository.go to find the closest existing method
    // (likely FindByID or GetByID returning *user.User). Project the fields.
    // If user.PGRepository has no FindByID at all, this is a hard blocker — see "Blockers".
}

// --- discovery.MatchNotifier adapter ---
// match.PGRepository has no NotifyMatch. For Phase 3, fire a no-op that logs.
// The actual match record is created inside discovery.Service.Swipe via the
// DiscoveryRepository — notification is a separate concern owned by Phase 4 push pipeline.
type matchNotifierAdapter struct{ log *slog.Logger }

func (a *matchNotifierAdapter) NotifyMatch(ctx context.Context, userAID, userBID, matchID uuid.UUID) error {
    a.log.Info("match_notify_stub", "user_a", userAID, "user_b", userBID, "match_id", matchID)
    return nil
}

// --- upgrade.CoachRepository adapter ---
// upgrade.NewService wants its own *upgrade.CoachProfile type; coach.PGRepository
// uses *coach.CoachProfile. Same fields. Field-copy.
type upgradeCoachAdapter struct{ inner *coach.PGRepository }

func (a *upgradeCoachAdapter) UpsertProfile(ctx context.Context, p *upgrade.CoachProfile) error {
    cp := &coach.CoachProfile{
        UserID:          p.UserID,
        Specialties:     p.Specialties,
        Certifications:  p.Certifications,
        SessionModes:    p.SessionModes,
        HourlyRateCents: p.HourlyRateCents,
        Bio:             p.Bio,
        IsActive:        p.IsActive,
    }
    return a.inner.UpsertProfile(ctx, cp)
}

// --- upgrade.NutritionistRepository adapter --- (same shape)
type upgradeNutAdapter struct{ inner *nutritionist.PGRepository }

func (a *upgradeNutAdapter) UpsertProfile(ctx context.Context, p *upgrade.NutritionistProfile) error {
    np := &nutritionist.NutritionistProfile{
        UserID:         p.UserID,
        Specialties:    p.Specialties,
        Certifications: p.Certifications,
        PlanPriceCents: p.PlanPriceCents,
        Bio:            p.Bio,
        IsActive:       p.IsActive,
    }
    return a.inner.UpsertProfile(ctx, np)
}

// --- upgrade.UserRepository adapter ---
// upgrade.UserRepository wants FindByID/Update on *auth.User.
// If auth.PGRepository already exposes both with these signatures, pass it directly
// and skip this adapter. Otherwise project here.
type upgradeUserAdapter struct{ inner *auth.PGRepository }
// methods: FindByID(ctx, uuid) (*auth.User, error); Update(ctx, *auth.User) error
```

@forge: verify each adapter's field/method names by reading the *_repository.go files before typing. Compile errors here are the highest-risk surface.

### Migrations preflight (step 5, ~10 lines)

```go
// Probe schema_migrations for dirty state. Tolerates missing table (warn-only).
var row struct {
    Version int
    Dirty   bool
}
err := database.Raw("SELECT version, dirty FROM schema_migrations LIMIT 1").Scan(&row).Error
switch {
case err != nil && strings.Contains(err.Error(), "does not exist"):
    slogger.Warn("schema_migrations table missing — has migrate run?")
case err != nil:
    slogger.Error("migrations preflight failed", "error", err)
    os.Exit(1)
case row.Dirty:
    slogger.Error("migrations are dirty", "version", row.Version)
    os.Exit(1)
default:
    slogger.Info("migrations preflight ok", "version", row.Version)
}
```

---

## M2: `internal/server/server.go`

### Middleware change (lines 65-72)

**Replace:**

```go
func (s *Server) registerMiddleware() {
    s.router.Use(
        middleware.Recovery(s.log),
        middleware.RequestID(),
        middleware.CORS(),
        gin.Logger(),                  // DROP THIS
    )
}
```

**With:**

```go
func (s *Server) registerMiddleware() {
    s.router.Use(
        middleware.Recovery(s.log),
        middleware.RequestID(),
        middleware.CORS(),
        middleware.SlogRequestLogger(s.log),
    )
}
```

Order: Recovery → RequestID → CORS → SlogRequestLogger. Recovery must be first (catches panics in everything downstream). RequestID before SlogRequestLogger (logger reads the request_id key).

### `/readyz` trim (replace lines 103-128)

```go
func (s *Server) handleReadyz(c *gin.Context) {
    ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
    defer cancel()

    sqlDB, err := s.db.DB()
    if err != nil || sqlDB.PingContext(ctx) != nil {
        c.JSON(http.StatusServiceUnavailable, gin.H{
            "status": "unhealthy",
            "checks": gin.H{"database": "unhealthy"},
        })
        return
    }
    c.JSON(http.StatusOK, gin.H{
        "status": "ok",
        "checks": gin.H{"database": "ok"},
    })
}
```

### Supabase field

Grep `s.supabase` in the repo before deciding. If `handleReadyz` was the only consumer, drop the field from the `Server` struct and the `Supabase` field from `Options`. If anything else uses it, leave it but stop calling `Ping`. Recommendation: leave the field for now; trimming the struct is a separate cleanup.

---

## M3: `internal/auth/handler.go` — split Register

**Replace lines 24-36** (the existing `Register`):

```go
// RegisterPublic registers public auth routes (no auth required).
// Mounted under a rate-limited group in main.go.
func (h *Handler) RegisterPublic(rg *gin.RouterGroup) {
    auth := rg.Group("/auth")
    {
        auth.POST("/signup", h.signUp)
        auth.POST("/login", h.login)
        auth.POST("/refresh", h.refresh)
        auth.POST("/oauth/google", h.oauthGoogle)
        auth.POST("/oauth/apple", h.oauthApple)
    }
}

// RegisterAuthed registers auth routes that require a valid JWT.
func (h *Handler) RegisterAuthed(rg *gin.RouterGroup) {
    auth := rg.Group("/auth")
    {
        auth.POST("/logout", h.logout)
        auth.POST("/face-scan/verify", h.verifyFaceScan)
        auth.GET("/me", h.me)
    }
}
```

Route split rationale (from reading handler.go:24-35):

| Existing route | Goes to |
| --- | --- |
| `POST /auth/signup` | `RegisterPublic` (calls `h.signUp`, no userID extraction) |
| `POST /auth/login` | `RegisterPublic` |
| `POST /auth/refresh` | `RegisterPublic` (uses refresh token from body, not Bearer) |
| `POST /auth/oauth/google` | `RegisterPublic` |
| `POST /auth/oauth/apple` | `RegisterPublic` |
| `POST /auth/logout` | `RegisterAuthed` (revokes refresh token; needs identity) |
| `POST /auth/face-scan/verify` | `RegisterAuthed` (handler reads `c.Get("userID")` at line 228) |
| `GET /auth/me` | `RegisterAuthed` (handler reads `c.Get("userID")` at line 265) |

**Also delete line 281:** `var _ = http.StatusOK` (dead placeholder) and the unused `net/http` import if it becomes unused after the deletion. (Check; the handler may still use `http.StatusOK` elsewhere.)

---

## M4: `internal/upgrade/handler.go` — split Register

**Replace lines 23-36:**

```go
// RegisterUser registers the user-facing upgrade routes (auth required).
func (h *Handler) RegisterUser(rg *gin.RouterGroup) {
    upgrade := rg.Group("/upgrade-requests")
    {
        upgrade.POST("", h.submit)
        upgrade.GET("/me", h.getMyRequest)
    }
}

// RegisterAdmin registers admin-only upgrade routes.
// Mounted under a group already guarded by RequireRole(RoleAdmin).
func (h *Handler) RegisterAdmin(rg *gin.RouterGroup) {
    // rg is already /api/v1/admin; mount /upgrade-requests under it
    upgrade := rg.Group("/upgrade-requests")
    {
        upgrade.GET("", h.adminList)
        upgrade.POST("/:id/approve", h.adminApprove)
        upgrade.POST("/:id/reject", h.adminReject)
    }
}
```

Route split rationale (from handler.go:23-36):

| Existing route | Goes to |
| --- | --- |
| `POST /upgrade-requests` | `RegisterUser` |
| `GET /upgrade-requests/me` | `RegisterUser` |
| `GET /admin/upgrade-requests` | `RegisterAdmin` → becomes `/admin/upgrade-requests` (admin group prefix + handler's group) |
| `POST /admin/upgrade-requests/:id/approve` | `RegisterAdmin` |
| `POST /admin/upgrade-requests/:id/reject` | `RegisterAdmin` |

Note: the per-handler `role != "admin"` checks at lines 84-86, 103-104, 132-133 become redundant once `RequireRole` guards the admin group. Leave them in for defense-in-depth (cheap, no functional change).

**Also delete line 171:** `var _ = http.StatusOK`.

---

## M5: `internal/discovery/handler.go`

Delete line 227: `var _ = http.StatusOK`. If `net/http` becomes unused (grep the file first), drop the import.

---

## M6: `internal/moderation/handler.go`

The design doc claimed `/blocks:userId` typo at line 26. **The file on disk currently reads `/blocks/:userId`** (verified). If the typo really exists at @forge's implementation time, fix to `/blocks/:userId`. If already correct, no change to this file.

Delete line 127 dead `var _ = http.StatusOK` while in the area.

---

## Middleware order summary

### Engine-level (applied in `server.registerMiddleware`)

1. `Recovery(log)` — first, catches panics
2. `RequestID()` — sets X-Request-ID
3. `CORS()` — permissive
4. `SlogRequestLogger(log)` — last, logs after `c.Next()` returns

### Group-level (applied in `wireRoutes`)

- `AuthRateLimit()` — on the public auth surface group only (signup/login/refresh/oauth)
- `RequireAuth(jwt)` — on the `authed` group
- `RequireRole(domain.RoleAdmin)` — on `admin` group (nested inside `authed`)

---

## Swagger pipeline

### Command

```
swag init -g cmd/api/main.go -o docs/ --parseDependency --parseInternal
```

If a `Makefile` target named `swagger` exists, use `make swagger`; otherwise invoke `swag` directly. `swag` v1.16.3 is in `go.mod`.

### Expected outputs in `docs/`

- `docs/docs.go` — generated, embeds the spec for `swag.Register("swagger", ...)`
- `docs/swagger.json` — raw JSON
- `docs/swagger.yaml` — raw YAML

`internal/server/server.go:15` already does `_ "github.com/pairly/fit-backend/docs"` so the blank import picks up the registration. Server already mounts `/swagger/*any` via `ginSwagger.WrapHandler` at line 77 — **no server-side change**.

### Phantom routes footnote (accepted)

The `chat`, `nutritionist`, `booking`, `subscription`, `notification` packages have no handlers, so `swag init` will not emit any routes for them. The `internal/admin` package has no handler either. **However**, any orphan `@Router` annotations in non-handler files (e.g. service.go docs) could leak. @forge runs `grep -r "@Router" internal/` after generation and confirms the spec lists only the 9 wired domains.

This is acceptable Phase 3 outcome. A Phase 4 cleanup task can scrub stale annotations.

### Gin serving

Already working. Reachable at `GET /swagger/index.html`. No change.

---

## docker-compose verification checklist

@trace runs this after @forge declares done. Each step must pass before the next.

### Pre-flight

```
[ ] go build ./...                       # clean
[ ] go vet ./...                         # clean
[ ] swag init -g cmd/api/main.go -o docs/ --parseDependency --parseInternal
[ ] cp .env.example .env if missing      # ensure JWT_ACCESS_SECRET, JWT_REFRESH_PEPPER, QR_HMAC_SECRET set
```

### Compose verification

```
[ ] docker compose down -v
[ ] docker compose up --build -d
[ ] docker compose ps                    # postgres healthy, migrate exited 0, api healthy
[ ] curl -sf http://localhost:8080/healthz
        expect: {"status":"ok"}                                       HTTP 200
[ ] curl -sf http://localhost:8080/readyz
        expect: {"status":"ok","checks":{"database":"ok"}}            HTTP 200
[ ] open http://localhost:8080/swagger/index.html
        expect: 9 domain tag groups visible (auth, users, discovery,
                matches, events, meetups, upgrade, coaches, moderation)
[ ] Authenticated round-trip:
    A. SIGN UP:
       curl -X POST http://localhost:8080/api/v1/auth/signup \
            -H 'Content-Type: application/json' \
            -d '{"email":"smoke@pairly.fit","password":"hunter2hunter2"}'
       expect: 201 with {access_token, refresh_token, user{...}}
       export ACCESS=<the token>
    B. LOGIN (same creds — proves credential storage):
       curl -X POST http://localhost:8080/api/v1/auth/login \
            -H 'Content-Type: application/json' \
            -d '{"email":"smoke@pairly.fit","password":"hunter2hunter2"}'
       expect: 200 with fresh tokens
    C. AUTHED ROUND-TRIP:
       curl -sf http://localhost:8080/api/v1/auth/me \
            -H "Authorization: Bearer $ACCESS"
       expect: 200 with user payload
    D. ADMIN GATE (negative test):
       curl -i http://localhost:8080/api/v1/admin/upgrade-requests \
            -H "Authorization: Bearer $ACCESS"
       expect: 403 forbidden (default role is "user", not "admin")
    E. UNAUTHED REJECTION:
       curl -i http://localhost:8080/api/v1/discovery/feed
       expect: 401 unauthorized
[ ] docker compose logs api | head -50
       expect: structured JSON slog output, no plaintext gin.Logger lines
[ ] docker compose down -v
```

Any red step rolls back to that step's implementation and re-verifies.

---

## Acceptance criteria

1. `go build ./...` exits clean.
2. `go vet ./...` exits clean.
3. `docker compose up --build` lands the service on `:8080` with `api` container healthy.
4. `GET /healthz` returns `200 {"status":"ok"}`.
5. `GET /readyz` returns `200` when the DB is up; `503` when it is down (verified via `docker compose stop postgres`).
6. `GET /swagger/index.html` loads the Swagger UI listing the 9 wired domain tags.
7. The authenticated round-trip in the checklist (steps A → E) all pass with expected status codes.
8. `docker compose logs api` shows only structured slog output (no duplicate gin plaintext logger lines).

---

## Test plan (Phase 3)

**No unit tests are added in Phase 3.** Verification is via @trace running curl smoke tests against the live container per the verification checklist above. Do NOT gold-plate with package-level test files.

Rationale: Phase 3 is pure glue — every wired domain already has (or will have, in later phases) its own test suite. The risk surface here is exclusively at the composition root and middleware chain, which curl-against-live-compose exercises end-to-end more effectively than mocked unit tests.

@trace's smoke pass IS the test plan.

---

## Risks / open questions

| # | Risk | Severity | Mitigation |
| --- | --- | --- | --- |
| R1 | Cross-domain interface mismatch (see "Adapters" section). Compile will fail until each adapter compiles. | **High** | Adapters listed explicitly in this spec. @forge implements them inline and runs `go build ./...` after each one. |
| R2 | `discovery.UserProfile` projection from `user.User` — fields may not align. | Medium | @forge reads both struct definitions before writing the adapter body. If a field is missing on `user.User`, this is a Phase 4 schema gap, not a Phase 3 blocker — return zero value with a TODO comment. |
| R3 | `auth.PGRepository` may not have `Update(ctx, *auth.User)`. | Medium | If missing, write it (or use `user.PGRepository`). See Judgment E. |
| R4 | Dropping `gin.Logger()` removes a fallback log stream. If `SlogRequestLogger` has a bug, requests log to nothing. | Low | Slog middleware is 30 lines, no panic surface beyond `c.Next()`. Recovery middleware catches anything from `c.Next()`. |
| R5 | Migrations preflight couples startup to the `schema_migrations` table managed by golang-migrate. | Low | The table is part of golang-migrate's stable contract; treat "table missing" as warn-only. |
| R6 | Swagger annotations may reference deferred routes. | Low | Accept phantom routes for Phase 3. File a cleanup task for Phase 4. |

---

## Judgment calls (ambiguity in the design doc, resolved here)

- **Judgment A — face-scan verifier factory.** The design doc says `faceVerif := auth.NewFaceScanVerifier(cfg)`. That function does NOT exist; only `&auth.StubVerifier{}` does. **Decision:** instantiate `&auth.StubVerifier{}` directly in `main.go` for Phase 3. If the design intent was a switch on `cfg.FaceScan.Provider`, that's Phase 4 work — there's no second implementation to switch to.
- **Judgment B — discovery UserRepository adapter vs satisfying user.PGRepository directly.** The design said "Go's structural interface satisfaction will accept them, provided the methods line up." `user.PGRepository` has no `FindUserByID` returning `*discovery.UserProfile`. **Decision:** write the inline adapter in `main.go`. If `user.PGRepository` has a method returning `*user.User`, the adapter projects it into `*discovery.UserProfile`. Treat this as a 6-line adapter, not a refactor of either domain.
- **Judgment C — MatchNotifier behavior.** The design implied `*match.PGRepository` would satisfy `MatchNotifier`. It doesn't. **Decision:** Phase 3 `matchNotifierAdapter.NotifyMatch` is a logging no-op. Real push notification on match is Phase 4 (requires hooking pusher tokens into matched users). The match record itself is still created by `discovery.Service.Swipe` via `DiscoveryRepository`, so the user-visible feature degrades only in "did they get a push" — fine for now.
- **Judgment D — upgrade ↔ coach/nutritionist profile adapters.** The design said pass `*coach.PGRepository` directly. Types differ (`coach.CoachProfile` vs `upgrade.CoachProfile`). **Decision:** field-copying adapters as shown.
- **Judgment E — upgrade.UserRepository source.** The interface wants `*auth.User`. Both `auth.PGRepository` and `user.PGRepository` work in principle. **Decision:** wrap `auth.PGRepository` since `auth.User` is its domain type. @forge verifies it exposes both `FindByID` and `Update` with the right signature; if not, add them in `auth/repository.go` (out-of-scope) or write a tiny adapter.
- **Judgment F — coach.UserRepository source.** Coach service wants `FindByID(ctx, uuid) (UserInfo, error)`. `user.PGRepository` returns `*user.User`, not `coach.UserInfo`. **Decision:** another 6-line projection adapter (`coachUserAdapter`). Same pattern as `discoveryUserAdapter`.
- **Judgment G — `server.Options.JWT` field.** The design suggests adding `JWT auth.TokenVerifier` to `Options`. **Decision:** SKIP the Options change. `wireRoutes` already receives `jwt *auth.JWTService` directly from main.go, so the server shell stays unchanged. Smaller diff.
- **Judgment H — moderation typo fix.** Design says fix `/blocks:userId` at handler.go:26. **The file on disk currently reads `/blocks/:userId` (correct).** Decision: re-verify before editing; if the typo is genuinely present at implementation time, fix; otherwise leave alone.

---

## Handoff to Forge

### Implementation order (sequential commits, each green build)

1. **Commit 1 — pre-flight cleanups.** M3 (auth handler split + drop dead line), M4 (upgrade handler split + drop dead line), M5 (discovery drop dead line), M6 (moderation: verify typo, drop dead line). No wiring yet. **Verify:** `go build ./...` and `go vet ./...` clean.
2. **Commit 2 — server middleware + readyz.** C1 (new `request_logger.go`), M2 (server.go middleware swap + readyz trim). **Verify:** start app standalone, `curl /healthz` 200, `curl /readyz` 200, logs are JSON.
3. **Commit 3 — composition root.** M1 (full `main.go` rewrite including all adapters). **Verify:** `go build ./...` clean, app starts under `docker compose up --build`, signup curl returns 201.
4. **Commit 4 — migrations preflight.** Add the gorm `.Raw` probe in main.go between db.New and storage.New. **Verify:** restart with manually-set `dirty=true` → fatal startup; clean → normal startup.
5. **Commit 5 — swagger regeneration.** Run `swag init`, commit `docs/docs.go`, `docs/swagger.json`, `docs/swagger.yaml`. **Verify:** UI lists 9 wired domains.
6. **Commit 6 — full compose verification.** Run the checklist end-to-end. Hand off to @trace.

Each commit is revert-safe. If commit N fails verification, revert it and re-plan; commit N-1's state is always runnable.

### What @forge MUST verify before each commit

- `go build ./...` exit 0
- `go vet ./...` exit 0
- For commits 2+: `docker compose up --build` succeeds and `curl /healthz` returns 200

### What @forge MUST NOT do

- Add unit tests. Verification is curl-via-@trace.
- Touch `chat`, `nutritionist` (beyond the repository constructor needed for upgrade), `admin`, `booking`, `notification`, `subscription`.
- Refactor any domain handler beyond the auth/upgrade Register splits.
- Add new exported interfaces or new packages.
- Modify `server.Options` (Judgment G).
- Gold-plate the slog middleware beyond the ~30 lines shown.

End of spec.
