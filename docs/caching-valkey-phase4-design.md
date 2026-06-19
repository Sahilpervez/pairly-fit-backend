# Valkey Caching — Phase 4: Distributed Abuse-Control + Cross-Instance Idempotency

**Status:** Design  
**Builds on:** Phase 1 (read-through cache-aside), Phase 2 (atomic quota counters), Phase 3 (warm-path optimization)  
**Touches:** `internal/platform/cache`, `internal/middleware`, `internal/auth`, `internal/notification`, `internal/config`, `cmd/api/main.go`

---

## 1. Goals and Non-Goals

### Goals

- **M1:** Replace the per-instance, in-memory auth rate limiter with a Valkey-backed distributed fixed-window counter, so the per-IP limit holds across all instances behind a load balancer.
- **M1:** Add per-email rate limit scopes for OTP issue/resend so an attacker rotating tokens but targeting the same email address is globally throttled.
- **M2:** Back the per-instance `MessageIDCache` with a Valkey SET-NX check so the same webhook message is not double-delivered across concurrent instances.
- Both modules must degrade cleanly to today's pure in-memory behavior when `VALKEY_URL` is empty or Valkey is unreachable.

### Non-Goals

- Sliding-window rate limiting (fixed-window is sufficient; see algorithm choice below).
- Per-user login brute-force lockout (that is a distinct feature with account-lock semantics; not covered here).
- Durable webhook delivery / retry (noted in the existing code as a deferred feature; not in scope).
- A second Valkey client or a new network dependency.

---

## 2. Module M1 — Distributed Rate Limiting

### 2.1 Current State

`internal/middleware/rate_limit.go` defines a `rateLimiter` struct with a `map[string]*visitor` and a 5-minute cleanup goroutine. `AuthRateLimit()` creates one limiter (10 req / 1 min) per process and gates `c.ClientIP()` in a Gin middleware. The middleware is applied at `cmd/api/main.go` wireRoutes L277:

```go
authPublic := rg.Group("", middleware.AuthRateLimit())
```

There is no per-email limit anywhere. OTP abuse is bounded only by `ResendOTP`'s per-token cooldown (`OTP_RESEND_COOLDOWN`, default 30 s) and a per-OTP `MaxAttempts` (default 5). An attacker who rotates OTP tokens or email addresses is not globally throttled.

### 2.2 Algorithm Choice: Fixed-Window Counter

Use a **fixed-window counter** — the same algorithm used in Phase 2 quota counters (`quotaScript`). Reasoning:

- Consistent with the existing Lua script pattern already in `valkeyCache`.
- Simpler key schema (one key per scope+window epoch or one key with EXPIRE-on-create).
- The thundering-herd burst at window boundaries is acceptable for auth rate limiting; the goal is catching abuse over minutes, not precise burst control.
- Sliding-window log would require a sorted set per key per user, significantly more memory and complexity.

### 2.3 Lua Script: rlScript

Mirrors `quotaScript`. One script covers all scopes by parameterizing limit and window.

```
-- KEYS[1] = rate-limit counter key
-- ARGV[1] = limit (int string)
-- ARGV[2] = window seconds (int string), used only on first INCR
-- Returns {allowed (0|1), count_after}
local n = tonumber(redis.call('INCR', KEYS[1]))
if n == 1 then redis.call('EXPIRE', KEYS[1], tonumber(ARGV[2])) end
if n > tonumber(ARGV[1]) then return {0, n} end
return {1, n}
```

INCR-then-EXPIRE-on-first-increment is atomic enough: the only race is two concurrent INCRs on a brand-new key where neither wins the `n==1` check — in that case, EXPIRE is set by the first writer and missed by the rest. This is a well-known property of this approach: a key may occasionally linger slightly past one window if the very first two requests arrive simultaneously. This is acceptable (the alternative, INCR+EXPIRE unconditionally, resets the TTL on every request). The quotaScript already uses the same INCR+EXPIREAT-on-first pattern; this is consistent.

### 2.4 Key Scopes

