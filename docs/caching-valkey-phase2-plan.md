# Caching — Valkey Phase 2: Atomic Quota Counters — Implementation Plan

Status: ready for Forge
Author: Quill
Design source: `docs/caching-valkey-phase2-design.md` (all §12 decisions approved)
Module: `github.com/pairly/fit-backend`

---

## Divergences and risks Forge must know

Before the steps, a summary of every place the real code differs from the
design's assumptions:

**D1. `discovery.DailyQuota` has extra fields.**
The type is `{Swipes, Superlikes int; QuotaDate string; IsPremium bool;
FreeSwipes, FreeSuperlikes int}`. The adapter `GetDailyQuota` currently sets
only `Swipes`, `Superlikes`, and `IsPremium`. The new
`discoveryQuotaAdapter.TryConsumeQuota` must also populate `QuotaDate`,
`FreeSwipes`, and `FreeSuperlikes` from the snapshot and cfg limits so that any
caller that reads those fields is not silently broken. Forge must set them the
same way the existing `GetDailyQuota` adapter would have.

**D2. `discovery.Swipe` reads `quota.Swipes` and `quota.Superlikes` (not
`SwipesUsed`/`SuperlikesUsed`).**
After replacing `GetDailyQuota`+`IncrementSwipes` with `TryConsumeQuota`, the
`quota.Swipes >= freeSwipes` check is gone — the allowed/rejected decision comes
from the atomic Valkey gate result. There is no remaining use of the
`DailyQuota.Swipes`/`Superlikes` fields inside `Swipe`. The replaced block
(lines 321–338 of `service.go`) is removed wholesale; the only value discovery
consumes from `TryConsumeQuota` is the `allowed bool`.

**D3. `discovery.DiscoveryRepository` is a flat interface (no quota
sub-interface).**
The design says "add `TryConsumeQuota` to the quota interface". There is no
separate quota sub-interface — everything is on `DiscoveryRepository`. Forge
adds `TryConsumeQuota` directly to `DiscoveryRepository` and to
`discovery.PGRepository` (with a stub body — the real implementation lives in
the adapter). `fakeDiscoveryRepo` in tests must also gain the method.

**D4. `discovery.PGRepository.IncrementSwipes` is already a no-op.**
It does nothing (comment: "Swipes are recorded individually"). The adapter's
`IncrementSwipes` calls `sub.IncrementQuota`. Both are kept unchanged (design
§8.3). The new `PGRepository.TryConsumeQuota` stub can return `(false,
DailyQuota{IsPremium: true}, nil)` matching the existing `GetDailyQuota` fake
default, so the PGRepository always passes interface compile checks. Production
never calls the PGRepository's quota methods — they are only stubs for
structural satisfaction.

**D5. Subscription `QuotaSnapshot` is a plain struct, not a pointer.**
`func (s *Service) QuotaSnapshot(...)` returns `(QuotaSnapshot, error)` by
value. `TryConsumeQuota` builds and returns a `QuotaSnapshot` value. No change
to the method signature or the type is needed.

**D6. `utcDay` already exists in `subscription/repository.go` (package-level).**
`nextUTCMidnight` and `quotaKeys` go in a new file `subscription/quota_cache.go`
in the same package. They can call the existing `utcDay` without any import.

**D7. FakeCache counter methods must not break existing tests.**
The existing test files call `cachetest.NewFakeCache()` and `cachetest.ErrCache`
without any counter methods. Adding the new methods is purely additive — no
existing call sites break. However, `FakeCache.TryConsume` needs an in-memory
atomic counter so Phase-2-specific unit tests can verify the deny path. The
counter map is keyed by `keys.Swipes`; a `sync/atomic` int or a mutex-protected
map is acceptable.

**D8. `SeedCounters` uses `Set().Nx().Ex()` — confirm builder chain.**
Design §2 confirms `client.B().Set().Key(...).Value(...).Ex(ttl).Build()` is
the Phase 1 pattern. For `NX`, the builder chain extends to
`client.B().Set().Key(k).Value(v).Ex(ttl).Nx().Build()`. Forge must verify the
`Nx()` step is available on the builder returned by `Ex()` in valkey-go
v1.0.75. If the order is wrong (`Nx()` before `Ex()`), try
`client.B().Set().Key(k).Value(v).Nx().Ex(ttl).Build()`. The integration test
will surface this immediately.

**D9. Lua `EXPIREAT` takes a Unix second timestamp as string.**
`ARGV[4]` is `strconv.FormatInt(expireAt.Unix(), 10)`. The script uses
`redis.call('EXPIREAT', KEYS[1], ARGV[4])` — Valkey accepts the integer-as-
string form; it is parsed server-side. This is safe.

**D10. Phase 1 `QuotaSnapshot` has no Valkey-first path yet.**
The design calls for making `QuotaSnapshot` Valkey-first (§6). This is
implemented in Phase 2 by adding a `GetCounters` call at the top of
`QuotaSnapshot` before the PG fallback. The existing function signature and
return type do not change.

---

## Group A — cache package

### A1. Remove `Incr` from `Cache` interface and both implementations

**File:** `internal/platform/cache/cache.go`

Remove the `Incr` line from the `Cache` interface (lines 35–38):

