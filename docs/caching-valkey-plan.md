# Valkey Caching — Phase 1 Implementation Plan

Status: ready for implementation  
Design source: `docs/caching-valkey-design.md` (§3–§9, §12–§13) — approved as-is  
Module: `github.com/pairly/fit-backend`

---

## Goal

Introduce a read-through cache-aside layer backed by Valkey across five hot service read paths (user profile, discovery feed, coach catalog, nutritionist catalog, subscription entitlement). All changes are fail-open. No repository, handler, route, or DTO shapes change.

---

## Current state (grounded in real code)

### `cmd/api/main.go` — the five real constructor call sites

```go
coachSvc        := coach.NewService(coachRepo, coachUsers, slogger)
userSvc         := user.NewService(userRepo, blob, cfg, outboxSvc)
subscriptionSvc := subscription.NewService(subscriptionRepo, cfg, slogger)
discoverySvc    := discovery.NewService(&discoveryQuotaAdapter{...}, discoveryUsers, matchNotifier, outboxSvc, cfg)
nutritionistSvc := nutritionist.NewService(nutritionistRepo, nutritionistUsers, bookingRepo, slogger)
```

### Service constructors + field struct (real signatures)

| Service | Constructor | `Service` struct fields |
|---|---|---|
| `user.Service` | `NewService(repo UserRepository, storage BlobStore, cfg *config.Config, outbox OutboxEnqueuer) *Service` | `repo`, `storage`, `cfg`, `outbox` |
| `discovery.Service` | `NewService(repo DiscoveryRepository, userRepo UserRepository, matchRepo MatchNotifier, enqueuer OutboxEnqueuer, cfg *config.Config) *Service` | `repo`, `userRepo`, `matchRepo`, `enqueuer`, `cfg` |
| `coach.Service` | `NewService(repo Repository, userRepo UserRepository, log *slog.Logger) *Service` | `repo`, `userRepo`, `log` |
| `nutritionist.Service` | `NewService(repo Repository, userRepo UserRepository, bookingRepo BookingAccessChecker, log *slog.Logger) *Service` | `repo`, `userRepo`, `bookingRepo`, `log` |
| `subscription.Service` | `NewService(repo Repository, cfg *config.Config, log *slog.Logger) *Service` | `repo`, `cfg`, `log` |

### Hot read methods + write/invalidation methods (real names)

| Service | Read to wrap | Return type | Invalidation write methods |
|---|---|---|---|
| `user.Service` | `GetProfile(ctx, userID, verifiedGender string) (*ProfileResponse, error)` | `*user.ProfileResponse` | `UpdateProfile`, `AddPhoto`, `DeletePhoto`, `ReorderPhotos`, `SetWomenOnlyMode`, `SetInterests`, `SetWorkoutTimings`, `SetFitnessGoals`, `CompleteOnboarding` |
| `discovery.Service` | `GetFeed(ctx, viewerID uuid.UUID, params FeedParams) ([]DiscoveryCard, error)` | `[]discovery.DiscoveryCard` | none (TTL-only) |
| `coach.Service` | `ListCoaches(ctx, specialty, sessionMode string, maxPrice *int) ([]CoachListResponse, error)` | `[]coach.CoachListResponse` | `UpdateProfile` |
| `nutritionist.Service` | `ListNutritionists(ctx) ([]NutritionistListResponse, error)` | `[]nutritionist.NutritionistListResponse` | `UpdateProfile` |
| `subscription.Service` | `GetMine(ctx, userID) (SubscriptionResponse, error)` | `subscription.SubscriptionResponse` | `HandleWebhook` (the only write path that mutates subscription tier/status) |

### `FeedParams` fields (for hash construction)

```go
type FeedParams struct {
    RadiusKm  float64
    MinAge    *int
    MaxAge    *int
    Interests []string
    Cursor    string
    Limit     int
}
```

### `internal/config/config.go` — helpers available

`getEnv(key, fallback string) string`, `getBoolEnv`, `getIntEnv`. Duration parsing uses `time.ParseDuration(getEnv(...))` inline (as seen in JWT, OTP, Outbox blocks). The `Cache` block slots in after `Outbox` before `return cfg, nil`.

### `docker-compose.yml` — real `api` depends_on pattern

```yaml
depends_on:
  migrate:
    condition: service_completed_successfully
  postgres:
    condition: service_healthy
```

### `docker-compose.override.yml` — local machine tweaks only

One service override (`postgres: ports: !reset []`). The `valkey` service and `api` env additions go in `docker-compose.yml`, not the override, consistent with the existing pattern where all functional compose config lives in the base file.

### Divergences from design's illustrative signatures

1. **`user.GetProfile` takes a `verifiedGender string` second argument.** The design shows `GetProfile(ctx, userID)` but the real method is `GetProfile(ctx, userID uuid.UUID, verifiedGender string) (*ProfileResponse, error)`. Cache wrap must forward `verifiedGender` as part of the cache key or accept that the cached value was built with a particular `verifiedGender`. See "Risks / open questions" below.

2. **`discovery.Service` constructor already has 5 args (not 4 like the design implies).** The `enqueuer OutboxEnqueuer` is already present. Appending `cache cache.Cache` makes it the 6th arg.