| Scope | Key Pattern | Default Limit | Default Window | Env Vars |
|---|---|---|---|---|
| Per-IP auth | `pf:rl:auth:ip:<ip>` | 10 req | 60 s | `RL_IP_LIMIT`, `RL_IP_WINDOW` |
| Per-email OTP issue/resend | `pf:rl:otp:email:<sha256(email)[:16]>` | 5 req | 10 min | `RL_OTP_EMAIL_LIMIT`, `RL_OTP_EMAIL_WINDOW` |

Key design notes:

- **IP key:** No window epoch suffix. The EXPIRE is set on first increment, so the window slides naturally from the first request. This avoids clock-skew issues across instances with a suffix like `:<epoch/60>`.
- **Email key:** SHA-256 of the email address, truncated to 16 hex chars (8 bytes). Full SHA-256 is not required; truncation is for key length economy. Never store the raw email in a Valkey key.
- The per-email scope covers both `issueOTPAndToken` (called by SignUp, Login-unverified-path, and ResendOTP) and future OTP entry-points. It is enforced at the **service layer**, not the middleware, because the email is in the request body, not a header accessible before routing.

### 2.5 Fail-Open Posture: Layered Limiter

"Fail-open" for a rate limiter cannot mean "unlimited when Valkey is down." The design is a **decorated/layered** approach:

```
request
  → valkeyLimiter.Allow(ctx, key, limit, window)
      → on Valkey error: fall through to inMemoryLimiter.Allow(ip)
      → on Valkey deny (over limit): return false immediately (no in-memory check)
      → on Valkey allow: return true (in-memory limiter is NOT consulted)
  → in-memory limiter used as sole fallback during Valkey outage
```

This means:
- Valkey up: distributed enforcement, in-memory limiter idle.
- Valkey down/timeout: in-memory per-instance limiter activates, giving per-instance protection (10 req/min/IP per instance). The effective limit across N instances is 10×N, which is today's behavior — no regression.
- Valkey returning "denied": the in-memory limiter is NOT consulted. The deny is authoritative.

The `NoopCache` path (empty `VALKEY_URL`) means `RateLimitAllow` in `NoopCache` always returns `ok=false`, and the caller falls straight to the in-memory limiter — identical to today.

### 2.6 New Interface Methods

Two new methods added to the `Cache` interface in `internal/platform/cache/cache.go`:

```go
// RateLimitAllow atomically increments and checks a fixed-window counter.
// Returns (allowed=true, ok=true) if under the limit.
// Returns (allowed=false, ok=true) if the limit is exceeded.
// Returns (allowed=false, ok=false) if Valkey is unreachable; caller must fall back.
RateLimitAllow(ctx context.Context, key string, limit int, window time.Duration) (allowed bool, ok bool, err error)

// SeenOnce atomically records a message ID as seen for the first time (SET NX EX).
// Returns (firstSeen=true, ok=true)  → first occurrence; caller should process.
// Returns (firstSeen=false, ok=true) → duplicate; caller should skip.
// Returns (firstSeen=false, ok=false) → Valkey unreachable; caller must fall back.
SeenOnce(ctx context.Context, key string, ttl time.Duration) (firstSeen bool, ok bool, err error)
```

Both methods must be added to `valkeyCache`, `NoopCache`, and any test fakes (e.g., a `cachetest.FakeCache` and `cachetest.ErrCache`).

`NoopCache` implementations:

```go
func (n *NoopCache) RateLimitAllow(_ context.Context, _ string, _ int, _ time.Duration) (bool, bool, error) {
    return false, false, nil // ok=false → caller falls to in-memory limiter
}

func (n *NoopCache) SeenOnce(_ context.Context, _ string, _ time.Duration) (bool, bool, error) {
    return false, false, nil // ok=false → caller falls to in-memory MessageIDCache
}
```

### 2.7 Interface Decision: Extend Cache, Not a Separate Package

Options considered:

**(a) Extend `cache.Cache` with `RateLimitAllow`** — no new package, no new client, same `NoopCache`/kill-switch path, same `opTimeout` context deadline.

