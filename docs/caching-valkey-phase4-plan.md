# Caching — Valkey Phase 4: Distributed Rate Limiting + Cross-Instance Idempotency — Implementation Plan

Status: ready for Forge
Author: Quill
Design source: `docs/caching-valkey-phase4-design.md` (approved, do not redesign)
Module: `github.com/pairly/fit-backend`

---

## Design-doc guesses corrected by reading the source

The following discrepancies were found by reading every file named in the brief. Use these
over anything stated in the design doc or the request brief where they differ.

**D1. `auth.NewService` real signature (9 params, no `cache` yet).**
The design doc shows `func NewService(repo, jwt, supabase, cfg, faceVerif, emailer, fbVerif, outbox, cache)`.
The real signature at `internal/auth/service.go:58` is:
```go
func NewService(
    repo AuthRepository,
    jwt *JWTService,
    supabase *SupabaseJWTService,
    cfg *config.Config,
    faceVerif Verifier,
    emailer email.Emailer,
    fbVerif FirebaseVerifier,
    outbox OutboxEnqueuer,
    db *gorm.DB,
) *Service
```
There is no `cache` param yet. `db` is the 9th param (passed so outbox enqueue has a real
transaction). Phase 4 adds `cache cache.Cache` as the 10th and final param.

**D2. `auth.Service` struct has no `cache` field yet.**
The struct at `service.go:45-55` has 8 fields. Phase 4 adds `cache cache.Cache`.

**D3. `sha256Hash` already exists in `internal/auth/service.go:487`.**
It is package-private and is `func sha256Hash(s string) string { h := sha256.Sum256([]byte(s)); return fmt.Sprintf("%x", h) }`.
The new `sha256Prefix` helper for email truncation must NOT re-implement the same logic
from scratch; it should call `sha256Hash` and slice the result to 16 chars.

**D4. `notification.NewService` real signature (5 params, no cache yet).**
The design doc shows 7 params. The real signature at `internal/notification/service.go:32` is:
```go
func NewService(
    repo Repository,
    pusher push.Pusher,
    presence PresenceChecker,
    idCache *MessageIDCache,
    log *slog.Logger,
) *Service
```
Phase 4 adds `cache cache.Cache` as 6th param and `cfg *config.Config` as 7th param.

**D5. `notification.Service` struct has no `cache` or `cfg` fields yet.**
The struct at `service.go:21-27` has 5 fields. Phase 4 adds `cache` and `cfg`.

**D6. `HandleNewMessageWebhook` exact line ranges (from disk, not design doc).**
- Step 1 idempotency guard: L157-160 (`s.idCache.Contains` check + early return).
- `s.idCache.Add` after presence-skip: L173.
- `s.idCache.Add` after last-seen-skip: L189.
- `s.idCache.Add` after no-tokens: L214.
- `s.idCache.Add` after FCM dispatch: L231.
These are the 4 `Add` lines that get deleted under claim-at-Step-1 semantics.

**D7. Auth test files construct `*Service` directly by struct literal, not via `NewService`.**
Both `testService` in `email_otp_test.go:259` and `buildTestSvc` in `handler_otp_test.go:34`
do `return &Service{repo: repo, jwt: jwtSvc, cfg: cfg, emailer: emailer, fbVerif: fbVerif}`.
Adding `cache cache.Cache` to the struct adds a **zero-value field** to each, which compiles
without change. However, Phase 4 new tests that exercise the rate-limit path MUST explicitly
set `cache: cachetest.NewFakeCache()` (or `cachetest.ErrCache{}`) on the struct literal.
The existing tests (`email_otp_test.go`, `handler_otp_test.go`) need no edits; they leave
`cache` nil, which means `RateLimitAllow` is never called (no email passed through
`issueOTPAndToken` for those that call it directly, OR the nil check in the guard is safe
because `nil.RateLimitAllow` would panic — **this is a risk: see risks section**).

**D8. Notification tests construct `*Service` directly by struct literal.**
`buildWebhookSvc` in `webhook_test.go:191-202` does:
```go
return &Service{repo: repo, pusher: pusher, presence: presence, idCache: idCache, log: log}
```
Adding `cache` and `cfg` fields to the struct is zero-value-safe only if `seenOrMark`
guards against `s.cache == nil`. The design does not show a nil guard. **Forge must add a
nil guard to `seenOrMark`** (if `s.cache == nil`, go straight to in-memory fallback) OR
update `buildWebhookSvc` to pass `cachetest.ErrCache{}`. Updating `buildWebhookSvc` is
simpler and cleaner — see Group F.

**D9. `cacheClient` variable name in `cmd/api/main.go` is exactly `cacheClient` (L145).**
`cacheClient, err := cache.New(cfg.Cache.ValkeyURL, slogger, cfg.Cache.OpTimeout)`. The
design doc guessed this correctly.

**D10. `notification.NewService` call site is at `main.go:170`.**
`notifSvc := notification.NewService(notificationRepo, pusher, supabaseClient, idCache, slogger)`
This is the line to update.

**D11. `auth.NewService` call site is at `main.go:184`.**
`authSvc := auth.NewService(authRepo, jwt, supabaseJWT, cfg, faceVerif, emailer, fbVerif, outboxSvc, database)`
This is the line to update.

**D12. `getDurationEnv` does NOT exist in `config.go`.**
The existing helpers are `getEnv` (L269), `getBoolEnv` (L276), and `getIntEnv` (L288).
There is no `getDurationEnv`. The existing `Cache` block duration fields (`OpTimeout`,
`ProfileTTL`, etc.) use `time.ParseDuration(getEnv(...))` with inline `err` checks and
`return nil, fmt.Errorf(...)` on failure. The `RateLimit` block must follow the **exact
same pattern** for duration fields (no new helper). Integer fields use `getIntEnv` as-is.

**D13. The `Cache` interface and all its Phase 1-3 implementations are already complete and
shipped.** `cache.go` ends at L401 with `NoopCache.CountersExist`. `cachetest.go` ends at
L212 with `ErrCache.CountersExist`. There is nothing to add for Phase 1-3 — these files
only receive the two new Phase 4 methods (`RateLimitAllow`, `SeenOnce`).

**D14. `issueOTPAndToken` starts at L36 of `email_otp.go`.**
The per-email rate-limit check must be inserted **before** `s.repo.ConsumeAllUserEmailOTPs`
(the first existing line, L37). The full function starts at L36; the first executable line
is L37.

