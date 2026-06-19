# Caching — Valkey Phase 3: Cold-Path PG Read Gating — Implementation Plan

Status: ready for Forge
Author: Quill
Design source: `docs/caching-valkey-phase3-design.md` (approved, do not redesign)
Module: `github.com/pairly/fit-backend`

---

## Divergences: real code vs. design anchors

The following facts were verified by reading the source files. Use these over anything
stated in the design doc or the request brief where they differ.

**D1. `valkeyCache.TryConsume` already uses `result.AsIntSlice()`, not `result.ToArray()`.**
The Phase 2 plan mentioned `ToArray()` as a TBD; it was resolved to `AsIntSlice()` in the
shipped code (`cache.go` L232). Do not change this; it has nothing to do with Phase 3.

**D2. `SeedCounters` builder chain is `Nx().Ex(ttl)` (not `Ex(ttl).Nx()`).**
The Phase 2 plan flagged this as an open question. The shipped code confirms `Nx().Ex(ttl)`
(`cache.go` L317, L325). Do not change. Not in Phase 3 scope.

**D3. `cachetest.FakeCache` and `ErrCache` already implement all Phase 2 counter methods.**
`TryConsume`, `GetCounters`, and `SeedCounters` are fully implemented on both test doubles
(`cachetest/cachetest.go` L89-186). Phase 3 adds one method (`CountersExist`) to each.

**D4. `FakeCache.TryConsume` AUTO-CREATES zero-valued keys if absent (L97-103).**
This is the key gotcha for the new warm-path test. After `TryConsumeQuota` calls
`CountersExist` (cold → seed runs → keys created), the subsequent `TryConsume` call
also finds the keys. On the second call, `CountersExist` returns `(true, true, nil)` and
the seed block is skipped. The existing `TestTryConsumeQuota_FreeUserValkey` test already
relies on this and must still pass — see analysis below.

**D5. `quota_cache_test.go` already exists with all tests the brief says "must still pass".**
`TestTryConsumeQuota_PremiumBypass`, `TestTryConsumeQuota_ColdStartAntiBypass`,
`TestTryConsumeQuota_WriteThroughFailure_NoRollback`, and
`TestTryConsumeQuota_ReadAfterWriteConsistency` are all present at their current locations
in `internal/subscription/quota_cache_test.go`. Forge must not delete or rename them.

**D6. `countingSubRepo` already has `getQuotaCalls` and `incrementQuotaCalls` counters.**
These are defined in `service_cache_test.go` L25-28 and used in `quota_cache_test.go`.
The new test `TestTryConsumeQuota_WarmPath_NoPGRead` uses the same spy — no changes to
`service_cache_test.go` are required.

**D7. `cache_integration_test.go` already exists with four integration tests.**
`TestTryConsume_ConcurrentRace`, `TestSeedCounters_ColdKey`, `TestGetCounters_AbsentKey`,
and `TestSeedCounters_NX_NoOverwrite` are shipped. The new `TestCountersExist_WarmAndCold`
appends to this file.

**D8. `service.go` Phase 3 seed block is L226-231.**
The comment reads `// Phase 3: cold-key seeding can be gated behind...` at L226. The block
to replace is L226-231 inclusive (comment + GetQuota + SeedCounters call).

---

## Correctness analysis: existing tests still pass under Phase 3

The following tests are not modified. Here is why each still passes after the service change.

**`TestTryConsumeQuota_PremiumBypass`:**
Premium user exits at `t != domain.TierFree` before the `CountersExist` call. Neither
`getQuotaCalls` nor `fc.TryCalls` accumulate. Assertions `getQuotaCalls==0`,
`TryCalls==0` hold.

**`TestTryConsumeQuota_ColdStartAntiBypass`:**
FakeCache is cold (no counters seeded). `CountersExist` locks `countersMu`, finds
neither `keys.Swipes` nor `keys.Superlikes` in the map, returns `(false, true, nil)`.
`existsOK && !present` = true, so the seed block runs: `GetQuota` returns
`{SwipesUsed:2, SuperlikesUsed:0}`, `SeedCounters` stores swipes=2. `TryConsume` sees
sw=2 at limit=2, returns `Allowed=false`. Assertions hold. `getQuotaCalls==1` (the seed
read). Anti-bypass is intact.