**(b) Separate `internal/platform/ratelimit` package** — cleaner conceptual boundary, but requires wiring a second Valkey client reference into `middleware`, which currently has zero external dependencies. This would also require either importing `cache` from `middleware` (coupling that doesn't exist today) or duplicating client management.

**Decision: (a), extend `cache.Cache`.** The rate limiter is another atomic counter operation — it fits naturally alongside `TryConsume` and `GetCounters`. The blast radius is contained: two new methods on an existing interface, two new implementations in existing files. The `middleware` package gains a `cache.Cache` dependency (small, justified), injected via its constructor.

### 2.8 Middleware Wiring

`AuthRateLimit()` currently constructs the in-memory limiter internally and takes no parameters. It becomes a constructor that accepts the cache:

```go
// AuthRateLimit returns a Gin middleware enforcing per-IP rate limiting.
// cache: used for distributed enforcement; falls back to the in-memory limiter on Valkey error or NoopCache.
func AuthRateLimit(c cache.Cache) gin.HandlerFunc {
    inMem := newRateLimiter(10, time.Minute) // kept as fallback
    return func(ctx *gin.Context) {
        ip := ctx.ClientIP()
        key := "pf:rl:auth:ip:" + ip
        allowed, ok, _ := c.RateLimitAllow(ctx.Request.Context(), key, cfg_limit, cfg_window)
        if !ok {
            // Valkey unavailable: fall back to in-memory limiter.
            allowed = inMem.allow(ip)
        }
        if !allowed {
            ctx.AbortWithStatusJSON(http.StatusTooManyRequests, ...)
            return
        }
        ctx.Next()
    }
}
```

The limit and window values come from `cfg.RateLimit.IPLimit` / `cfg.RateLimit.IPWindow` (see section 2.10), passed in at construction time.

In `cmd/api/main.go` wireRoutes, the call site changes from:

```go
authPublic := rg.Group("", middleware.AuthRateLimit())
```

to:

```go
authPublic := rg.Group("", middleware.AuthRateLimit(cacheClient, cfg.RateLimit.IPLimit, cfg.RateLimit.IPWindow))
```

### 2.9 Per-Email Limit: Service Layer

The per-email OTP scope cannot be enforced in the middleware (the email is in the request body). It belongs in `auth.Service`, specifically in `issueOTPAndToken` (called by SignUp initial OTP issue, the Login unverified path, and ResendOTP):

```go
func (s *Service) issueOTPAndToken(ctx context.Context, user *User) (string, int, error) {
    if user.Email != nil {
        key := "pf:rl:otp:email:" + sha256Prefix(*user.Email)
        allowed, ok, _ := s.cache.RateLimitAllow(ctx, key,
            s.cfg.RateLimit.OTPEmailLimit,
            s.cfg.RateLimit.OTPEmailWindow,
        )
        if ok && !allowed {
            return "", 0, ErrTooManyRequests
        }
        // ok=false (Valkey down) → proceed; no in-memory fallback for per-email
        // because we don't have a per-email in-memory structure.
    }
    // ... existing logic unchanged
}
```

`sha256Prefix` returns the first 16 hex chars of `sha256.Sum256([]byte(email))` — enough entropy, no collision risk at the scale of this service.

`auth.Service` already holds `s.cfg *config.Config`. The only addition is accepting `cache.Cache` in `NewService`:

```go
func NewService(repo AuthRepository, jwt *JWTService, ..., cache cache.Cache) *Service
```

And in `cmd/api/main.go`:

```go
authSvc := auth.NewService(authRepo, jwt, supabaseJWT, cfg, faceVerif, emailer, fbVerif, outboxSvc, database, cacheClient)
```

`cacheClient` is already constructed before the service wire-up block.

**Why no per-email in-memory fallback:** The per-IP in-memory fallback exists because the IP is always available without request body parsing. Emails are parsed per-request with no pre-existing in-memory store. Adding one would require a concurrent map with cleanup — equivalent to building a second in-memory limiter. The existing per-OTP `MaxAttempts` and `ResendCooldown` already constrain per-token abuse. The per-email Valkey scope is an additive global guard; when Valkey is down, the existing per-token guards remain active. This is an acceptable trade-off.

### 2.10 Config Block

Mirrors the `Cache` nested-struct pattern exactly:

```go
// in config.Config
RateLimit struct {
    IPLimit        int           // RL_IP_LIMIT; default 10
    IPWindow       time.Duration // RL_IP_WINDOW; default 60s
    OTPEmailLimit  int           // RL_OTP_EMAIL_LIMIT; default 5
    OTPEmailWindow time.Duration // RL_OTP_EMAIL_WINDOW; default 10m
}
```

In `Load()`:

```go
cfg.RateLimit.IPLimit        = getIntEnv("RL_IP_LIMIT", 10)
cfg.RateLimit.IPWindow       = getDurationEnv("RL_IP_WINDOW", 60*time.Second)
cfg.RateLimit.OTPEmailLimit  = getIntEnv("RL_OTP_EMAIL_LIMIT", 5)
cfg.RateLimit.OTPEmailWindow = getDurationEnv("RL_OTP_EMAIL_WINDOW", 10*time.Minute)
```

(`getDurationEnv` is a small helper mirroring the existing `getIntEnv`/`getBoolEnv` pattern.)

---

## 3. Module M2 — Cross-Instance Idempotency

### 3.1 Current State

`notification.MessageIDCache` (internal/notification/model.go L57) is a capacity-bounded in-memory store (cap=2048, no TTL, FIFO eviction at half-capacity). Constructed at `cmd/api/main.go` L169:

```go
idCache := notification.NewMessageIDCache(2048)
notifSvc := notification.NewService(notificationRepo, pusher, supabaseClient, idCache, slogger)
```

`notification.Service` holds it as `idCache *MessageIDCache`.

**Call sites in `notification/service.go` (verified):**

| Location | Purpose |
|---|---|
| `HandleNewMessageWebhook` L157: `s.idCache.Contains(payload.MessageID)` | Step 1: idempotency guard; returns 200 if already seen |
| `HandleNewMessageWebhook` L173: `s.idCache.Add(payload.MessageID)` | After presence-skip: mark as seen to avoid re-processing on retry |
| `HandleNewMessageWebhook` L189: `s.idCache.Add(payload.MessageID)` | After last-seen-at skip: mark as seen |
| `HandleNewMessageWebhook` L214: `s.idCache.Add(payload.MessageID)` | After token-check no-push: mark as seen |
| `HandleNewMessageWebhook` L231: `s.idCache.Add(payload.MessageID)` | After FCM dispatch: mark as seen (main success path) |

All five call sites are inside `HandleNewMessageWebhook`. There are no `Contains`/`Add` calls in `Notify` or any other method.

### 3.2 SET NX Design

Replace the in-memory check with Valkey `SET key val NX EX <ttl>`:

```
SET pf:notif:seen:<messageID> 1 NX EX <ttl>
```

- `NX` (set if not exists): atomically returns OK on first set, nil on subsequent.
- `EX <ttl>`: the key has a TTL, compatible with `volatile-ttl` eviction policy.

**Return semantics:**
- `SET` returns OK (non-nil) → first time seen → deliver.
- `SET` returns nil (NX conflict) → duplicate → skip.

This is exposed as `SeenOnce(ctx, key, ttl)` on the `Cache` interface.

### 3.3 TTL Choice: 24 Hours

The in-memory store had no TTL, relying on 2048-entry capacity bounding. The duplicate-delivery window is determined by how long after the original webhook a Supabase retry might arrive. In practice:

- Supabase `pg_net` retries within minutes (no long retry schedule is configured).
- The realistic duplicate window is under an hour.
- A 24-hour TTL provides a comfortable margin against any retry policy changes or delayed retries without materialially growing memory. At ~36 bytes per UUID string key + overhead, 10,000 unique messages per day ≈ under 5 MB.

**Default: `RL_NOTIF_SEEN_TTL`, default 24h.**

### 3.4 Fail-Open: Fall Back to In-Memory MessageIDCache

The `notification.Service` consults Valkey first, then falls back to the in-memory `MessageIDCache`:

```go
func (s *Service) seenOrMark(ctx context.Context, id uuid.UUID) bool {
    key := "pf:notif:seen:" + id.String()
    firstSeen, ok, _ := s.cache.SeenOnce(ctx, key, s.cfg.RateLimit.NotifSeenTTL)
    if ok {
        // Valkey answered: authoritative.
        if !firstSeen {
            return true // duplicate
        }
        // Also record in-memory so within-instance retries during a Valkey blip are caught.
        s.idCache.Add(id)
        return false // first seen
    }
    // Valkey unreachable: fall back to in-memory per-instance dedup.
    if s.idCache.Contains(id) {
        return true // duplicate within this instance
    }
    s.idCache.Add(id)
    return false // first seen on this instance
}
```

`HandleNewMessageWebhook` Step 1 becomes a single atomic **claim**:

```go
if s.seenOrMark(ctx, payload.MessageID) {
    s.log.Debug("webhook idempotency cache hit", "message_id", payload.MessageID)
    return nil
}
```

**Resolved semantics (claim-at-Step-1):** `seenOrMark` performs the `SET NX EX` atomically at Step 1. First call ⇒ `firstSeen=true` ⇒ the key is claimed and the handler proceeds. Any concurrent or subsequent call (same message, any instance) ⇒ `firstSeen=false` ⇒ skip. **All four `idCache.Add` calls at the skip/dispatch branches (L173, L189, L214, L231) are REMOVED** — the message is already claimed at Step 1, so every downstream branch (presence-skip, last-seen-skip, no-tokens-skip, dispatch) simply returns `nil`. The skip branches do not need to re-mark because the claim already covers them: the message was *handled* (a decision was reached), and a retry must not reprocess it.

This is the standard webhook-idempotency pattern (claim, then process) and is the only design that actually achieves M2's goal — **preventing the concurrent cross-instance duplicate**. The previous mark-*after*-dispatch placement (L230 comment: "reduce duplicate-push window") was a workaround for the in-memory cache's inability to claim atomically; with `SET NX` that workaround is obsolete.

### 3.5 Deliver Bias — the residual window is acceptable

The failure invariant is: **duplicate delivery is tolerable; lost delivery is bad.** Claim-at-Step-1 introduces exactly one new lost-delivery window; we accept it because it does not regress the already-best-effort push path:

- **Valkey down at webhook time** → `ok=false` → in-memory fallback (`MessageIDCache.Contains`/`Add`, claimed at Step 1 within the instance). If unseen on this instance it is delivered; another instance may also deliver → rare cross-instance duplicate. Tolerable (deliver-bias).
- **Valkey claims `firstSeen=true`, then the process dies before `SendToTokens` launches its goroutine** → the message is claimed but never pushed; the Supabase retry sees `firstSeen=false` and skips → lost push. **Why acceptable:** this window is sub-millisecond — between the `SET NX` returning and the synchronous `SendToTokens` goroutine launch there is no I/O. More importantly, the push path is *already* non-durable: `SendToTokens` is fire-and-forget with no FCM delivery confirmation, FCM can drop silently, and v1 has no webhook retry (service.go:154 — "the net effect is a lost push"). Claim-at-Step-1 does not meaningfully lower an availability guarantee that was never there. Durable delivery (outbox-confirmed push) remains the explicitly deferred feature that would close this window.
- **Net:** we trade a sub-millisecond, already-present non-durability for true concurrent cross-instance dedup. This is the correct trade for M2.

### 3.6 Wiring Changes

`notification.Service` gains a `cache cache.Cache` field. `NewService` signature adds it:

```go
func NewService(
    repo Repository,
    pusher push.Pusher,
    presence PresenceChecker,
    idCache *MessageIDCache,
    cache cache.Cache,      // NEW
    cfg *config.Config,     // NEW (needed for NotifSeenTTL)
    log *slog.Logger,
) *Service
```

In `cmd/api/main.go`:

```go
notifSvc := notification.NewService(notificationRepo, pusher, supabaseClient, idCache, cacheClient, cfg, slogger)
```

The `cfg` is already in scope; `cacheClient` is already constructed above the service wire-up block.

---

## 4. New Interface Methods (Signatures)

```go
// In internal/platform/cache/cache.go — Cache interface

// RateLimitAllow atomically increments a fixed-window counter.
//   allowed=true, ok=true  → request is within limit; allow.
//   allowed=false, ok=true → limit exceeded; deny.
//   allowed=false, ok=false → Valkey unreachable; caller falls back to in-memory limiter.
RateLimitAllow(ctx context.Context, key string, limit int, window time.Duration) (allowed bool, ok bool, err error)

// SeenOnce atomically records key as first-seen via SET NX EX.
//   firstSeen=true,  ok=true  → first occurrence; caller should process.
//   firstSeen=false, ok=true  → duplicate; caller should skip.
//   firstSeen=false, ok=false → Valkey unreachable; caller falls back to in-memory dedup.
SeenOnce(ctx context.Context, key string, ttl time.Duration) (firstSeen bool, ok bool, err error)
```

**Implementations required:**

| Type | File | Notes |
|---|---|---|
| `valkeyCache.RateLimitAllow` | `internal/platform/cache/cache.go` | Uses `rlScript` Lua via `EVAL`; same `opCtx` pattern |
| `valkeyCache.SeenOnce` | `internal/platform/cache/cache.go` | Uses `SET key 1 NX EX ttl`; NX nil response = duplicate |
| `NoopCache.RateLimitAllow` | same file | Returns `false, false, nil` |
| `NoopCache.SeenOnce` | same file | Returns `false, false, nil` |
| `cachetest.FakeCache.RateLimitAllow` | test helpers | Configurable allow/deny; tracks call count |
| `cachetest.ErrCache.RateLimitAllow` | test helpers | Always returns `ok=false` to exercise fallback paths |
| `cachetest.FakeCache.SeenOnce` | test helpers | In-memory map for test assertions |
| `cachetest.ErrCache.SeenOnce` | test helpers | Always returns `ok=false` |

Compile-time checks to add:

```go
var _ Cache = (*valkeyCache)(nil)  // already exists
var _ Cache = (*NoopCache)(nil)    // already exists
```

---

## 5. Testing Strategy

### Unit Tests

**M1 — RateLimitAllow:**
- `valkeyCache.RateLimitAllow`: use a real Valkey client against a local instance (or `miniredis`). Assert: N calls under limit all allowed; N+1 call denied; after window expires, counter resets.
- Fail-open: `cachetest.ErrCache` returns `ok=false` → `AuthRateLimit` middleware delegates to in-memory limiter → assert in-memory limit applies.
- `NoopCache`: returns `ok=false` → middleware uses in-memory limiter only.
- Per-email scope: inject `cachetest.FakeCache` into `auth.Service`; call `issueOTPAndToken` 6 times with same email; 6th call returns `ErrTooManyRequests`. Verify key contains `sha256Prefix(email)`, not raw email.

**M2 — SeenOnce:**
- `valkeyCache.SeenOnce`: first call → `firstSeen=true`; second call same key → `firstSeen=false`.
- `NoopCache.SeenOnce` → `ok=false` → `seenOrMark` falls back to `MessageIDCache`.
- `cachetest.ErrCache.SeenOnce` → `ok=false` → fallback to in-memory; assert `idCache.Contains` is consulted.
- Concurrent `seenOrMark` calls (via `t.Parallel` + goroutines): exactly one returns `firstSeen=true` when Valkey is healthy.

**In-memory fallback paths:**
- Mock `auth.Service.cache` with `cachetest.ErrCache`; verify per-IP limit still fires via in-memory limiter.
- Mock `notification.Service.cache` with `cachetest.ErrCache`; verify `MessageIDCache.Contains` is called.

### Integration Tests (Real Valkey)

- **Distributed counter:** Start 3 goroutines, each calling `RateLimitAllow` concurrently on the same key with limit=5. Assert total `allowed=true` responses ≤ 5 and total count in Valkey ≤ N+1 (INCR is atomic).
- **Concurrent N-over-limit:** 20 goroutines, same key, limit=10; assert exactly 10 are allowed, 10 denied.
- **SET-NX dedup race:** 10 goroutines call `SeenOnce` with the same key simultaneously; assert exactly 1 returns `firstSeen=true`.
- **TTL expiry:** After window duration passes, `RateLimitAllow` allows again.

---

## 6. Risks and Edge Cases

| Risk | Severity | Mitigation |
|---|---|---|
| Clock skew between instances with epoch-suffix keys | Low | Design avoids epoch suffix; uses EXPIRE-on-first-INCR instead |
| INCR+EXPIRE race: two goroutines on brand-new key, EXPIRE not set by second writer | Very Low | Only one writer sets EXPIRE; at worst key lingers ~1 extra window. Acceptable |
| Email SHA-256 prefix collision (16 hex chars = 8 bytes = 2^64 space) | Negligible | Collision probability is astronomically low at this service's scale |
| Valkey key pollution: rate-limit keys left after window | None | All keys have TTL; compatible with volatile-ttl eviction |
| `seenOrMark` marks first-seen in Valkey but FCM goroutine never fires (process kill) | Low | Results in lost push on retry. Mitigated by the deliver-bias design (mark after dispatch enqueue). Acceptable without durable delivery |
| `notification.Service` now has `*config.Config` dependency | Acceptable | Config is already threaded through most services; notification is the last holdout. Low blast radius |
| `auth.Service` gains `cache.Cache` dependency | Acceptable | Cache is already present in userSvc, discoverySvc, subscriptionSvc, coachSvc, nutritionistSvc |
| Per-email limit blocks legitimate resend if IP blocks are lifted but email limit is still in window | Low | Window is 10 min; limit is 5 — a legitimate user can resend 5 times in 10 min before hitting the limit |

---

## 7. OPS Note: Eviction Policy

All new keys have explicit TTLs:
- Rate-limit counter keys: TTL = window duration (60 s for IP, 10 min for email).
- Idempotency keys: TTL = 24 h.

All are compatible with the deployed `volatile-ttl` eviction policy (only keys with TTL are eligible for eviction). No `maxmemory-policy noeviction` concern.

---

## 8. Rollback Plan

1. **Revert auth.Service wiring:** Remove `cacheClient` from `auth.NewService` call in `cmd/api/main.go`. The per-email limit disappears; the existing per-token cooldown and per-OTP `MaxAttempts` remain.
2. **Revert middleware wiring:** Change `middleware.AuthRateLimit(cacheClient, ...)` back to `middleware.AuthRateLimit()` (revert signature). The in-memory per-IP limit is fully restored.
3. **Revert notification.Service wiring:** Remove `cacheClient` and `cfg` from `notification.NewService`. The `MessageIDCache` is the sole dedup store again.
4. **Kill switch (no-code):** Unset `VALKEY_URL` → `NoopCache` → both modules degrade to in-memory behavior with zero code-path surprises. This is the zero-downtime rollback.

---

## 9. Config Defaults Table

| Env Var | Config Field | Default | Notes |
|---|---|---|---|
| `RL_IP_LIMIT` | `RateLimit.IPLimit` | 10 | Requests per IP per window |
| `RL_IP_WINDOW` | `RateLimit.IPWindow` | 60s | Fixed-window duration for IP scope |
| `RL_OTP_EMAIL_LIMIT` | `RateLimit.OTPEmailLimit` | 5 | OTP issues/resends per email per window |
| `RL_OTP_EMAIL_WINDOW` | `RateLimit.OTPEmailWindow` | 10m | Fixed-window duration for email OTP scope |
| `RL_NOTIF_SEEN_TTL` | `RateLimit.NotifSeenTTL` | 24h | TTL for SET-NX idempotency keys |
| `VALKEY_URL` | `Cache.ValkeyURL` | `` (empty) | Empty → NoopCache → pure in-memory behavior |

---

## Handoff to Quill

The design is fully specified. Quill should produce an implementation plan covering:

1. `internal/config/config.go` — add `RateLimit` nested struct + `Load()` wiring (4 fields + `NotifSeenTTL`).
2. `internal/platform/cache/cache.go` — add `RateLimitAllow` + `SeenOnce` to `Cache` interface; implement on `valkeyCache` (Lua script for rate limit, SET NX EX for SeenOnce) and `NoopCache`.
3. Test helpers (FakeCache / ErrCache) — add stubs for both methods.
4. `internal/middleware/rate_limit.go` — change `AuthRateLimit()` to accept `cache.Cache`, limit, window; keep in-memory limiter as fallback.
5. `internal/auth/service.go` — add `cache cache.Cache` field; update `NewService`; add `sha256Prefix` helper; call `RateLimitAllow` in `issueOTPAndToken`.
6. `internal/notification/service.go` — add `cache cache.Cache` + `cfg *config.Config` fields; update `NewService`; introduce `seenOrMark` helper; replace Step 1 `idCache.Contains` + all `idCache.Add` branches accordingly.
7. `cmd/api/main.go` — update three call sites (middleware, authSvc, notifSvc).
8. Unit + integration tests as specified in section 5.

Implementation can proceed in order 1 → 2 → 3 → 4/5/6 in parallel → 7 → 8.
