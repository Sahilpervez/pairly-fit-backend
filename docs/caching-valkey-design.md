# Caching Layer Design — Valkey (Phase 1: read-through, Phase 2: counters)

Status: design — no implementation yet.
Author: Atlas (system design)
Module: `github.com/pairly/fit-backend`
Scope of this doc: **Phase 1** (read-through cache-aside on hot reads). Phase 2 (quota counters) is sketched for boundaries only.

---

## 1. Goal

Add a cache layer in front of Postgres for hot, read-heavy paths (user profiles, discovery feed/candidates, coach & nutritionist catalogs, subscription/entitlement lookups) to cut DB load and tail latency. The cache is an **optimization, never a dependency**: every read still works correctly with the cache empty, missing, or down. Postgres remains the single source of truth.

Locked decisions (not re-litigated here):
- Engine: **Valkey**, client `github.com/valkey-io/valkey-go`.
- Topology: Valkey container in dev compose; **managed Valkey in prod** via `VALKEY_URL` (`rediss://…`). **Empty `VALKEY_URL` ⇒ no-op cache** (mirrors `email.New`/`push.New` stub-on-empty-env).
- **Fail-open everywhere**: a miss OR a Valkey error ⇒ fall through to Postgres, log at warn, serve the request. The cache never produces a 5xx.

---

## 2. Current architecture (relevant slice)

- Each domain in `internal/<domain>/` is `service.go` (business logic) + `repository.go` (GORM/Postgres reads). Handlers call services; services call repos.
- Services are constructed once in `cmd/api/main.go` and already receive cross-cutting deps by constructor injection — e.g. `*config.Config` and `*slog.Logger` (`slogger`). Example: `subscription.NewService(subscriptionRepo, cfg, slogger)`, `coach.NewService(coachRepo, coachUsers, slogger)`.
- Stub-on-empty-env precedent: `internal/email` and `internal/push` each export an `Emailer`/`Pusher` interface, a real impl, a `Stub*` impl, and a `New(...)` that returns the stub when the env knob is empty. Compile-time checks (`var _ Emailer = (*StubEmailer)(nil)`) are used.
- `internal/platform/` already hosts cross-cutting infra packages: `logger`, `db`, `httpx`, `geo`, `validator`. A new `internal/platform/cache` package fits this layout exactly.
- Hot-read call sites (already verified):
  - `internal/discovery/service.go` `GetFeed`: `userRepo.FindUserByID`, `repo.ListCandidates` (expensive geo query), `repo.GetActiveBoostedUserIDs`.
  - `internal/user`: `FindUserByID` / profile reads — on nearly every authed path.
  - `internal/coach`, `internal/nutritionist`: catalog/listing reads.
  - `internal/subscription`: `QuotaToday` / entitlement reads (`QuotaSnapshot`, `GetQuota`).
  - `internal/discovery` daily quota: Postgres `daily_quotas` table — the **Phase 2** counter target.
- Existing in-memory caches to leave untouched: `auth.JWKSCache`, `notification.MessageIDCache`. These are process-local and out of scope.

Constraint: cache-aside belongs at the **service layer**, wrapping repo reads. Repos stay pure Postgres. This keeps the source of truth and the SQL visible and testable.

---

## 3. Proposed system design

A single small infrastructure package, `internal/platform/cache`, exposing a narrow `Cache` interface. Services depend on the **interface**, never on `valkey-go`. `cache.New(url, logger)` returns:
- a real valkey-go-backed `valkeyCache` when `url != ""`, or
- a `NoopCache` when `url == ""` (every method is a miss / no-op, no error).

Fail-open and context-timeout discipline live **inside** the package, so call sites stay clean: a service does a `GetJSON` → on miss/error it reads Postgres → it does a best-effort `SetJSON`. The service never branches on "is the cache up?".

```
handler → service ──(1) GetJSON(key)──▶ cache.Cache ──▶ Valkey | Noop
                │                              │
                │◀─────── hit ────────────────-┘     (miss or err → fall through)
                │
                ├──(2) repo.Find…(ctx) ──▶ Postgres  (source of truth)
                │
                └──(3) SetJSON(key, dto, ttl) ──▶ cache  (best-effort, errors swallowed)
```

Phase 1 changes only `service.go` files plus the new package, config, wiring, and compose. No repository, handler, route, or DTO-shape changes.

---

## 4. Components / responsibilities

### `internal/platform/cache` (new)

