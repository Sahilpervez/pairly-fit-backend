# Valkey Caching Phase 3 Design — Cold-Path PG Read Gating

**Status:** Design complete — not yet implemented  
**Date:** 2026-06-19  
**Scope:** `internal/platform/cache/cache.go`, `internal/platform/cache/cachetest/cachetest.go`, `internal/subscription/service.go`

---

## 1. Goal & Non-Goals

**Goal:** Eliminate the unconditional Postgres `GetQuota` read that happens on every free-user swipe in `TryConsumeQuota`. When the Valkey counter keys are already warm (the common path after the first swipe of the day), the service should reach TryConsume with zero Postgres round-trips. A single `EXISTS` command to Valkey gates the decision.

**Non-goals:**
- Not changing the cold-path semantics — the anti-bypass seed from Postgres remains.
- Not changing the write-through `IncrementQuota` call on a successful swipe.
- Not touching premium users, `QuotaSnapshot`, or any other service methods.
- Not adding new dependencies or abstraction layers beyond one new interface method.

---

## 2. Why `GetCounters` Cannot Gate the Seed

`GetCounters` treats `IsValkeyNil` (absent key) as a legitimately-zero result and returns `(0, 0, true, nil)`. This is correct for the read path — a counter that has never been incremented today is genuinely 0. However, it means `GetCounters` returns the same value for two meaningfully different states:

| State | `GetCounters` return |
|---|---|
| Key absent (cold) | `(0, 0, true, nil)` |
| Key present, value = 0 (hypothetical; never occurs in practice because the first INCR leaves the key at 1, but conceptually…) | `(0, 0, true, nil)` |

There is no way to distinguish "key was not there" from "key was there with value 0" using `GetCounters`. A real `EXISTS` command is required; it returns an integer count of how many of the supplied keys actually exist, making the distinction explicit.

---

## 3. The EXISTS Gate Design

### New Cache Interface Method

```go
// CountersExist reports whether both per-day quota counter keys are present in
// Valkey. A single EXISTS command is issued for both keys together.
//
//   bothPresent=true, ok=true  → both keys exist; skip the PG seed.
//   bothPresent=false, ok=true → at least one key is absent; seed from PG.
//   ok=false                   → Valkey unreachable; caller must skip seed and
//                                rely on TryConsume returning ok=false, which
//                                triggers the existing PG-gate fallback.
CountersExist(ctx context.Context, keys QuotaKeys) (bothPresent bool, ok bool, err error)
```

**Why `bothPresent = (count == 2)` rather than checking either key individually:**  
The Phase 2 design guarantees both keys are created together by `SeedCounters` (SET NX on both in the same call, same TTL = next UTC midnight). Under `volatile-ttl` eviction, the policy targets the key with the nearest expiry. Because both keys share the same EXPIREAT, they are evicted together (or neither). A hypothetical state where only one key exists indicates a mid-seed race or an unusual eviction ordering — treating that as cold (bothPresent=false) and re-seeding via NX is safe because NX is idempotent for the key that is already present.

### Updated `TryConsumeQuota` Logic (Service Layer)

```
// Phase 3: gate the PG read+seed behind an EXISTS check.
present, existsOK, _ := s.cache.CountersExist(ctx, keys)
if existsOK && !present {
    if dq, pgErr := s.repo.GetQuota(ctx, userID, day); pgErr == nil {
        _ = s.cache.SeedCounters(ctx, keys, dq.SwipesUsed, dq.SuperlikesUsed, expireAt)
    }
}
res, ok, _ := s.cache.TryConsume(ctx, keys, limits, isSuperlike, expireAt)
// ... (rest unchanged)
```

The error return from `CountersExist` is intentionally ignored in the call above (the `_`) because `ok=false` already encodes the failure signal: `existsOK && !present` is false when `existsOK=false`, so the seed block is skipped. The subsequent `TryConsume` then also returns `ok=false` (Valkey is down), triggering the existing PG-gate fallback path. No behavioural change from today's Valkey-down handling.

### Three Traced Paths