3. **Coach `UpdateProfile` does not call any deactivate/approve method.** There is no `AdminApprove` or `Deactivate` in `coach.Service`. The only coach mutate method in `coach.Service` is `UpdateProfile`. The approval path lives in `upgrade.Service.AdminApprove → executeApproval → coachRepo.UpsertProfile` — this bypasses `coach.Service` entirely and so cannot call `Del` on the cache through coach.Service. **Forge must add `Del` inside `coach.Service.UpdateProfile` only; approval-path invalidation requires a separate decision** (see Risks).

4. **No `upgrade` or `subscription` method deactivates a coach.** Deactivation of coaches/nutritionists is not present in the current service layer — only `UpsertProfile(IsActive: false)` from the upgrade flow. This is outside Phase 1 scope.

5. **Subscription entitlement caching: `GetMine` returns `SubscriptionResponse`.** The design references an "entitlement" read — the closest real method is `GetMine`. `IsPremium` and `effectiveTier` are private, not service-level calls. Cache `GetMine`'s output as the entitlement cache. `HandleWebhook` is the sole write path that changes tier/status, so `Del(entitlementKey(userID))` goes there.

6. **`valkey-go` is not yet in `go.mod`.** Must be added with `go get github.com/valkey-io/valkey-go`.

---

## Ordered implementation steps

---

### A. Cache package

#### A1. `go get github.com/valkey-io/valkey-go`

Run `go get github.com/valkey-io/valkey-go` to add the dependency. This updates `go.mod` and `go.sum`. No code change yet.

Acceptance check: `go.mod` contains `github.com/valkey-io/valkey-go`.

---

#### A2. Create `internal/platform/cache/cache.go`

New file. Contains:

**`Cache` interface:**

```go
type Cache interface {
    GetJSON(ctx context.Context, key string, dest any) (found bool, err error)
    SetJSON(ctx context.Context, key string, v any, ttl time.Duration) error
    Del(ctx context.Context, keys ...string) error
    Incr(ctx context.Context, key string, ttl time.Duration) (int64, error) // Phase 2 stub
}
```

**`NoopCache` struct:**
- `GetJSON` → `(false, nil)`
- `SetJSON` → `nil`
- `Del` → `nil`
- `Incr` → `(0, nil)`

**`valkeyCache` struct:**

Fields: `client valkey.Client`, `log *slog.Logger`, `opTimeout time.Duration`.

`GetJSON`:
1. Derive a child context with `opTimeout` deadline from caller's ctx.
2. Call `client.Do(opCtx, client.B().Get().Key(key).Build())`.
3. On `valkey.IsValkeyNil(err)` → return `(false, nil)`.
4. On any other error → log warn `"cache get failed"` with `key=`, `err=` → return `(false, nil)` (fail-open).
5. Extract bytes, `json.Unmarshal` into `dest`. On unmarshal error → log warn → return `(false, nil)`.
6. Return `(true, nil)`.

`SetJSON`:
1. `json.Marshal(v)`. On error → log warn → return `nil`.
2. Derive opCtx from caller ctx with `opTimeout`.
3. `client.Do(opCtx, client.B().Set().Key(key).Value(string(b)).Ex(ttl).Build())`.
4. On error → log warn `"cache set failed"` → return `nil` (fail-open).
5. Return `nil`.

`Del`:
1. Derive opCtx.
2. `client.Do(opCtx, client.B().Del().Key(keys...).Build())`.
3. On error → log warn `"cache del failed"` → return `nil`.
4. Return `nil`.

`Incr` (stub for Phase 2):
- Return `(0, nil)` immediately (NoopCache behavior). Phase 2 replaces this.

**`New(url string, log *slog.Logger) (Cache, error)`:**

```go
func New(url string, log *slog.Logger) (Cache, error) {
    if url == "" {
        return &NoopCache{}, nil
    }
    client, err := valkey.NewClient(valkey.MustParseURL(url))
    if err != nil {
        return nil, fmt.Errorf("cache: dial valkey: %w", err)
    }
    pingCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
    defer cancel()
    if err := client.Do(pingCtx, client.B().Ping().Build()).Error(); err != nil {
        return nil, fmt.Errorf("cache: ping valkey: %w", err)
    }
    return &valkeyCache{client: client, log: log, opTimeout: 50 * time.Millisecond}, nil
}
```

Note: `opTimeout` at construction time uses the hardcoded 50ms default. The config-driven `OpTimeout` is threaded in from `main.go` (see step D). Forge should accept `opTimeout time.Duration` as a third param to `New`, or make the `valkeyCache` field settable after construction. Recommended: add `opTimeout time.Duration` to `New`:

```go
func New(url string, log *slog.Logger, opTimeout time.Duration) (Cache, error)
```

This keeps the timeout configurable without a separate setter.

**Compile-time checks:**

```go
var _ Cache = (*valkeyCache)(nil)
var _ Cache = (*NoopCache)(nil)
```

Acceptance check: `go build ./internal/platform/cache/...` passes.

---

#### A3. Create `internal/platform/cache/cache_test.go`

New file. Contains three test helper types and their tests.

**`fakeCache`** (in-package test helper, not exported):

```go
type fakeCache struct {
    mu    sync.Mutex
    store map[string][]byte
    sets  int
    dels  []string
}
```

Implements `Cache` with real JSON marshal/unmarshal. `Incr` returns `(0, nil)`.

**`errCache`**: `GetJSON` logs and returns `(false, nil)` (already fail-open); `SetJSON` → log + return nil; `Del` → nil.

**Tests to write:**