```go
package cache

// Cache is the narrow contract services depend on. Implementations MUST be
// fail-open: GetJSON returns (found=false, nil) on any backend error, and
// SetJSON/Del swallow backend errors (logged at warn). They NEVER return an
// error that should reach the HTTP layer.
type Cache interface {
    // GetJSON unmarshals the value at key into dest.
    // found=false on miss OR on any backend/unmarshal error (fail-open).
    GetJSON(ctx context.Context, key string, dest any) (found bool, err error)

    // SetJSON marshals v and stores it at key with the given TTL.
    // Best-effort: backend errors are logged and discarded (err is nil).
    SetJSON(ctx context.Context, key string, v any, ttl time.Duration) error

    // Del removes keys. Best-effort; missing keys are not an error.
    Del(ctx context.Context, keys ...string) error

    // --- reserved for Phase 2 (counters); part of the interface now so the
    //     shape is stable, but unused in Phase 1. ---
    // Incr increments key by 1, setting ttl only when the key is created.
    Incr(ctx context.Context, key string, ttl time.Duration) (int64, error)
}
```

- `err` on `GetJSON` is retained in the signature for symmetry/future use, but Phase 1 callers ignore it and key only off `found`. (Implementations return `nil` err so the simplest caller — `found, _ := …` — is correct.)
- Constructor: `func New(url string, log *slog.Logger) (Cache, error)`. Empty `url` → `&NoopCache{}, nil`. Non-empty → dial valkey-go, ping once with a short timeout; **a dial failure returns an error so startup fails loudly** (misconfigured prod should not silently run uncached — operators set `VALKEY_URL` deliberately). Steady-state failures after a good start are fail-open.
- `NoopCache`: `GetJSON` → `(false, nil)`; `SetJSON`/`Del` → `nil`; `Incr` → `(0, nil)` so a Phase-2 caller falls back to Postgres.
- Compile-time checks: `var _ Cache = (*valkeyCache)(nil)`, `var _ Cache = (*NoopCache)(nil)`.

### Per-domain service edits (Phase 1)

Each target service gains a `cache cache.Cache` field (injected via its existing constructor) and wraps its hot repo read with the get → fallback → set sequence. Key construction is a tiny per-domain helper (`profileKey(id)`, etc.) so the schema lives next to the code that owns it.

---

## 5. Fail-open semantics & timeouts

The rules — enforced **inside** `internal/platform/cache`, so no call site can get them wrong:

1. **Every backend call gets its own short context timeout** derived from the caller's ctx (default 50ms, configurable via `VALKEY_OP_TIMEOUT`). A hung or slow Valkey can never stall a request handler longer than that — the op times out and the service falls through to Postgres. This is the single most important resilience property.
2. **`GetJSON`**: on `valkey nil` (miss), timeout, dial error, or `json.Unmarshal` error → return `found=false`, log at **warn** with `op=get key=<key>` and the error (sampled/rate-limited consideration noted in §10 risks). The caller then reads Postgres.
3. **`SetJSON` / `Del`**: best-effort. On any error → log at **warn**, return `nil`. A failed write just means the next read misses again — correct, only slower.
4. **The cache layer never returns an error that a handler would turn into a 5xx.** The only error that escapes the package is the **constructor** dial failure at startup (fail-fast on misconfig), never a per-request error.
5. **Logging discipline**: warn-level, low-cardinality messages (`"cache get failed"`, `"cache set failed"`) with key/op/err as structured attributes — never interpolated into the message string — so log aggregators group them. Hits are not logged (too hot); optionally a debug counter later.

This is the same shape as `email`/`push`: the stub/real split plus best-effort delivery means the rest of the app is oblivious to backend health.

---

## 6. Key schema & naming

Convention:

```
pf:<domain>:<entity>:<id>:v<n>
```

- `pf:` — global namespace prefix (Pairly Fit), so a shared/managed Valkey can host other tenants without collision and `KEYS pf:*` scopes our data.
- `<domain>` — owning package: `user`, `discovery`, `coach`, `nutritionist`, `subscription`.
- `<entity>` — logical object: `profile`, `feed`, `candidates`, `catalog`, `entitlement`.
- `<id>` — UUID (or composite, see below).
- `v<n>` — **schema version of the cached payload**. When a DTO's shape changes, bump `v1`→`v2`. Old keys are simply never read again and expire by TTL. **A schema change is a key-version bump, not a cache flush** — no coordinated invalidation, no stampede on deploy.