```
// Incr atomically increments key and sets its TTL on first creation.
// Phase-2 stub: currently returns (0, nil). Phase 2 replaces this.
Incr(ctx context.Context, key string, ttl time.Duration) (int64, error)
```

Remove the `valkeyCache.Incr` stub method (lines 147–150):

```
// Incr is a Phase-2 stub. Returns (0, nil) unconditionally.
func (c *valkeyCache) Incr(_ context.Context, _ string, _ time.Duration) (int64, error) {
    return 0, nil
}
```

Remove the `NoopCache.Incr` method (lines 170–172):

```
func (n *NoopCache) Incr(_ context.Context, _ string, _ time.Duration) (int64, error) {
    return 0, nil
}
```

**Acceptance:** `go build ./internal/platform/cache/...` passes (the compile-time
`var _ Cache` checks confirm both implementations still satisfy the interface).

---

### A2. Add counter types and three new interface methods

**File:** `internal/platform/cache/cache.go`

Add after the existing imports (add `"strconv"` to the import block):

```go
// CounterResult is returned by TryConsume.
type CounterResult struct {
    Allowed        bool
    SwipesUsed     int
    SuperlikesUsed int
}

// QuotaKeys holds the two Valkey counter key strings for one user+day.
type QuotaKeys struct {
    Swipes     string
    Superlikes string
}

// QuotaLimits holds the per-day free-tier limits.
type QuotaLimits struct {
    Swipes     int
    Superlikes int
}
```

Add three methods to the `Cache` interface after `Del`:

```go
// TryConsume atomically checks and increments the per-day quota counters.
// ok==false means the cache did not answer; caller must fall back to Postgres.
TryConsume(ctx context.Context, keys QuotaKeys, limits QuotaLimits, isSuperlike bool, expireAt time.Time) (res CounterResult, ok bool, err error)

// GetCounters reads current counter values for the read path.
// ok==false means the cache did not answer; caller falls back to Postgres.
// A nil/absent key is ok==true with value 0 (cold key is legitimately zero).
GetCounters(ctx context.Context, keys QuotaKeys) (swipes, superlikes int, ok bool, err error)

// SeedCounters best-effort SET…EX…NX seeds cold keys from Postgres counts.
// Returns no fail-open signal; errors are logged internally.
SeedCounters(ctx context.Context, keys QuotaKeys, swipes, superlikes int, expireAt time.Time) error
```

---

### A3. Implement `valkeyCache.TryConsume`

**File:** `internal/platform/cache/cache.go`

Add the Lua script constant at package level (below the type declarations):

```go
// quotaScript is the atomic check-and-increment Lua script.
// KEYS[1]=swipes key, KEYS[2]=superlikes key
// ARGV[1]=swipeLimit, ARGV[2]=superlikeLimit, ARGV[3]=isSuperlike (0|1),
// ARGV[4]=expireAtUnixSeconds
// Returns {allowed(0|1), swipesUsed, superlikesUsed}.
const quotaScript = `
local s  = tonumber(redis.call('GET', KEYS[1]) or '0')
local sl = tonumber(redis.call('GET', KEYS[2]) or '0')
local isSL = ARGV[3] == '1'
if s >= tonumber(ARGV[1]) then return {0, s, sl} end
if isSL and sl >= tonumber(ARGV[2]) then return {0, s, sl} end
local ns = redis.call('INCR', KEYS[1])
if ns == 1 then redis.call('EXPIREAT', KEYS[1], ARGV[4]) end
local nsl = sl
if isSL then
  nsl = redis.call('INCR', KEYS[2])
  if nsl == 1 then redis.call('EXPIREAT', KEYS[2], ARGV[4]) end
end
return {1, ns, nsl}
`
```

Add method on `valkeyCache`:

```go
func (c *valkeyCache) TryConsume(
    ctx context.Context,
    keys QuotaKeys,
    limits QuotaLimits,
    isSuperlike bool,
    expireAt time.Time,
) (CounterResult, bool, error) {
    opCtx, cancel := c.opCtx(ctx)
    defer cancel()

    isSLArg := "0"
    if isSuperlike {
        isSLArg = "1"
    }
    expireArg := strconv.FormatInt(expireAt.Unix(), 10)

    cmd := c.client.B().Eval().
        Script(quotaScript).
        Numkeys(2).
        Key(keys.Swipes, keys.Superlikes).
        Arg(
            strconv.Itoa(limits.Swipes),
            strconv.Itoa(limits.Superlikes),
            isSLArg,
            expireArg,
        ).
        Build()

    result := c.client.Do(opCtx, cmd)
    if err := result.Error(); err != nil {
        c.log.WarnContext(ctx, "cache quota TryConsume failed",
            slog.String("swipes_key", keys.Swipes), slog.Any("err", err))
        return CounterResult{}, false, err
    }

    vals, err := result.ToArray()
    if err != nil {
        c.log.WarnContext(ctx, "cache quota TryConsume decode failed",
            slog.String("swipes_key", keys.Swipes), slog.Any("err", err))
        return CounterResult{}, false, err
    }
    if len(vals) != 3 {
        c.log.WarnContext(ctx, "cache quota TryConsume unexpected array length",
            slog.String("swipes_key", keys.Swipes), slog.Int("len", len(vals)))
        return CounterResult{}, false, fmt.Errorf("cache: unexpected TryConsume result length %d", len(vals))
    }

    allowed, err0 := vals[0].AsInt64()
    sw, err1     := vals[1].AsInt64()
    sl, err2     := vals[2].AsInt64()
    if err0 != nil || err1 != nil || err2 != nil {
        c.log.WarnContext(ctx, "cache quota TryConsume result decode failed",
            slog.String("swipes_key", keys.Swipes))
        return CounterResult{}, false, fmt.Errorf("cache: TryConsume result decode error")
    }

    return CounterResult{
        Allowed:        allowed == 1,
        SwipesUsed:     int(sw),
        SuperlikesUsed: int(sl),
    }, true, nil
}
```