**D15. `middleware` package currently has no import of `cache`.**
`rate_limit.go` imports only `net/http`, `sync`, `time`, and `github.com/gin-gonic/gin`.
The new `AuthRateLimit` signature adds a `cache.Cache` param, requiring a new import of
`github.com/pairly/fit-backend/internal/platform/cache`. No import cycle: `cache` is
`internal/platform/cache`; `middleware` is `internal/middleware`. Neither imports the other
today.

---

## Group A — Config

### A1. Add `RateLimit` nested struct to `Config`

**File:** `internal/config/config.go`

**Where:** After the `Cache struct { ... }` block (which ends at L107, closing `}`), before
the closing `}` of the `Config` struct (L108).

**Add:**
```go
    RateLimit struct {
        IPLimit        int           // RL_IP_LIMIT; default 10
        IPWindow       time.Duration // RL_IP_WINDOW; default 60s
        OTPEmailLimit  int           // RL_OTP_EMAIL_LIMIT; default 5
        OTPEmailWindow time.Duration // RL_OTP_EMAIL_WINDOW; default 10m
        NotifSeenTTL   time.Duration // RL_NOTIF_SEEN_TTL; default 24h
    }
```

**Acceptance:** The Config struct compiles. `cfg.RateLimit.IPLimit` is accessible.

---

### A2. Wire `RateLimit` fields in `Load()`

**File:** `internal/config/config.go`

**Where:** After the `cfg.Cache.EntitlementTTL` block (which ends at L264), before
`return cfg, nil` (L266).

**Add:** (mirror the exact pattern used for `Cache` duration fields — `time.ParseDuration`
on `getEnv`, with a `return nil, fmt.Errorf(...)` on parse failure)

```go
    cfg.RateLimit.IPLimit = getIntEnv("RL_IP_LIMIT", 10)
    rlIPWindow, err := time.ParseDuration(getEnv("RL_IP_WINDOW", "60s"))
    if err != nil {
        return nil, fmt.Errorf("invalid RL_IP_WINDOW: %w", err)
    }
    cfg.RateLimit.IPWindow = rlIPWindow

    cfg.RateLimit.OTPEmailLimit = getIntEnv("RL_OTP_EMAIL_LIMIT", 5)
    rlOTPEmailWindow, err := time.ParseDuration(getEnv("RL_OTP_EMAIL_WINDOW", "10m"))
    if err != nil {
        return nil, fmt.Errorf("invalid RL_OTP_EMAIL_WINDOW: %w", err)
    }
    cfg.RateLimit.OTPEmailWindow = rlOTPEmailWindow

    notifSeenTTL, err := time.ParseDuration(getEnv("RL_NOTIF_SEEN_TTL", "24h"))
    if err != nil {
        return nil, fmt.Errorf("invalid RL_NOTIF_SEEN_TTL: %w", err)
    }
    cfg.RateLimit.NotifSeenTTL = notifSeenTTL
```

**Pattern note:** Each duration block re-uses the variable name `err` with `:=` assignment
after the first block, since the first `err` from the cache block is already declared above.
Match the existing style exactly: all subsequent duration blocks use `err =` (plain
assignment), not `:=`. Verify by checking how `cacheFeedTTL` and `cacheCatalogTTL` are
declared in the existing block (they re-assign `err`).

**Acceptance:** `go build ./internal/config/...` passes. `config.Load()` returns a non-nil
`RateLimit` struct with correct defaults when env vars are unset.

---

## Group B — Cache interface + `valkeyCache` + `NoopCache`

### B1. Add `rlScript` Lua constant

**File:** `internal/platform/cache/cache.go`

**Where:** After `quotaScript` const block (which ends at L57, the closing backtick), before
the `// Cache is the minimal interface` comment (L59).

**Add:**
```go
// rlScript is the atomic fixed-window rate-limit Lua script.
// KEYS[1] = counter key
// ARGV[1] = limit (int string)
// ARGV[2] = window seconds (int string); EXPIRE is set only on first INCR
// Returns {allowed(0|1), count_after}.
const rlScript = `
local n = tonumber(redis.call('INCR', KEYS[1]))
if n == 1 then redis.call('EXPIRE', KEYS[1], tonumber(ARGV[2])) end
if n > tonumber(ARGV[1]) then return {0, n} end
return {1, n}
`
```

**Acceptance:** Package compiles. Script constant is accessible to `valkeyCache.RateLimitAllow`.

---

### B2. Add `RateLimitAllow` and `SeenOnce` to the `Cache` interface

**File:** `internal/platform/cache/cache.go`

**Where:** After `CountersExist` declaration (L97), before the closing `}` of the `Cache`
interface (L98).

**Add:**
```go
    // RateLimitAllow atomically increments a fixed-window counter.
    //   allowed=true,  ok=true  → request is within limit; allow.
    //   allowed=false, ok=true  → limit exceeded; deny.
    //   allowed=false, ok=false → Valkey unreachable; caller falls back to in-memory limiter.
    RateLimitAllow(ctx context.Context, key string, limit int, window time.Duration) (allowed bool, ok bool, err error)

    // SeenOnce atomically records key as first-seen via SET NX EX.
    //   firstSeen=true,  ok=true  → first occurrence; caller should process.
    //   firstSeen=false, ok=true  → duplicate; caller should skip.
    //   firstSeen=false, ok=false → Valkey unreachable; caller falls back to in-memory dedup.
    SeenOnce(ctx context.Context, key string, ttl time.Duration) (firstSeen bool, ok bool, err error)
```

**Acceptance:** `var _ Cache = (*valkeyCache)(nil)` (L101) and `var _ Cache = (*NoopCache)(nil)` (L102)
will both fail to compile until B3 and B4 are complete. Do not run the build until all four
steps in Group B are done.

---

### B3. Implement `valkeyCache.RateLimitAllow` and `valkeyCache.SeenOnce`

**File:** `internal/platform/cache/cache.go`

**Where:** After `valkeyCache.CountersExist` (which ends at L367, closing `}`), before the
`// ---- NoopCache` comment (L369).

**Add:**