Composite keys (lists keyed by more than an id) encode the discriminators in `<id>`:
- Discovery feed is personalized + paginated → `pf:discovery:feed:<viewerID>:<paramsHash>:v1`, where `paramsHash` is a short stable hash (e.g. fnv) of the normalized `FeedParams` (cursor/limit/filters). This keeps distinct pages/filter-sets from clobbering one another.
- Candidate set (pre-personalization geo result) → `pf:discovery:candidates:<geohashPrefix>:v1` if cached independently (see §7 note — likely folded into feed for Phase 1).

Examples:
```
pf:user:profile:7c9e…:v1
pf:discovery:feed:7c9e…:a1b2c3:v1
pf:coach:catalog:list:v1            # global catalog page (no per-user id)
pf:subscription:entitlement:7c9e…:v1
```

Keys are built by small per-domain helpers, never hand-typed at call sites.

---

## 7. Per-target TTLs, staleness tolerance & invalidation

Defaults below are sane starting points; each is overridable by env (§8) without code change. "Invalidation" = explicit `Del` on a write path.

| Target | Key | Default TTL | Staleness tolerance | Invalidation on write |
|---|---|---|---|---|
| **User profile** | `pf:user:profile:<id>:v1` | 5 min | Low — a user expects their own edits to show. | **Yes.** `user` profile update / photo change / premium toggle → `Del(profileKey(id))`. TTL is the safety net for any uncovered write path. |
| **Discovery feed** | `pf:discovery:feed:<viewer>:<hash>:v1` | 30–60 s | High — feed is inherently fuzzy/ranked; brief staleness is invisible to users. | **No explicit invalidation.** Personalized + volatile (boosts, new swipes, new users constantly shift it). Rely on short TTL. Explicit invalidation here would be high-effort, low-value, and stampede-prone. |
| **Discovery candidates** (geo query result) | `pf:discovery:candidates:<geo>:v1` | 30–60 s | High — same reasoning. | No. For Phase 1, prefer caching the **assembled feed** per viewer rather than a separate shared candidate set, to keep the change surgical (one wrap in `GetFeed`). Revisit a shared candidate cache only if profiling shows the geo query dominating across viewers. |
| **Coach catalog** | `pf:coach:catalog:list:v1` (+ `:<id>:v1` for detail) | 5–10 min | Medium — catalog changes are infrequent/admin-driven. | **Yes, coarse.** On coach create/update/approve/deactivate → `Del` the affected list/detail keys. If list keys are paginated, a `v`-bump or a small fixed key set is simpler than enumerating pages. |
| **Nutritionist catalog** | `pf:nutritionist:catalog:list:v1` (+ detail) | 5–10 min | Medium — same as coach. | **Yes, coarse.** Same pattern as coach. |
| **Subscription / entitlement** | `pf:subscription:entitlement:<id>:v1` | 1–5 min | Low–medium — entitlement gates premium features; stale "not premium" is annoying but self-heals within TTL. | **Yes.** On subscription upgrade/downgrade/expiry (`upgrade`/`subscription` write paths) → `Del(entitlementKey(id))`. **Note:** the daily quota *counter* is **not** cached read-through in Phase 1 — it is the Phase 2 INCR target. Phase 1 caches only the relatively-static entitlement/plan facts, not the per-day counts. |

Principle: **short TTL where invalidation is hard (feeds), explicit `Del` + safety-net TTL where correctness matters (profile, entitlement, catalog).** Never cache anything where stale data is a correctness/safety problem with no TTL bound.

---

## 8. Serialization

- **`encoding/json`** (stdlib, zero new deps), matching the project's existing JSON usage.
- **Cache DTOs, not GORM models.** Cache the same shaped struct the service already returns to the handler (e.g. `UserProfile`, the catalog DTO, the entitlement DTO) — not the raw `gorm.Model`-bearing entity. This avoids caching GORM internals/`DeletedAt`, keeps payloads small, and makes the `v<n>` version map cleanly to the API/DTO shape. Where a service currently returns the model directly, cache exactly that shape so the round-trip is transparent.
- **Cache stampede**: **accepted for Phase 1.** On a popular key expiring, several concurrent requests may each miss and hit Postgres once before one repopulates. Given fail-open + short critical sections, this is a tolerable thundering-herd, not an outage. `golang.org/x/sync/singleflight` to collapse concurrent misses is a **Phase 2** consideration, added only if profiling shows real herd pain on a specific key.
- Marshal/unmarshal errors are treated as misses (fail-open, §5) — a corrupt or schema-drifted value never breaks a request.