**`TestTryConsumeQuota_WriteThroughFailure_NoRollback`:**
FakeCache is cold on first call. `CountersExist` returns `(false, true, nil)`, seed runs
(PG returns `{SwipesUsed:0}`), seeds at 0. `TryConsume` increments to 1, returns
`Allowed=true`. `IncrementQuota` returns the forced error; warn is logged, no rollback.
Snapshot is `{SwipesUsed:1}`. `incrementQuotaCalls==1`. Valkey counter stays at 1.
All assertions hold. `getQuotaCalls==1` (the seed read — the test does not assert this).

**`TestTryConsumeQuota_ReadAfterWriteConsistency`:**
Cold FakeCache. `CountersExist` → cold → seed from PG (0 used) → `TryConsume` → 1.
`QuotaToday` → `QuotaSnapshot` → `GetCounters` returns sw=1. `today.SwipesUsed==1`.
Assertions hold.

**`TestTryConsumeQuota_FreeUserValkey`:**
Three calls for the same userID. Call 1: cold `CountersExist` → seed from PG (0) →
`TryConsume` (sw 0→1, allowed). Call 2: warm `CountersExist` (both keys present from
the auto-create in TryConsume) → `existsOK && !present` = false → seed skipped →
`TryConsume` (sw 1→2, allowed). Call 3: warm `CountersExist` → seed skipped →
`TryConsume` (sw=2 at limit=2, rejected). `TryCalls==3`. All assertions hold.

---

## Group A — Cache interface + `valkeyCache` implementation

### A1. Add `CountersExist` to the `Cache` interface

**File:** `internal/platform/cache/cache.go`

**Where:** After `SeedCounters` (L87), before the closing `}` of the `Cache` interface.

**Change:** Add one method declaration:

```go
// CountersExist reports whether both per-day quota counter keys are present in
// Valkey. A single EXISTS command is issued for both keys together.
//
//   bothPresent=true,  ok=true  → both keys exist; caller may skip the PG seed.
//   bothPresent=false, ok=true  → at least one key is absent; caller must seed from PG.
//   ok=false                    → Valkey unreachable; caller skips the seed block and
//                                 relies on TryConsume returning ok=false, triggering
//                                 the existing PG-gate fallback.
CountersExist(ctx context.Context, keys QuotaKeys) (bothPresent bool, ok bool, err error)
```

**Acceptance:** `var _ Cache = (*valkeyCache)(nil)` (L91) fails to compile until A2 is
done. Do not run the build until both A1 and A2 are complete.

---

### A2. Implement `valkeyCache.CountersExist`

**File:** `internal/platform/cache/cache.go`

**Where:** After `valkeyCache.SeedCounters` (which ends at L332), before the
`// ---- NoopCache` comment block.

**Change:** Add the method:

```go
func (c *valkeyCache) CountersExist(
	ctx context.Context,
	keys QuotaKeys,
) (bothPresent bool, ok bool, err error) {
	opCtx, cancel := c.opCtx(ctx)
	defer cancel()

	cmd := c.client.B().Exists().Key(keys.Swipes, keys.Superlikes).Build()
	result := c.client.Do(opCtx, cmd)
	if err := result.Error(); err != nil {
		c.log.WarnContext(ctx, "cache CountersExist failed",
			slog.String("swipes_key", keys.Swipes), slog.Any("err", err))
		return false, false, err
	}

	n, err := result.AsInt64()
	if err != nil {
		c.log.WarnContext(ctx, "cache CountersExist decode failed",
			slog.String("swipes_key", keys.Swipes), slog.Any("err", err))
		return false, false, err
	}

	return n == 2, true, nil
}
```

**Pattern notes:**
- Builder chain `c.client.B().Exists().Key(keys.Swipes, keys.Superlikes).Build()` follows
  the same pattern as all other methods — `opCtx`, `c.client.Do`, `result.Error()`,
  `result.AsInt64()`, `c.log.WarnContext` on failure.
