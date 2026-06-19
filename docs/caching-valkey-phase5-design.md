# Valkey Caching — Phase 5: Cache-Stampede Protection (singleflight)

## 1. Goal & Non-Goals

**Goal.** Eliminate the thundering-herd window on the two expensive cached-read paths by coalescing concurrent identical-key misses within a single process: one goroutine ("leader") runs the Postgres load; all concurrently-waiting goroutines share the leader's result.

**Non-goals.**
- Distributed stampede suppression across N instances (per-instance is sufficient; see §4).
- Applying singleflight to any path other than `GetFeed` and `GetProfile` (all other cached reads are cheap/low-cardinality; see §5).
- Changing TTL values, eviction policy, or any other caching behaviour.
- New external dependencies (`golang.org/x/sync` is already in `go.mod` line 125 as indirect; importing `singleflight` promotes it to direct; `go mod tidy` adjusts the `// indirect` comment — no new module is added).

---

## 2. The Stampede Window

Both miss-load sections follow identical cache-aside structure:

```
GetJSON  →  miss  →  [expensive Postgres load]  →  SetJSON  →  return
```

### 2a. `internal/discovery/service.go` — `GetFeed` (L98–140)

Fast path (L101): `GetJSON` returns on hit. Miss path (L105–138): `FindUserByID` + geohash neighbour calculation + `getBoostedUserIDs` + `buildFeedCards` (up to three `ListCandidates` geo queries). This is the most expensive and highest-traffic miss-load in the service.

### 2b. `internal/user/service.go` — `GetProfile` (L51–145)

Fast path (L54): `GetJSON` returns on hit. Miss path (L61–144): five sequential repo calls (`GetProfile`, `GetPhotos`, `GetInterests`, `GetWorkoutTimings`, `GetFitnessGoals`) plus struct assembly. Hit on nearly every authenticated request after any cache-warming path write, but cold at startup or after `Del`.

Under load, an expired or cold key for either path causes N concurrent requests to all miss and all hit Postgres simultaneously.

---

## 3. singleflight Design

### 3a. `Group` field placement

Add one `singleflight.Group` field to each service struct. The group is zero-value-usable (no init required).

```go
// internal/discovery/service.go
import "golang.org/x/sync/singleflight"

type Service struct {
    repo      DiscoveryRepository
    userRepo  UserRepository
    matchRepo MatchNotifier
    enqueuer  OutboxEnqueuer
    cfg       *config.Config
    cache     cache.Cache
    feedTTL   time.Duration
    sfGroup   singleflight.Group  // add
}
```

```go
// internal/user/service.go
import "golang.org/x/sync/singleflight"

type Service struct {
    repo       UserRepository
    storage    storage.BlobStore
    cfg        *config.Config
    outbox     OutboxEnqueuer
    cache      cache.Cache
    profileTTL time.Duration
    sfGroup    singleflight.Group  // add
}
```

`NewService` constructors require no change — the zero value of `singleflight.Group` is ready to use.

### 3b. The `Do`-wrapped closure

The fast-path `GetJSON` call stays OUTSIDE `Do`. Only the miss path enters `Do`. After `Do` returns, callers get the shared value via a type assertion.

#### `GetFeed` — before / after

**Before:**
```go
func (s *Service) GetFeed(ctx context.Context, viewerID uuid.UUID, params FeedParams) ([]DiscoveryCard, error) {
    key := feedKey(viewerID, params)
    var cached []DiscoveryCard
    if found, _ := s.cache.GetJSON(ctx, key, &cached); found {
        return cached, nil
    }

    viewer, err := s.userRepo.FindUserByID(ctx, viewerID)
    // ... miss-load ...
    _ = s.cache.SetJSON(ctx, key, cards, s.feedTTL)
    return cards, nil
}
```