---

## 9. Config & wiring

### `internal/config/config.go`

Add a nested `Cache` block, matching the existing anonymous-struct + `getEnv` style:

```go
Cache struct {
    ValkeyURL   string        // VALKEY_URL; empty ⇒ NoopCache (local/test)
    OpTimeout   time.Duration // VALKEY_OP_TIMEOUT; default 50ms
    // per-target TTL overrides, all with defaults:
    ProfileTTL      time.Duration // CACHE_TTL_PROFILE; default 5m
    FeedTTL         time.Duration // CACHE_TTL_FEED; default 45s
    CatalogTTL      time.Duration // CACHE_TTL_CATALOG; default 10m
    EntitlementTTL  time.Duration // CACHE_TTL_ENTITLEMENT; default 2m
}
```

Loaded with the existing helpers (`getEnv`, plus `time.ParseDuration` like the JWT/OTP blocks). `VALKEY_URL` has **no** required-check — empty is a valid (no-op) configuration, unlike `DATABASE_URL`.

### `docker-compose` (dev)

Add a `valkey` service alongside `postgres`/`migrate`/`api`/`worker`:

```yaml
valkey:
  image: valkey/valkey:8-alpine
  command: ["valkey-server", "--maxmemory", "256mb", "--maxmemory-policy", "allkeys-lru", "--save", ""]
  ports: ["6379:6379"]
  healthcheck:
    test: ["CMD", "valkey-cli", "ping"]
    interval: 10s
    timeout: 3s
    retries: 5
```

- `allkeys-lru` + `maxmemory`: the cache is a bounded LRU, never an unbounded memory sink (eviction is correct here — an evicted key is just a future miss).
- `--save ""`: no persistence; a Valkey restart is a cold cache, which fail-open handles.
- `api` (and `worker` only if it ever does cached reads) gets `VALKEY_URL=redis://valkey:6379` in its dev env and a `depends_on: valkey` (with healthcheck condition, mirroring postgres).

### `cmd/api/main.go`

Construct **once**, inject into the services that need it — exactly like `pusher`/`emailer`/`slogger` today:

```go
cacheClient, err := cache.New(cfg.Cache.ValkeyURL, slogger)
if err != nil { /* fatal — misconfigured prod cache */ }
// …then thread cacheClient (+ cfg.Cache TTLs) into the Phase-1 service constructors:
userSvc         := user.NewService(userRepo, blob, cfg, outboxSvc, cacheClient)
discoverySvc    := discovery.NewService(repo, userRepo, matchRepo, enqueuer, cfg, cacheClient)
coachSvc        := coach.NewService(coachRepo, coachUsers, slogger, cacheClient)
nutritionistSvc := nutritionist.NewService(nutritionistRepo, nutritionistUsers, bookingRepo, slogger, cacheClient)
subscriptionSvc := subscription.NewService(subscriptionRepo, cfg, slogger, cacheClient)
```

(Constructor arg lists are illustrative — append `cacheClient` to the existing signatures.) No DI library; this matches the manual constructor-injection already used throughout `main.go`.

---

## 10. Risks & rollout

| Risk | Mitigation |
|---|---|
| **Stale reads** (profile/entitlement after a write) | Explicit `Del` on write paths + short safety-net TTL. Feeds/catalogs tolerate staleness by design (§7). |
| **Memory growth** in managed Valkey | `maxmemory` + `allkeys-lru` eviction; payloads are small DTOs; TTLs bound lifetime. Size prod `maxmemory` to working set; LRU evicts the rest. |
| **Valkey down / slow** | Fail-open + 50ms per-op timeout. Requests degrade to direct Postgres, never error. Logged at warn. |
| **Warn-log flood** when Valkey is fully down | Logs are low-cardinality and structured; if volume is a concern, add slog sampling on the cache warn path (Phase 2). |
| **Security** (managed Valkey over public network) | Prod uses `rediss://` (TLS) with auth in the URL; valkey-go honors the `rediss` scheme. Secrets via env/secret-manager, same as `DATABASE_URL`/`SUPABASE_*`. |
| **Cache stampede** on hot-key expiry | Accepted for Phase 1 (§8). `singleflight` only if measured. |
| **Bad deploy / cache misbehavior** | **Kill switch: unset `VALKEY_URL`** ⇒ instant bypass to `NoopCache` on next boot. No code change, no flush needed. This is the rollback. |
| **Schema drift of cached payloads** | `v<n>` key segment: bump the version, old keys age out. Unmarshal failures are treated as misses. |