Note on `result.ToArray()`: the Phase-1 code uses `result.AsBytes()` and
`result.AsInt64()`. For an array result from EVAL, valkey-go's `ValkeyMessage`
exposes `ToArray() ([]ValkeyMessage, error)`. Forge must confirm this method
name exists on `valkey.ValkeyResult` in v1.0.75 by grepping
`go/pkg/mod/github.com/valkey-io/valkey-go@v1.0.75/message.go` for `ToArray`.
The alternative name is `AsStrSlice` (for string arrays) — but the Lua script
returns integers, so `ToArray` returning `[]ValkeyMessage` is the correct path.
If `ToArray` is on `ValkeyMessage` (not `ValkeyResult`), write
`result.AsMessage().ToArray()` or call `result.ToArray()` if `ValkeyResult`
wraps it directly. Forge must check and use the correct method.

---

### A4. Implement `valkeyCache.GetCounters`

**File:** `internal/platform/cache/cache.go`

```go
func (c *valkeyCache) GetCounters(
    ctx context.Context,
    keys QuotaKeys,
) (swipes, superlikes int, ok bool, err error) {
    opCtx, cancel := c.opCtx(ctx)
    defer cancel()

    swResult := c.client.Do(opCtx, c.client.B().Get().Key(keys.Swipes).Build())
    if e := swResult.Error(); e != nil {
        if valkey.IsValkeyNil(e) {
            // Key absent = cold = legitimately 0; still ok=true.
            swipes = 0
        } else {
            c.log.WarnContext(ctx, "cache GetCounters swipes failed",
                slog.String("key", keys.Swipes), slog.Any("err", e))
            return 0, 0, false, e
        }
    } else {
        n, err := swResult.AsInt64()
        if err != nil {
            c.log.WarnContext(ctx, "cache GetCounters swipes decode failed",
                slog.String("key", keys.Swipes), slog.Any("err", err))
            return 0, 0, false, err
        }
        swipes = int(n)
    }

    slResult := c.client.Do(opCtx, c.client.B().Get().Key(keys.Superlikes).Build())
    if e := slResult.Error(); e != nil {
        if valkey.IsValkeyNil(e) {
            superlikes = 0
        } else {
            c.log.WarnContext(ctx, "cache GetCounters superlikes failed",
                slog.String("key", keys.Superlikes), slog.Any("err", e))
            return 0, 0, false, e
        }
    } else {
        n, err := slResult.AsInt64()
        if err != nil {
            c.log.WarnContext(ctx, "cache GetCounters superlikes decode failed",
                slog.String("key", keys.Superlikes), slog.Any("err", err))
            return 0, 0, false, err
        }
        superlikes = int(n)
    }

    return swipes, superlikes, true, nil
}
```

Note: two sequential `GET` calls share one `opCtx`. The timeout covers both
calls combined. If the first GET gets a nil result, the second GET still uses
the same context with remaining budget.

---

### A5. Implement `valkeyCache.SeedCounters`

**File:** `internal/platform/cache/cache.go`

```go
func (c *valkeyCache) SeedCounters(
    ctx context.Context,
    keys QuotaKeys,
    swipes, superlikes int,
    expireAt time.Time,
) error {
    ttl := time.Until(expireAt)
    if ttl <= 0 {
        return nil // expiry already passed; do not seed a key that would be immediately stale
    }

    opCtx, cancel := c.opCtx(ctx)
    defer cancel()

    swCmd := c.client.B().Set().Key(keys.Swipes).
        Value(strconv.Itoa(swipes)).
        Ex(ttl).Nx().Build()
    if err := c.client.Do(opCtx, swCmd).Error(); err != nil && !valkey.IsValkeyNil(err) {
        c.log.WarnContext(ctx, "cache SeedCounters swipes failed",
            slog.String("key", keys.Swipes), slog.Any("err", err))
    }

    slCmd := c.client.B().Set().Key(keys.Superlikes).
        Value(strconv.Itoa(superlikes)).
        Ex(ttl).Nx().Build()
    if err := c.client.Do(opCtx, slCmd).Error(); err != nil && !valkey.IsValkeyNil(err) {
        c.log.WarnContext(ctx, "cache SeedCounters superlikes failed",
            slog.String("key", keys.Superlikes), slog.Any("err", err))
    }

    return nil
}
```

Note on `SET … NX` response: when the key already exists, the valkey-go client
returns a nil-type response (`IsValkeyNil == true`), not an error. Forge must
suppress `IsValkeyNil` on the SET NX result — it is not an error, it means
"seed skipped because key is already warm". The `!valkey.IsValkeyNil(err)` guard
handles this.