- `GetCounters` at L251 is the nearest template for the `AsInt64()` decode path.
- `EXISTS` returns an integer count of how many of the supplied keys exist in Valkey.
  Two keys supplied, two present → n=2 → `bothPresent=true`.
- On error: log at Warn, return `(false, false, err)`. This routes the caller to skip
  the seed block and fall through to `TryConsume`, which will also fail and trigger the
  PG-gate fallback.

**Acceptance:** `go build ./internal/platform/cache/...` passes (compile-time check
`var _ Cache = (*valkeyCache)(nil)` satisfied).

---

### A3. Add `CountersExist` to `NoopCache`

**File:** `internal/platform/cache/cache.go`

**Where:** After `NoopCache.SeedCounters` (L360-362), at the end of the file.

**Change:** Add:

```go
func (n *NoopCache) CountersExist(_ context.Context, _ QuotaKeys) (bool, bool, error) {
	return false, false, nil
}
```

**Why `ok=false`:** `NoopCache` is the kill-switch. `ok=false` causes `existsOK && !present`
to be false, so the seed block is skipped. `TryConsume` also returns `ok=false`, which
triggers the existing PG-gate fallback. Behaviour is identical to today's Noop path.

**Acceptance:** `var _ Cache = (*NoopCache)(nil)` (L92) satisfies. `go build ./...` passes.

---

## Group B — Test doubles

### B1. Add `CountersExist` to `FakeCache`

**File:** `internal/platform/cache/cachetest/cachetest.go`

**Where:** After `FakeCache.SeedCounters` (which ends at L154), before the
`// ---- ErrCache` comment.

**Change:** Add:

```go
// CountersExist reports whether both quota counter keys are present in the in-memory map.
// Returns ok=true always (fake is never "down"). Callers must call SeedCounters (or allow
// TryConsume to auto-create) before CountersExist can return bothPresent=true.
func (f *FakeCache) CountersExist(_ context.Context, keys cache.QuotaKeys) (bool, bool, error) {
	f.countersMu.Lock()
	defer f.countersMu.Unlock()
	_, swOK := f.counters[keys.Swipes]
	_, slOK := f.counters[keys.Superlikes]
	return swOK && slOK, true, nil
}
```

**Behaviour contract:**
- Returns `(false, true, nil)` when either or both keys are absent — cold path.
- Returns `(true, true, nil)` when both keys exist — warm path.
- Returns `ok=true` always — the fake is never simulating Valkey-down. Use `ErrCache` for
  that scenario.
- Guards `countersMu` (same mutex `SeedCounters` and `GetCounters` use).

**Gotcha (see D4):** `TryConsume` auto-creates zero-valued keys for absent keys (L97-103).
This means after the first `TryConsumeQuota` call (which calls `TryConsume`), both keys
will exist in the fake. On the second call, `CountersExist` returns `(true, true, nil)`.
Tests that want to assert the cold path must call `TryConsumeQuota` only once, or must
inspect `getQuotaCalls` on the first call.

**Acceptance:** Package `cachetest` compiles. No existing test in `cachetest` or `subscription`
breaks.

---

### B2. Add `CountersExist` to `ErrCache`

**File:** `internal/platform/cache/cachetest/cachetest.go`

**Where:** After `ErrCache.SeedCounters` (L184-186), at the end of the file.

**Change:** Add:

```go
func (e *ErrCache) CountersExist(_ context.Context, _ cache.QuotaKeys) (bool, bool, error) {
	return false, false, nil // ok=false = Valkey-down signal; routes to PG-gate fallback
}
```

**Why `ok=false`:** `ErrCache` simulates a permanently-down Valkey. Returning `ok=false`
means `existsOK && !present` = false in the service, so the seed block is skipped. Then
`TryConsume` also returns `ok=false`, and the PG-gate fallback runs. The
`TestTryConsumeQuota_FailOpen_ErrCache` test must still pass with this return value.