1. `TestNoopCache_Miss`: `GetJSON` on NoopCache returns `(false, nil)`, service-level logic should receive a miss and not crash.
2. `TestFakeCache_HitMiss`: set a value via `SetJSON`, get it back via `GetJSON`, assert `found=true` and value round-trips correctly.
3. `TestFakeCache_Del`: set, del, get — assert `found=false` after del.
4. `TestErrCache_FailOpen`: `errCache.GetJSON` always returns `(false, nil)`, never propagates error to caller.

Acceptance check: `go test ./internal/platform/cache/...` passes.

---

### B. Config

#### B1. Edit `internal/config/config.go`

**In the `Config` struct**, add after the `Outbox` block:

```go
Cache struct {
    ValkeyURL      string        // VALKEY_URL; empty => NoopCache
    OpTimeout      time.Duration // VALKEY_OP_TIMEOUT; default 50ms
    ProfileTTL     time.Duration // CACHE_TTL_PROFILE; default 5m
    FeedTTL        time.Duration // CACHE_TTL_FEED; default 45s
    CatalogTTL     time.Duration // CACHE_TTL_CATALOG; default 10m
    EntitlementTTL time.Duration // CACHE_TTL_ENTITLEMENT; default 2m
}
```

**In the `Load()` function**, add after the Outbox block (before `return cfg, nil`):

```go
cfg.Cache.ValkeyURL = getEnv("VALKEY_URL", "") // no required-check; empty => NoopCache

cacheOpTimeout, err := time.ParseDuration(getEnv("VALKEY_OP_TIMEOUT", "50ms"))
if err != nil {
    return nil, fmt.Errorf("invalid VALKEY_OP_TIMEOUT: %w", err)
}
cfg.Cache.OpTimeout = cacheOpTimeout

cacheProfileTTL, err := time.ParseDuration(getEnv("CACHE_TTL_PROFILE", "5m"))
if err != nil {
    return nil, fmt.Errorf("invalid CACHE_TTL_PROFILE: %w", err)
}
cfg.Cache.ProfileTTL = cacheProfileTTL

cacheFeedTTL, err := time.ParseDuration(getEnv("CACHE_TTL_FEED", "45s"))
if err != nil {
    return nil, fmt.Errorf("invalid CACHE_TTL_FEED: %w", err)
}
cfg.Cache.FeedTTL = cacheFeedTTL

cacheCatalogTTL, err := time.ParseDuration(getEnv("CACHE_TTL_CATALOG", "10m"))
if err != nil {
    return nil, fmt.Errorf("invalid CACHE_TTL_CATALOG: %w", err)
}
cfg.Cache.CatalogTTL = cacheCatalogTTL

cacheEntitlementTTL, err := time.ParseDuration(getEnv("CACHE_TTL_ENTITLEMENT", "2m"))
if err != nil {
    return nil, fmt.Errorf("invalid CACHE_TTL_ENTITLEMENT: %w", err)
}
cfg.Cache.EntitlementTTL = cacheEntitlementTTL
```

Note: reuse the local `err` variable with `:=` for the first duration and `=` for subsequent ones, consistent with the existing Outbox block pattern in the file.

Acceptance check: `go build ./internal/config/...` passes. `VALKEY_URL` absent from env → `cfg.Cache.ValkeyURL == ""`.

---

### C. Docker Compose

#### C1. Edit `docker-compose.yml`

**Add `valkey` service** (after `postgres`, before `migrate`):

```yaml
  valkey:
    image: valkey/valkey:8-alpine
    command: ["valkey-server", "--maxmemory", "256mb", "--maxmemory-policy", "allkeys-lru", "--save", ""]
    ports:
      - "6379:6379"
    healthcheck:
      test: ["CMD", "valkey-cli", "ping"]
      interval: 10s
      timeout: 3s
      retries: 5
```

**In the `api` service**, add to `environment`:

```yaml
      VALKEY_URL: redis://valkey:6379
```

**In the `api` service `depends_on`**, add:

```yaml
      valkey:
        condition: service_healthy
```

The `worker` service does not perform cached reads in Phase 1, so it does not get `VALKEY_URL` or a valkey `depends_on`.

Acceptance check: `docker compose config` parses without error. `docker compose up valkey` starts and `valkey-cli ping` returns `PONG`.

---

### D. `cmd/api/main.go` wiring

#### D1. Add `cache` package import

Add `"github.com/pairly/fit-backend/internal/platform/cache"` to the imports block.

#### D2. Construct `cacheClient` once

Insert after the `outboxSvc` block and before the repositories section:

```go
cacheClient, err := cache.New(cfg.Cache.ValkeyURL, slogger, cfg.Cache.OpTimeout)
if err != nil {
    slogger.Error("init cache", "error", err)
    os.Exit(1)
}
```

The pattern mirrors `push.New` / `email.New` / `storage.New` — fail-fast on construction error, no soft-fail. This is correct: `VALKEY_URL` empty always succeeds (returns NoopCache); a non-empty but unreachable URL is a misconfig and must fail loudly at boot.

#### D3. Thread `cacheClient` into the five service constructors

Replace the current five constructor calls with:

```go
coachSvc        := coach.NewService(coachRepo, coachUsers, slogger, cacheClient)
userSvc         := user.NewService(userRepo, blob, cfg, outboxSvc, cacheClient)
subscriptionSvc := subscription.NewService(subscriptionRepo, cfg, slogger, cacheClient)
nutritionistSvc := nutritionist.NewService(nutritionistRepo, nutritionistUsers, bookingRepo, slogger, cacheClient)
discoverySvc    := discovery.NewService(
    &discoveryQuotaAdapter{PGRepository: discoveryRepo, sub: subscriptionSvc},
    discoveryUsers, matchNotifier, outboxSvc, cfg, cacheClient,
)
```

Note: `discoverySvc` depends on `subscriptionSvc`, so `subscriptionSvc` must be constructed before `discoverySvc` — which is already the ordering in the current file, and is preserved here.

Also thread per-service TTLs from `cfg.Cache` into service constructors. The simplest approach is to pass the entire `cfg.Cache` struct (already passed as `cfg` in some services) or pass the specific `time.Duration` TTLs. Recommended: pass the specific TTL as a field in the service constructor or store `cfg.Cache.XxxTTL` on the `Service` struct. See per-service steps below for the exact approach.

Acceptance check: `go build ./cmd/api/...` with `VALKEY_URL=""` starts and emits `"cache noop"` or similar log; the existing test suite passes unchanged.

---

### E. Per-service cache wraps and invalidation

The pattern for each service:

1. Add `cache cache.Cache` and `xxxTTL time.Duration` fields to the `Service` struct.
2. Add `cache cache.Cache` and TTL param(s) to `NewService`.
3. Add a private key-helper function: `func xyzKey(id uuid.UUID) string`.
4. Wrap the hot read: get → on miss, call repo → best-effort set.
5. Add `Del(ctx, key)` call at the start of each write method that invalidates.

---

#### E1. `internal/user/service.go`

**Struct changes:**

```go
type Service struct {
    repo       UserRepository
    storage    storage.BlobStore
    cfg        *config.Config
    outbox     OutboxEnqueuer
    cache      cache.Cache       // new
    profileTTL time.Duration     // new
}
```

**Constructor change:**

```go
func NewService(repo UserRepository, storage storage.BlobStore, cfg *config.Config, outbox OutboxEnqueuer, c cache.Cache) *Service {
    return &Service{
        repo:       repo,
        storage:    storage,
        cfg:        cfg,
        outbox:     outbox,
        cache:      c,
        profileTTL: cfg.Cache.ProfileTTL,
    }
}
```

**Key helper (unexported, at bottom of file):**

```go
func profileKey(id uuid.UUID) string {
    return "pf:user:profile:" + id.String() + ":v1"
}
```

**`GetProfile` wrap:**

```go
func (s *Service) GetProfile(ctx context.Context, userID uuid.UUID, verifiedGender string) (*ProfileResponse, error) {
    key := profileKey(userID)
    var cached ProfileResponse
    if found, _ := s.cache.GetJSON(ctx, key, &cached); found {
        return &cached, nil
    }

    // ... existing body unchanged ...

    resp := &ProfileResponse{ /* existing assembly */ }
    _ = s.cache.SetJSON(ctx, key, resp, s.profileTTL)
    return resp, nil
}
```

**Note on `verifiedGender` and caching:** `verifiedGender` is sourced from the JWT claim (not from DB), so it does not vary per cache entry — the DB-derived fields are the same for a given user. Including `verifiedGender` in the cache key would create N entries per user and defeat the cache. The correct approach: cache the response without `verifiedGender`, then overwrite the `VerifiedGender` field from the JWT claim after the cache hit. This keeps the cache correct and per-user (not per-claim). Forge must apply this pattern:

```go
if found, _ := s.cache.GetJSON(ctx, key, &cached); found {
    cached.VerifiedGender = verifiedGender // stamp the claim on the cached hit
    return &cached, nil
}
```

**Invalidation — add `Del` at top of each write method:**

All methods that change profile state must invalidate. These are: `UpdateProfile`, `SetLocation`, `SetWomenOnlyMode`, `AddPhoto`, `DeletePhoto`, `ReorderPhotos`, `SetInterests`, `SetWorkoutTimings`, `SetFitnessGoals`, `CompleteOnboarding`. Pattern:

```go
func (s *Service) UpdateProfile(ctx context.Context, userID uuid.UUID, req *OnboardingProfileRequest) error {
    defer func() { _ = s.cache.Del(ctx, profileKey(userID)) }()
    // ... existing body unchanged ...
}
```

Using `defer` ensures Del fires even if the repo write returns an error — which is the correct behavior (a failed write still means any cached version is now potentially stale if the write was partial). Alternatively, call Del after a successful repo write only. Either is defensible; defer is simpler. Forge may choose post-success Del to avoid unnecessary Del on repo error — both are acceptable.

**New import needed:** `"github.com/pairly/fit-backend/internal/platform/cache"`

Acceptance check: `go build ./internal/user/...`.

---

#### E2. `internal/discovery/service.go`

**Struct changes:**

```go
type Service struct {
    repo      DiscoveryRepository
    userRepo  UserRepository
    matchRepo MatchNotifier
    enqueuer  OutboxEnqueuer
    cfg       *config.Config
    cache     cache.Cache       // new
    feedTTL   time.Duration     // new
}
```

**Constructor change:**

```go
func NewService(
    repo      DiscoveryRepository,
    userRepo  UserRepository,
    matchRepo MatchNotifier,
    enqueuer  OutboxEnqueuer,
    cfg       *config.Config,
    c         cache.Cache,
) *Service {
    return &Service{
        repo:      repo,
        userRepo:  userRepo,
        matchRepo: matchRepo,
        enqueuer:  enqueuer,
        cfg:       cfg,
        cache:     c,
        feedTTL:   cfg.Cache.FeedTTL,
    }
}
```