**After:**
```go
func (s *Service) GetFeed(ctx context.Context, viewerID uuid.UUID, params FeedParams) ([]DiscoveryCard, error) {
    key := feedKey(viewerID, params)

    // Fast path: cache hit — no coalescing needed.
    var cached []DiscoveryCard
    if found, _ := s.cache.GetJSON(ctx, key, &cached); found {
        return cached, nil
    }

    // Miss path: coalesce concurrent identical-key misses.
    val, err, _ := s.sfGroup.Do(key, func() (any, error) {
        // Double-check: the leader may have populated the cache while this
        // goroutine was queuing behind a previous Do call.
        var dc []DiscoveryCard
        if found, _ := s.cache.GetJSON(ctx, key, &dc); found {
            return dc, nil
        }

        viewer, err := s.userRepo.FindUserByID(ctx, viewerID)
        if err != nil {
            if !errors.Is(err, ErrProfileNotFound) {
                return nil, err
            }
            viewer = &UserProfile{ID: viewerID}
        }

        centerHash := ""
        if viewer.Geohash != nil && *viewer.Geohash != "" {
            centerHash = *viewer.Geohash
        } else if viewer.Lat != nil && viewer.Lng != nil {
            centerHash = geohash.EncodeWithPrecision(*viewer.Lat, *viewer.Lng, 5)
        }

        var neighbors []string
        if centerHash != "" {
            neighbors = getNeighborHashes(centerHash)
        }

        boostedIDs, err := s.getBoostedUserIDs(ctx)
        if err != nil {
            return nil, err
        }

        cards, err := s.buildFeedCards(ctx, viewer, neighbors, params, boostedIDs)
        if err != nil {
            return nil, err
        }

        _ = s.cache.SetJSON(ctx, key, cards, s.feedTTL)
        return cards, nil
    })
    if err != nil {
        return nil, err
    }
    return val.([]DiscoveryCard), nil
}
```

#### `GetProfile` — after (key changes only)

```go
func (s *Service) GetProfile(ctx context.Context, userID uuid.UUID, verifiedGender string) (*ProfileResponse, error) {
    key := profileKey(userID)

    // Fast path: cache hit.
    var cached ProfileResponse
    if found, _ := s.cache.GetJSON(ctx, key, &cached); found {
        cached.VerifiedGender = verifiedGender  // JWT claim, never cached
        return &cached, nil
    }

    // Miss path: coalesce.
    val, err, _ := s.sfGroup.Do(key, func() (any, error) {
        // Double-check.
        var dc ProfileResponse
        if found, _ := s.cache.GetJSON(ctx, key, &dc); found {
            return &dc, nil
        }

        p, err := s.repo.GetProfile(ctx, userID)
        if err != nil {
            if errors.Is(err, ErrNotFound) {
                return nil, ErrNotFound
            }
            return nil, fmt.Errorf("getting profile: %w", err)
        }

        // ... all existing repo calls and resp assembly ...

        _ = s.cache.SetJSON(ctx, key, resp, s.profileTTL)
        return resp, nil  // VerifiedGender NOT set here — see §3c
    })
    if err != nil {
        return nil, err
    }
    resp := val.(*ProfileResponse)
    // Stamp verifiedGender AFTER the shared load, on the caller's copy.
    // See §3c for why this is safe.
    result := *resp              // shallow copy of the struct
    result.VerifiedGender = verifiedGender
    return &result, nil
}
```

### 3c. Return-value typing and aliasing

`singleflight.Group.Do` signature:
```go
func (g *Group) Do(key string, fn func() (any, error)) (v any, err error, shared bool)
```

**Type assertions:**
- `GetFeed`: `val.([]DiscoveryCard)` — a slice header (pointer + len + cap). Safe because `appendCandidateCards` is only called inside the `fn` closure; the returned slice is never mutated by the caller. The handler at `handler.go:101` calls `httpx.OK(c, cards)` which JSON-marshals the slice read-only. No mutation.
- `GetProfile`: `val.(*ProfileResponse)` — a pointer to a struct.

**The aliasing concern — `verifiedGender` stamping.**

Before Phase 5, `GetProfile` builds a fresh `*ProfileResponse` per miss-load and stamps `VerifiedGender` directly onto it before returning. With singleflight, all M waiters share ONE `*ProfileResponse`. If each waiter wrote `resp.VerifiedGender = verifiedGender` on the shared pointer, the last write would win and all waiters would observe that last waiter's gender — a data race and a correctness bug.