```go
func (c *valkeyCache) RateLimitAllow(
    ctx context.Context,
    key string,
    limit int,
    window time.Duration,
) (allowed bool, ok bool, err error) {
    opCtx, cancel := c.opCtx(ctx)
    defer cancel()

    windowSecs := strconv.FormatInt(int64(window.Seconds()), 10)

    cmd := c.client.B().Eval().
        Script(rlScript).
        Numkeys(1).
        Key(key).
        Arg(strconv.Itoa(limit), windowSecs).
        Build()

    result := c.client.Do(opCtx, cmd)
    if err := result.Error(); err != nil {
        c.log.WarnContext(ctx, "cache RateLimitAllow failed",
            slog.String("key", key), slog.Any("err", err))
        return false, false, err
    }

    vals, err := result.AsIntSlice()
    if err != nil {
        c.log.WarnContext(ctx, "cache RateLimitAllow decode failed",
            slog.String("key", key), slog.Any("err", err))
        return false, false, err
    }
    if len(vals) != 2 {
        c.log.WarnContext(ctx, "cache RateLimitAllow unexpected array length",
            slog.String("key", key), slog.Int("len", len(vals)))
        return false, false, fmt.Errorf("cache: unexpected RateLimitAllow result length %d", len(vals))
    }

    return vals[0] == 1, true, nil
}

func (c *valkeyCache) SeenOnce(
    ctx context.Context,
    key string,
    ttl time.Duration,
) (firstSeen bool, ok bool, err error) {
    opCtx, cancel := c.opCtx(ctx)
    defer cancel()

    cmd := c.client.B().Set().Key(key).Value("1").Nx().Ex(ttl).Build()
    result := c.client.Do(opCtx, cmd)
    if err := result.Error(); err != nil {
        if valkey.IsValkeyNil(err) {
            // NX conflict: key already exists → duplicate.
            return false, true, nil
        }
        c.log.WarnContext(ctx, "cache SeenOnce failed",
            slog.String("key", key), slog.Any("err", err))
        return false, false, err
    }
    // SET NX succeeded (returned OK) → first occurrence.
    return true, true, nil
}
```

**Pattern notes:**
- `RateLimitAllow`: mirrors `TryConsume` — `EVAL` via builder, `AsIntSlice()` decode,
  `WarnContext` on failure, returns `(false, false, err)` on any error.
- `SeenOnce`: mirrors `SeedCounters` builder chain — `.Value("1").Nx().Ex(ttl).Build()`
  (confirmed ship order from SeedCounters at L325-327). `valkey.IsValkeyNil` on the result
  means the key already existed (NX rejected the write) — that is `firstSeen=false, ok=true,
  nil` (not an error). Any other error is `false, false, err`.
- Both use `c.opCtx(ctx)` + `defer cancel()` as all other methods do.

**Acceptance:** `go build ./internal/platform/cache/...` passes (compile-time interface
checks satisfied).

---

### B4. Add `RateLimitAllow` and `SeenOnce` to `NoopCache`

**File:** `internal/platform/cache/cache.go`

**Where:** After `NoopCache.CountersExist` (L399-401), at the end of the file.

**Add:**
```go
func (n *NoopCache) RateLimitAllow(_ context.Context, _ string, _ int, _ time.Duration) (bool, bool, error) {
    return false, false, nil // ok=false → caller falls to in-memory limiter
}

func (n *NoopCache) SeenOnce(_ context.Context, _ string, _ time.Duration) (bool, bool, error) {
    return false, false, nil // ok=false → caller falls to in-memory MessageIDCache
}
```

**Acceptance:** `var _ Cache = (*NoopCache)(nil)` compiles. `go build ./...` passes.

---

## Group C — Cachetest doubles

### C1. Add `RateLimitAllow` to `FakeCache`

**File:** `internal/platform/cache/cachetest/cachetest.go`

**Where:** After `FakeCache.SetCounter` (which ends at L176), before the
`// ---- ErrCache` comment (L178). A `FakeCache` needs its own rate-limit counter
map, separate from the quota `counters` map, so tests can control both independently.

**New fields to add to `FakeCache` struct** (at the struct definition, L20-35, after the
`counters`/`countersMu` fields):
```go
    // rlCounters maps a rate-limit key → current count (for RateLimitAllow).
    rlCounters   map[string]int
    rlLimits     map[string]int
    rlMu         sync.Mutex
```

**Update `NewFakeCache`** to initialise both:
```go
func NewFakeCache() *FakeCache {
    return &FakeCache{
        store:      map[string][]byte{},
        Dels:       []string{},
        counters:   map[string]*int64{},
        rlCounters: map[string]int{},
        rlLimits:   map[string]int{},
    }
}
```

**Add the method** (after `SetCounter`):
```go
// RateLimitAllow performs an in-memory fixed-window rate-limit check.
// Returns ok=true always (fake is never "down").
// The window param is ignored (no TTL in the fake).
func (f *FakeCache) RateLimitAllow(_ context.Context, key string, limit int, _ time.Duration) (bool, bool, error) {
    f.rlMu.Lock()
    defer f.rlMu.Unlock()
    f.rlCounters[key]++
    f.rlLimits[key] = limit
    if f.rlCounters[key] > limit {
        return false, true, nil
    }
    return true, true, nil
}
```

**Acceptance:** `go build ./internal/platform/cache/...` passes. `FakeCache` satisfies
`cache.Cache`.

---

### C2. Add `SeenOnce` to `FakeCache`

**File:** `internal/platform/cache/cachetest/cachetest.go`

**New fields to add to `FakeCache` struct** (after the `rlCounters`/`rlLimits`/`rlMu` fields
added in C1):
```go
    // seenKeys tracks keys passed to SeenOnce (for cross-instance dedup tests).
    seenKeys map[string]struct{}
    seenMu   sync.Mutex
```

**Update `NewFakeCache`** to initialise `seenKeys`:
```go
seenKeys: map[string]struct{}{},
```

**Add the method** (after `RateLimitAllow`):
```go
// SeenOnce atomically records key as first-seen in the in-memory set.
// Returns ok=true always. TTL param is ignored.
func (f *FakeCache) SeenOnce(_ context.Context, key string, _ time.Duration) (bool, bool, error) {
    f.seenMu.Lock()
    defer f.seenMu.Unlock()
    if _, exists := f.seenKeys[key]; exists {
        return false, true, nil
    }
    f.seenKeys[key] = struct{}{}
    return true, true, nil
}
```

**Acceptance:** Package compiles. `FakeCache` satisfies `cache.Cache`.

---

### C3. Add `RateLimitAllow` and `SeenOnce` to `ErrCache`

**File:** `internal/platform/cache/cachetest/cachetest.go`

**Where:** After `ErrCache.CountersExist` (L210-212), at the end of the file.

**Add:**
```go
func (e *ErrCache) RateLimitAllow(_ context.Context, _ string, _ int, _ time.Duration) (bool, bool, error) {
    return false, false, nil // ok=false = Valkey-down signal; caller falls to in-memory limiter
}

func (e *ErrCache) SeenOnce(_ context.Context, _ string, _ time.Duration) (bool, bool, error) {
    return false, false, nil // ok=false = Valkey-down signal; caller falls to in-memory MessageIDCache
}
```