**Key helper:**

The feed key encodes `viewerID` plus a stable FNV hash of `FeedParams`. Add to `discovery/service.go` (or a new `keys.go` alongside):

```go
import "hash/fnv"
import "fmt"
import "sort"

func feedKey(viewerID uuid.UUID, params FeedParams) string {
    h := fnv.New32a()
    fmt.Fprintf(h, "r=%.4f;min=%v;max=%v;c=%s;l=%d;",
        params.RadiusKm, params.MinAge, params.MaxAge, params.Cursor, params.Limit)
    // Normalize Interests: sort before hashing
    interests := make([]string, len(params.Interests))
    copy(interests, params.Interests)
    sort.Strings(interests)
    for _, i := range interests {
        fmt.Fprintf(h, "i=%s;", i)
    }
    return fmt.Sprintf("pf:discovery:feed:%s:%x:v1", viewerID.String(), h.Sum32())
}
```

**`GetFeed` wrap:**

```go
func (s *Service) GetFeed(ctx context.Context, viewerID uuid.UUID, params FeedParams) ([]DiscoveryCard, error) {
    key := feedKey(viewerID, params)
    var cached []DiscoveryCard
    if found, _ := s.cache.GetJSON(ctx, key, &cached); found {
        return cached, nil
    }

    // ... existing body (viewer lookup, buildFeedCards, etc.) unchanged ...

    _ = s.cache.SetJSON(ctx, key, cards, s.feedTTL)
    return cards, nil
}
```

No explicit invalidation — TTL only (45s default, per design §7).

**New imports needed:** `"hash/fnv"`, `"fmt"` (may already be imported), `"sort"` (may already be imported), `"github.com/pairly/fit-backend/internal/platform/cache"`.

Acceptance check: `go build ./internal/discovery/...`.

---

#### E3. `internal/coach/service.go`

**Struct changes:**

```go
type Service struct {
    repo       Repository
    userRepo   UserRepository
    log        *slog.Logger
    cache      cache.Cache     // new
    catalogTTL time.Duration   // new
}
```

**Constructor change:**

```go
func NewService(repo Repository, userRepo UserRepository, log *slog.Logger, c cache.Cache) *Service {
    return &Service{
        repo:       repo,
        userRepo:   userRepo,
        log:        log,
        cache:      c,
        catalogTTL: cfg.Cache.CatalogTTL,  // see note
    }
}
```

**Note:** `coach.Service` currently does not receive `*config.Config`. The TTL must come from somewhere. Options:

- Option A (recommended): pass `catalogTTL time.Duration` directly as the last constructor arg instead of the whole `cfg`. This matches the "minimum diff" principle. Constructor becomes `NewService(repo, userRepo, log, c cache.Cache, catalogTTL time.Duration)`. In `main.go`: `coach.NewService(coachRepo, coachUsers, slogger, cacheClient, cfg.Cache.CatalogTTL)`.
- Option B: pass `*config.Config` and store the pointer. This adds a new dependency on the config package to coach.

**Forge must choose Option A** to minimize blast radius.

**Key helpers:**

```go
func catalogListKey() string {
    return "pf:coach:catalog:list:v1"
}

func coachDetailKey(id uuid.UUID) string {
    return "pf:coach:catalog:" + id.String() + ":v1"
}
```

**`ListCoaches` wrap:**

The current `ListCoaches` signature is `(ctx, specialty, sessionMode string, maxPrice *int)`. The list key must encode the filter params to avoid serving the wrong cached slice on a filtered request. Use a parameterized list key:

```go
func catalogListKey(specialty, sessionMode string, maxPrice *int) string {
    mp := "nil"
    if maxPrice != nil {
        mp = fmt.Sprintf("%d", *maxPrice)
    }
    return fmt.Sprintf("pf:coach:catalog:list:%s:%s:%s:v1", specialty, sessionMode, mp)
}
```

This means invalidation on `UpdateProfile` must Del a fixed set. Since filters are arbitrary, use a simple approach: **Del a wildcard is not possible in Valkey without SCAN**. Recommended for Phase 1: store the coach list under a single unparameterized key `pf:coach:catalog:list:v1` and **only cache `ListCoaches` when called with empty filters** (the common catalog browse case). Skip the cache when filters are non-empty (pass through to repo always). Or, cache each filter combo and on `UpdateProfile`, call a `catalog.InvalidateAll(ctx)` helper that does SCAN-based deletion — but this is complex. **Simplest Phase 1 approach**: cache the full unfiltered list only (`specialty == "" && sessionMode == "" && maxPrice == nil`), use key `pf:coach:catalog:list:v1`, and on `UpdateProfile` Del that single key.

Forge must implement the "unfiltered list only" strategy:

```go
func (s *Service) ListCoaches(ctx context.Context, specialty, sessionMode string, maxPrice *int) ([]CoachListResponse, error) {
    unfiltered := specialty == "" && sessionMode == "" && maxPrice == nil
    key := "pf:coach:catalog:list:v1"

    if unfiltered {
        var cached []CoachListResponse
        if found, _ := s.cache.GetJSON(ctx, key, &cached); found {
            return cached, nil
        }
    }

    // ... existing body unchanged ...

    if unfiltered {
        _ = s.cache.SetJSON(ctx, key, result, s.catalogTTL)
    }
    return result, nil
}
```