Note on builder chain order: try `Ex(ttl).Nx()` first. If the compiler rejects
it (method not available on the Ex-builder), try `Nx().ExAt(expireAt)` or
`Nx().Px(ttl)`. Forge must resolve from the actual generated code in
`valkey-go@v1.0.75/internal/cmds/`.

---

### A6. Implement `NoopCache` counter methods

**File:** `internal/platform/cache/cache.go`

```go
func (n *NoopCache) TryConsume(_ context.Context, _ QuotaKeys, _ QuotaLimits, _ bool, _ time.Time) (CounterResult, bool, error) {
    return CounterResult{}, false, nil
}

func (n *NoopCache) GetCounters(_ context.Context, _ QuotaKeys) (int, int, bool, error) {
    return 0, 0, false, nil
}

func (n *NoopCache) SeedCounters(_ context.Context, _ QuotaKeys, _, _ int, _ time.Time) error {
    return nil
}
```

**Acceptance:** `var _ Cache = (*valkeyCache)(nil)` and `var _ Cache =
(*NoopCache)(nil)` compile. `go build ./...` passes.

---

### A7. Update `cachetest.FakeCache` and `ErrCache`

**File:** `internal/platform/cache/cachetest/cachetest.go`

Add to import block: `"sync/atomic"` (for the counter) or keep mutex pattern;
add to `FakeCache` struct:

```go
// TryCalls counts TryConsume invocations (for spy assertions).
TryCalls int
// counters maps QuotaKeys.Swipes string → int64 (atomic swipe count).
counters map[string]*int64
countersMu sync.Mutex
```

Initialize `counters` in `NewFakeCache`:

```go
counters: map[string]*int64{},
```

Implement `FakeCache.TryConsume`:

```go
func (f *FakeCache) TryConsume(_ context.Context, keys cache.QuotaKeys, limits cache.QuotaLimits, isSuperlike bool, _ time.Time) (cache.CounterResult, bool, error) {
    f.mu.Lock()
    f.TryCalls++
    f.mu.Unlock()

    f.countersMu.Lock()
    defer f.countersMu.Unlock()

    if _, ok := f.counters[keys.Swipes]; !ok {
        var z int64
        f.counters[keys.Swipes] = &z
    }
    if _, ok := f.counters[keys.Superlikes]; !ok {
        var z int64
        f.counters[keys.Superlikes] = &z
    }

    sw := atomic.LoadInt64(f.counters[keys.Swipes])
    sl := atomic.LoadInt64(f.counters[keys.Superlikes])

    if sw >= int64(limits.Swipes) {
        return cache.CounterResult{Allowed: false, SwipesUsed: int(sw), SuperlikesUsed: int(sl)}, true, nil
    }
    if isSuperlike && sl >= int64(limits.Superlikes) {
        return cache.CounterResult{Allowed: false, SwipesUsed: int(sw), SuperlikesUsed: int(sl)}, true, nil
    }

    atomic.AddInt64(f.counters[keys.Swipes], 1)
    sw++
    if isSuperlike {
        atomic.AddInt64(f.counters[keys.Superlikes], 1)
        sl++
    }
    return cache.CounterResult{Allowed: true, SwipesUsed: int(sw), SuperlikesUsed: int(sl)}, true, nil
}
```

Note: `FakeCache` is in package `cachetest` which imports `cache`. It will need
`import "github.com/pairly/fit-backend/internal/platform/cache"` for the types.
Check whether this creates an import cycle (cache imports nothing from cachetest;
cachetest imports cache — one-way, no cycle).

Implement `FakeCache.GetCounters` and `FakeCache.SeedCounters`:

```go
func (f *FakeCache) GetCounters(_ context.Context, keys cache.QuotaKeys) (int, int, bool, error) {
    f.countersMu.Lock()
    defer f.countersMu.Unlock()
    sw := int64(0)
    sl := int64(0)
    if p, ok := f.counters[keys.Swipes]; ok {
        sw = atomic.LoadInt64(p)
    }
    if p, ok := f.counters[keys.Superlikes]; ok {
        sl = atomic.LoadInt64(p)
    }
    return int(sw), int(sl), true, nil
}

func (f *FakeCache) SeedCounters(_ context.Context, keys cache.QuotaKeys, swipes, superlikes int, _ time.Time) error {
    f.countersMu.Lock()
    defer f.countersMu.Unlock()
    // Only seed if key not already present (mirrors NX semantics).
    if _, ok := f.counters[keys.Swipes]; !ok {
        v := int64(swipes)
        f.counters[keys.Swipes] = &v
    }
    if _, ok := f.counters[keys.Superlikes]; !ok {
        v := int64(superlikes)
        f.counters[keys.Superlikes] = &v
    }
    return nil
}
```

Add to `ErrCache`:

```go
func (e *ErrCache) TryConsume(_ context.Context, _ cache.QuotaKeys, _ cache.QuotaLimits, _ bool, _ time.Time) (cache.CounterResult, bool, error) {
    return cache.CounterResult{}, false, nil // ok=false = fail-open signal
}

func (e *ErrCache) GetCounters(_ context.Context, _ cache.QuotaKeys) (int, int, bool, error) {
    return 0, 0, false, nil
}

func (e *ErrCache) SeedCounters(_ context.Context, _ cache.QuotaKeys, _, _ int, _ time.Time) error {
    return nil
}
```