**Acceptance:** `go build ./internal/platform/cache/...` passes. Both compile-time interface
checks satisfied.

---

## Group D — Middleware

### D1. Update `AuthRateLimit` to accept `cache.Cache`, limit, and window

**File:** `internal/middleware/rate_limit.go`

**Change 1 — add import** (add to existing import block):
```go
"github.com/pairly/fit-backend/internal/platform/cache"
```

**Change 2 — replace `AuthRateLimit` function** (L60-75 is the entire current function).
Replace:
```go
func AuthRateLimit() gin.HandlerFunc {
    rl := newRateLimiter(10, time.Minute)
    return func(c *gin.Context) {
        ip := c.ClientIP()
        if !rl.allow(ip) {
            c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{
                "error": gin.H{
                    "code":    "rate_limited",
                    "message": "too many requests, please try again later",
                },
            })
            return
        }
        c.Next()
    }
}
```

With:
```go
// AuthRateLimit returns a Gin middleware enforcing per-IP rate limiting.
// c: used for distributed enforcement via Valkey; falls back to the in-memory
// limiter when Valkey returns ok=false (unreachable or NoopCache).
func AuthRateLimit(c cache.Cache, limit int, window time.Duration) gin.HandlerFunc {
    inMem := newRateLimiter(limit, window)
    return func(ctx *gin.Context) {
        ip := ctx.ClientIP()
        key := "pf:rl:auth:ip:" + ip
        allowed, ok, _ := c.RateLimitAllow(ctx.Request.Context(), key, limit, window)
        if !ok {
            // Valkey unavailable or NoopCache: fall back to per-instance in-memory limiter.
            allowed = inMem.allow(ip)
        }
        if !allowed {
            ctx.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{
                "error": gin.H{
                    "code":    "rate_limited",
                    "message": "too many requests, please try again later",
                },
            })
            return
        }
        ctx.Next()
    }
}
```

**Layered logic:**
- Valkey up (`ok=true`): `allowed` from Valkey is authoritative. In-memory limiter is not
  consulted.
- Valkey down (`ok=false`): in-memory limiter is the sole fallback. Effective limit becomes
  `limit × instances` (same as today — no regression).
- Valkey denied (`ok=true, allowed=false`): in-memory limiter is NOT consulted; deny is
  returned immediately.

**Acceptance:** `go build ./internal/middleware/...` passes. No import cycle (verified: cache
does not import middleware).

---

## Group E — Auth service

### E1. Add `cache cache.Cache` field and param to `auth.Service`

**File:** `internal/auth/service.go`

**Change 1 — add import** (add to existing import block):
```go
"github.com/pairly/fit-backend/internal/platform/cache"
```

**Change 2 — add `cache` field to `Service` struct** (after `db *gorm.DB` field at L54):
```go
    cache cache.Cache
```

**Change 3 — add `cache cache.Cache` param to `NewService`** (add as 10th param after
`db *gorm.DB` at L67):
```go
    cache cache.Cache,
```

**Change 4 — assign in the return block** (add after `db: db,` inside the `return &Service{...}`
at L69-79):
```go
    cache: cache,
```

**Acceptance:** `go build ./internal/auth/...` passes. Call site in `main.go` will fail until
Group G is complete.

---

### E2. Add `sha256Prefix` helper

**File:** `internal/auth/service.go`

**Where:** After `sha256Hash` (L487-490), before `stringPtr` (L492).

**Add:**
```go
// sha256Prefix returns the first 16 hex chars (8 bytes) of sha256(s).
// Used for email key hashing in rate-limit keys — never stores raw emails in Valkey.
func sha256Prefix(s string) string {
    return sha256Hash(s)[:16]
}
```

**Note:** `sha256Hash` returns a full 64-hex-char string. Slicing `[:16]` is safe and gives
8 bytes of entropy (2^64 space), acceptable for this use case.

**Acceptance:** Package compiles. `sha256Prefix("test@example.com")` returns a 16-char hex string.

---

### E3. Add per-email rate limit check to `issueOTPAndToken`

**File:** `internal/auth/email_otp.go`

**Where:** At the top of `issueOTPAndToken`, **before** `s.repo.ConsumeAllUserEmailOTPs` (L37).
The function signature is at L36; insert after that line.

**Insert:**
```go
    // Per-email OTP rate limit (Valkey distributed, fail-open on Valkey-down).
    if user.Email != nil {
        key := "pf:rl:otp:email:" + sha256Prefix(*user.Email)
        allowed, ok, _ := s.cache.RateLimitAllow(ctx, key,
            s.cfg.RateLimit.OTPEmailLimit,
            s.cfg.RateLimit.OTPEmailWindow,
        )
        if ok && !allowed {
            return "", 0, ErrTooManyRequests
        }
        // ok=false (Valkey down) → proceed without per-email limit;
        // the existing per-OTP MaxAttempts guard remains active.
    }
```

**Guard note:** The guard is `ok && !allowed` — only deny when Valkey explicitly said no.
When `ok=false` (Valkey unreachable), proceed without the distributed limit.

**No new import needed:** `sha256Prefix` is in `internal/auth/service.go` (same package);
`ErrTooManyRequests` and `s.cfg.RateLimit` are already accessible.

**Acceptance:** `go build ./internal/auth/...` passes. Calling `issueOTPAndToken` on a user
whose email has hit the limit returns `ErrTooManyRequests`.

---

## Group F — Notification service

### F1. Add `cache` and `cfg` fields + params to `notification.Service`

**File:** `internal/notification/service.go`

**Change 1 — add imports** (add to existing import block):
```go
"github.com/pairly/fit-backend/internal/config"
"github.com/pairly/fit-backend/internal/platform/cache"
```

**Change 2 — add fields to `Service` struct** (after `idCache *MessageIDCache` at L25, before
`log *slog.Logger` at L26):
```go
    cache cache.Cache
    cfg   *config.Config
```

**Change 3 — add params to `NewService`** (add after `idCache *MessageIDCache` at L37, before
`log *slog.Logger` at L38):
```go
    cache cache.Cache,
    cfg   *config.Config,
```

**Change 4 — assign in return block** (add after `idCache: idCache,` inside `return &Service{...}`):
```go
    cache: cache,
    cfg:   cfg,
```

**Acceptance:** `go build ./internal/notification/...` passes (call site in main.go will
fail until Group G is complete).