**`UpdateProfile` invalidation:**

```go
func (s *Service) UpdateProfile(ctx context.Context, coachID uuid.UUID, req UpdateProfileRequest) error {
    if err := s.repo.UpsertProfile(ctx, profile); err != nil {
        return fmt.Errorf("upserting coach profile: %w", err)
    }
    _ = s.cache.Del(ctx, "pf:coach:catalog:list:v1", coachDetailKey(coachID))
    return nil
}
```

**`ServiceI` interface change:** The `ServiceI` interface in `coach/service.go` must not change (it does not include `NewService`). No interface update needed — `NewService` is not part of `ServiceI`.

**New imports needed:** `"fmt"`, `"github.com/pairly/fit-backend/internal/platform/cache"`.

Acceptance check: `go build ./internal/coach/...`.

---

#### E4. `internal/nutritionist/service.go`

Same pattern as coach. `ListNutritionists` has no filter params, so the cache key is simply `pf:nutritionist:catalog:list:v1`.

**Struct changes:**

```go
type Service struct {
    repo        Repository
    userRepo    UserRepository
    bookingRepo BookingAccessChecker
    log         *slog.Logger
    cache       cache.Cache    // new
    catalogTTL  time.Duration  // new
}
```

**Constructor change:**

```go
func NewService(repo Repository, userRepo UserRepository, bookingRepo BookingAccessChecker, log *slog.Logger, c cache.Cache, catalogTTL time.Duration) *Service {
    return &Service{
        repo:        repo,
        userRepo:    userRepo,
        bookingRepo: bookingRepo,
        log:         log,
        cache:       c,
        catalogTTL:  catalogTTL,
    }
}
```

In `main.go`: `nutritionist.NewService(nutritionistRepo, nutritionistUsers, bookingRepo, slogger, cacheClient, cfg.Cache.CatalogTTL)`.

**Key helper:**

```go
func catalogListKey() string {
    return "pf:nutritionist:catalog:list:v1"
}

func nutritionistDetailKey(id uuid.UUID) string {
    return "pf:nutritionist:catalog:" + id.String() + ":v1"
}
```

**`ListNutritionists` wrap:**

```go
func (s *Service) ListNutritionists(ctx context.Context) ([]NutritionistListResponse, error) {
    key := catalogListKey()
    var cached []NutritionistListResponse
    if found, _ := s.cache.GetJSON(ctx, key, &cached); found {
        return cached, nil
    }

    // ... existing body unchanged ...

    _ = s.cache.SetJSON(ctx, key, result, s.catalogTTL)
    return result, nil
}
```

**`UpdateProfile` invalidation:**

```go
func (s *Service) UpdateProfile(ctx context.Context, nutritionistID uuid.UUID, req UpdateProfileRequest) error {
    // ... existing body ...
    if err := s.repo.UpsertProfile(ctx, profile); err != nil {
        return fmt.Errorf("upserting nutritionist profile: %w", err)
    }
    _ = s.cache.Del(ctx, catalogListKey(), nutritionistDetailKey(nutritionistID))
    return nil
}
```

**New imports needed:** `"github.com/pairly/fit-backend/internal/platform/cache"`.

Acceptance check: `go build ./internal/nutritionist/...`.

---

#### E5. `internal/subscription/service.go`

**Struct changes:**

```go
type Service struct {
    repo           Repository
    cfg            *config.Config
    log            *slog.Logger
    cache          cache.Cache    // new
    entitlementTTL time.Duration  // new
}
```

**Constructor change:**

```go
func NewService(repo Repository, cfg *config.Config, log *slog.Logger, c cache.Cache) *Service {
    return &Service{
        repo:           repo,
        cfg:            cfg,
        log:            log,
        cache:          c,
        entitlementTTL: cfg.Cache.EntitlementTTL,
    }
}
```

`subscription.Service` already receives `*config.Config`, so `cfg.Cache.EntitlementTTL` is available without a new parameter.

**Key helper:**

```go
func entitlementKey(id uuid.UUID) string {
    return "pf:subscription:entitlement:" + id.String() + ":v1"
}
```

**`GetMine` wrap:**

```go
func (s *Service) GetMine(ctx context.Context, userID uuid.UUID) (SubscriptionResponse, error) {
    key := entitlementKey(userID)
    var cached SubscriptionResponse
    if found, _ := s.cache.GetJSON(ctx, key, &cached); found {
        return cached, nil
    }

    // ... existing body unchanged ...

    _ = s.cache.SetJSON(ctx, key, resp, s.entitlementTTL)
    return resp, nil
}
```

**`HandleWebhook` invalidation:**

```go
func (s *Service) HandleWebhook(ctx context.Context, req WebhookRequest) (WebhookResponse, error) {
    // ... existing body (signature check, upsert) ...
    _ = s.cache.Del(ctx, entitlementKey(userID))
    return WebhookResponse{Tier: sub.Tier, Status: sub.Status}, nil
}
```

Del after successful upsert, before the return.

**New imports needed:** `"github.com/pairly/fit-backend/internal/platform/cache"`.

Acceptance check: `go build ./internal/subscription/...`.

---

### F. Tests

#### F1. `internal/platform/cache/cache_test.go` (already described in A3)

Forge writes the test file as part of step A3. This step is a reminder of the four test scenarios:

1. `NoopCache` miss: always `(false, nil)`.
2. `fakeCache` round-trip: set → get → assert value and `found=true`.
3. `fakeCache` del: set → del → get → assert `found=false`.
4. `errCache` fail-open: `GetJSON` always `(false, nil)`, never propagates an error.

#### F2. Per-service hit/miss tests

For each service that received cache wraps, write or update `_test.go` (e.g. `internal/user/service_test.go`) using the `fakeCache` from the cache package:

**Hit test pattern (user as example):**

```go
func TestGetProfile_CacheHit(t *testing.T) {
    fc := cache.NewFakeCache()          // exported from cache package for test use
    countingRepo := &countingUserRepo{} // wraps a real or stub repo, counts GetProfile calls
    svc := user.NewService(countingRepo, stubBlob, cfg, stubOutbox, fc)

    // First call: miss → repo hit → populated
    _, err := svc.GetProfile(ctx, userID, "female")
    require.NoError(t, err)
    assert.Equal(t, 1, countingRepo.calls)

    // Second call: hit → repo NOT called
    _, err = svc.GetProfile(ctx, userID, "female")
    require.NoError(t, err)
    assert.Equal(t, 1, countingRepo.calls) // still 1
}
```

Write equivalent tests for `discovery.GetFeed`, `coach.ListCoaches` (unfiltered), `nutritionist.ListNutritionists`, `subscription.GetMine`.

**Invalidation test pattern (user as example):**

```go
func TestGetProfile_InvalidatedOnUpdate(t *testing.T) {
    fc := cache.NewFakeCache()
    svc := user.NewService(repo, stubBlob, cfg, stubOutbox, fc)

    _, _ = svc.GetProfile(ctx, userID, "female") // populate cache
    _ = svc.UpdateProfile(ctx, userID, &req)      // should Del
    _, _ = svc.GetProfile(ctx, userID, "female") // should re-query repo

    assert.Equal(t, 2, repo.calls) // repo called twice
}
```

**Fail-open test pattern:**

```go
func TestGetProfile_FailOpen(t *testing.T) {
    svc := user.NewService(repo, stubBlob, cfg, stubOutbox, &cache.ErrCache{})
    result, err := svc.GetProfile(ctx, userID, "female")
    require.NoError(t, err) // cache error must never propagate
    assert.NotNil(t, result)
}
```

Export `FakeCache` and `ErrCache` from `internal/platform/cache` (capitalize, or place in a `cachetest` sub-package) so per-service tests can import them.

Acceptance check: `go test ./internal/user/... ./internal/discovery/... ./internal/coach/... ./internal/nutritionist/... ./internal/subscription/...` all pass.

---

### G. Final gate

```
go build ./...
go vet ./...
go test ./...
```

All three must pass with `VALKEY_URL` unset (NoopCache path). No existing tests should fail — the NoopCache is a transparent miss-every-time implementation, so all existing behavior is identical.

---

## Files to change

| File | Change type |
|---|---|
| `go.mod` / `go.sum` | add `github.com/valkey-io/valkey-go` |
| `internal/platform/cache/cache.go` | **NEW** — Cache interface, NoopCache, valkeyCache, New |
| `internal/platform/cache/cache_test.go` | **NEW** — fakeCache, errCache, unit tests |
| `internal/config/config.go` | add `Cache` struct + 6 env loads |
| `docker-compose.yml` | add valkey service; add VALKEY_URL + depends_on to api |
| `cmd/api/main.go` | import cache pkg; construct cacheClient; update 5 constructor calls |
| `internal/user/service.go` | add cache field; wrap GetProfile; Del on 9 write methods |
| `internal/discovery/service.go` | add cache field; wrap GetFeed + feedKey helper |
| `internal/coach/service.go` | add cache field + catalogTTL param; wrap ListCoaches (unfiltered); Del on UpdateProfile |
| `internal/nutritionist/service.go` | add cache field + catalogTTL param; wrap ListNutritionists; Del on UpdateProfile |
| `internal/subscription/service.go` | add cache field; wrap GetMine; Del on HandleWebhook |
| `internal/user/service_test.go` | add hit/miss, invalidation, fail-open tests |
| `internal/discovery/service_test.go` | add hit/miss, fail-open tests |
| `internal/coach/service_test.go` | add hit/miss, invalidation, fail-open tests |
| `internal/nutritionist/service_test.go` | add hit/miss, invalidation, fail-open tests |
| `internal/subscription/service_test.go` | add hit/miss, invalidation, fail-open tests |

**Do NOT touch:** `auth.JWKSCache`, `notification.MessageIDCache`, any `repository.go`, handlers, routes, DTO types, `cmd/worker/main.go`, `internal/upgrade/service.go`.

---

## Acceptance criteria

1. `go build ./...` clean with `VALKEY_URL` unset.
2. `go vet ./...` clean.
3. `go test ./...` passes — all pre-existing tests pass; new cache tests pass.
4. `docker compose up` starts cleanly; `valkey` service is healthy before `api` starts.
5. With `VALKEY_URL` set: a repeated `GET /api/v1/users/me` returns correctly on second call; adding a `slog` debug line in `GetJSON` confirms the cache hit.
6. With `VALKEY_URL` unset: service behavior is identical to pre-PR; no panics.
7. Compile-time: `var _ cache.Cache = (*valkeyCache)(nil)` and `var _ cache.Cache = (*NoopCache)(nil)` both satisfied.
8. Invalidation: after `PUT /api/v1/users/me`, the next `GET /api/v1/users/me` returns the updated value (not the stale cached one).

