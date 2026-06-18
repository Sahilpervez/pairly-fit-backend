# Caching Layer Design — Valkey (Phase 2: atomic quota counters)

Status: design — no implementation yet.
Author: Atlas (system design)
Module: `github.com/pairly/fit-backend`
Scope: **Phase 2** — migrate the daily swipe/superlike quota counters from the
Postgres `daily_quotas` table to **Valkey atomic counters**, fixing the swipe
TOCTOU race in the same change. Phase 1 (read-through cache-aside, commit
`5086ee9`) is done and unchanged by this doc.

Prerequisite reading: `docs/caching-valkey-design.md` §11 (phase boundaries),
`docs/caching-valkey-plan.md` (established patterns).

---

## 1. Goal & scope

Today the swipe path enforces the free-tier daily limit with **two** separate
calls against `daily_quotas` (via `subscription.Service`):

1. `GetDailyQuota` — read the current count, compare to the limit (the CHECK).
2. …record the swipe…
3. `IncrementSwipes` — upsert +1 (the RECORD).

Between (1) and (3) there is no lock, so two concurrent swipes from the same
user can both pass the check at count `N == limit-1` and both record, pushing
the user to `limit+1`. This is a genuine **TOCTOU race** (`internal/discovery/service.go`
~L321 read, ~L350 record).

Phase 2 does three things:

1. **Move the live counter read/write to Valkey-first**, using an atomic
   check-and-increment so the race is structurally impossible (one round trip
   decides "allowed?" and "+1" together).
2. **Premium users bypass counting entirely** — unlimited tier never touches a
   counter key and never blocks. (Already true in spirit; we keep it explicit.)
3. **Keep Postgres `daily_quotas` as the durable store + fail-open fallback.**
   If Valkey is unreachable or errors at any point, the swipe path falls back to
   the existing Postgres quota path and **never blocks a swipe or returns 5xx**
   (user-locked: *fail-open including counters*).

Non-goals: changing the limit values, the day boundary semantics, the
`QuotaToday` API shape, or any Phase 1 read-through caching.

### Consistency model (stated plainly)

- **Valkey is authoritative for the live count *when present and reachable*.**
  Postgres is the durable record of truth and the fallback when Valkey is cold
  or down.
- The two are kept convergent by **synchronous write-through**: every accepted
  swipe increments Valkey (the gate) *and* writes Postgres (durability) in the
  same request (§4). They can diverge only transiently — Valkey ahead of
  Postgres by the in-flight PG write, or Postgres ahead of a cold/evicted Valkey
  key (which is then **seeded from Postgres**, §3.4).
- A Valkey→PG divergence is bounded and self-correcting: it never *under*-counts
  the user into infinite swipes, because either Valkey is the gate (accurate) or
  we fall back to the PG gate (accurate as of the last write-through).

---

## 2. Current system (verified)

- **`subscription.Service` owns `daily_quotas`.** Methods (verified in
  `internal/subscription/service.go` / `repository.go`):
  - `QuotaSnapshot(ctx, userID, day) (QuotaSnapshot, error)` — read; resolves
    live `IsPremium` from `effectiveTier`.
  - `IncrementQuota(ctx, userID, day, isSuperlike bool) error` — write; raw
    `INSERT … ON CONFLICT (user_id, day) DO UPDATE` that **always +1 to
    `swipes_used`** and **+1 to `superlikes_used` only when `isSuperlike`**.
  - `QuotaToday(ctx, userID) (QuotaTodayResponse, error)` — API read; premium ⇒
    limits `-1` (unlimited); free limits from `cfg.FreeSwipesPerDay` (default 20)
    / `cfg.FreeSuperlikesPerDay` (default 1).
  - Repo `GetQuota` returns a **zero-value** `DailyQuota` (not an error) when no
    row exists for the day.
- **Day boundary is UTC.** `subscription.utcDay(t)` = `time.Date(y,m,d,0,0,0,0,
  time.UTC)`; the discovery repo's window logic matches
  (`internal/discovery/repository.go:120`). **All TTL-to-midnight math in this
  doc is UTC midnight**, to match exactly.
- **Wiring:** `discovery.Swipe` calls `s.repo.GetDailyQuota` then
  `s.repo.IncrementSwipes`. In production both route through
  `discoveryQuotaAdapter` (`cmd/api/main.go` ~L375), which maps
  `GetDailyQuota → sub.QuotaSnapshot` and `IncrementSwipes → sub.IncrementQuota`.
  (The discovery `PGRepository`'s own `GetDailyQuota`/`IncrementSwipes` are
  swipe-table-derived and **bypassed** in the wired path — retained only for
  interface satisfaction.)
- **Semantic note:** every swipe counts toward `swipes_used` regardless of
  action; superlikes *additionally* count toward `superlikes_used`. The Valkey
  design must preserve this dual-counting.