---

### F2. Add `seenOrMark` helper to `notification.Service`

**File:** `internal/notification/service.go`

**Where:** After `notificationPayloadBytes` (which ends at L248), before `Notify` (L250).

**Add:**
```go
// seenOrMark claims a message ID atomically (SET NX EX via Valkey).
// Returns true if the message is a duplicate and should be skipped.
// Returns false if this is the first occurrence and the handler should proceed.
//
// Valkey available: SET NX EX is the authoritative claim.
// Valkey unavailable: falls back to the in-memory MessageIDCache.
func (s *Service) seenOrMark(ctx context.Context, id uuid.UUID) bool {
    if s.cache != nil {
        key := "pf:notif:seen:" + id.String()
        firstSeen, ok, _ := s.cache.SeenOnce(ctx, key, s.cfg.RateLimit.NotifSeenTTL)
        if ok {
            // Valkey answered authoritatively.
            if !firstSeen {
                return true // duplicate
            }
            // Also record in-memory so within-instance retries during a Valkey blip are caught.
            s.idCache.Add(id)
            return false // first seen
        }
        // ok=false: Valkey unreachable — fall through to in-memory fallback.
    }
    // In-memory fallback (also the path when cache is nil).
    if s.idCache.Contains(id) {
        return true
    }
    s.idCache.Add(id)
    return false
}
```

**Nil guard rationale (see D8):** Existing tests construct `*Service` by struct literal
without a `cache` field. The nil guard (`if s.cache != nil`) makes the existing tests safe
without requiring them to supply a cache. This is the simplest fix and avoids touching
every existing test helper. The only downside is a minor consistency gap: tests that
construct `Service` directly bypass the distributed path entirely. That is acceptable because
the distributed path is covered by the new Phase 4 tests.

**Acceptance:** Package compiles. `seenOrMark` is accessible within the package.

---

### F3. Replace Step-1 idempotency guard + delete 4 `idCache.Add` calls

**File:** `internal/notification/service.go`

**Change 1 — replace Step 1 guard** (L157-160). Replace:
```go
    // Step 1: idempotency — if message already processed, return 200 silently.
    if s.idCache.Contains(payload.MessageID) {
        s.log.Debug("webhook idempotency cache hit", "message_id", payload.MessageID)
        return nil
    }
```

With:
```go
    // Step 1: idempotency — claim atomically (Valkey SET NX EX, fall back to in-memory).
    // seenOrMark returns true if this is a duplicate; first occurrence proceeds.
    if s.seenOrMark(ctx, payload.MessageID) {
        s.log.Debug("webhook idempotency cache hit", "message_id", payload.MessageID)
        return nil
    }
```

**Change 2 — delete `s.idCache.Add(payload.MessageID)` after presence-skip** (L173).
Remove the entire line. The surrounding code becomes:
```go
    } else if present {
        s.log.Debug("recipient present, skipping FCM", "recipient_id", payload.RecipientID)
        return nil
    }
```

**Change 3 — delete `s.idCache.Add(payload.MessageID)` after last-seen-skip** (L189).
Remove the entire line. The surrounding code becomes:
```go
    } else if !lastSeen.IsZero() && time.Since(lastSeen) < 90*time.Second {
        s.log.Debug("recipient recently active, skipping FCM", ...)
        return nil
    }
```

**Change 4 — delete `s.idCache.Add(payload.MessageID)` after no-tokens** (L214).
Remove the entire line. The surrounding code becomes:
```go
    if len(tokens) == 0 {
        s.log.Debug("recipient has no device tokens, skipping FCM", "recipient_id", payload.RecipientID)
        return nil
    }
```

**Change 5 — delete `s.idCache.Add(payload.MessageID)` after FCM dispatch** (L231).
Remove the entire line (and the comment on L230 referencing the old rationale):
```go
    // Mark as processed AFTER dispatch attempt to reduce duplicate-push window.
    s.idCache.Add(payload.MessageID)
```
Both lines (L230 comment + L231 Add) are removed.

**Rationale for all 4 deletions:** Under claim-at-Step-1 semantics, `seenOrMark` at Step 1
atomically claims the message ID (either in Valkey or in-memory). Every downstream branch
(presence-skip, last-seen-skip, no-tokens, dispatch) simply returns; the claim was already
made. Re-adding `idCache.Add` in downstream branches would be redundant and, in the Valkey
path, impossible (the key already exists in Valkey by definition).

**Acceptance:** `go build ./internal/notification/...` passes. All existing webhook tests
still pass (see test plan).

---

## Group G — `cmd/api/main.go` wiring

### G1. Update three call sites

**File:** `cmd/api/main.go`

**Change 1 — `notifSvc` (L170)**. Replace:
```go
notifSvc := notification.NewService(notificationRepo, pusher, supabaseClient, idCache, slogger)
```
With:
```go
notifSvc := notification.NewService(notificationRepo, pusher, supabaseClient, idCache, cacheClient, cfg, slogger)
```

**Change 2 — `authSvc` (L184)**. Replace:
```go
authSvc := auth.NewService(authRepo, jwt, supabaseJWT, cfg, faceVerif, emailer, fbVerif, outboxSvc, database)
```
With:
```go
authSvc := auth.NewService(authRepo, jwt, supabaseJWT, cfg, faceVerif, emailer, fbVerif, outboxSvc, database, cacheClient)
```

**Change 3 — `AuthRateLimit` call site at `wireRoutes` L277**. Replace:
```go
authPublic := rg.Group("", middleware.AuthRateLimit())
```
With:
```go
authPublic := rg.Group("", middleware.AuthRateLimit(cacheClient, cfg.RateLimit.IPLimit, cfg.RateLimit.IPWindow))
```

**Note:** `wireRoutes` does not have `cacheClient` or `cfg` in scope — they are local to
`main()`. The call at L226 passes handler values into `wireRoutes`. Forge must check whether
`wireRoutes` needs `cacheClient` and `cfg` threaded in, OR whether the `AuthRateLimit` call
can be moved outside `wireRoutes` (constructing the middleware in `main()` and passing it in
as a `gin.HandlerFunc` param). **Recommended approach:** construct the middleware in `main()`
before calling `wireRoutes`, then pass it as a `gin.HandlerFunc` parameter. This keeps
`wireRoutes` free of cache/config dependencies. If Forge prefers to thread `cacheClient` and
`cfg` into `wireRoutes`, both are acceptable — just pick one and do not leave the call site
in an ambiguous state.

**Acceptance:** `go build ./cmd/api/...` passes. `go build ./...` passes.