**Acceptance:** `go build ./internal/platform/cache/...` passes. `ErrCache` satisfies
the `cache.Cache` interface via the compile-time check.

---

## Group C — Service wiring

### C1. Replace the unconditional seed block in `TryConsumeQuota`

**File:** `internal/subscription/service.go`

**Where:** Lines 226-231 (the `// Phase 3:` comment + unconditional GetQuota/SeedCounters block).

**Replace this exact block:**

```go
	// Phase 3: cold-key seeding can be gated behind a GetCounters EXISTS check
	// to avoid the warm-path PG read. For now, seed unconditionally (simpler, correct).
	dq, pgErr := s.repo.GetQuota(ctx, userID, day)
	if pgErr == nil {
		_ = s.cache.SeedCounters(ctx, keys, dq.SwipesUsed, dq.SuperlikesUsed, expireAt)
	}
```

**With this:**

```go
	// Phase 3: skip the PG seed-read on the warm path. Seed from Postgres only when
	// the counter keys are cold (absent), preserving cold-start anti-bypass.
	present, existsOK, _ := s.cache.CountersExist(ctx, keys)
	if existsOK && !present {
		if dq, pgErr := s.repo.GetQuota(ctx, userID, day); pgErr == nil {
			_ = s.cache.SeedCounters(ctx, keys, dq.SwipesUsed, dq.SuperlikesUsed, expireAt)
		}
	}
```

**Nothing else in `TryConsumeQuota` changes.** `s.cache.TryConsume` at L233 and the
PG-gate fallback at L251-266 are untouched.

**No import changes required:** `s.cache.CountersExist` uses `context.Context` and
`cache.QuotaKeys`, both already imported.

**Path-by-path reasoning:**

- Warm path (`existsOK=true, present=true`): `existsOK && !present` = false. Seed block
  skipped. `TryConsume` runs against warm keys. Zero PG reads. This is the win.
- Cold path (`existsOK=true, present=false`): `existsOK && !present` = true. `GetQuota`
  runs, `SeedCounters` NX-seeds both keys. `TryConsume` runs against freshly-seeded keys.
  Anti-bypass preserved: user at PG limit gets denied.
- Valkey-down path (`existsOK=false`): `existsOK && !present` = false. Seed block skipped.
  `TryConsume` returns `ok=false`. PG-gate fallback runs (L251-266). Identical to today.

**Acceptance:** `go build ./internal/subscription/...` passes. All existing tests in
`quota_cache_test.go` pass unchanged (see correctness analysis above).

---

## Group D — New unit tests

### D1. Add `TestTryConsumeQuota_WarmPath_NoPGRead`

**File:** `internal/subscription/quota_cache_test.go`

**Where:** After `TestTryConsumeQuota_ReadAfterWriteConsistency` and before the
`// --- QuotaSnapshot tests` section.

**Test body:**

```go
// TestTryConsumeQuota_WarmPath_NoPGRead proves that when both Valkey counter keys are
// already present, TryConsumeQuota skips GetQuota entirely (zero PG reads). This is
// the Phase 3 warm-path optimisation: a single Valkey EXISTS replaces a Postgres read.
func TestTryConsumeQuota_WarmPath_NoPGRead(t *testing.T) {
	fc := cachetest.NewFakeCache()
	repo := &countingSubRepo{} // free user; GetQuota returns DailyQuota{} if called

	userID := uuid.New()
	now := time.Now()
	day := utcDay(now)
	keys := quotaKeys(userID, day)

	// Pre-seed the FakeCache so CountersExist returns (true, true, nil).
	// SeedCounters NX-seeds both keys; TryConsume will then find them warm.
	err := fc.SeedCounters(context.Background(), keys, 1, 0, nextUTCMidnight(now))
	require.NoError(t, err)

	svc := NewService(repo, quotaCfg(5, 2), slog.Default(), fc)

	allowed, snap, err := svc.TryConsumeQuota(context.Background(), userID, false)

	require.NoError(t, err)
	assert.True(t, allowed, "warm path: swipe must be allowed (1 used, limit=5)")
	assert.Equal(t, 2, snap.SwipesUsed, "warm path: snapshot reflects post-increment count (seeded at 1, incremented to 2)")
	assert.Equal(t, 0, repo.getQuotaCalls, "warm path: PG GetQuota must NOT be called when cache keys are present")
}
```