### valkey-go v1.0.75 API verified (`go/pkg/mod/.../valkey-go@v1.0.75`)

- Eval chain: `client.B().Eval().Script(s).Numkeys(1).Key(k).Arg(a...).Build()`
  (`internal/cmds/gen_scripting.go`: `Eval → Script → Numkeys(int64) → Key(...) →
  Arg(...) → Build`).
- `client.B().Incr().Key(k).Build()` and `client.B().Incrby()` (lowercase `b`).
- `client.B().Expire()` (gen_generic.go), `Set().Nx()` for seed.
- Result decode: `client.Do(ctx, cmd).AsInt64()` and `.ToInt64()`
  (`message.go:244` / `:174`); `valkey.IsValkeyNil(err)` for misses.

---

## 3. Counter key schema, TTL, premium bypass

### 3.1 Keys

```
pf:quota:<userID>:<YYYY-MM-DD>:swipes      # total swipes today (every action)
pf:quota:<userID>:<YYYY-MM-DD>:superlikes  # superlikes today
```

- `pf:` namespace prefix (matches Phase 1 schema convention).
- `<YYYY-MM-DD>` is the **UTC** day from `utcDay(now)` — formatted exactly like
  `QuotaDate`/`daily_quotas.day`.
- These are integer counters (`INCR`/`Eval`), **not** the JSON values Phase 1
  caches — a deliberately separate keyspace (see eviction, §8/§10).

**Versioning:** unlike Phase 1's `:v<n>` payload version, counters carry no
schema. A version bump here would *reset live counts mid-day* (harmful). If the
key *format* ever changes, treat it as a day-rollover-style migration, not a
silent bump. We therefore **omit** a `:v1` suffix on counter keys and document
that the format is frozen.

### 3.2 TTL to UTC midnight

A counter created at any time on day `D` must expire at **`D+1` 00:00:00 UTC**,
so the next UTC day starts from a clean (absent) key. Compute the absolute
expiry once and use `EXPIREAT`/`PEXPIRE` semantics rather than a relative
"24h" TTL:

```go
// nextUTCMidnight returns the first instant of the next UTC day after now.
func nextUTCMidnight(now time.Time) time.Time {
    d := now.UTC()
    return time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC).Add(24 * time.Hour)
}
// ttl := nextUTCMidnight(now).Sub(now)  // always (0, 24h]
```

- **Key created at 23:59 UTC:** TTL ≈ 60s; it expires at 00:00, and the first
  swipe of the new day creates a fresh key for the new `<YYYY-MM-DD>`. The
  date is *in the key name*, so even if expiry is slightly late, the new day's
  swipes write a different key — there is no cross-day contamination.
- The TTL is **set only on key creation** (first increment), never re-extended
  by later increments (§3.3), so a key always tracks the correct day.

### 3.3 First-increment EXPIRE (set TTL only on creation)

The race-free pattern is to set the expiry **only when the counter is created**.
Two acceptable mechanics; the Lua script (§3.5) does this in one shot. For the
non-Lua reference: `INCR` returns the new value; if it returned `1`, the key was
just created, so issue `EXPIREAT key <nextUTCMidnight>` (or `EXPIRE … NX`). Later
increments see value `> 1` and skip the expire. This guarantees exactly one TTL,
pinned to the creation day.

### 3.4 Seeding a cold Valkey key from Postgres

A Valkey cold start (restart, eviction, or first swipe after Phase 2 deploy)
must **not** reset a mid-day user to `0` and hand them a fresh full quota. On a
*cold key* (counter absent), before/at the first atomic op we **seed** the key
from the current Postgres count for that user+day:

1. Read `daily_quotas` via `QuotaSnapshot` (existing call) → `swipesUsed`,
   `superlikesUsed`.