Resolution (shown in §3b): the `fn` closure does NOT set `VerifiedGender` on `resp` before storing it in the cache or returning it from `Do`. After `Do` returns, each caller takes a shallow copy (`result := *resp`) and stamps their own `verifiedGender` onto the copy before returning to the HTTP handler. The shallow copy is safe because all fields of `ProfileResponse` that reference external memory (slices: `Photos`, `Interests`, `WorkoutTimings`, `FitnessGoals`) are read-only after construction — the handler marshals them to JSON and does not mutate them.

**The `shared` bool** (`_, err, _` — third return) can be ignored. It is informational (true when the caller got a coalesced result). Logging it is optional and adds no correctness value.

### 3d. Error semantics and fail-open

`singleflight.Do` propagates the `fn` error to all waiting goroutines. This matches current behaviour exactly: today a PG error on miss-load is returned per-request; under `Do`, all M waiters receive the same error from the same failed load.

- **Fail-open preserved.** A Valkey fault inside `fn` (the double-check `GetJSON`) is ignored (`if found, _ := ...`). A PG error is returned as an `error` — same as before. No change to the fail-open contract.
- **Transient errors are not sticky.** `Do` removes the in-flight entry as soon as `fn` returns, whether it returns a result or an error. A subsequent request on the same key will start a new `Do` call; the error is NOT cached. `Forget` is therefore unnecessary.
- **`DoChan` + context is not needed** for this synchronous path. `DoChan` is useful when you need to select on context cancellation while blocked on a slow leader. Here, the leader itself holds a `context.Context` from the request; if the caller's context is cancelled, the PG queries inside `fn` will return early. For correctness this is sufficient — a waiter whose context is cancelled will receive the error or result whenever `fn` finishes (which may be quickly if the leader's context also cancelled). This is acceptable.

### 3e. Key correctness

`feedKey(viewerID, params)` — produces a string that encodes the viewer UUID and an FNV hash of all filter params (radius, min/max age by VALUE via `intPtrKey`, cursor, limit, sorted interests). Two different viewers produce different keys. Two requests from the same viewer with the same params produce the same key. Coalescing granularity is correct.

Phase-1 BUG1 note: `intPtrKey` (L162–167) was added specifically to format `*int` by value, not pointer address. The fix is already in place. Distinct age values produce distinct keys; identical age values produce the same key. singleflight relies on this being correct and it is.

`profileKey(userID)` — `"pf:user:profile:" + id.String() + ":v1"`. Granularity is one key per user UUID. Correct.

---

## 4. Per-Instance Scope

`singleflight.Group` is an in-process data structure. Coalescing happens only within one process instance.

Across N instances: in the worst case N concurrent requests on N separate instances, each with a cold key, will each elect one leader per instance — producing N Postgres loads instead of the previous N×concurrency loads. This is a large, practical reduction at zero infrastructure cost.

A distributed lock (Redis/Valkey SET NX + TTL) would reduce this to ≤1 load globally but adds round-trip latency to every miss, requires lease refresh logic, and introduces distributed failure modes. The additional benefit does not justify the complexity for this workload. Per-instance singleflight is sufficient.

---

## 5. Scope: Why Catalog Reads Are Excluded

Four other paths use the same `GetJSON`/`SetJSON` cache-aside pattern:

| Path | Key cardinality | Miss cost |
|---|---|---|
| `coach/service.go` `ListCoachCatalog` | 1 (global key `coachCatalogListKey`) | Low — single `SELECT *` |
| `nutritionist/service.go` `ListNutritionistCatalog` | 1 (global key `nutritionistCatalogListKey`) | Low — single `SELECT *` |
| `subscription/service.go` entitlement | per-user | Low — single `SELECT` |
| `user/service.go` `GetPublicProfile` | not cached (no `GetJSON`/`SetJSON`) | N/A |

The catalog reads use a single global key: all concurrent misses coalesce trivially (there is only one in-flight key at a time), but the load itself is a single cheap query with no geo computation. The marginal benefit of singleflight is low. Including them would expand the diff with no material gain. Exclude.

