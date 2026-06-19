# Valkey Caching Phase 5 — Implementation Plan
## Cache-Stampede Protection via `singleflight`

**Design authority:** `docs/caching-valkey-phase5-design.md` (approved, authoritative).
**Phases already shipped:** 1–4 (fail-open read-through, atomic quota counters, cold-path gating, distributed rate limiting + idempotency).

---

## Goal

Eliminate the thundering-herd window on the two most expensive cached-read paths (`GetFeed`, `GetProfile`) by coalescing concurrent identical-key misses within a single process. One goroutine runs the Postgres load; all concurrent waiters share the leader's result.

---

## Current State

Both paths use the cache-aside pattern:

```
GetJSON → miss → [expensive Postgres load] → SetJSON → return
```

Under concurrent load, when a key expires or is cold, N goroutines all miss the fast-path `GetJSON` simultaneously and each fires a separate Postgres load. For `GetFeed` this means up to three `ListCandidates` geo queries per waiter; for `GetProfile` five sequential repo calls per waiter.

---

## DO-NOT-CHANGE List

- TTL values (`FeedTTL`, `ProfileTTL`) — no change.
- Eviction policy — no change.
- `NoopCache` semantics — no change (singleflight still applies; the double-check `GetJSON` inside `Do` returns `false` from `NoopCache`, the leader loads from PG, all waiters share that load — the kill-switch behaviour is unchanged).
- Cache-aside in `coach/service.go`, `nutritionist/service.go`, `subscription/service.go` — excluded per design §5.
- `NewService` constructors in both packages — zero-value `singleflight.Group` is usable without init; no constructor change.
- The fast-path `GetJSON` call outside `Do` — stays outside.

---

## Proposed Approach

Add `sfGroup singleflight.Group` to each service struct. Wrap only the miss path in `sfGroup.Do`. The fast-path `GetJSON` remains outside `Do`. Inside `Do`, a double-check `GetJSON` handles the case where a previous leader already populated the cache before this leader acquired the in-flight lock.

For `GetProfile`, the existing inline `VerifiedGender: verifiedGender` field in the struct literal is a data-race hazard under singleflight because all M waiters would share a single `*ProfileResponse`. The fix: remove `VerifiedGender` from the closure's struct literal entirely; after `Do` returns, each caller takes a shallow copy of the shared `*ProfileResponse` and stamps its own `verifiedGender` onto the copy.

---

## Files to Change

### Group A — `internal/discovery/service.go`

**A1. Import block**

Add `"golang.org/x/sync/singleflight"` to the import block. No other import changes.

**A2. `Service` struct (L67–75)**

Add field `sfGroup singleflight.Group` after `feedTTL time.Duration`. The field is zero-value-usable; no constructor change.

**A3. `GetFeed` body (L98–140)**

Replace the current miss path (L105–139) with a `sfGroup.Do` call. The exact shape, per design §3b:

```
func (s *Service) GetFeed(ctx, viewerID, params) ([]DiscoveryCard, error) {
    key := feedKey(viewerID, params)

    // Fast path — stays OUTSIDE Do.
    var cached []DiscoveryCard
    if found, _ := s.cache.GetJSON(ctx, key, &cached); found {
        return cached, nil
    }

    // Miss path — coalesce.
    val, err, _ := s.sfGroup.Do(key, func() (any, error) {
        // Double-check: leader re-reads cache in case a previous leader
        // already populated it while this goroutine queued.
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

Notes:
- The third return of `Do` (`shared bool`) is discarded via `_`.
- Type assertion is `val.([]DiscoveryCard)`. Safe because the returned slice is never mutated by the caller — `handler.go` JSON-marshals it read-only.
- All existing logic (geohash, neighbors, getBoostedUserIDs, buildFeedCards) moves verbatim inside the closure.

---

### Group B — `internal/user/service.go`

**B1. Import block**

Add `"golang.org/x/sync/singleflight"` to the import block. No other import changes.

**B2. `Service` struct (L29–36)**

Add field `sfGroup singleflight.Group` after `profileTTL time.Duration`. Zero-value-usable; no constructor change.

**B3. `GetProfile` body (L51–146)**

Three precise edits, applied together:

1. **Fast-path block (L54–59) — no change.** The existing pattern `if found, _ := s.cache.GetJSON(...); found { cached.VerifiedGender = verifiedGender; return &cached, nil }` is correct and stays outside `Do`.

2. **Miss path — wrap in `sfGroup.Do`.** Replace the current miss body (L61–145) with a `Do` call. Inside the closure:
   - Add the double-check `GetJSON` at the top (same pattern as Group A).
   - Move all existing repo calls (`GetProfile`, `GetPhotos`, `GetInterests`, `GetWorkoutTimings`, `GetFitnessGoals`) and all struct-assembly logic verbatim inside the closure.
   - **Remove `VerifiedGender: verifiedGender` from the `resp := &ProfileResponse{...}` struct literal.** This is the critical aliasing fix — the cached struct must not carry a caller-specific JWT claim.
   - The closure returns `resp, nil` (type `*ProfileResponse`).

3. **Post-`Do` shallow copy and stamp.** After `Do` returns and `err` is checked, replace any direct `return val.(*ProfileResponse), nil` with the two-line pattern:

```go
resp := val.(*ProfileResponse)
result := *resp                        // shallow copy — each caller gets their own struct
result.VerifiedGender = verifiedGender // stamp JWT claim onto this caller's copy
return &result, nil
```

   The shallow copy is safe: all slice fields (`Photos`, `Interests`, `WorkoutTimings`, `FitnessGoals`) are read-only after construction — the handler marshals them to JSON without mutation.

Full shape of the rewritten function, per design §3b:

```
func (s *Service) GetProfile(ctx, userID, verifiedGender) (*ProfileResponse, error) {
    key := profileKey(userID)

    // Fast path — stays OUTSIDE Do, stamps verifiedGender on hit.
    var cached ProfileResponse
    if found, _ := s.cache.GetJSON(ctx, key, &cached); found {
        cached.VerifiedGender = verifiedGender
        return &cached, nil
    }

    // Miss path — coalesce.
    val, err, _ := s.sfGroup.Do(key, func() (any, error) {
        var dc ProfileResponse
        if found, _ := s.cache.GetJSON(ctx, key, &dc); found {
            return &dc, nil
        }

        p, err := s.repo.GetProfile(ctx, userID)
        if err != nil {
            if errors.Is(err, ErrNotFound) { return nil, ErrNotFound }
            return nil, fmt.Errorf("getting profile: %w", err)
        }
        photos, err := s.repo.GetPhotos(ctx, userID)
        ...
        // [all existing assembly logic unchanged]
        resp := &ProfileResponse{
            ID:             userID,
            DisplayName:    displayName,
            Age:            age,
            Bio:            bio,
            Photos:         photoURLs,
            Lat:            p.Lat,
            Lng:            p.Lng,
            City:           city,
            Country:        country,
            FitnessLevel:   p.FitnessLevel,
            WomenOnlyMode:  p.WomenOnlyMode,
            Interests:      interests,
            WorkoutTimings: timings,
            FitnessGoals:   goals,
            // VerifiedGender intentionally omitted — stamped per-caller below
            OnboardingDone: p.OnboardingDone,
            IsPremium:      isPremium,
        }
        _ = s.cache.SetJSON(ctx, key, resp, s.profileTTL)
        return resp, nil
    })
    if err != nil {
        return nil, err
    }
    resp := val.(*ProfileResponse)
    result := *resp
    result.VerifiedGender = verifiedGender
    return &result, nil
}
```

---

### Group C — `go.mod` / `go.sum`

After production edits are complete, run:

```
go mod tidy
```

`golang.org/x/sync v0.20.0` is already present at line 125 of `go.mod` as `// indirect`. Importing `singleflight` in two production files promotes it to a direct dependency; `go mod tidy` removes the `// indirect` comment. No new module is downloaded; `go.sum` entries are already present.