2. Seed Valkey: `SET key <pgCount> EX <ttl> NX` (NX ⇒ only if still absent, so a
   concurrent seeder doesn't clobber). The `NX` + the atomic increment script
   together mean the *first* request through seeds, and everyone races on the
   already-seeded key.
3. Proceed with the atomic check-and-increment against the now-seeded key.

This makes a mid-day Valkey cold start correct, not exploitable. **Cost:** one
extra PG read on the cold-key path only (amortized to ~once per user per day);
the hot path (warm key) does zero PG reads on the gate.

> **Alternative considered — accept reset-to-0 under fail-open.** Rejected.
> Reset-to-0 on every Valkey restart would let a user re-earn their full daily
> quota by waiting out an eviction/restart — a quota-bypass, not graceful
> degradation. Seeding is cheap and removes the exploit. (Eviction of counter
> keys is separately prevented in §8/§10.)

### 3.5 Premium bypass

Premium (`effectiveTier != free`) users are **unlimited** and must never touch a
counter key:

- `TryConsumeQuota` (§7) checks `IsPremium` *first*. If premium ⇒ `allowed=true`
  immediately, **no Valkey key created, no INCR, no PG counter write for the
  gate**. (We still record the swipe row as today; only the *quota counter* is
  skipped — premium has no quota to track.)
- This keeps premium swipes off Valkey entirely (no key churn for the largest-
  volume users) and matches today's "skip quota check" branch.

---

## 4. Atomic check-and-increment

### 4.1 The two options

**(a) INCR-then-compare, DECR-on-overflow.**
`INCR key` → if result `> limit`, the swipe is over quota, so `DECR key` to undo
and reject. Problem: between the `INCR` and the `DECR` the counter is transiently
*over* the limit; a concurrent swipe reading in that window sees an inflated
value and is wrongly rejected (false negative), and the compensating `DECR` adds
a second round trip and a failure window (if the process dies after INCR before
DECR, the count is permanently inflated). It "works" but has a correctness window
and double the round trips.

**(b) Lua/`EVAL`: GET + compare + INCR + EXPIRE in one atomic server-side step.**
Valkey executes the whole script atomically (single-threaded, no interleave). No
decrement window, no compensating write, one round trip. This is the standard
rate-limit primitive and the clean fix for the TOCTOU race.

**Recommendation: (b) — a small Lua script via `EVAL`.** It is the only option
that is *both* atomic and free of a transient-overflow window, and it folds the
first-create EXPIRE into the same atomic step (§3.3).

### 4.2 The script

One script handles both the swipe counter and (for superlikes) the superlike
counter, returning whether the action is allowed and the resulting counts. Keys
are passed as `KEYS`, limits/ttl/flags as `ARGV`. Sketch (illustrative; exact
text finalized by Quill/Forge):

```lua
-- KEYS[1] = swipes key, KEYS[2] = superlikes key
-- ARGV[1] = swipeLimit, ARGV[2] = superlikeLimit
-- ARGV[3] = isSuperlike (0|1), ARGV[4] = expireAtUnixSeconds
local s  = tonumber(redis.call('GET', KEYS[1]) or '0')
local sl = tonumber(redis.call('GET', KEYS[2]) or '0')
local isSL = ARGV[3] == '1'

-- check BEFORE incrementing (every swipe counts toward swipes)
if s >= tonumber(ARGV[1]) then return {0, s, sl} end
if isSL and sl >= tonumber(ARGV[2]) then return {0, s, sl} end

-- record
local ns = redis.call('INCR', KEYS[1])
if ns == 1 then redis.call('EXPIREAT', KEYS[1], ARGV[4]) end
local nsl = sl
if isSL then
  nsl = redis.call('INCR', KEYS[2])
  if nsl == 1 then redis.call('EXPIREAT', KEYS[2], ARGV[4]) end
end
return {1, ns, nsl}   -- {allowed, swipesUsed, superlikesUsed}
```

- Atomic: the GET→compare→INCR→EXPIREAT sequence cannot interleave with another
  request ⇒ **the TOCTOU race is gone by construction**.
- The dual-counter semantics (every swipe → swipes; superlike → +both) are
  preserved exactly as the Postgres SQL does.
- `EXPIREAT` only fires on the create (`== 1`) ⇒ TTL pinned to the creation day,
  never re-extended (§3.3).
- Returns the post-increment counts so the caller can build the snapshot without
  a second read.
- The script is `Numkeys(2)`; both keys hash to the same slot only matters under
  Cluster — see §8 (we run single-node managed Valkey; if Cluster is ever used,
  add a `{<userID>}` hash tag so both keys colocate).

### 4.3 Seeding interaction

The `SET … EX … NX` seed (§3.4) runs *before* the script on the cold-key path.
Because the seed is `NX`, and the script's `INCR` is atomic, the ordering is:
seed-if-absent → script increments the seeded base. A concurrent racer that also
seeds is a no-op (`NX`), and the script still sees a consistent base.

---

## 5. Durability / Postgres reconciliation

**THE key tradeoff.** Two shapes:

- **Write-through (synchronous):** on every accepted swipe, after the Valkey
  increment, also call `IncrementQuota` (the existing PG upsert) in the same
  request. PG stays exact; the fail-open fallback is always usable (at most one
  in-flight swipe behind). Cost: one PG write per swipe — **identical to today's
  cost** (today already does the PG upsert on every swipe).
- **Async/batched reconcile:** increment only Valkey on the hot path; flush
  counts to PG periodically. Faster (no PG write per swipe), but PG lags, so the
  fail-open fallback **under-counts** — if Valkey dies between flushes, the PG
  gate lets the user over-swipe by the un-flushed delta. It also adds a worker, a
  flush-failure mode, and a "what is authoritative during a flush" question.

**Recommendation: synchronous write-through.** Rationale, weighed against the
locked fail-open requirement:

1. **The fallback must be *usable*.** Fail-open means "on Valkey failure, use the
   PG gate." That gate is only trustworthy if PG is current. Async reconcile
   directly undermines the one property the user explicitly chose to keep.
2. **No new cost.** Today's swipe already writes `daily_quotas` once per swipe.
   Write-through keeps that exact write; we are *adding* the Valkey gate in front,
   not adding a second durable write.
3. **No new failure surface.** No flush worker, no batch-loss window, no
   reconciliation drift to monitor. Boring and maintainable (project mandate).

Order of operations in the accepted-swipe path: **Valkey gate first** (it is the
authoritative limiter and the race-fix), **then** the PG write-through. If the PG
write-through fails *after* a successful Valkey increment, we have already
recorded the swipe in Valkey (the gate) and the swipe row itself; PG counter is
momentarily behind and will be reconciled by the next seed (§3.4) or simply
re-converges on the next swipe's upsert. We log at warn but do **not** roll back
the Valkey increment (rolling back would re-open a gap).

> If profiling later shows the per-swipe PG write is a real bottleneck,
> async reconcile can be revisited as a *Phase 3* item with an explicit,
> separately-approved relaxation of the fallback-accuracy guarantee. Not now.

---

## 6. Read paths (`QuotaSnapshot`, `QuotaToday`)

The read paths must report the same numbers the gate enforces.

- **`QuotaSnapshot(ctx, userID, day)`** becomes Valkey-first:
  1. Resolve `IsPremium` (unchanged — `effectiveTier`). If premium, counts are
     irrelevant to limits; return snapshot with whatever counts (or zero — the
     caller treats premium as unlimited). No Valkey read needed for premium.
  2. For free users: `GET` both counter keys via the cache (a new
     `GetCounter`/batched read).
     - **Both present** ⇒ use Valkey values.
     - **Key absent (cold) or Valkey error** ⇒ fall back to PG `GetQuota`
       (existing path). Optionally seed Valkey from the PG value so the next
       gate is warm (best-effort; the gate's own seed in §3.4 also covers this).
- **`QuotaToday(ctx, userID)`** is unchanged in shape; it calls `QuotaSnapshot`
  and applies the same premium/limit logic it does today. Because it reads from
  the same Valkey-first snapshot, the displayed "used" matches the gate.

Consistency with the increment path: both the gate (Lua) and the read use the
same keys and the same UTC-day formatting. The gate returns post-increment
counts, so a swipe response and an immediately-following `QuotaToday` agree.

---

## 7. cache package additions

The current `Cache` interface (`internal/platform/cache/cache.go`) has a reserved
`Incr(ctx, key, ttl) (int64, error)` stub. Phase 2 needs an **atomic
check-and-increment** plus a **counter read** and a **seed**, each with a
fail-open *signal* so the caller knows to use Postgres.

### 7.1 Fail-open sentinel

The `(int64, error)` shape is insufficient: `Incr` returning `(0, nil)` from
NoopCache is ambiguous with a real "limit is 0" or a real error. Phase 2 adds an
explicit **`ok bool`** "the cache answered" signal:

```go
// CounterResult is returned by the atomic quota op.
type CounterResult struct {
    Allowed        bool  // the swipe is within quota
    SwipesUsed     int   // post-increment (only meaningful when ok)
    SuperlikesUsed int   // post-increment (only meaningful when ok)
}

// TryConsume atomically checks the per-day swipe (and, when isSuperlike,
// superlike) counters against the limits and increments on success, setting
// TTL-to-midnight on key creation. It is fail-open:
//   ok == false  ⇒ the cache did not answer (Noop, Valkey down/timeout/error)
//                  → the CALLER MUST fall back to the Postgres quota gate.
//   ok == true   ⇒ res is authoritative for this request.
TryConsume(ctx context.Context, keys QuotaKeys, limits QuotaLimits, isSuperlike bool, expireAt time.Time) (res CounterResult, ok bool, err error)

// GetCounters reads the current counter values for the read path.
//   ok == false ⇒ cache did not answer → caller uses Postgres GetQuota.
GetCounters(ctx context.Context, keys QuotaKeys) (swipes, superlikes int, ok bool, err error)

// SeedCounters best-effort SET …EX…NX seeds cold keys from Postgres counts.
// Returns no signal the caller must act on (best-effort warm-up).
SeedCounters(ctx context.Context, keys QuotaKeys, swipes, superlikes int, expireAt time.Time) error
```

- `err` is retained for logging/observability but callers branch on **`ok`**, not
  `err` (mirrors Phase 1's `found, _ :=` discipline). Any backend error ⇒
  `ok=false, err=<the error>` and the caller goes to Postgres.
- `QuotaKeys` is a tiny struct (`Swipes`, `Superlikes` string) built by a
  per-domain key helper so the schema lives next to the owner (subscription).
- **NoopCache** returns `ok=false` from `TryConsume`/`GetCounters` and `nil` from
  `SeedCounters` ⇒ dev/test/empty-`VALKEY_URL` transparently use the Postgres
  gate, exactly as today. **This is the kill switch** (§10).
- The existing reserved `Incr` stub is **removed** in favor of these
  intent-named methods (it was a placeholder; no production caller exists). The
  `valkeyCache` implements `TryConsume` with the §4 Lua script via
  `client.B().Eval().Script(quotaScript).Numkeys(2).Key(swKey, slKey).Arg(...).Build()`
  and decodes the array result; `GetCounters` via `MGET`/two `GET`s; `SeedCounters`
  via `Set().Nx().Ex()`.

### 7.2 valkeyCache failure mapping

Inside `valkeyCache`, every op gets the existing per-op timeout (`opTimeout`,
default 50ms). On `valkey.IsValkeyNil` for a counter `GET` ⇒ treat as cold
(`ok=true`-with-zero for read? no — for the gate, absence is handled in-script;
for `GetCounters`, a nil key ⇒ value 0 *and* `ok=true` so the read path can
report 0 without a PG hit). On timeout/dial/script error ⇒ warn-log, return
`ok=false` so the caller falls back. (Distinguish "key absent" = legitimately
zero, `ok=true`, from "cache unreachable" = `ok=false`.)

---

## 8. Wiring

### 8.1 Collapse check+increment into one atomic call (kills the race)

Add a single method to `subscription.Service`:

```go
// TryConsumeQuota performs the atomic Valkey gate (premium bypass, else
// check-and-increment), writes through to Postgres on success, and falls back
// to the Postgres gate when Valkey does not answer. It REPLACES the separate
// QuotaSnapshot-check + IncrementQuota for the swipe path.
func (s *Service) TryConsumeQuota(ctx context.Context, userID uuid.UUID, isSuperlike bool) (allowed bool, snap QuotaSnapshot, err error)
```

Flow inside `TryConsumeQuota`:

1. `effectiveTier` → if premium ⇒ `allowed=true`, snapshot with `IsPremium=true`,
   **no counter, no PG counter write.** (Swipe row still recorded by discovery.)
2. Free user: build `QuotaKeys` (UTC day), `expireAt = nextUTCMidnight(now)`.
3. `cache.TryConsume(...)`:
   - `ok=true` ⇒ use `res.Allowed`; if allowed, `IncrementQuota` write-through
     (PG durability, §5); build snapshot from `res` counts.
   - `ok=false` (Valkey down/Noop) ⇒ **fall back to the legacy gate**:
     `QuotaSnapshot` (PG read) → compare to limits → if allowed,
     `IncrementQuota` (PG write). Identical to today's behavior. Never 5xx.
4. (Cold-key seed from §3.4 happens inside the `cache.TryConsume` cold path or as
   a pre-step; either way it is internal to the Valkey-first branch.)

### 8.2 discovery.Swipe & the adapter

`discovery.Swipe` currently does `GetDailyQuota` (check) … `IncrementSwipes`
(record) as two calls. Replace **both** with one call to a new repo-interface
method so the race is gone at the call site too:

- Add to discovery's quota interface a `TryConsumeQuota(ctx, userID, isSuperlike)
  (allowed bool, snapshot, error)` (mirroring the subscription method shape, in
  discovery's own types).
- `discovery.Swipe`: after the `HasSwiped`/self-swipe checks, call
  `s.repo.TryConsumeQuota(ctx, swiperID, isSuperlike)`; if `!allowed` ⇒
  `ErrQuotaExceeded`; else proceed to record the swipe + match logic. The old
  `GetDailyQuota`+`IncrementSwipes` pair is removed from the swipe path.
- **`discoveryQuotaAdapter`** (`cmd/api/main.go`) gains a `TryConsumeQuota` that
  delegates to `subscription.Service.TryConsumeQuota` and maps the snapshot to
  discovery's `DailyQuota`/response type.

### 8.3 Back-compat for `GetDailyQuota` / `IncrementSwipes`

The interface methods `GetDailyQuota` and `IncrementSwipes` are **kept on the
interface** (other readers, tests, and the `QuotaToday`-style read still use
`GetDailyQuota`; `IncrementSwipes` becomes unused by the swipe path). Minimal
blast radius:

- Keep both methods; the swipe path simply stops calling the pair and calls
  `TryConsumeQuota` instead.
- `IncrementSwipes` remains valid (the adapter still maps it to
  `IncrementQuota`) for any non-swipe caller; if none remain after the change, it
  can be deprecated in a later cleanup — **not** removed in Phase 2 (keep the
  diff surgical).
- `GetDailyQuota` is repointed (read path, §6) to be Valkey-first via
  `QuotaSnapshot`, which is itself now Valkey-first — so the read stays
  consistent with the gate without an interface change.

---

## 9. Failure modes & correctness

| # | Scenario | What happens | Why acceptable |
|---|---|---|---|
| 1 | **Valkey down at check** (`TryConsume` errors/timeouts) | `ok=false` ⇒ fall back to PG gate (`QuotaSnapshot` check + `IncrementQuota`). | Exactly today's behavior. No 5xx, no block. Fail-open honored. |
| 2 | **Valkey down at increment** | Same as #1 — `TryConsume` is one atomic call; a failure means it never incremented, so the whole gate falls back to PG. No partial state. | Atomicity means there is no "checked but didn't increment" Valkey state. |
| 3 | **Valkey up, PG write-through fails after Valkey INCR** | Valkey gate already recorded the swipe (authoritative for the live limit). PG counter is momentarily behind; warn-logged; re-converges on next swipe upsert or next cold-key seed. We do **not** roll back the Valkey INCR. | Valkey is the live gate; PG lag of ≤1 swipe is within the consistency model (§1). Rolling back would re-open the quota gap. |
| 4 | **Counter key evicted mid-day** (e.g. `allkeys-lru`) | Next swipe sees a cold key → seeds from PG (§3.4) → continues. | **Only safe because of seeding + the §10 eviction fix.** Without the fix, eviction silently resets the user to 0 → quota bypass. See §10 — counters MUST NOT live in an evictable keyspace. |
| 5 | **Clock skew across API instances** | The UTC day key and `expireAt` are derived from each instance's `time.Now().UTC()`. Skew of seconds around midnight could place two instances on adjacent day-keys briefly. | Bounded to a few seconds at the rollover; at worst a user gets a near-zero extra allowance for a few seconds once a day. Same exposure exists today (PG `utcDay`). Acceptable; mitigate with NTP. |
| 6 | **Day rollover at midnight** | Old key TTL-expires at 00:00 UTC; first swipe of new day creates a fresh key for the new date. Date-in-key means no contamination even if expiry lags. | Clean, automatic reset. No worker, no cron. |
| 7 | **Premium status changes mid-day** (free→premium) | Next swipe takes the premium branch ⇒ no counter touched, unlimited. Existing counter key simply ages out at midnight. | User immediately gets unlimited; stale counter is harmless (never read for premium). |
| 8 | **Premium→free mid-day** (downgrade/expiry) | Next swipe takes the free branch; if the counter key is cold, it seeds from PG (which has been recording swipes? — note: premium swipes were **not** counted). Seed reflects only counted (free-period) swipes. | A user downgraded mid-day starts the free gate from their PG-recorded count. Premium-period swipes were unlimited and uncounted by design; the free gate begins from whatever free-period count exists. Edge case is rare and not a safety issue. |
| 9 | **Two concurrent swipes at limit-1** (the original race) | Both hit the atomic Lua script; Valkey serializes them; the first gets `allowed=1` (count→limit), the second sees `count>=limit` ⇒ `allowed=0` ⇒ `ErrQuotaExceeded`. | **The race is provably fixed** by server-side atomicity. |

---

## 10. Risks & rollout

### 10.1 ⚠️ `allkeys-lru` eviction of counter keys (FLAGGED — must fix)

Phase 1 configured the dev Valkey with `--maxmemory-policy allkeys-lru`
(`docs/caching-valkey-design.md` §9). `allkeys-lru` can evict **any** key under
memory pressure, **including a quota counter mid-day**. Under fail-open + seeding
(§3.4) an evicted counter is re-seeded from PG, so it is *not* a correctness
disaster — **but** it (a) silently resets the live gate to the PG value (which is
correct only because of write-through) and (b) adds PG load (a seed per eviction).
The real danger is the variant where seeding is absent or PG lags: eviction →
reset-to-0 → quota bypass.

**Recommended concrete fix: keep counters in a keyspace that LRU will not evict
before their TTL.** Options, in order of preference:

1. **`volatile-lru` (or `volatile-ttl`) maxmemory-policy + always-TTL'd keys.**
   Every quota counter has a TTL-to-midnight, and every Phase 1 cache value also
   has a TTL. With `volatile-*`, only keys *with* a TTL are eviction candidates,
   and `volatile-ttl` evicts the *nearest-expiry* first — which for counters is
   end-of-day, the least harmful to evict. This is a one-line compose/prod config
   change and requires that **all** cached keys carry a TTL (Phase 1 already sets
   TTLs on every `SetJSON`). **Recommended.**
2. **Separate logical DB / instance for counters** with `noeviction`. Strongest
   isolation (counters can never be evicted), but adds a second connection/DB and
   the `noeviction` write-error mode to handle. Heavier than warranted given
   write-through already bounds the blast radius.
3. **Accept eviction under fail-open + seeding** (do nothing). Viable *only*
   because §3.4 seeding + §5 write-through make an evicted counter self-heal from
   PG. The downside is the silent reset + PG seed load and the fragility if either
   guard regresses.

**Recommendation: (1) `volatile-ttl`** for the shared Valkey, *plus* the §3.4
seeding as defense-in-depth. It is the smallest change that removes the
"counters silently reset to 0" failure while keeping a single Valkey instance.
This must be approved (see §12) because it changes the Phase 1 dev/prod
maxmemory-policy. (Phase 1 JSON values all carry TTLs, so they remain evictable
under `volatile-ttl` — no regression to Phase 1 behavior.)

### 10.2 Other risks

| Risk | Mitigation |
|---|---|
| **Per-swipe PG write cost** | Unchanged from today (today already writes per swipe). Write-through adds no new durable write. |
| **Lua script not loaded / `NOSCRIPT`** | Use `EVAL` (ships the script each call) rather than `EVALSHA`, or fall back to `EVAL` on `NOSCRIPT`. Script is tiny; `EVAL` cost is negligible vs a round trip. Fail-open covers any script error (`ok=false` → PG gate). |
| **Cluster key colocation** | Single-node managed Valkey today. If Cluster is adopted, hash-tag both counter keys with `{<userID>}` so they share a slot for the 2-key script. Documented, not implemented now. |
| **Warn-log flood when Valkey down** | Same as Phase 1 — low-cardinality structured warns; add slog sampling on the counter warn path if volume warrants. |
| **Divergence Valkey vs PG** | Bounded (§1): write-through keeps PG ≤1 swipe behind; seeding reconciles cold keys. Neither path under-counts into unlimited swipes. |

### 10.3 Kill switch & phased enable

- **Kill switch:** unset `VALKEY_URL` ⇒ `NoopCache` ⇒ `TryConsume` returns
  `ok=false` ⇒ every swipe uses the pure-Postgres gate = **exactly today's
  behavior** (including today's TOCTOU race, which is the pre-Phase-2 baseline).
  No code change, no flush. This is the rollback.
- **Phased enable:**
  1. Ship the cache methods + `TryConsumeQuota` + wiring with `VALKEY_URL` empty
     in non-prod ⇒ verify the Noop/PG path is byte-for-byte today's behavior and
     all swipe tests pass.
  2. Set the `volatile-ttl` policy and enable `VALKEY_URL` in staging; run the
     concurrency test (§11) to confirm the race is fixed and counts match PG.
  3. Enable in prod; watch warn logs (Valkey errors), the race metric (rejected-
     at-limit count), and PG quota write volume (should be flat vs pre-Phase-2).

---

## 11. Testing strategy

- **Atomicity / race fixed (the headline test):** spin up the real compose
  Valkey, set limit `N`, fire `N+K` concurrent `TryConsume` calls for one
  user+day via goroutines, assert **exactly `N` allowed and `K` rejected** and
  the final counter `== N`. Run with `-race`. This is the provable race fix and
  requires a real Valkey (the Lua atomicity is the unit under test — a fake can't
  validate server-side serialization). Phase 1's trace proved the live
  round-trip harness works.
- **Fail-open (Valkey down ⇒ PG):** `errCache`/`NoopCache` whose `TryConsume`
  returns `ok=false`; assert the swipe still enforces the limit via the PG gate,
  returns correct allow/reject, and never returns a 5xx/error from a cache fault.
- **TTL / expiry:** create a counter near a simulated midnight; assert
  `expireAt == nextUTCMidnight(now)` and that a new-day key is distinct. Unit-test
  `nextUTCMidnight` across DST-irrelevant UTC and the 23:59 edge.
- **Premium bypass:** premium user ⇒ assert **no** Valkey key is created (spy
  cache records zero `TryConsume`/INCR calls) and the swipe is always allowed.
- **Cold-key seeding:** PG has `swipesUsed=N`, Valkey key absent ⇒ first
  `TryConsume` seeds to `N` and the gate enforces from `N` (not 0). Assert a user
  at the PG limit is rejected on the first post-cold swipe.
- **Day rollover:** swipe on day `D` to the limit, advance the clock/key to `D+1`,
  assert a fresh key and allowance.
- **Unit default:** services under test get `&cache.NoopCache{}` ⇒ pure-PG path,
  proving the cache is never load-bearing for correctness (mirrors Phase 1).
- **Read consistency:** after a `TryConsume` that increments, assert
  `QuotaToday`/`QuotaSnapshot` reports the post-increment count from the same
  keys.

No Valkey container needed for the Noop/fake unit tests; the **atomic race test**
and **seeding test** require the compose `valkey` service (integration tier),
matching Phase 1's split.

---

## 12. Decisions the USER must approve before Quill plans

1. **maxmemory-policy change `allkeys-lru` → `volatile-ttl`** (§10.1) for the
   shared Valkey (dev compose + prod). This is the recommended eviction fix and
   the only Phase-1-config-touching change. Approve, or choose a separate
   counters DB/instance with `noeviction` instead.
2. **Synchronous write-through to `daily_quotas` on every accepted swipe** (§5)
   vs async/batched reconcile. Recommend write-through (keeps fallback usable,
   no new cost). Confirm this is the intended durability model.
3. **New `subscription.Service.TryConsumeQuota` + discovery
   `repo.TryConsumeQuota` collapsing the check+increment into one atomic call**
   (§8), with `GetDailyQuota`/`IncrementSwipes` kept-but-unused on the swipe path
   for back-compat. Confirm the interface-shape change is acceptable (it is the
   minimal way to kill the race at the call site).
4. **Removing the reserved `cache.Incr` stub** in favor of intent-named
   `TryConsume`/`GetCounters`/`SeedCounters` with an explicit `ok bool` fail-open
   signal (§7). Confirm the interface evolution (no production caller of `Incr`
   exists, so this is safe).

---

## 13. Phase 2 scope checklist (for Quill)

**cache package** (`internal/platform/cache/cache.go`):
- [ ] Remove reserved `Incr` stub from `Cache` interface.
- [ ] Add `TryConsume(ctx, keys, limits, isSuperlike, expireAt) (CounterResult, ok bool, err error)`, `GetCounters(...) (sw, sl int, ok bool, err error)`, `SeedCounters(...) error`; plus `CounterResult`, `QuotaKeys`, `QuotaLimits` types.
- [ ] `valkeyCache`: implement `TryConsume` via `Eval().Script(quotaScript).Numkeys(2).Key(swKey,slKey).Arg(...).Build()` + array decode; `GetCounters` via two `GET`s (nil ⇒ 0, `ok=true`); `SeedCounters` via `Set().Nx().Ex()`. Per-op timeout + warn-log + `ok=false` on any backend error.
- [ ] `NoopCache`: `TryConsume`/`GetCounters` return `ok=false`; `SeedCounters` nil. (Kill-switch path.)
- [ ] Compile-time `var _ Cache` checks unchanged.

**subscription** (`internal/subscription/`):
- [ ] `service.go`: add `TryConsumeQuota(ctx, userID, isSuperlike) (allowed bool, QuotaSnapshot, error)` — premium bypass → else Valkey gate (`cache.TryConsume`) with cold-key seed → PG write-through on success → fall back to PG gate when `ok=false`.
- [ ] `service.go`: make `QuotaSnapshot` (and thus `QuotaToday`) Valkey-first via `cache.GetCounters`, PG fallback on `ok=false`/cold.
- [ ] add counter-key helper(s) (`quotaKeys(userID, day)`) and `nextUTCMidnight(now)` next to `utcDay`.
- [ ] Inject `cfg.FreeSwipesPerDay`/`FreeSuperlikesPerDay` into the gate (already on cfg).

**discovery** (`internal/discovery/`):
- [ ] `repository.go`: add `TryConsumeQuota` to the quota interface; keep `GetDailyQuota`/`IncrementSwipes` for back-compat.
- [ ] `service.go` `Swipe`: replace the `GetDailyQuota`(check)+`IncrementSwipes`(record) pair with a single `s.repo.TryConsumeQuota(...)`; map `!allowed → ErrQuotaExceeded`.

**wiring** (`cmd/api/main.go`):
- [ ] `discoveryQuotaAdapter`: add `TryConsumeQuota` delegating to `subscription.Service.TryConsumeQuota`, mapping the snapshot to discovery's type.

**config / infra**:
- [ ] `docker-compose*.yml` (+ override): change Valkey `--maxmemory-policy` from `allkeys-lru` to `volatile-ttl` (pending decision §12.1). No new env vars required (limits/day already in cfg).

**tests**:
- [ ] Real-Valkey integration: concurrent race test (exactly N allowed), cold-key seeding test.
- [ ] Unit: fail-open (`ok=false` ⇒ PG gate), premium bypass (no key created), `nextUTCMidnight`/TTL edges, day rollover, Noop default path.

**Out of scope (do not touch):** Phase 1 read-through caching, `auth.JWKSCache`,
`notification.MessageIDCache`, the limit values, `QuotaToday` response shape,
async reconcile (explicitly deferred).