**Acceptance:** `go build ./internal/platform/cache/...` passes; existing
`cache_test.go` tests still pass unchanged.

---

## Group B — subscription package

### B1. Add `quotaKeys`, `nextUTCMidnight` helpers

**File:** `internal/subscription/quota_cache.go` (NEW file)

```go
package subscription

import (
    "fmt"
    "time"

    "github.com/google/uuid"
    "github.com/pairly/fit-backend/internal/platform/cache"
)

// quotaKeys builds the Valkey counter key pair for a user on a given UTC day.
// Format matches design §3.1: pf:quota:<userID>:<YYYY-MM-DD>:swipes / :superlikes
func quotaKeys(userID uuid.UUID, day time.Time) cache.QuotaKeys {
    d := utcDay(day).Format("2006-01-02")
    base := fmt.Sprintf("pf:quota:%s:%s", userID.String(), d)
    return cache.QuotaKeys{
        Swipes:     base + ":swipes",
        Superlikes: base + ":superlikes",
    }
}

// nextUTCMidnight returns the first instant of the next UTC calendar day after now.
// The result is always in (now, now+24h] — it is safe to use as EXPIREAT.
func nextUTCMidnight(now time.Time) time.Time {
    d := now.UTC()
    return time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC).Add(24 * time.Hour)
}
```

**Acceptance:** unit test `TestNextUTCMidnight` (Group F) exercises this.

---

### B2. Update `QuotaSnapshot` to be Valkey-first

**File:** `internal/subscription/service.go`

Replace the existing `QuotaSnapshot` method body. The new body:

1. Resolves `effectiveTier`; if premium, no counter read needed.
2. For free users: calls `cache.GetCounters(ctx, quotaKeys(userID, day))`.
3. `ok=true`: build snapshot from Valkey values.
4. `ok=false` or cold (both keys zero and PG might have data — handled by
   trusting Valkey 0 as correct; the first `TryConsume` seeds from PG): fall
   back to PG `GetQuota`.

```go
func (s *Service) QuotaSnapshot(ctx context.Context, userID uuid.UUID, day time.Time) (QuotaSnapshot, error) {
    t, err := s.effectiveTier(ctx, userID)
    if err != nil {
        return QuotaSnapshot{}, err
    }
    isPremium := t != domain.TierFree

    if !isPremium {
        keys := quotaKeys(userID, day)
        sw, sl, ok, _ := s.cache.GetCounters(ctx, keys)
        if ok {
            return QuotaSnapshot{
                SwipesUsed:     sw,
                SuperlikesUsed: sl,
                IsPremium:      false,
            }, nil
        }
    }

    // PG fallback (premium always lands here; free lands here only when cache is down).
    dq, err := s.repo.GetQuota(ctx, userID, day)
    if err != nil {
        return QuotaSnapshot{}, err
    }
    return QuotaSnapshot{
        SwipesUsed:     dq.SwipesUsed,
        SuperlikesUsed: dq.SuperlikesUsed,
        IsPremium:      isPremium,
    }, nil
}
```

Note: `effectiveTier` is moved to the top (was previously called after
`GetQuota`). This changes the order but not the result — `effectiveTier` does
not depend on quota state.

---

### B3. Add `TryConsumeQuota`

**File:** `internal/subscription/service.go`

Add new method after `IncrementQuota`:

```go
// TryConsumeQuota is the atomic swipe-gate for the discovery path.
// Premium users: bypass counters, always allowed.
// Free users: Valkey-first atomic check-and-increment; synchronous PG write-through on success.
// Cache down (ok=false): falls back to legacy PG gate (QuotaSnapshot check + IncrementQuota).
// Never returns 5xx from a cache fault — fail-open.
func (s *Service) TryConsumeQuota(
    ctx context.Context,
    userID uuid.UUID,
    isSuperlike bool,
) (allowed bool, snap QuotaSnapshot, err error) {
    now := time.Now()
    day := utcDay(now)

    t, err := s.effectiveTier(ctx, userID)
    if err != nil {
        return false, QuotaSnapshot{}, err
    }

    if t != domain.TierFree {
        // Premium: unlimited, no counter.
        return true, QuotaSnapshot{IsPremium: true}, nil
    }

    // Free user: try Valkey-first atomic gate.
    keys := quotaKeys(userID, day)
    expireAt := nextUTCMidnight(now)
    limits := cache.QuotaLimits{
        Swipes:     s.cfg.FreeSwipesPerDay,
        Superlikes: s.cfg.FreeSuperlikesPerDay,
    }

    // Cold-key seeding: read PG, seed Valkey NX, then proceed with TryConsume.
    // SeedCounters is NX-safe (concurrent seeders are no-ops).
    dq, pgErr := s.repo.GetQuota(ctx, userID, day)
    if pgErr == nil {
        _ = s.cache.SeedCounters(ctx, keys, dq.SwipesUsed, dq.SuperlikesUsed, expireAt)
    }

    res, ok, _ := s.cache.TryConsume(ctx, keys, limits, isSuperlike, expireAt)
    if ok {
        if res.Allowed {
            // Synchronous PG write-through (durability + fail-open fallback accuracy).
            if wtErr := s.repo.IncrementQuota(ctx, userID, day, isSuperlike); wtErr != nil {
                s.log.WarnContext(ctx, "quota write-through failed (Valkey already incremented)",
                    slog.String("user_id", userID.String()), slog.Any("err", wtErr))
                // Do NOT roll back Valkey increment — see design §5.
            }
        }
        return res.Allowed, QuotaSnapshot{
            SwipesUsed:     res.SwipesUsed,
            SuperlikesUsed: res.SuperlikesUsed,
            IsPremium:      false,
        }, nil
    }

    // Valkey down / Noop: fall back to pure-PG gate (= today's behavior).
    snap2, err2 := s.QuotaSnapshot(ctx, userID, day)
    if err2 != nil {
        return false, QuotaSnapshot{}, err2
    }
    if isSuperlike && snap2.SuperlikesUsed >= s.cfg.FreeSuperlikesPerDay {
        return false, snap2, nil
    }
    if !isSuperlike && snap2.SwipesUsed >= s.cfg.FreeSwipesPerDay {
        return false, snap2, nil
    }
    if err3 := s.repo.IncrementQuota(ctx, userID, day, isSuperlike); err3 != nil {
        return false, QuotaSnapshot{}, err3
    }
    // Re-read for accurate post-increment snapshot on the fallback path.
    snap3, _ := s.QuotaSnapshot(ctx, userID, day)
    return true, snap3, nil
}
```