**Path A — Warm** (`existsOK=true, bothPresent=true`):  
- `CountersExist` returns `(true, true, nil)`.
- Seed block is skipped (`existsOK && !present` = false).
- `TryConsume` issues the Lua EVAL atomically. One Valkey round-trip (EXISTS) + one Valkey round-trip (EVAL) = two Valkey ops, zero Postgres reads.
- Net change from today: -1 PG `GetQuota`, +1 Valkey `EXISTS`. This is the win — Valkey EXISTS latency is ~0.1 ms vs ~1-5 ms for a Postgres query under typical load.

**Path B — Cold** (`existsOK=true, bothPresent=false`):  
- `CountersExist` returns `(false, true, nil)`.
- Seed block executes: `GetQuota` from Postgres, then `SeedCounters` (SET NX on both keys).
- `TryConsume` then runs against the freshly-seeded keys.
- Total: 1 Valkey EXISTS + 1 PG GetQuota + 1 Valkey SeedCounters (2 SET NX commands) + 1 Valkey EVAL.
- Behaviour identical to Phase 2 for the first swipe of the day or after a key eviction. Anti-bypass preserved: if the user was at their limit before the key evicted, SeedCounters sets the counter to their real usage and TryConsume correctly denies the swipe.

**Path C — Down** (`existsOK=false`):  
- `CountersExist` returns `(_, false, err)`.
- Seed block is skipped (condition is false).
- `TryConsume` is called; Valkey is down, returns `ok=false`.
- Service falls through to the existing pure-PG gate (lines 251–266 of `service.go`).
- Behaviour identical to today's Valkey-down path. No regression.

---

## 4. New `CountersExist` Signatures per Implementation

### `valkeyCache` (production)

```go
func (c *valkeyCache) CountersExist(
    ctx context.Context,
    keys cache.QuotaKeys,
) (bothPresent bool, ok bool, err error)
```

Implementation: build `client.B().Exists().Key(keys.Swipes, keys.Superlikes).Build()`, call `client.Do(opCtx, cmd)`, read count via `result.AsInt64()`. Return `(count == 2, true, nil)` on success. On any non-nil error: log at Warn (matching existing patterns), return `(false, false, err)`.

The `valkey-go` v1.0.75 builder chain for EXISTS on multiple keys is:
```
client.B().Exists().Key(k1, k2).Build()
```
The response integer is the count of keys that exist. Reading it: `result.AsInt64()`.

### `NoopCache` (empty VALKEY_URL)

```go
func (n *NoopCache) CountersExist(_ context.Context, _ cache.QuotaKeys) (bool, bool, error) {
    return false, false, nil
}
```

`ok=false` routes all callers to the PG-gate fallback, which is the correct no-cache behaviour. The seed block is also skipped (condition `existsOK && !present` = false), so the PG read inside the seed block would be redundant — it is still taken, but only in the TryConsume fallback path where it was always taken. Correct.

### `cachetest.FakeCache` (unit tests)

```go
func (f *FakeCache) CountersExist(_ context.Context, keys cache.QuotaKeys) (bool, bool, error) {
    f.countersMu.Lock()
    defer f.countersMu.Unlock()
    _, swOK := f.counters[keys.Swipes]
    _, slOK := f.counters[keys.Superlikes]
    return swOK && slOK, true, nil
}
```

Returns `ok=true` always (fake is never down). Matches `SeedCounters`'s NX semantics: keys are present if and only if a seed or TryConsume has already placed them.

### `cachetest.ErrCache` (always-failing tests)

```go
func (e *ErrCache) CountersExist(_ context.Context, _ cache.QuotaKeys) (bool, bool, error) {
    return false, false, nil // ok=false = Valkey-down signal
}
```

---

## 5. Correctness Invariants and Tests

### Existing tests that MUST still pass unchanged

| Test | What it proves |
|---|---|
| `TestColdStartAntiBypass` | Cold path: user at limit in PG, keys absent → TryConsume denies. If EXISTS gate is introduced correctly, the seed must still run on cold path. |
| `TestWriteThroughFailure_NoRollback` | PG write-through failure after a Valkey INCR must not roll back the Valkey state. No change to this path. |
| `TestReadAfterWriteConsistency` | Snapshot immediately after a swipe reflects the incremented count. No change. |
| `TestPremiumBypass` | Premium users must have `getQuotaCalls == 0`. No change — premium exits before the EXISTS gate. |