---

## Test plan

| Test | Location | What it proves |
|---|---|---|
| `TestNoopCache_Miss` | `cache_test.go` | NoopCache always misses, never errors |
| `TestFakeCache_RoundTrip` | `cache_test.go` | JSON marshal/unmarshal round-trips cleanly |
| `TestFakeCache_Del` | `cache_test.go` | Del causes subsequent miss |
| `TestErrCache_FailOpen` | `cache_test.go` | Error in cache never propagates |
| `TestGetProfile_CacheHit` | `user/service_test.go` | Repo not called twice on warm cache |
| `TestGetProfile_InvalidatedOnUpdate` | `user/service_test.go` | UpdateProfile causes re-query on next read |
| `TestGetProfile_FailOpen` | `user/service_test.go` | errCache does not break GetProfile |
| `TestGetFeed_CacheHit` | `discovery/service_test.go` | Repo not called twice for same viewerID+params |
| `TestGetFeed_ParamVariation` | `discovery/service_test.go` | Different FeedParams → different keys → independent entries |
| `TestListCoaches_CacheHit` | `coach/service_test.go` | Unfiltered list served from cache on 2nd call |
| `TestListCoaches_FilteredBypass` | `coach/service_test.go` | Filtered call never reads/writes cache |
| `TestListCoaches_InvalidatedOnUpdate` | `coach/service_test.go` | UpdateProfile Dels catalog key |
| `TestListNutritionists_CacheHit` | `nutritionist/service_test.go` | Catalog served from cache |
| `TestListNutritionists_InvalidatedOnUpdate` | `nutritionist/service_test.go` | UpdateProfile Dels catalog key |
| `TestGetMine_CacheHit` | `subscription/service_test.go` | Entitlement served from cache |
| `TestGetMine_InvalidatedOnWebhook` | `subscription/service_test.go` | HandleWebhook Dels entitlement key |
| `TestGetMine_FailOpen` | `subscription/service_test.go` | errCache does not break GetMine |

No Valkey container required for any of the above. Optional integration test against compose Valkey can be added as a build-tagged file (`//go:build integration`) but is not required for CI green.

---

## Risks / open questions

1. **`user.GetProfile` + `verifiedGender` cache correctness.** The `verifiedGender` argument comes from the JWT claim, not from the DB. The cached `ProfileResponse` must have `VerifiedGender` stamped from the live claim on every cache hit, not stored as part of the cached value. Forge must apply the post-hit stamp pattern described in E1. If this is not done, the cached response will always return whatever `verifiedGender` was used on the first warm call.

2. **Coach catalog invalidation from `upgrade.Service.AdminApprove`.** When an upgrade is approved, `upgrade.Service.executeApproval` calls `coachRepo.UpsertProfile` directly, bypassing `coach.Service`. The coach catalog cache will not be invalidated. Phase 1 mitigation: the 10m `CatalogTTL` acts as the safety net. If this is unacceptable, Forge has two options: (a) inject `cacheClient` into `upgrade.Service` and call `cache.Del` after `coachRepo.UpsertProfile` — this requires adding cache to `upgrade.Service`, out of design scope; or (b) accept the TTL gap. The design explicitly states "TTL is the safety net for any uncovered write path." Option (b) is Phase 1 correct.

3. **Coach `ListCoaches` filter-param cache strategy.** The plan recommends caching only the unfiltered list. If the majority of real traffic uses filters, the cache is largely bypassed. An alternative is to cache all filter combos and Del by SCAN on write — Phase 2 concern, not Phase 1.

4. **`cache.FakeCache` export.** Per-service tests need `FakeCache` and `ErrCache`. These must be exported from `internal/platform/cache` (or a `cachetest` sub-package). Forge should place them in `internal/platform/cache/testing.go` with build constraint `//go:build !production` or simply export them unconditionally (since they're small and test-only types, not circular). The simplest approach is to export them without build tag and let the compiler tree-shake.

5. **`valkey-go` API surface for `MustParseURL`.** Verify the actual function name in `valkey-go` — it may be `valkey.ParseURL` returning `(valkey.ClientOption, error)` rather than `MustParseURL`. Forge must check the actual `valkey-go` API (use Context7 to fetch current docs) before writing `New`. The constructor's exact valkey-go call is the highest-risk line in the package.

6. **`discovery.cfg.Cache.FeedTTL`:** `discovery.Service` already holds `*config.Config` via `cfg`. The simplest TTL approach is to store `cfg.Cache.FeedTTL` into `feedTTL time.Duration` at construction rather than reading `s.cfg.Cache.FeedTTL` at every call — both are correct, the field approach is slightly cleaner.

---

## Handoff to Forge

Implementation order: A1 → A2 → A3 → B1 → C1 → D1-D3 → E1 → E2 → E3 → E4 → E5 → F1 → F2 → G gate.

Before writing `internal/platform/cache/cache.go`, Forge must fetch the `valkey-go` API docs (use Context7 `resolve-library-id: valkey-go`) to confirm the exact client construction call, URL parsing function name, and the correct `PING` builder syntax. Do not assume the illustrative signatures in this plan are the exact `valkey-go` API — verify them.

Each step is independently buildable and testable. Forge should run `go build ./...` after each group (A, B, C, D, E, F) before proceeding.