---

## Group H — Tests

### H1. New unit tests: rate-limit middleware (`internal/middleware/rate_limit_test.go`)

**File:** `internal/middleware/rate_limit_test.go` (NEW FILE)

**Tests to add:**

```
TestAuthRateLimit_AllowUnderLimit
    - Use cachetest.NewFakeCache(), limit=3, window=time.Minute.
    - Send 3 requests from same IP → all 200.
    - Assert no HTTP 429.

TestAuthRateLimit_DenyOverLimit
    - Same setup. 4th request → 429.

TestAuthRateLimit_FailOpen_ErrCache
    - Use &cachetest.ErrCache{}, limit=2, window=time.Minute.
    - ErrCache.RateLimitAllow returns ok=false; middleware falls to in-memory.
    - Send 2 requests → 200. 3rd → 429 (in-memory limit=2 kicks in).
    - Assert: in-memory limiter is the enforcer, not Valkey (since ok=false always).

TestAuthRateLimit_ValkeyDeny_SkipsInMemory
    - Need a fake that returns (false, true, nil) for every call.
    - Add a tiny inline struct or extend FakeCache with a forced-deny mode for this test.
    - First request → 429 (Valkey says denied; in-memory is not consulted).
```

**Import needed:** `"github.com/pairly/fit-backend/internal/platform/cache/cachetest"`

---

### H2. New unit tests: per-email OTP rate limit (`internal/auth/rate_limit_test.go`)

**File:** `internal/auth/rate_limit_test.go` (NEW FILE, `package auth`)

**Tests to add:**

```
TestIssueOTPAndToken_EmailRateLimit_AllowUnderLimit
    - Use cachetest.NewFakeCache() for s.cache.
    - Set cfg.RateLimit.OTPEmailLimit=5, OTPEmailWindow=10m.
    - Call issueOTPAndToken 5 times for same email → all succeed (no ErrTooManyRequests).

TestIssueOTPAndToken_EmailRateLimit_DenyOnSixth
    - Call issueOTPAndToken 6 times for same email → 6th returns ErrTooManyRequests.

TestIssueOTPAndToken_EmailRateLimit_KeyUsesSHA256Prefix
    - Inject a custom FakeCache or spy that records keys.
    - Call issueOTPAndToken once for "test@example.com".
    - Assert the key seen by RateLimitAllow starts with "pf:rl:otp:email:" and
      does NOT contain "test@example.com" (raw email not in key).
    - Assert key length suffix is 16 hex chars.

TestIssueOTPAndToken_ErrCache_FailOpen
    - Use &cachetest.ErrCache{} for s.cache.
    - Call issueOTPAndToken → no ErrTooManyRequests (ok=false → proceed).

TestIssueOTPAndToken_NilEmail_SkipsRateLimit
    - User with nil Email (phone-only user) → no cache call, no error.
```

**Helper note:** Tests in `package auth` can construct `*Service` by struct literal:
```go
svc := &Service{
    repo:    repo,
    jwt:     jwtSvc,
    cfg:     cfg,
    emailer: &fakeEmailer{},
    fbVerif: &fakeFirebaseVerifier{},
    cache:   cachetest.NewFakeCache(),
}
```

---

### H3. New unit tests: `SeenOnce` and `seenOrMark` (`internal/notification/seen_test.go`)

**File:** `internal/notification/seen_test.go` (NEW FILE, `package notification`)

**Tests to add:**

```
TestSeenOrMark_FirstSeen_FakeCache
    - Construct Service with cachetest.NewFakeCache() and a real idCache.
    - Call seenOrMark(ctx, id) → returns false (first seen, should proceed).
    - Call again same id → returns true (duplicate, should skip).

TestSeenOrMark_ErrCache_FallsToInMemory
    - Construct Service with &cachetest.ErrCache{} and a real idCache.
    - Call seenOrMark(ctx, id) → ok=false → in-memory fallback.
    - First call: idCache.Contains=false → Add called → returns false.
    - Second call: idCache.Contains=true → returns true.

TestSeenOrMark_NilCache_FallsToInMemory
    - Construct Service with cache=nil (exercises the nil guard in seenOrMark).
    - Same assertions as ErrCache path above.
```

**Note on `cfg`:** Tests in `package notification` that use `seenOrMark` need a non-nil
`cfg.RateLimit.NotifSeenTTL`. Construct a minimal `*config.Config` inline:
```go
cfg := &config.Config{}
cfg.RateLimit.NotifSeenTTL = 24 * time.Hour
```

---

### H4. Regression: existing webhook tests must still pass after F3

**File:** `internal/notification/webhook_test.go`

**No changes needed to the test file itself.** The existing tests use `buildWebhookSvc`,
which constructs `*Service` by struct literal without `cache` or `cfg`. After Group F1,
these fields default to `nil`. The nil guard in `seenOrMark` (Group F2) routes to in-memory
when `s.cache == nil`, so idempotency behaviour is unchanged. The tests that check
idempotency (`TestHandleWebhook_IdempotentReplay`) continue to work because `seenOrMark`
still calls `s.idCache.Contains` + `s.idCache.Add` on the fallback path.

**However:** `buildWebhookSvc` must be updated so that `cfg` is not nil (required because
`seenOrMark` dereferences `s.cfg.RateLimit.NotifSeenTTL` when `s.cache != nil`, but when
`s.cache == nil` the nil guard short-circuits before touching `cfg`). Therefore no update
is required to `buildWebhookSvc` — the nil guard on `s.cache` protects `s.cfg` from
ever being accessed when both are nil.

**Forge must run these tests explicitly:**
- `TestHandleWebhook_IdempotentReplay`
- `TestHandleWebhook_PresenceTrue_SkipFCM`
- `TestHandleWebhook_LastSeenRecent_SkipFCM`
- `TestHandleWebhook_NoTokens_SkipFCM`
- `TestHandleWebhook_Dispatch`
- `TestHandleWebhook_PresenceError_FailOpen`
- `TestHandleWebhook_FeedRowWrittenBeforeTokenCheck`

All must pass unchanged.

---

### H5. Integration tests: distributed counter + SET-NX dedup race

**File:** `internal/platform/cache/cache_integration_test.go`

**Where:** Append after `TestCountersExist_WarmAndCold` (which ends at L177).

**Add:**