### New tests to add

**`TestWarmPath_NoPGRead`**  
Setup: `FakeCache` with counters already seeded (call `SeedCounters` directly before the test). Call `TryConsumeQuota`. Assert: `repo.getQuotaCalls == 0`.

**`TestExistsGate_BothMustExist`**  
Setup: `FakeCache` with only `keys.Swipes` counter present, `keys.Superlikes` absent (manipulate `counters` map directly). Assert: `CountersExist` returns `(false, true, nil)`. The service must then seed and not bypass the PG read.

**Integration: `TestCountersExist_WarmAndCold`** (real Valkey in CI)  
- Cold: call `CountersExist` against a fresh keyspace → expect `(false, true, nil)`.
- Warm: call `SeedCounters` then `CountersExist` → expect `(true, true, nil)`.

---

## 6. Risks and Edge Cases

**Cold-start race (two concurrent first-swipes):**  
Both goroutines call `CountersExist` and both see `bothPresent=false`. Both fetch PG and call `SeedCounters`. The second `SeedCounters` call hits `SET NX` on already-present keys — NX makes it a no-op. Both then call `TryConsume` with the atomic Lua script, which is serialised inside Valkey. One swipe will be counted once. Net cost: one redundant PG `GetQuota` call, no correctness loss. This race already existed in Phase 2; Phase 3 does not widen it.

**Independent single-key eviction under `volatile-ttl`:**  
If `volatile-ttl` evicts only the swipes key before the superlikes key (unusual, as they share the same TTL), `CountersExist` returns `(false, true, nil)`. The seed runs with SET NX. NX succeeds for the missing key and is a no-op for the present key. Both keys now exist with the correct seeded value and TTL. TryConsume proceeds. Correct.

**New process start (warm Valkey, fresh process):**  
Keys are in Valkey from before the restart. `CountersExist` returns `(true, true, nil)`. No PG read needed. The Lua script's INCR is correct because the existing counter values are the source of truth. This is the primary win of Phase 3 — processes restarting during the day no longer impose a PG read on every swipe until a new day.

**EXISTS round-trip cost:**  
On the warm path, Phase 3 adds one Valkey EXISTS call and removes one PG GetQuota. Since Valkey EXISTS is a single key lookup (~0.1 ms) vs a Postgres indexed read (~1-5 ms), the warm path is net faster. On the cold path, the EXISTS call is an additional Valkey round-trip on top of the PG read, adding ~0.1 ms to a path that already costs ~1-5 ms. This is acceptable.

---

## 7. Rollback

Phase 3 is an additive interface change. Rollback options in order of preference:

1. **Revert to unconditional seed:** Remove the `CountersExist` call in `TryConsumeQuota` and restore the unconditional `dq, pgErr := s.repo.GetQuota(...)` + `SeedCounters` block. This is exactly the Phase 2 behaviour and requires no interface changes to stay shipped.

2. **Kill switch via `VALKEY_URL`:** Unsetting `VALKEY_URL` activates `NoopCache`, which returns `ok=false` from `CountersExist`, skipping the EXISTS gate and routing all quota decisions to the PG fallback path. This already works and is unchanged from Phase 1/2.

3. **Feature flag (not recommended):** The blast radius is small enough that a code revert is preferable to adding flag-checking complexity.

---

## 8. File Locations and Interface Slot

The new method slots in after `SeedCounters` in the `Cache` interface defined at `/home/sahilpervez/Desktop/work/pairly-fit-backend/internal/platform/cache/cache.go` (line 63–88). The compile-time checks at lines 91–92 (`var _ Cache = (*valkeyCache)(nil)` and `var _ Cache = (*NoopCache)(nil)`) will catch missing implementations at build time.

Both `FakeCache` and `ErrCache` in `/home/sahilpervez/Desktop/work/pairly-fit-backend/internal/platform/cache/cachetest/cachetest.go` must receive the new method to satisfy the interface (they are used in test files that import `cache.Cache` via the `newSubSvc` constructor).

Service change is confined to the seed block in `TryConsumeQuota` at `/home/sahilpervez/Desktop/work/pairly-fit-backend/internal/subscription/service.go` lines 227–231. No other call sites are affected.