Forge must run `go mod tidy` as the final step before committing.

---

### Group D — New Test Functions

#### D1. `internal/discovery/service_cache_test.go` — append 4 new test functions

All new tests are in `package discovery`. Existing infrastructure to reuse:
- `countingFeedRepo` (already defined in this file): embeds `fakeDiscoveryRepo` and counts `ListCandidates` calls.
- `fakeUserRepository` (defined in `service_swipe_test.go`): `FindUserByID` returns `nil, ErrProfileNotFound` by default.
- `newFeedSvc(repo DiscoveryRepository, c cache.Cache) *Service` (already defined in this file).
- `feedCfg() *config.Config` (already defined in this file).
- `intPtr(v int) *int` (already defined in this file).
- `cachetest.NewFakeCache()` and `cachetest.ErrCache{}`.
- `minimalConfig()` (defined in `service_swipe_test.go`).

**Do NOT re-declare** any of the above. The new test functions may use them directly since all test files share the same `package discovery`.

For the coalescing tests, a `countingUserRepo` is needed (separate from `fakeUserRepository` which always returns `ErrProfileNotFound`). Forge must declare a small new counting stub in this file — it must satisfy `UserRepository`:

```go
// countingUserRepo counts FindUserByID calls for singleflight coalescing assertions.
// It uses a mutex to be safe under concurrent access.
type countingUserRepo struct {
    mu    sync.Mutex
    calls int
}

func (r *countingUserRepo) FindUserByID(_ context.Context, id uuid.UUID) (*UserProfile, error) {
    r.mu.Lock()
    r.calls++
    r.mu.Unlock()
    return &UserProfile{ID: id}, nil
}
```

Import `"sync"` if not already imported in the file. (Currently `service_cache_test.go` does not import `sync`; it must be added.)

**Test 1: `TestGetFeed_SF_Coalescing`**

Prove N concurrent misses on the same key produce exactly one `FindUserByID` call.

```
- N = 10
- repo: &countingUserRepo{}
- disco repo: &countingFeedRepo{} (default: returns empty candidates)
- cache: cachetest.NewFakeCache()
- svc: NewService(&countingFeedRepo{}, repo, nil, nil, feedCfg(), fc)
  Note: newFeedSvc wires fakeUserRepository; for this test use NewService directly
        to wire countingUserRepo as the userRepo argument.
- viewerID = uuid.New(), params = FeedParams{}
- launch N goroutines simultaneously via sync.WaitGroup + chan struct{} start gate
- all goroutines call svc.GetFeed(ctx, viewerID, params)
- collect results into [][]DiscoveryCard (protected by mutex or via channel)
- assertions:
    require.NoError for all results
    assert.Equal(t, 1, repo.calls, "FindUserByID must be called exactly once (leader only)")
    assert.Equal(t, 1, fc.Sets, "cache must be populated exactly once")
    // all N results are equal (compare JSON serialisation or deep-equal first result)
    for i, cards := range results {
        assert.Equal(t, results[0], cards, "waiter %d must get same cards as leader", i)
    }
```

**Test 2: `TestGetFeed_SF_HitShortCircuits`**

Fast-path `GetJSON` hit must bypass `Do` entirely; `FindUserByID` must not be called.