```go
// TestRateLimitAllow_DistributedCounter verifies distributed enforcement:
// N concurrent goroutines over a limit of L → exactly L are allowed, N-L denied.
func TestRateLimitAllow_DistributedCounter(t *testing.T) {
    c := newIntegrationCache(t)
    key := "pf:test:rl:" + uuid.New().String()
    const limit = 5
    const total = 10
    window := 60 * time.Second

    var mu sync.Mutex
    var allowed, denied int
    var wg sync.WaitGroup
    wg.Add(total)
    for i := 0; i < total; i++ {
        go func() {
            defer wg.Done()
            a, ok, err := c.RateLimitAllow(context.Background(), key, limit, window)
            require.NoError(t, err)
            assert.True(t, ok)
            mu.Lock()
            if a {
                allowed++
            } else {
                denied++
            }
            mu.Unlock()
        }()
    }
    wg.Wait()

    assert.Equal(t, limit, allowed, "exactly limit goroutines must be allowed")
    assert.Equal(t, total-limit, denied, "exactly total-limit goroutines must be denied")
}

// TestRateLimitAllow_WindowReset verifies that after TTL expiry the counter resets.
// Uses a 1-second window; sleeps 2s to ensure expiry.
func TestRateLimitAllow_WindowReset(t *testing.T) {
    if testing.Short() {
        t.Skip("skipping TTL-expiry test in short mode")
    }
    c := newIntegrationCache(t)
    key := "pf:test:rl:reset:" + uuid.New().String()
    window := 1 * time.Second

    a1, ok1, err := c.RateLimitAllow(context.Background(), key, 1, window)
    require.NoError(t, err)
    assert.True(t, ok1)
    assert.True(t, a1, "first call must be allowed")

    a2, ok2, _ := c.RateLimitAllow(context.Background(), key, 1, window)
    assert.True(t, ok2)
    assert.False(t, a2, "second call within window must be denied")

    time.Sleep(2 * time.Second) // wait for window TTL to expire

    a3, ok3, err := c.RateLimitAllow(context.Background(), key, 1, window)
    require.NoError(t, err)
    assert.True(t, ok3)
    assert.True(t, a3, "first call after window reset must be allowed")
}

// TestSeenOnce_FirstAndDuplicate verifies SET-NX semantics on a real Valkey.
func TestSeenOnce_FirstAndDuplicate(t *testing.T) {
    c := newIntegrationCache(t)
    key := "pf:test:seen:" + uuid.New().String()
    ttl := 60 * time.Second

    firstSeen, ok, err := c.SeenOnce(context.Background(), key, ttl)
    require.NoError(t, err)
    assert.True(t, ok)
    assert.True(t, firstSeen, "first call must return firstSeen=true")

    firstSeen2, ok2, err2 := c.SeenOnce(context.Background(), key, ttl)
    require.NoError(t, err2)
    assert.True(t, ok2)
    assert.False(t, firstSeen2, "second call same key must return firstSeen=false")
}

// TestSeenOnce_ConcurrentRace verifies that exactly one goroutine wins the SET NX race.
func TestSeenOnce_ConcurrentRace(t *testing.T) {
    c := newIntegrationCache(t)
    key := "pf:test:seen:race:" + uuid.New().String()
    ttl := 60 * time.Second

    const goroutines = 10
    var mu sync.Mutex
    var firstCount int
    var wg sync.WaitGroup
    wg.Add(goroutines)
    for i := 0; i < goroutines; i++ {
        go func() {
            defer wg.Done()
            fs, ok, err := c.SeenOnce(context.Background(), key, ttl)
            require.NoError(t, err)
            assert.True(t, ok)
            if fs {
                mu.Lock()
                firstCount++
                mu.Unlock()
            }
        }()
    }
    wg.Wait()

    assert.Equal(t, 1, firstCount, "exactly one goroutine must win the SET NX race")
}
```

**Acceptance:** `go test -tags integration -race ./internal/platform/cache/...` with
`VALKEY_URL` set passes all nine integration tests.

---

## Build / test gate checklist

Forge must run these in order after completing all groups:

1. `go build ./...`
   Must be clean. If it fails, check compile-time interface assertions for `valkeyCache`
   and `NoopCache` (B2-B4), then `FakeCache`/`ErrCache` (C1-C3), then `auth.Service` (E1),
   then `notification.Service` (F1), then the `main.go` call sites (G1).

2. `go vet ./...`
   Must be clean.

3. `go vet -tags integration ./internal/platform/cache/...`
   Must be clean (integration file uses `c.(*valkeyCache)` type assertion).

4. `go test ./internal/platform/cache/... ./internal/auth/... ./internal/notification/... ./internal/middleware/...`
   (without `VALKEY_URL` set — integration tests self-skip via `t.Skip`)
   All unit tests must pass. Key tests to verify explicitly:
   - `TestAuthRateLimit_AllowUnderLimit` (NEW)
   - `TestAuthRateLimit_DenyOverLimit` (NEW)
   - `TestAuthRateLimit_FailOpen_ErrCache` (NEW)
   - `TestIssueOTPAndToken_EmailRateLimit_DenyOnSixth` (NEW)
   - `TestIssueOTPAndToken_EmailRateLimit_KeyUsesSHA256Prefix` (NEW)
   - `TestIssueOTPAndToken_ErrCache_FailOpen` (NEW)
   - `TestSeenOrMark_FirstSeen_FakeCache` (NEW)
   - `TestSeenOrMark_ErrCache_FallsToInMemory` (NEW)
   - `TestHandleWebhook_IdempotentReplay` (REGRESSION — must still pass)
   - `TestHandleWebhook_PresenceTrue_SkipFCM` (REGRESSION — must still pass)
   - `TestHandleWebhook_LastSeenRecent_SkipFCM` (REGRESSION — must still pass)
   - `TestHandleWebhook_NoTokens_SkipFCM` (REGRESSION — must still pass)
   - `TestHandleWebhook_Dispatch` (REGRESSION — must still pass)
   - `TestHandleWebhook_PresenceError_FailOpen` (REGRESSION — must still pass)
   - `TestHandleWebhook_FeedRowWrittenBeforeTokenCheck` (REGRESSION — must still pass)

5. `go test ./...`
   Full suite must be green. This exercises all other packages (subscription, discovery,
   etc.) that depend on `cache.Cache` — any missed interface method will surface here.

6. With `docker compose up -d valkey` and `VALKEY_URL=redis://localhost:6379`:
   `go test -tags integration -race ./internal/platform/cache/...`
   All nine integration tests must pass, including the four new Phase 4 tests.

---

## DO NOT CHANGE

The following are explicitly out of scope for Phase 4. Forge must not touch them.