Note on cold-key seeding: the design places seeding before `TryConsume`. The
approach above seeds unconditionally on the Valkey-first path (always one PG
read per TryConsumeQuota call). This is safe but costs one extra PG read. An
alternative — seed only when `GetCounters` returns `(0,0,ok=true)` on a fresh
key — is more efficient but requires an extra `GetCounters` call before
`TryConsume`. For Phase 2, the unconditional seed is simpler and correct; the
PG cost is identical to today on the cold path and adds one read on the warm
path. Forge may optimize this to a pre-seed `GetCounters` check in Phase 3.

---

## Group C — discovery package

### C1. Add `TryConsumeQuota` to `DiscoveryRepository`

**File:** `internal/discovery/repository.go`

Add to the `DiscoveryRepository` interface after `IncrementSwipes`:

```go
// TryConsumeQuota atomically checks and consumes quota for the swipe path.
// In the PGRepository stub, this returns (false, &DailyQuota{IsPremium: true}, nil).
// Production behavior is provided by discoveryQuotaAdapter in cmd/api/main.go.
TryConsumeQuota(ctx context.Context, userID uuid.UUID, isSuperlike bool) (allowed bool, quota *DailyQuota, err error)
```

Add stub on `PGRepository` (after the existing `IncrementSwipes` stub):

```go
func (r *PGRepository) TryConsumeQuota(ctx context.Context, userID uuid.UUID, isSuperlike bool) (bool, *DailyQuota, error) {
    // Stub: production path is always the discoveryQuotaAdapter.
    // Return premium=true so tests that hit this path are always allowed.
    return true, &DailyQuota{IsPremium: true}, nil
}
```

**Acceptance:** `var _ DiscoveryRepository = (*PGRepository)(nil)` still compiles.

---

### C2. Update `fakeDiscoveryRepo` in tests

**File:** `internal/discovery/service_swipe_test.go`

Add field to `fakeDiscoveryRepo`:

```go
tryConsumeQuota func(ctx context.Context, userID uuid.UUID, isSuperlike bool) (bool, *DailyQuota, error)
```

Add method implementation:

```go
func (r *fakeDiscoveryRepo) TryConsumeQuota(ctx context.Context, userID uuid.UUID, isSuperlike bool) (bool, *DailyQuota, error) {
    if r.tryConsumeQuota != nil {
        return r.tryConsumeQuota(ctx, userID, isSuperlike)
    }
    return true, &DailyQuota{IsPremium: true}, nil // default: allowed, premium
}
```

---

### C3. Replace `GetDailyQuota` + `IncrementSwipes` in `Swipe` with `TryConsumeQuota`

**File:** `internal/discovery/service.go`

In `Swipe`, remove lines 321–351 (the quota check+limit block + `IncrementSwipes`
call). Replace with:

```go
isSuperlike := req.Action == "superlike"
allowed, _, err := s.repo.TryConsumeQuota(ctx, swiperID, isSuperlike)
if err != nil {
    return nil, err
}
if !allowed {
    return nil, ErrQuotaExceeded
}
```

The removed lines are specifically:

```go
// REMOVE: quota, err := s.repo.GetDailyQuota(ctx, swiperID, time.Now())
// REMOVE: if err != nil { return nil, err }
// REMOVE: isSuperlike := req.Action == "superlike"
// REMOVE: freeSwipes := s.cfg.FreeSwipesPerDay
// REMOVE: freeSuperlikes := s.cfg.FreeSuperlikesPerDay
// REMOVE: if quota.IsPremium { /* skip */ } else { ... if ErrQuotaExceeded ... }
```

And later:

```go
// REMOVE: if err := s.repo.IncrementSwipes(ctx, swiperID, time.Now(), isSuperlike); err != nil {
// REMOVE:     return nil, err
// REMOVE: }
```