**Spy used:** `countingSubRepo.getQuotaCalls` (defined in `service_cache_test.go` L26).
`GetQuota` returns `&DailyQuota{}` if called — the test asserts it is never called.

**Why `snap.SwipesUsed == 2`:** `SeedCounters` stores swipes=1. `TryConsume` (warm,
`existsOK && !present` = false, seed skipped) reads sw=1 from the map, increments to 2.

---

### D2. Cold-path coverage note

**`TestTryConsumeQuota_ColdStartAntiBypass` already covers the cold path** end-to-end
(cold FakeCache → `CountersExist` returns cold → seed runs from PG → `TryConsume` with
seeded value → rejection at limit). Add a comment at the top of that test referencing
Phase 3 so the intent is clear:

**File:** `internal/subscription/quota_cache_test.go`

**Where:** The comment block immediately before `TestTryConsumeQuota_ColdStartAntiBypass`
(L154).

**Replace the opening comment line:**

```go
// TestTryConsumeQuota_ColdStartAntiBypass is the security-relevant case
```

**With:**

```go
// TestTryConsumeQuota_ColdStartAntiBypass is the security-relevant case (also covers
// Phase 3 cold path: CountersExist returns cold → seed runs from PG → anti-bypass holds).
```

This is the only change to that test. No assertions change.

---

## Group E — Integration test

### E1. Add `TestCountersExist_WarmAndCold` to the integration test file

**File:** `internal/platform/cache/cache_integration_test.go`

**Where:** Append after `TestSeedCounters_NX_NoOverwrite` (which ends at L144).

**Change:** Add:

```go
// TestCountersExist_WarmAndCold verifies the Phase 3 EXISTS gate against a real Valkey.
// Cold path: fresh keyspace → CountersExist must report bothPresent=false.
// Warm path: after SeedCounters → CountersExist must report bothPresent=true.
func TestCountersExist_WarmAndCold(t *testing.T) {
	c := newIntegrationCache(t)
	keys := uniqueKeys("exists")
	expireAt := time.Now().Add(60 * time.Second)

	// Cold: neither key exists yet.
	bothPresent, ok, err := c.CountersExist(context.Background(), keys)
	require.NoError(t, err)
	assert.True(t, ok, "cold CountersExist must return ok=true (Valkey reachable)")
	assert.False(t, bothPresent, "cold CountersExist must return bothPresent=false (keys absent)")

	// Warm: seed both keys.
	require.NoError(t, c.SeedCounters(context.Background(), keys, 3, 1, expireAt))

	bothPresent2, ok2, err2 := c.CountersExist(context.Background(), keys)
	require.NoError(t, err2)
	assert.True(t, ok2, "warm CountersExist must return ok=true")
	assert.True(t, bothPresent2, "warm CountersExist must return bothPresent=true after SeedCounters")

	// Partial: only the swipes key exists (simulate uneven state).
	keysPartial := uniqueKeys("exists-partial")
	swCmd := c.(*valkeyCache).client.B().Set().Key(keysPartial.Swipes).Value("1").Ex(60 * time.Second).Build()
	c.(*valkeyCache).client.Do(context.Background(), swCmd)

	bothPresent3, ok3, err3 := c.CountersExist(context.Background(), keysPartial)
	require.NoError(t, err3)
	assert.True(t, ok3)
	assert.False(t, bothPresent3, "partial CountersExist (one key absent) must return bothPresent=false")
}
```

**Note on the partial-key sub-case:** The integration test accesses `c.(*valkeyCache)`
to issue a raw SET for just the swipes key. This is acceptable in an integration test file
within the same package (`package cache`). The type assertion is safe because
`newIntegrationCache` returns a `*valkeyCache` wrapped in the `Cache` interface.

**Acceptance:** `go test -tags integration ./internal/platform/cache/...` with
`VALKEY_URL` set passes all five integration tests.