```
- repo: &countingUserRepo{}
- Pre-populate FakeCache with a valid []DiscoveryCard JSON under feedKey(viewerID, params)
  using fc.SetJSON(ctx, key, []DiscoveryCard{}, 5*time.Minute)
  or by calling svc.GetFeed once with countingFeedRepo then resetting repo.calls to 0 and repo2 to assert
- Simpler approach: construct svc with countingUserRepo; call GetFeed once (populates cache);
  record repo.calls after first call; call GetFeed again; assert repo.calls unchanged.
  (This overlaps with TestGetFeed_CacheHit already present — so scope this test to confirm
   specifically that sfGroup.Do is not entered on a hit, not just that repo is not called.
   Acceptable to assert repo.calls == callsAfterFirst.)
- assertions:
    assert repo.calls == callsAfterFirst (i.e., the second call did not increment)
```

Note: because `TestGetFeed_CacheHit` already covers the same repo-not-called assertion using `countingFeedRepo.listCandidatesCalls`, this test's distinct value is asserting it with the user repo. Forge may choose to expand `TestGetFeed_CacheHit` instead of adding a duplicate — acceptable either way.

**Test 3: `TestGetFeed_SF_ErrorPropagates`**

When the leader's `FindUserByID` returns a non-`ErrProfileNotFound` error, all concurrent waiters must receive that error.

```
- wantErr = errors.New("pg down")
- userRepo stub: FindUserByID returns (nil, wantErr)
  Declare inline or as a small local type — must implement UserRepository.
- N = 5 goroutines, same viewerID+params, NoopCache (cachetest.ErrCache so GetJSON always misses)
  Note: ErrCache.GetJSON returns (false, nil) per cachetest — suitable for forcing miss path.
- collect errors from all goroutines
- assert every error wraps or equals wantErr
  (singleflight propagates the exact error; use errors.Is)
```

**Test 4: `TestGetFeed_SF_DistinctKeysIndependent`**

Two different `viewerID`s produce different keys; each elects its own leader; `FindUserByID` must be called twice total.

```
- repo: &countingUserRepo{}
- viewerID1 = uuid.New(), viewerID2 = uuid.New(), params = FeedParams{}
- call GetFeed(viewerID1, params) then GetFeed(viewerID2, params) sequentially
  (sequential is fine here — no coalescing intended, just distinct-key isolation)
- assert repo.calls == 2
```

---

#### D2. `internal/user/service_cache_test.go` — append 5 new test functions

All new tests are in `package user`. Existing infrastructure to reuse:
- `countingProfileRepo` (already defined in this file): `GetProfile` increments `r.calls`; all other repo methods have safe defaults. Thread-safe enough for concurrent tests since incrementing `calls` from multiple goroutines is a race — Forge must add a `sync.Mutex` to `countingProfileRepo` to guard `calls` (or use `sync/atomic`). The existing serial tests are unaffected. Alternatively, declare a new `concurrentCountingProfileRepo` with a mutex, to avoid touching the existing struct.

Recommended: declare `concurrentCountingProfileRepo` separately in the new test block to avoid disturbing existing tests:

```go
// concurrentCountingProfileRepo is a thread-safe counting repo for singleflight tests.
type concurrentCountingProfileRepo struct {
    mu    sync.Mutex
    calls int
}

// Implement every UserRepository method. For methods other than GetProfile,
// delegate to the same return values as countingProfileRepo (empty slices / nil errors).
// GetProfile increments calls under mu.
func (r *concurrentCountingProfileRepo) GetProfile(_ context.Context, id uuid.UUID) (*Profile, error) {
    r.mu.Lock()
    r.calls++
    r.mu.Unlock()
    return &Profile{UserID: id}, nil
}
// GetPhotos, GetInterests, GetWorkoutTimings, GetFitnessGoals — return empty slices, nil.
// All other UserRepository methods — panic or return zero values.
```

Forge must implement all `UserRepository` interface methods to make this type compile. Mirror the pattern of `countingProfileRepo` for the non-counted methods (copy all the method stubs that return safe zero values). Do NOT add methods that are not in the `UserRepository` interface.

Import `"sync"` if not already imported in `service_cache_test.go`. (Currently it is not imported there.)

**Test 5: `TestGetProfile_SF_Coalescing`**