`isSuperlike` was previously declared inside the quota block; it is now
declared by the replacement. The surrounding `RecordSwipe` call and match logic
are untouched.

Remove the `time` import from `service.go` only if it is no longer used after
this change. Check: `time.Now()` is used in `ActivateBoost` and `GetBoostStatus`
— `time` stays imported.

Remove `s.cfg.FreeSwipesPerDay` and `s.cfg.FreeSuperlikesPerDay` usage from
`Swipe` only. These fields remain on `config.Config` and are used elsewhere in
the service.

---

## Group D — wiring (`cmd/api/main.go`)

### D1. Add `TryConsumeQuota` to `discoveryQuotaAdapter`

**File:** `cmd/api/main.go`

Add method on `discoveryQuotaAdapter` after `IncrementSwipes`:

```go
func (a *discoveryQuotaAdapter) TryConsumeQuota(
    ctx context.Context, userID uuid.UUID, isSuperlike bool,
) (bool, *discovery.DailyQuota, error) {
    allowed, snap, err := a.sub.TryConsumeQuota(ctx, userID, isSuperlike)
    if err != nil {
        return false, nil, err
    }
    return allowed, &discovery.DailyQuota{
        Swipes:         snap.SwipesUsed,
        Superlikes:     snap.SuperlikesUsed,
        IsPremium:      snap.IsPremium,
        QuotaDate:      time.Now().UTC().Format("2006-01-02"),
        FreeSwipes:     a.sub.Cfg().FreeSwipesPerDay,
        FreeSuperlikes: a.sub.Cfg().FreeSuperlikesPerDay,
    }, nil
}
```

**Cfg() accessor note:** `subscription.Service.cfg` is an unexported field.
`TryConsumeQuota` in the adapter needs the limit values to populate
`DailyQuota.FreeSwipes` and `DailyQuota.FreeSuperlikes`. Options (Forge picks
one):

Option A — expose a `Cfg() *config.Config` method on `subscription.Service` (a
one-liner accessor). This is the cleanest.

Option B — pass `cfg *config.Config` to `discoveryQuotaAdapter` as a second
field alongside `sub`, populated from the same `cfg` passed to `main()`. This
requires a struct field change but avoids modifying `subscription.Service`.

Option C — `discovery.DailyQuota.FreeSwipes`/`FreeSuperlikes` are only used by
the discovery handler (if at all) and are already populated by the old
`GetDailyQuota` adapter; if no production code path reads them, leave them zero
(still correct for quota enforcement, which is now done by `TryConsumeQuota`
returning `allowed`). Forge should grep for callers of those fields before
choosing.

Recommended: Option B (no exported accessor, minimal changes to
`subscription.Service`). Add `cfg *config.Config` field to
`discoveryQuotaAdapter`, set it at construction:

```go
&discoveryQuotaAdapter{PGRepository: discoveryRepo, sub: subscriptionSvc, cfg: cfg}
```

and reference `a.cfg.FreeSwipesPerDay` / `a.cfg.FreeSuperlikesPerDay` in the
method body.

---

## Group E — infrastructure

### E1. Change Valkey `maxmemory-policy` from `allkeys-lru` to `volatile-ttl`

**File:** `docker-compose.yml`

Change line 21:

```
command: ["valkey-server", "--maxmemory", "256mb", "--maxmemory-policy", "allkeys-lru", "--save", ""]
```

to:

```
command: ["valkey-server", "--maxmemory", "256mb", "--maxmemory-policy", "volatile-ttl", "--save", ""]
```

**File:** `docker-compose.override.yml`

No change needed — the override only resets the postgres port mapping.

**No new env vars.** `FreeSwipesPerDay` and `FreeSuperlikesPerDay` are already
in `config.Config` (used in `QuotaToday`). `VALKEY_URL` already exists.

---

## Group F — tests

### F1. Unit tests — `subscription` package

**File:** `internal/subscription/quota_cache_test.go` (NEW)

```
package subscription

Tests:
- TestNextUTCMidnight_Basic: call at 2026-06-18T14:30:00Z → expect 2026-06-19T00:00:00Z
- TestNextUTCMidnight_23_59: call at 2026-06-18T23:59:59Z → expect 2026-06-19T00:00:00Z (TTL≈1s)
- TestNextUTCMidnight_Midnight: call at 2026-06-18T00:00:00Z → expect 2026-06-19T00:00:00Z
- TestQuotaKeys_Format: quotaKeys(userID, day) → keys.Swipes has prefix "pf:quota:", suffix ":swipes"
- TestTryConsumeQuota_PremiumBypass: fake repo + FakeCache; effectiveTier=premium → allowed=true; FakeCache.TryCalls==0
- TestTryConsumeQuota_FailOpen_ErrCache: ErrCache returns ok=false → PG gate used; service returns correct allow/reject based on PG counts; no panic; no 5xx
- TestTryConsumeQuota_FreeUserValkey: FakeCache; limits={swipes:2, superlikes:1}; 2 swipes → allowed; 3rd → not allowed; FakeCache.TryCalls==3
- TestTryConsumeQuota_Noop: NoopCache → ok=false → PG gate path always used; identical to legacy behavior
- TestQuotaSnapshot_ValkeyColdFallback: GetCounters ok=false → snapshot comes from PG
- TestQuotaSnapshot_ValkeyHit: GetCounters ok=true → snapshot from Valkey (no PG repo call for quota)
```