- `quotaScript` const — Phase 2 Lua script for quota counters. Do not modify.
- `valkeyCache.TryConsume` — Lua EVAL, `AsIntSlice()` decode, write logic. Do not modify.
- `valkeyCache.GetCounters` — `IsValkeyNil` miss-as-zero behaviour. Do not modify.
- `valkeyCache.SeedCounters` — `.Nx().Ex(ttl)` builder chain, NX semantics. Do not modify.
- `valkeyCache.CountersExist` — Phase 3, already shipped. Do not modify.
- `NoopCache.TryConsume`, `NoopCache.GetCounters`, `NoopCache.SeedCounters`,
  `NoopCache.CountersExist` — already shipped. Do not modify.
- `FakeCache.TryConsume`, `FakeCache.GetCounters`, `FakeCache.SeedCounters`,
  `FakeCache.CountersExist`, `FakeCache.SetCounter` — already shipped. Do not modify.
- `ErrCache.TryConsume`, `ErrCache.GetCounters`, `ErrCache.SeedCounters`,
  `ErrCache.CountersExist` — already shipped. Do not modify.
- The PG-gate fallback block in `subscription.TryConsumeQuota` — Phase 3. Do not modify.
- The Phase 3 `CountersExist` seed gate in `subscription.TryConsumeQuota`. Do not modify.
- The discovery/subscription quota path — no changes anywhere in `internal/discovery/`
  or `internal/subscription/`.
- The payment webhook at `cmd/api/main.go:283-285` — deliberately NOT rate-limited (HMAC-
  verified internally; provider retry storms must not be throttled). Do not add rate limiting.
- `notificationH.RegisterWebhook(webhookPublic)` at `wireRoutes:285` — same group as the
  payment webhook; must remain in the un-rate-limited group.
- `docker-compose.yml` / `docker-compose.override.yml` — already set to `volatile-ttl`.
- Any migration files — Phase 4 adds no schema changes.
- Any handler files — HTTP layer is untouched; only service/middleware/config/cache change.

---

## Files to change

| File | Change type | Group |
|------|-------------|-------|
| `internal/config/config.go` | Add `RateLimit` struct + 5 `Load()` wiring lines | A1, A2 |
| `internal/platform/cache/cache.go` | Add `rlScript` const; add `RateLimitAllow`+`SeenOnce` to interface; add `valkeyCache` impls; add `NoopCache` stubs | B1, B2, B3, B4 |
| `internal/platform/cache/cachetest/cachetest.go` | Add `rlCounters`/`seenKeys` fields to `FakeCache`; add `RateLimitAllow`+`SeenOnce` to `FakeCache` and `ErrCache` | C1, C2, C3 |
| `internal/middleware/rate_limit.go` | Add `cache` import; replace `AuthRateLimit()` with parameterized version | D1 |
| `internal/auth/service.go` | Add `cache` import; add `cache` field + param; add `sha256Prefix` helper | E1, E2 |
| `internal/auth/email_otp.go` | Insert per-email rate-limit guard at top of `issueOTPAndToken` | E3 |
| `internal/notification/service.go` | Add `config`+`cache` imports; add `cache`+`cfg` fields + params; add `seenOrMark`; replace Step-1 guard; delete 4 `idCache.Add` lines | F1, F2, F3 |
| `cmd/api/main.go` | Update 3 call sites: `notifSvc`, `authSvc`, `AuthRateLimit` | G1 |
| `internal/middleware/rate_limit_test.go` | NEW FILE — middleware unit tests | H1 |
| `internal/auth/rate_limit_test.go` | NEW FILE — per-email OTP rate-limit unit tests | H2 |
| `internal/notification/seen_test.go` | NEW FILE — `seenOrMark` unit tests | H3 |
| `internal/platform/cache/cache_integration_test.go` | Append 4 integration tests | H5 |

Total: 8 modified files, 3 new test files. No new production packages. No new dependencies.

---

## Risks / open questions

**R1. `testService`/`buildTestSvc` use struct literals, not `NewService`.**
Adding `cache cache.Cache` to the `Service` struct is backward-compatible (zero value = nil).
The nil guard in `seenOrMark` protects the notification path. For auth, the guard
`if user.Email != nil { ...; s.cache.RateLimitAllow(...) }` will panic if `s.cache` is nil
and `user.Email` is non-nil. All existing auth tests that call `issueOTPAndToken` with an
email-bearing user will panic unless `s.cache` is non-nil in those tests. **Action:** Forge
must add `cache: &cachetest.NoopCache{}` (or `cache: cachetest.ErrCache{}`) to
`testService` and `buildTestSvc` in `email_otp_test.go` and `handler_otp_test.go`.
Alternatively, add a nil guard in `issueOTPAndToken`: `if s.cache != nil && user.Email != nil`.
The nil-guard approach is safer; the explicit-cache-in-test approach is cleaner. Pick one.

**R2. `wireRoutes` does not have `cacheClient`/`cfg` in scope.**
Forge must decide whether to pass them as new params or construct `AuthRateLimit(...)` in
`main()` before calling `wireRoutes`. The plan recommends constructing in `main()` and
passing the resulting `gin.HandlerFunc` as a parameter — this requires changing
`wireRoutes`'s signature. Both approaches are valid; pick one and be consistent.

**R3. `getDurationEnv` absent from config.**
The plan specifies using `time.ParseDuration(getEnv(...))` inline (same as the existing
Cache block). Do not invent a helper — match the existing pattern exactly.

**R4. Integration test TTL-expiry test is slow.**
`TestRateLimitAllow_WindowReset` sleeps 2 seconds. It is guarded by `testing.Short()`.
Forge should ensure CI runs integration tests without `-short` when `VALKEY_URL` is set.

---

## Handoff to Forge

All 12 files are identified. All signatures are exact and verified from disk. Group order:
A → B → C → D/E/F in parallel (no inter-dependency) → G → H.

Start with Group A (config), then Group B (cache interface must compile before cachetest
can be updated in Group C). Groups D, E, F can proceed in parallel once B and C compile.
Group G (main.go wiring) last before tests.

The three most critical correctness points:
1. `seenOrMark` nil guard on `s.cache` (protects all existing notification tests).
2. Nil or ErrCache in `testService`/`buildTestSvc` in auth test helpers (protects existing auth tests from nil-pointer panic on `s.cache.RateLimitAllow`).
3. The 4 `idCache.Add` deletions in `HandleNewMessageWebhook` are all-or-nothing — omitting any one of them leaves a split-claim state where Step-1 claims via Valkey but a downstream branch re-claims via in-memory, causing subtle test failures.