N concurrent misses on the same userID must result in `repo.GetProfile` called exactly once.

```
- N = 10
- repo: &concurrentCountingProfileRepo{}
- cache: cachetest.NewFakeCache()
- svc: NewService(repo, nil, minimalUserConfig(), &stubOutbox{}, fc)
- userID = uuid.New()
- launch N goroutines via WaitGroup + start gate; each calls svc.GetProfile(ctx, userID, "female")
- collect all *ProfileResponse results
- assertions:
    require.NoError for all results
    assert.Equal(t, 1, repo.calls, "GetProfile repo call must be coalesced to 1")
    assert.Equal(t, 1, fc.Sets)
    // all N responses are non-nil
```

**Test 6: `TestGetProfile_SF_HitShortCircuits`**

Cache hit on the outer fast-path `GetJSON` must not enter `Do`; repo not called.

```
- repo: &concurrentCountingProfileRepo{}
- fc: cachetest.NewFakeCache()
- svc: NewService(repo, nil, minimalUserConfig(), &stubOutbox{}, fc)
- call GetProfile once to warm cache; record callsAfterFirst := repo.calls
- call GetProfile again (same userID, same verifiedGender)
- assert repo.calls == callsAfterFirst (no second repo hit)
This is a complement to the existing TestGetProfile_CacheHit using the concurrent-safe repo.
Acceptable to skip if Forge judges it fully redundant with the existing test.
```

**Test 7: `TestGetProfile_SF_ErrorPropagates`**

Leader error propagates to all waiters.

```
- wantErr = errors.New("pg unavailable")
- errorRepo: inline stub or small local type implementing UserRepository;
  GetProfile returns (nil, wantErr).
- cache: &cachetest.ErrCache{} (GetJSON always returns false, nil — forces miss path)
- svc: NewService(errorRepo, nil, minimalUserConfig(), &stubOutbox{}, errCache)
- N = 5 goroutines, same userID, concurrent
- all must receive an error; assert errors.Is(err, wantErr) or err != nil for each
```

Note: `GetProfile` wraps the error with `fmt.Errorf("getting profile: %w", err)` for non-`ErrNotFound` errors, so `errors.Is(err, wantErr)` works via the `%w` chain.

**Test 8: `TestGetProfile_SF_DistinctUsersIndependent`**

Two different userIDs produce independent leaders; repo called twice total.

```
- repo: &concurrentCountingProfileRepo{}
- fc: cachetest.NewFakeCache()
- svc: NewService(repo, nil, minimalUserConfig(), &stubOutbox{}, fc)
- userID1 = uuid.New(), userID2 = uuid.New()
- call GetProfile(userID1, "female") then GetProfile(userID2, "male") sequentially
- assert repo.calls == 2
```

**Test 9: `TestGetProfile_SF_VerifiedGenderIsolation`** (CRITICAL — aliasing regression guard)

Two concurrent waiters with DIFFERENT `verifiedGender` values on a cold key must each receive their own gender in the response, not the other waiter's.

```
- repo: &concurrentCountingProfileRepo{}
- fc: cachetest.NewFakeCache()
- svc: NewService(repo, nil, minimalUserConfig(), &stubOutbox{}, fc)
- userID = uuid.New() (same key for both goroutines)
- goroutine A: calls svc.GetProfile(ctx, userID, "female"); stores result in respA
- goroutine B: calls svc.GetProfile(ctx, userID, "male"); stores result in respB
- Use a WaitGroup + start gate so both goroutines issue the call concurrently
- Wait for both to finish
- assertions:
    require.NoError for both
    assert.Equal(t, "female", respA.VerifiedGender,
        "goroutine A must get its own verifiedGender, not goroutine B's")
    assert.Equal(t, "male", respB.VerifiedGender,
        "goroutine B must get its own verifiedGender, not goroutine A's")
    // Other fields should be equal (same profile, different gender stamps)
    assert.Equal(t, respA.ID, respB.ID)
```