The existing `countingSubRepo` in `service_cache_test.go` must gain a
`TryConsumeQuota`-compatible counting repo. Add `getQuotaCalls` and
`incrementQuotaCalls` counters to `countingSubRepo` and update its stubs
(currently stubs return no-op `&DailyQuota{}`). The existing tests do not use
these fields so no breakage.

---

### F2. Unit tests — `discovery` package

**File:** `internal/discovery/service_swipe_test.go`

Existing tests pass `getDailyQuota` and `incrementSwipes` on `fakeDiscoveryRepo`.
After C3, those fields are no longer called by `Swipe`. The tests that relied on
`getDailyQuota` returning `{IsPremium: true}` for quota bypass must be updated to
use `tryConsumeQuota` returning `(true, &DailyQuota{IsPremium: true}, nil)` — but
since the `fakeDiscoveryRepo` default for the new method is already `(true, ..., nil)`,
existing tests continue to pass without any changes to the test bodies. Forge
must confirm this by running `go test ./internal/discovery/...` after Step C.

Add new test:

```go
// TestSwipe_QuotaExceeded_ErrQuotaExceeded: fakeDiscoveryRepo.tryConsumeQuota
// returns (false, &DailyQuota{}, nil) → Swipe returns ErrQuotaExceeded.
```

---

### F3. Integration tests — cache package

**File:** `internal/platform/cache/cache_integration_test.go` (NEW)

Build tag: `//go:build integration`

Reads `VALKEY_URL` from env; skips with `t.Skip` if unset.

```
TestTryConsume_ConcurrentRace (requires real Valkey):
  - limit N=5, concurrently fire N+K=8 TryConsume calls for same user+day
  - run with t.Parallel + goroutines; use WaitGroup + channel to collect results
  - assert exactly N allowed, K rejected, final counter value == N
  - run go test -race to confirm no data races

TestSeedCounters_ColdKey (requires real Valkey):
  - seed keys with swipes=4 (at limit-1 for limit=5)
  - TryConsume → allowed (count→5)
  - TryConsume again → rejected (count already at limit)
  - assert no Valkey key created with swipes=0 (seed was respected)

TestGetCounters_AbsentKey:
  - call GetCounters for a nonexistent key → ok=true, swipes=0, superlikes=0

TestSeedCounters_NX_NoOverwrite:
  - seed keys with value 3
  - seed again with value 7
  - GetCounters → 3 (NX prevented overwrite)
```

Gate with:
```go
func valkeyURL(t *testing.T) string {
    t.Helper()
    url := os.Getenv("VALKEY_URL")
    if url == "" {
        t.Skip("VALKEY_URL not set; skipping Valkey integration tests")
    }
    return url
}
```

---

## Final validation

After all groups, in order:

1. `go build ./...` — must be clean (zero errors).
2. `go vet ./...` — must be clean.
3. `go test ./...` (without `VALKEY_URL` set) — all tests pass; Valkey
   integration tests self-skip. Subscription Noop path, PG fallback, premium
   bypass all covered by unit tests.
4. With `docker compose up -d valkey` and `VALKEY_URL=redis://localhost:6379`:
   `go test -tags integration -race ./internal/platform/cache/...` — concurrent
   race test passes; exactly N allowed, K rejected.
5. Manually verify `docker-compose.yml` Valkey `volatile-ttl` change takes effect:
   `docker compose up -d valkey && docker exec pairly-fit-backend-valkey-1 valkey-cli config get maxmemory-policy` → `volatile-ttl`.

---

## Files to change

| File | Change type |
|------|-------------|
| `internal/platform/cache/cache.go` | Remove `Incr`; add types + 3 interface methods + `valkeyCache` implementations + `NoopCache` stubs |
| `internal/platform/cache/cachetest/cachetest.go` | Remove `Incr` stubs; add counter fields + 3 method impls on `FakeCache` and `ErrCache` |
| `internal/subscription/quota_cache.go` | NEW — `quotaKeys`, `nextUTCMidnight` helpers |
| `internal/subscription/service.go` | Rewrite `QuotaSnapshot` (Valkey-first); add `TryConsumeQuota` |
| `internal/discovery/repository.go` | Add `TryConsumeQuota` to `DiscoveryRepository` interface; add stub on `PGRepository` |
| `internal/discovery/service.go` | Remove `GetDailyQuota`+`IncrementSwipes` pair from `Swipe`; replace with `TryConsumeQuota` |
| `internal/discovery/service_swipe_test.go` | Add `tryConsumeQuota` field/method to `fakeDiscoveryRepo`; add `TestSwipe_QuotaExceeded` |
| `cmd/api/main.go` | Add `TryConsumeQuota` to `discoveryQuotaAdapter`; add `cfg` field if using Option B |
| `docker-compose.yml` | Change `allkeys-lru` → `volatile-ttl` |
| `internal/subscription/quota_cache_test.go` | NEW — unit tests for helpers + `TryConsumeQuota` |
| `internal/platform/cache/cache_integration_test.go` | NEW — real-Valkey integration tests (build tag: integration) |