The subscription entitlement read is per-user but also a single lightweight query. Exclude.

---

## 6. Testing Strategy

### Unit tests — `internal/discovery/service_test.go` additions

1. **Coalescing test (GetFeed cold key).**
   Construct a `Service` with a counting stub `UserRepository` and a stub `DiscoveryRepository`. Set cache to a `NoopCache` (Phase-1 type). Call `GetFeed` with N goroutines concurrently on the same viewerID+params. Assert:
   - `userRepo.FindUserByID` was called exactly once (the leader load).
   - All N goroutines returned equal results (same cards, no error).

2. **Cache-hit fast path unchanged.**
   Pre-populate the stub cache with a result for the key. Call `GetFeed`. Assert `FindUserByID` was NOT called (the fast-path `GetJSON` returned before entering `Do`).

3. **Error propagates to all waiters.**
   Make the stub `userRepo.FindUserByID` return a non-`ErrProfileNotFound` error. Call `GetFeed` concurrently. Assert all N goroutines received the error.

4. **Distinct keys do not coalesce.**
   Two different viewerIDs with different params produce different keys. Both should independently hit Postgres. Assert `FindUserByID` was called twice (once per leader).

### Unit tests — `internal/user/service_test.go` additions

Same four test shapes for `GetProfile`:
1. N concurrent misses → repo called once, all N get equal results.
2. Cache-hit fast path → repo not called.
3. Error propagates to all waiters.
4. Different userIDs → each calls repo independently.
5. **VerifiedGender isolation test.** Two concurrent waiters with DIFFERENT `verifiedGender` values on a cold key. Assert each waiter's returned `resp.VerifiedGender` equals its own input, not the other waiter's.

---

## 7. Risks / Edge Cases

| Risk | Assessment |
|---|---|
| `verifiedGender` aliasing | Mitigated by shallow-copy pattern in §3c. Each caller stamps their own gender on their own copy. |
| Slow leader blocks all waiters | Acceptable. The leader is doing the same PG work a waiter would have done anyway. The net effect is fewer total PG connections under load. |
| Context cancellation of a waiter while leader is slow | Waiters block until `fn` returns. If the leader's own context cancels, `fn` returns quickly and the error propagates. Waiter goroutines are bounded by `fn` completion — no leak. |
| `shared` bool semantics | When `shared == true`, the returned value came from another goroutine's `fn`. This has no correctness implication here since both the leader and waiters return read-only values. Ignore. |
| Double-check `GetJSON` inside `Do` calling Valkey on every leader | This is one extra Valkey round-trip per leader (not per waiter). The double-check avoids a redundant PG load in the edge case where a previous leader just populated the cache between the outer `GetJSON` miss and `Do` acquiring the lock. The cost is negligible. |
| `singleflight.Group` not reset between tests | The group is per-`Service` instance. Tests that construct a fresh `Service` per test case get a fresh group. Standard pattern — no issue. |

---

## 8. Rollback

Remove the `Do` wrapper from both `GetFeed` and `GetProfile`, reverting to the existing direct miss-load path. No schema change, no config change, no external state to clean up. The `sfGroup` field and the `singleflight` import can then be removed. The rollback is a single-file change per service.

---

## Handoff to Quill

Implementation plan should cover:

1. Add `sfGroup singleflight.Group` field to `discovery.Service` and `user.Service`.
2. Rewrite the miss path in `GetFeed` with `sfGroup.Do`, including the double-check, exact closure body, and `val.([]DiscoveryCard)` assertion.
3. Rewrite the miss path in `GetProfile` with `sfGroup.Do`, including the double-check, closure body that does NOT set `VerifiedGender`, and the post-`Do` shallow-copy + stamp pattern.
4. Run `go mod tidy` to promote `golang.org/x/sync` from indirect to direct.
5. Write the five unit tests for `GetFeed` and five for `GetProfile` as specified in §6.
6. Confirm `go test -race ./internal/discovery/... ./internal/user/...` passes cleanly.