**Rollout order:** ship the `cache` package + config + compose + wiring with **every TTL effectively off by leaving `VALKEY_URL` empty in non-prod**, verify NoopCache path is transparent, then enable `VALKEY_URL` in staging, watch DB load + warn logs, then prod. Turn on one domain at a time if desired by gating each service's wrap behind its own presence of `cacheClient` (already implicit — Noop makes it a no-op).

---

## 11. Phase boundaries

- **Phase 1 (this doc):** read-through cache-aside on the five targets; `Del`-on-write for profile/entitlement/catalog; the `cache` package, config, compose, wiring. Surgical: only `service.go` files + infra change.
- **Phase 2 (separate design):** migrate daily swipe/superlike **quota counters** to Valkey `INCR` + **TTL-to-midnight** (the `Incr` method reserved in the interface), with invalidation hardening and optional `singleflight`/log-sampling. Postgres `daily_quotas` becomes the durable fallback/reconciliation store; the counter read/write moves to Valkey-first. **Not in Phase 1 scope.**

---

## 12. Phase 1 scope checklist (for Quill)

New:
- [ ] `internal/platform/cache/cache.go` — `Cache` interface, `New(url, log)`, `valkeyCache` (valkey-go, per-op timeout, fail-open, JSON helpers), `NoopCache`, compile-time `var _ Cache` checks, `Incr` stub.
- [ ] `internal/platform/cache/cache_test.go` — fake/in-memory `Cache` + tests (see testing strategy below).

Config & infra:
- [ ] `internal/config/config.go` — add `Cache` nested struct + env loading (`VALKEY_URL`, `VALKEY_OP_TIMEOUT`, `CACHE_TTL_*`); no required-check on `VALKEY_URL`.
- [ ] `docker-compose.yml` (+ override if used) — `valkey/valkey:8-alpine` service, healthcheck, `allkeys-lru`/`maxmemory`; add `VALKEY_URL` + `depends_on` to `api`.
- [ ] `cmd/api/main.go` — construct `cache.New(...)` once; thread into the five service constructors.

Service edits (cache-aside wrap + key helper; `Del` on listed write paths):
- [ ] `internal/user/service.go` — wrap `FindUserByID`; `Del(profileKey)` on profile/photo/premium update paths.
- [ ] `internal/discovery/service.go` — wrap `GetFeed` (per-viewer+paramsHash feed key, short TTL, no explicit invalidation).
- [ ] `internal/coach/service.go` — wrap catalog/list reads; `Del` catalog keys on coach mutate/approve/deactivate.
- [ ] `internal/nutritionist/service.go` — wrap catalog/list reads; `Del` catalog keys on mutate.
- [ ] `internal/subscription/service.go` — wrap entitlement read; `Del(entitlementKey)` on upgrade/downgrade/expiry (coordinate with `internal/upgrade` write path). **Do not** cache the quota counter (Phase 2).

Out of scope (do not touch): `auth.JWKSCache`, `notification.MessageIDCache`, any `repository.go`, handlers, routes, DTO shapes, Phase 2 counters.

---

## 13. Testing strategy

- **Unit (default):** services under test get `&cache.NoopCache{}` → every read is a clean miss, behavior is identical to today (proves the wrap is transparent and the cache is never load-bearing for correctness).
- **Hit/miss assertions:** a `fakeCache` (in-memory `map[string][]byte` + TTL ignored or honored) implementing `Cache`, placed in `internal/platform/cache` test helpers or per-package. Assert: first call → repo hit + `SetJSON` recorded; second call → served from cache, repo **not** called (use a counting/mock repo).
- **Fail-open test:** an `errCache` whose `GetJSON` returns `(false, nil)` after an internal error and whose `SetJSON` errors — assert the service still returns correct data from Postgres and never propagates an error. Confirms a down Valkey can't 5xx.
- **Invalidation test:** call read (populates), call the write path, assert `Del(expectedKey)` was invoked and the next read re-queries the repo.
- No Valkey container needed for unit tests (NoopCache/fakeCache cover it). An optional integration test against the compose `valkey` service can verify real `valkey-go` round-trips, but is not required for the suite to pass — matching the repo's "local+test runs need no Valkey" requirement.