---

## Build / test gate checklist

Forge must run these in order after completing all groups:

1. `go build ./...`
   Must be clean. If it fails, `var _ Cache = (*valkeyCache)(nil)` or
   `var _ Cache = (*NoopCache)(nil)` will identify the missing method.

2. `go vet ./...`
   Must be clean.

3. `go vet -tags integration ./internal/platform/cache/...`
   Must be clean (integration file uses `*valkeyCache` type assertion).

4. `go test ./internal/platform/cache/... ./internal/subscription/...`
   (without `VALKEY_URL` set — integration tests self-skip)
   All unit tests must pass. Key tests to verify explicitly:
   - `TestTryConsumeQuota_PremiumBypass` (getQuotaCalls==0 still holds)
   - `TestTryConsumeQuota_ColdStartAntiBypass` (anti-bypass intact)
   - `TestTryConsumeQuota_WriteThroughFailure_NoRollback`
   - `TestTryConsumeQuota_ReadAfterWriteConsistency`
   - `TestTryConsumeQuota_FreeUserValkey` (TryCalls==3 still holds)
   - `TestTryConsumeQuota_WarmPath_NoPGRead` (NEW — getQuotaCalls==0)

5. With `docker compose up -d valkey` and `VALKEY_URL=redis://localhost:6379`:
   `go test -tags integration -race ./internal/platform/cache/...`
   All five integration tests must pass, including `TestCountersExist_WarmAndCold`.

---

## DO NOT CHANGE

The following are explicitly out of scope for Phase 3. Forge must not touch them.

- `valkeyCache.TryConsume` — Lua script, `AsIntSlice()` decode path, write logic.
- `valkeyCache.SeedCounters` — `Nx().Ex(ttl)` builder chain, NX semantics.
- `valkeyCache.GetCounters` — `IsValkeyNil` miss-as-zero behaviour.
- `NoopCache.TryConsume`, `NoopCache.GetCounters`, `NoopCache.SeedCounters`.
- The PG-gate fallback block in `TryConsumeQuota` (L251-266 of `service.go`).
- The premium bypass path in `TryConsumeQuota` (the `t != domain.TierFree` early return).
- `QuotaSnapshot`, `IncrementQuota`, `QuotaToday` — no changes to these methods.
- `internal/discovery/` — no changes. The new method is consumed only inside
  `subscription.TryConsumeQuota` via the `cache.Cache` interface already held there.
- `cmd/api/main.go` — no changes to wiring or adapters.
- `docker-compose.yml` / `docker-compose.override.yml` — already set to `volatile-ttl`
  from Phase 2.
- Any migration files, HTTP handlers, or repository implementations.

---

## Files to change

| File | Change type | Group |
|------|-------------|-------|
| `internal/platform/cache/cache.go` | Add `CountersExist` to `Cache` interface; add `valkeyCache.CountersExist`; add `NoopCache.CountersExist` | A1, A2, A3 |
| `internal/platform/cache/cachetest/cachetest.go` | Add `FakeCache.CountersExist`; add `ErrCache.CountersExist` | B1, B2 |
| `internal/subscription/service.go` | Replace unconditional seed block with `CountersExist`-gated block (L226-231) | C1 |
| `internal/subscription/quota_cache_test.go` | Add `TestTryConsumeQuota_WarmPath_NoPGRead`; update ColdStartAntiBypass comment | D1, D2 |
| `internal/platform/cache/cache_integration_test.go` | Append `TestCountersExist_WarmAndCold` | E1 |

Total: 5 files. No new files. No dependency changes.

---

## Handoff to Forge

All five files are identified. All method signatures are exact. The one service edit is
a precise six-line replacement at a known line range. The new unit test uses only
existing helpers (`countingSubRepo`, `quotaKeys`, `nextUTCMidnight`, `quotaCfg`,
`cachetest.NewFakeCache`). The integration test appends to an existing file in the same
package. There is no ambiguity left to resolve.

Start with Group A (interface first, then `valkeyCache`, then `NoopCache`) so the build
gate passes before touching test doubles or the service.