This test must be run with `-race` to catch the data-race that existed before the shallow-copy fix.

---

## Acceptance Criteria

1. `go build ./...` exits 0 with no errors or warnings.
2. `go vet ./...` exits 0.
3. `go test -race ./internal/discovery/... ./internal/user/...` exits 0; all existing tests continue to pass; all 9 new test functions pass.
4. `go test ./...` exits 0 (full suite green).
5. `go mod tidy` produces a clean diff: `golang.org/x/sync v0.20.0` loses the `// indirect` comment in `go.mod`; `go.sum` has no new entries.
6. `TestGetProfile_SF_VerifiedGenderIsolation` must pass under `-race` specifically — this is the aliasing regression guard.

---

## Test Plan

| Step | Command | Expected |
|------|---------|----------|
| Build | `go build ./...` | 0 |
| Vet | `go vet ./...` | 0 |
| Race-targeted | `go test -race ./internal/discovery/... ./internal/user/...` | PASS, 0 races |
| Full suite | `go test ./...` | PASS |
| Tidy check | `go mod tidy && git diff go.mod` | Only `// indirect` removed on x/sync line |

---

## Risks / Open Questions

1. **`countingUserRepo` concurrency safety in discovery tests.** The new coalescing tests call `FindUserByID` from multiple goroutines. `countingUserRepo.calls++` is a non-atomic write. Forge must protect it with a `sync.Mutex` (or use `atomic.AddInt64`). Failure to do so will cause the `-race` test to fail.

2. **`concurrentCountingProfileRepo` must implement the full `UserRepository` interface.** The `UserRepository` interface in `internal/user/` has more methods than `GetProfile`. Forge must stub all of them to compile. The safest approach is to copy the full method set from the existing `countingProfileRepo` and add only the mutex protection to `GetProfile`.

3. **Existing `TestGetProfile_CacheHit` and the fast-path `cached.VerifiedGender = verifiedGender` stamp.** The Phase 5 rewrite does not touch the fast-path block. The existing test `TestGetProfile_VerifiedGenderStampedOnHit` already covers the cache-hit stamp — it must continue to pass unchanged.

4. **`TestGetProfile_InvalidatedOnUpdate` behaviour.** After `UpdateProfile` calls `Del`, the next `GetProfile` will enter `Do` with a fresh group (the in-flight entry was completed by the first call). This test must continue to pass unchanged.

5. **`NoopCache` + singleflight interaction.** When `NoopCache` is wired (kill switch), every request misses the fast path and enters `Do`. The leader performs the PG load; all concurrent waiters share the result. The double-check `GetJSON` inside `Do` also returns `false` (NoopCache never stores). This is correct and desirable — it reduces PG load even under the kill switch. No additional test is required; `TestGetFeed_FailOpen` and `TestGetProfile_FailOpen` already exercise `ErrCache` (which has identical `GetJSON` behaviour to `NoopCache` for this purpose).

6. **`shared bool` from `Do`.** Discarded via `_` in both call sites. Do not log or expose it.

---

## Handoff to Forge

Implement in this order:

1. **Group A** — Edit `internal/discovery/service.go`: add import, add struct field, rewrite `GetFeed` miss path.
2. **Group B** — Edit `internal/user/service.go`: add import, add struct field, rewrite `GetProfile` miss path (remove inline `VerifiedGender`, add post-`Do` shallow copy).
3. **Group D** — Append test functions to `internal/discovery/service_cache_test.go` and `internal/user/service_cache_test.go`. Add `"sync"` import to both test files.
4. **Group C** — Run `go mod tidy`.
5. Run the acceptance gate: `go test -race ./internal/discovery/... ./internal/user/...` then `go test ./...`.

Do not edit any other files. Do not change TTLs, `NewService` signatures, or any cached paths other than `GetFeed` and `GetProfile`.
