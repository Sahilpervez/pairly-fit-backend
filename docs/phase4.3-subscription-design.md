# Phase 4.3 — `internal/subscription` System Design

**Author:** atlas, 2026-05-16
**Status:** Design complete. Awaiting @quill spec → @forge → @trace.
**Scope source:** `docs/phase4-plan.md` §4.3, `memory/phase4_resume.md`.
**Prereq state:** Phase 3 (9 domains) + 4.1 (notification) + 4.2 (chat) + 4.2b (discovery #3/#4) DONE & docker-verified. `go build ./...` / `go vet ./...` exit 0. `internal/subscription/` is empty.

---

## Goal

Build `internal/subscription` from scratch as the 12th wired domain:

- Tier management (`free`/`plus`/`gold`) over the existing `subscriptions` table.
- Daily quota tracking over the existing `daily_quotas` table — **subscription becomes the owner of quota truth**; discovery delegates its quota check/increment to subscription, replacing discovery's swipe-table-derived quota stubs.
- Checkout stub: returns a mock provider/session (no Stripe).
- Webhook stub: validates a mock signature, flips tier — **public route, no JWT**.
- A tier/quota seam discovery consults so `IsPremium` and over-quota become truthful — **without a circular import and without changing `discovery.NewService`'s signature**.

Non-goals (Phase 5+, do not pull in): real payment provider, refund flows, proration math, subscription history/audit, per-feature entitlement matrix beyond premium/free.

---

## Current architecture (relevant slice)

- **Composition root** `cmd/api/main.go`: repos → services → handlers → `wireRoutes`. Cross-domain coupling is solved with thin adapter structs declared in `main.go` (`discoveryUserAdapter`, `matchNotifierAdapter`, `upgradeUserAdapter`, `coachUserAdapter`, …). Consumer packages declare narrow interfaces; `main.go` wires concrete repos behind adapters. This is the established seam pattern and 4.3 will reuse it exactly.
- **Discovery quota today** (`internal/discovery/`):
  - `service.go` `Swipe`: reads `quota, _ := s.repo.GetDailyQuota(ctx, swiperID, now)`, branches on `quota.IsPremium` (currently **always false** — never set anywhere), checks `quota.Swipes`/`quota.Superlikes` against `s.cfg.FreeSwipesPerDay`/`FreeSuperlikesPerDay`, then `s.repo.IncrementSwipes(...)`.
  - `repository.go` `GetDailyQuota`: derives counts by `COUNT(*)`/`SUM(... action='superlike')` over the **`swipes` table** for the UTC day window. It never touches `daily_quotas`. `IncrementSwipes` is a deliberate **no-op placeholder**.
  - `ActivateBoost`: premium-gates on `viewer.IsPremium` from `discovery.UserProfile`, projected by `discoveryUserAdapter.FindUserByID` from `user.Profile`. `user.Profile` has no premium concept, so `UserProfile.IsPremium` is also **always false** → boost is currently ungateable in practice.
  - `discovery.NewService(discoveryRepo, discoveryUsers, matchNotifier, cfg)` — 4-arg signature, called once in `main.go:128`.
  - `DiscoveryRepository` interface owns `GetDailyQuota`/`IncrementSwipes`/`FindMatch`/… all satisfied by `discovery.PGRepository`.
- **JWT**: `auth.Claims` carries `Tier string` (`tier` claim), signed in `SignAccessToken` at login/refresh. `middleware.RequireAuth` sets `c.Set(PremiumTierKey, tier)` (`"premiumTier"`). The token is short-lived (15 min). Tier is a *snapshot at token mint time*.
- **httpx**: sentinel→status map in `WriteError` (`ErrNotFound`→404, `ErrConflict`→409, `ErrValidation`→422, `ErrBadRequest`→400, `ErrForbidden`→403, default→500). **There is no 402 helper.**
- **Tables (Phase 0, migration `000009`)**:
  - `subscriptions(id uuid PK, user_id uuid NOT NULL FK→users ON DELETE CASCADE, tier text NOT NULL DEFAULT 'free' CHECK in ('free','plus','gold'), status text NOT NULL DEFAULT 'active' CHECK in ('active','cancelled','expired'), started_at timestamptz NOT NULL DEFAULT now(), current_period_end timestamptz NULL, provider text NULL, provider_ref text NULL, created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now())`. Indexes: `idx_subscriptions_user(user_id)`, `idx_subscriptions_status(status)`. **No UNIQUE on `user_id`** — a user may have ≥0 rows.
  - `daily_quotas(user_id uuid FK→users ON DELETE CASCADE, day date NOT NULL, swipes_used int NOT NULL DEFAULT 0, superlikes_used int NOT NULL DEFAULT 0, PRIMARY KEY (user_id, day))` (migration `000005`).
- `internal/domain/types.go` already defines `SubscriptionTier` (`TierFree`/`TierPlus`/`TierGold`) and `SubscriptionStatus` (`SubActive`/`SubCancelled`/`SubExpired`).

---

## THE key decision: the discovery↔subscription seam

### Constraints

1. **No circular import.** discovery must not import subscription; subscription must not import discovery. (discovery currently has zero subscription dependency.)
2. **`discovery.NewService` signature must not change.** It is called exactly once (`main.go:128`) but adding a param ripples through nothing else *in main.go* — however the brief mandates minimal blast radius and the 9 wired domains must not regress. Changing the constructor is avoidable, so we avoid it.
3. The seam must let discovery learn (a) the user's effective tier / `IsPremium`, and (b) consume the daily quota truth that subscription now owns.

### Chosen design — interface owned by discovery, injected via the existing `DiscoveryRepository` seam (no constructor change)

discovery already funnels quota + premium decisions through two existing seams:

- `DiscoveryRepository.GetDailyQuota` / `IncrementSwipes` (quota truth).
- `discovery.UserProfile.IsPremium` produced by `discoveryUserAdapter` (premium truth for boost & swipe-skip).

**We route subscription into discovery through these two existing seams — not a new constructor parameter.** Concretely:

**(A) Quota — extend the adapter that already backs `DiscoveryRepository`.**
`main.go` constructs `discoveryRepo := discovery.NewPGRepository(database)` and passes it directly as the `DiscoveryRepository`. We introduce a thin **decorator in `main.go`**, `discoveryQuotaAdapter`, that embeds `*discovery.PGRepository` (promoting all its methods unchanged) and **overrides only `GetDailyQuota` and `IncrementSwipes`** to delegate to `*subscription.Service`. Discovery's interface, service code, and `NewService` signature are untouched — it still receives "a `DiscoveryRepository`"; that value is now subscription-backed for the two quota methods and PG-backed for everything else.

```go
// main.go — embeds the real repo, overrides only the 2 quota methods.
type discoveryQuotaAdapter struct {
    *discovery.PGRepository           // promotes FindMatch, GetBoost, RecordSwipe, …
    sub *subscription.Service
}

func (a *discoveryQuotaAdapter) GetDailyQuota(
    ctx context.Context, userID uuid.UUID, day time.Time,
) (*discovery.DailyQuota, error) {
    q, err := a.sub.QuotaSnapshot(ctx, userID, day) // subscription.QuotaSnapshot
    if err != nil {
        return nil, err
    }
    return &discovery.DailyQuota{
        Swipes:     q.SwipesUsed,
        Superlikes: q.SuperlikesUsed,
        IsPremium:  q.IsPremium,
    }, nil
}

func (a *discoveryQuotaAdapter) IncrementSwipes(
    ctx context.Context, userID uuid.UUID, day time.Time, isSuperlike bool,
) error {
    return a.sub.IncrementQuota(ctx, userID, day, isSuperlike)
}
```

Wiring change is a single substitution at `main.go:128` — pass `&discoveryQuotaAdapter{PGRepository: discoveryRepo, sub: subSvc}` instead of `discoveryRepo`. **`discovery.NewService` is called with the same arity; its source does not change.**

**(B) Premium for boost / swipe-skip — make `discoveryUserAdapter.IsPremium` truthful.**
`discoveryUserAdapter.FindUserByID` already builds `discovery.UserProfile`. It gains a subscription dependency (the adapter, in `main.go`, not the discovery package) and sets `up.IsPremium = subSvc.IsPremium(ctx, id)`. This makes `ActivateBoost`'s existing `if !viewer.IsPremium { return ErrPremiumRequired }` and the `Swipe` premium-skip branch truthful with **zero discovery code change**. The adapter already translates `user.ErrNotFound`→`discovery.ErrProfileNotFound`; the premium lookup is additive and best-effort (a subscription lookup failure must not break feed — see Edge Cases).

### Why this design (tradeoffs)

| Option | Verdict |
| --- | --- |
| **Chosen: decorate the existing `DiscoveryRepository` + enrich `discoveryUserAdapter` (both in `main.go`)** | No circular import (interfaces stay in discovery; subscription imported only by `main.go`). `discovery.NewService` unchanged → **zero blast radius on the 9 wired domains and on discovery source**. Reuses the proven adapter pattern. Embedding promotes the 8 untouched repo methods for free. |
| Add `SubscriptionService` param to `discovery.NewService` | Cleanest in isolation but mutates a constructor used by a docker-verified domain; widens blast radius for no functional gain over the decorator. Rejected. |
| New interface inside discovery + new constructor param | Same constructor-change cost; rejected for the same reason. |
| subscription imports discovery to satisfy its interface | Circular-import risk (discovery→subscription via wiring would close the loop later); violates "subscription must not import discovery". Rejected. |

**Blast radius summary:** discovery package source = **0 lines changed**. `cmd/api/main.go` = additive (new repo, new service, new handler, two adapter types, one substituted argument at the `discovery.NewService` call, `wireRoutes` gains a param + 2 mounts). 9 Phase-3 domains, notification, chat, 4.2b discovery fix = **untouched**.

---

## daily_quotas ownership boundary

**Decision: subscription OWNS `daily_quotas` read+write. discovery delegates.**

Rationale:
- The plan explicitly says subscription "replaces discovery quota stubs". discovery's `IncrementSwipes` is a no-op and `GetDailyQuota` derives from `swipes`, so today the `daily_quotas` table is **never written and never read** — quota is silently swipe-count-derived and premium never lifts it. That is the bug 4.3 must close.
- Making subscription the single owner gives one source of quota truth and lets the tier (premium = unlimited) be evaluated *at the same place* the counts are read.

Concretely, `subscription.Service` exposes (consumed by the `discoveryQuotaAdapter`):

- `QuotaSnapshot(ctx, userID, day) (QuotaSnapshot, error)` — `SELECT swipes_used, superlikes_used FROM daily_quotas WHERE user_id=$1 AND day=$2`. No row → zero-value snapshot (implicit fresh day, not an error). Sets `IsPremium` from the live tier lookup (see tier flow). Also exposes `Free` limits sourced from `cfg.FreeSwipesPerDay`/`FreeSuperlikesPerDay` so `/quota/today` can report `limit`.
- `IncrementQuota(ctx, userID, day, isSuperlike)` — single idempotent upsert:
  `INSERT INTO daily_quotas (user_id, day, swipes_used, superlikes_used) VALUES ($1,$2, 1, $superFlag) ON CONFLICT (user_id, day) DO UPDATE SET swipes_used = daily_quotas.swipes_used + 1, superlikes_used = daily_quotas.superlikes_used + $superFlag`. `superFlag` is `1` when superlike else `0`. `swipes_used` counts every swipe (like/pass/superlike) so the free-swipe ceiling matches today's `quota.Swipes` semantics; superlikes additionally bump `superlikes_used`. This mirrors the chat `MarkRead` ON CONFLICT idempotent-write idiom already in the codebase.
- `CheckQuota(ctx, userID, kind) (used, limit int, err error)` — the plan's named method, used by `/quota/today` and available for any future direct caller. `kind ∈ {"swipe","superlike"}`. Premium → `limit = -1` (sentinel "unlimited").

discovery's `Swipe` flow is unchanged in source: it still calls `s.repo.GetDailyQuota` then `s.repo.IncrementSwipes` — those calls now land on subscription via the decorator. The order (check-then-record-then-increment) is preserved exactly, so the 4.2b ordering/match invariants are not perturbed (quota is independent of the match-pair ordering).

**Note on the existing `swipes`-derived count:** after 4.3, `daily_quotas` is authoritative. The old `swipes`-COUNT path in `discovery.PGRepository.GetDailyQuota` is *no longer reached* (the decorator overrides it) but the method stays on `PGRepository` for compile-time interface satisfaction — dead but harmless, and removing it would be discovery source churn outside the minimal-blast-radius mandate. @quill should note it as a documented no-longer-reached method, not delete it.

---

## Tier flow: JWT `tier` claim vs live lookup

**Decision: live lookup is the source of truth for entitlement; the JWT `tier` claim is treated as a stale display hint only.**

Reasoning:
- The webhook flips tier on a row in `subscriptions`. The user's *existing* access token still carries the old `tier` for up to 15 minutes (token lifetime). If entitlement keyed off the JWT claim, a freshly-upgraded gold user would stay quota-blocked until their token refreshed — failing the acceptance test "webhook upgrades to gold → quota lifted" within a single session.
- Conversely a downgraded/expired user would keep premium until token expiry.
- Therefore **every entitlement decision (quota lift, boost gate, who-liked-me) resolves tier via `subscription.Service` against the DB at request time**, not from `c.Get(PremiumTierKey)`.

`subscription.Service` tier resolution — `effectiveTier(ctx, userID) domain.SubscriptionTier`:
1. `SELECT tier, status, current_period_end FROM subscriptions WHERE user_id=$1 ORDER BY started_at DESC LIMIT 1` (newest row wins; the table has no UNIQUE(user_id), index `idx_subscriptions_user` supports the lookup).
2. No row → `TierFree` (implicit free; not an error).
3. Row with `status != 'active'` → `TierFree` (cancelled/expired do not entitle).
4. Row `status = 'active'` but `current_period_end` non-NULL and `< now()` → treat as expired → `TierFree` (lazy expiry; we do not write the row back — no migration, no background job; the webhook or a future reconcile job flips `status`).
5. Else → the row's `tier`.

`IsPremium(ctx, userID) bool` = `effectiveTier(...) != TierFree`. (Both `plus` and `gold` are "premium" for the boolean gate; `/me` still returns the precise tier.)

**Staleness tradeoff (documented, accepted):** the JWT `tier` claim becomes advisory — clients may display a stale badge until refresh, but **no gate trusts it**. Cost: one indexed single-row `SELECT` per quota check / boost / who-liked-me. Acceptable: these are already DB-bound paths (swipe already does a `GetDailyQuota` round trip; we are replacing a `swipes` aggregate with a cheaper PK/indexed lookup). No caching layer is introduced (premature; revisit only if profiled).

We do **not** change `auth.SignAccessToken` or the `tier` claim — out of scope, and unnecessary since entitlement no longer depends on it.

---

## Public webhook routing (MUST NOT be under RequireAuth)

`POST /api/v1/subscriptions/webhook` is called by the (mock) payment provider, which has no user JWT. It MUST be mounted on the **public** group, exactly like `auth.RegisterPublic`.

- `wireRoutes` already builds `authPublic := rg.Group("", middleware.AuthRateLimit())` and `authed := rg.Group("", middleware.RequireAuth(jwt))`.
- The subscription handler exposes **two register methods**, mirroring `auth.Handler`'s `RegisterPublic`/`RegisterAuthed` split:
  - `RegisterPublic(public *gin.RouterGroup)` → `public.POST("/subscriptions/webhook", h.webhook)`.
  - `Register(authed *gin.RouterGroup)` → `/subscriptions/me`, `/subscriptions/checkout`, `/subscriptions/quota/today`.
- The webhook is mounted on `authPublic` (it already carries `AuthRateLimit()` — a sensible default brute-force guard for a public POST; no new middleware needed). It is **never** added to `authed`. @trace must explicitly verify the webhook returns non-401 with **no** `Authorization` header.

Webhook auth is the **mock signature**, not JWT (see stub contract).

---

## File layout (5-file pattern, mirroring chat)

`internal/subscription/` — package `subscription`:

| File | Contents |
| --- | --- |
| `model.go` | `Subscription` GORM struct (`TableName() "subscriptions"`), `DailyQuota` GORM struct (`TableName() "daily_quotas"`), `QuotaSnapshot` value type, `ToResponse()` mappers. Domain sentinels: `ErrNotFound`, `ErrInvalidSignature`. |
| `dto.go` | `SubscriptionResponse`, `QuotaTodayResponse`, `CheckoutRequest`, `CheckoutResponse`, `WebhookRequest`. JSON tags only; validation via `binding`/`validator` like chat. |
| `repository.go` | `Repository` interface (consumed here) + `PGRepository` (`var _ Repository = (*PGRepository)(nil)`). Methods: `GetActiveByUser`, `UpsertFromWebhook`, `GetQuota`, `IncrementQuota`. GORM, `WithContext(ctx)`, `gorm.ErrRecordNotFound`→`ErrNotFound`. |
| `service.go` | `Service` struct + `NewService(repo Repository, cfg *config.Config, log *slog.Logger) *Service`. Methods: `GetMine`, `Checkout`, `HandleWebhook`, `QuotaSnapshot`, `IncrementQuota`, `CheckQuota`, `IsPremium`, `effectiveTier` (unexported). `var _ ... ` not required (no shared interface). |
| `handler.go` | `Handler` struct, `NewHandler`, `Register(authed)`, `RegisterPublic(public)`, `getUserID(c)` idiom copied from chat, `writeSubError` sentinel→httpx translator, swagger annotations in the chat house style. |

Constructor signature follows the chat precedent (`repo, cfg, log` — ≤4 params, `context.Context` first on methods). No new third-party dependency. `slices`/`maps` stdlib only if needed.

---

## Stub contracts

### `POST /api/v1/subscriptions/checkout` (authed)

Request `CheckoutRequest`: `{ "tier": "plus" | "gold" }` (`binding:"required,oneof=plus gold"`; rejecting `free` — you don't "check out" into free).
Response `CheckoutResponse` (201): a deterministic mock session, **no DB write** (real provider confirms via webhook):
```json
{ "data": {
  "provider": "mock",
  "session_id": "mock_sess_<uuid>",
  "checkout_url": "https://pay.pairly.fit/mock/checkout/<session_id>",
  "tier": "gold"
} }
```
Documented contract: checkout only mints a session; tier does **not** change until the matching webhook arrives. This mirrors real Stripe semantics and keeps the state machine honest.

### `POST /api/v1/subscriptions/webhook` (PUBLIC, no JWT)

Request `WebhookRequest`: `{ "signature": "<mock>", "user_id": "<uuid>", "tier": "plus"|"gold"|"free", "status": "active"|"cancelled"|"expired", "provider_ref": "<opaque>" }`.

- **Signature validation (mock):** the request must carry the configured mock secret. Reuse the existing config surface — the project already has `cfg.QR.HMACSecret`-style shared secrets; @quill picks one config field (preferred: a dedicated `cfg`-resolved value if one exists, else compare the body `signature` to a fixed configured string) and validates with `crypto/subtle.ConstantTimeCompare` to avoid a timing oracle even on a stub. Mismatch → `ErrInvalidSignature` → **400** (`httpx.ErrBadRequest`; an unauthenticated webhook returning 401 would be misleading and there is no signed principal). @quill: document the chosen secret source explicitly.
- **Effect:** `UpsertFromWebhook` — `INSERT INTO subscriptions (id,user_id,tier,status,started_at,current_period_end,provider,provider_ref,created_at,updated_at) VALUES (...) ON CONFLICT` is not directly available (no UNIQUE(user_id)); instead the service does: look up newest row for `user_id`; if none → INSERT; if exists → UPDATE its `tier`,`status`,`provider='mock'`,`provider_ref`,`updated_at=now()`, and set/clear `current_period_end`. Wrapped in a single `db.Transaction` to keep the read-modify-write atomic (chat `SendMessage` txn precedent).
- **Idempotency / replay:** the upsert is naturally idempotent on `(user_id → desired tier/status)` — replaying the same webhook converges to the same row state (no counter, no append). Returns **200** with `{ "data": { "tier": "...", "status": "..." } }` on every successful apply, including replays. A replayed/duplicate event is a no-op success, never a 409. (We intentionally do **not** persist processed-event IDs — no table for it exists and the operation is convergent; documented as acceptable for a stub.)
- Unknown `user_id` (no such user) → FK on INSERT would fail; service pre-checks via the newest-row lookup returning no row then attempts INSERT — a FK violation surfaces as a generic 500. Acceptable for a stub; @quill may add an explicit 404 if cheap, but it is not required.

### Quota-exceeded behavior (402 question — resolved per directive)

There is no 402 helper in httpx and adding one is **out of scope** for this design. discovery's handler already maps `discovery.ErrQuotaExceeded` through its existing path (the `swipe` handler's `default: httpx.WriteError(c, err)` → `ErrQuotaExceeded` is not a known httpx sentinel → **500 `internal_error`** under the current map). **subscription must not change discovery's error contract.** Therefore:

- **Documented behavior:** over-quota continues to surface as whatever discovery's handler currently maps `ErrQuotaExceeded` to (today: HTTP 500 `internal_error` via the `default` branch). subscription/4.3 does **not** alter this.
- **Recommendation (non-binding, future cleanup):** a later discovery/httpx cleanup pass could add an `httpx.ErrPaymentRequired` (→ 402) sentinel and map `ErrQuotaExceeded` to it in the discovery swipe handler. This is *not* required for 4.3 acceptance and is explicitly out of scope here — it would be a discovery+httpx change, not a subscription change.

The functional acceptance ("free user blocked after N swipes; gold lifts it") is fully satisfiable regardless of the HTTP status: @trace asserts the swipe is **rejected** (non-2xx) at the limit and **accepted** after upgrade. The exact code is documented as discovery's existing mapping, not a 4.3 contract.

---

## Edge cases

| Case | Handling |
| --- | --- |
| **No `subscriptions` row** | Implicit `free`. `GetMine` returns a synthesized free response (`tier:"free"`, `status:"active"`, `started_at` omitted/null) — never 404. `effectiveTier`→`TierFree`. |
| **Multiple rows for a user** | Newest by `started_at DESC LIMIT 1` wins (no UNIQUE constraint exists; webhook updates newest, only inserts when none). Deterministic. |
| **Expired subscription** | `status='expired'` OR (`status='active'` AND `current_period_end < now()`) → `effectiveTier`=`TierFree` (lazy expiry, no row rewrite, no migration, no cron). Documented: status is not auto-flipped; a future reconcile job/webhook does that. |
| **Webhook replay / duplicate** | Convergent upsert → 200, no-op on identical state, no 409, no processed-event ledger (none exists; acceptable for stub). |
| **Quota rollover at day boundary** | `day` is a `DATE`; the service computes the day key as the **UTC calendar date** of `time.Now()` (matching discovery's existing `time.Date(..., time.UTC)` window in `GetDailyQuota`). New UTC day → no `daily_quotas` row for `(user, today)` → `QuotaSnapshot` returns zeros → fresh quota. No deletion of yesterday's row (harmless history; no migration to add TTL). Consistency note for @quill: use UTC date everywhere so check and increment agree. |
| **Tier downgrade mid-day** | Entitlement is live (`effectiveTier` per request). A gold→free webhook mid-day: the *next* swipe re-evaluates `IsPremium`→false and the **already-accumulated** `daily_quotas` counts now apply. If the user had unlimited swipes as gold, `swipes_used` may already exceed the free ceiling → they are immediately quota-blocked for the rest of the UTC day. This is the correct/safe behavior (no negative entitlement, no row mutation). Documented as intended. |
| **Subscription lookup fails during feed/boost** | `discoveryUserAdapter` premium enrichment is **best-effort**: on subscription lookup error, set `IsPremium=false` and proceed (feed/boost must not 500 because the subscription read hiccuped — same defensive posture as 4.2b's profile-less tolerance). The quota *decorator* path, by contrast, propagates errors (a swipe must not silently bypass quota on a DB error). |
| **`checkout` with `tier:"free"`** | 422 validation (`oneof=plus gold`). |
| **Self-consistency of swipe count** | `swipes_used` increments on every swipe action (like/pass/superlike) so the free ceiling semantics match today's `quota.Swipes`. Superlike additionally bumps `superlikes_used`. Single upsert does both atomically. |

---

## Acceptance criteria

1. `go build ./...` and `go vet ./...` exit 0 throughout.
2. `internal/subscription/` has exactly 5 files in the chat pattern; no new migration; no new third-party dependency.
3. discovery package source unchanged; `discovery.NewService` arity unchanged; 9 Phase-3 domains + notification + chat + 4.2b discovery fix unbroken.
4. `GET /api/v1/subscriptions/me` (authed): no row → free synthesized response; with row → exact tier/status; bad/missing JWT → 401.
5. `GET /api/v1/subscriptions/quota/today` (authed): returns `swipes_used`/`superlikes_used`/limits; premium → limit sentinel (unlimited); reflects increments from real swipes.
6. `POST /api/v1/subscriptions/checkout` (authed): valid tier → 201 mock session, **no tier change**; `free`/missing → 422.
7. `POST /api/v1/subscriptions/webhook` (**public, no JWT**): reachable with no `Authorization` header; bad signature → 400; valid → 200 and tier flips; replay → 200 idempotent no-op.
8. **Free user hits swipe quota → blocked.** After `FreeSwipesPerDay` swipes, the next swipe is rejected (non-2xx, via discovery's existing `ErrQuotaExceeded` mapping — documented, unchanged).
9. **Webhook → gold → quota lifted.** Same user, post-webhook, swipes succeed again (premium unlimited) in the **same session** (live tier lookup, not JWT).
10. Boost (`POST /api/v1/discovery/boost`) is premium-gated by real tier: free → `ErrPremiumRequired` path; gold → succeeds (via `discoveryUserAdapter.IsPremium` now truthful).
11. Pre-existing open bugs #1/#2/#5/#6 are **not** touched.

---

## @trace docker smoke checklist (API-native)

Run against the live container (`docker compose up -d --wait`; recipe in `memory/phase4_resume.md`). Prefer API-native; psql only as a last-resort fixture.

1. **Build/vet gate:** `go build ./...` && `go vet ./...` → exit 0.
2. **Public webhook reachable w/o JWT:** `POST /api/v1/subscriptions/webhook` with **no** `Authorization` header, bad signature → expect **400** (not 401) — proves it's on the public group.
3. **Webhook bad signature:** valid body, wrong signature → 400 `bad_request`.
4. Signup user A; capture access token. `GET /subscriptions/me` → free synthesized (`tier:"free"`, no 404).
5. `GET /subscriptions/quota/today` → zeros, free limits present.
6. **Free quota block:** swipe `FreeSwipesPerDay` times via `POST /api/v1/discovery/swipe` (use fresh targets / 4.2b match path; self-swipe is open bug #6 — avoid). Confirm `quota/today` increments. Next swipe → **rejected** (non-2xx; record the exact status = discovery's existing `ErrQuotaExceeded` mapping; do not assert 402).
7. **Webhook upgrade:** `POST /subscriptions/webhook` (valid mock signature) `{user_id:A, tier:"gold", status:"active"}` → 200. `GET /subscriptions/me` → `gold`.
8. **Quota lifted same session:** reuse A's *original* token (do not re-login — proves live lookup, not JWT claim). Swipe again → **succeeds** (premium unlimited).
9. **Webhook replay:** repeat step 7 body verbatim → 200, `/me` still `gold` (idempotent, no 409, no duplicate effect; optional psql `SELECT count(*) FROM subscriptions WHERE user_id=A` sanity).
10. **Downgrade mid-day:** webhook `{user_id:A, tier:"free", status:"cancelled"}` → 200; `/me`→`free`; next swipe → blocked again (accumulated `daily_quotas` now applies).
11. **Checkout stub:** `POST /subscriptions/checkout {tier:"gold"}` → 201 mock session JSON; confirm `/me` tier **unchanged** (checkout ≠ activation). `{tier:"free"}` → 422.
12. **Boost premium gate:** fresh free user B → `POST /discovery/boost` → premium-required path (current `ErrPremiumRequired` mapping). Webhook B→gold; retry boost → succeeds.
13. **Regression sweep — 9 domains + 4.1 + 4.2 + 4.2b:** `GET /events`, `GET /matches`, `GET /conversations`, `GET /notifications` → 200; `POST /push-tokens` → 201; 4.2b: fresh D/E swipe→match→`POST /conversations/:id/messages` end-to-end (no psql) → 201 and recipient sees it; profile-less feed → 200 `{data:[]}`. No new 500s beyond the documented pre-existing #1/#2 (upgrade) and #6 (self-swipe).
14. **Hygiene:** no panics, structured slog only, clean `docker compose down` preserving `pg_data`.

---

## Handoff to @quill

Spec the 5 files (`internal/subscription/{model,dto,repository,service,handler}.go`) plus the `cmd/api/main.go` additive wiring. Lock these decisions:

- **Seam:** `discoveryQuotaAdapter` in `main.go` embeds `*discovery.PGRepository`, overrides only `GetDailyQuota`/`IncrementSwipes` to delegate to `*subscription.Service`. `discoveryUserAdapter` gains a `*subscription.Service` and sets `IsPremium` (best-effort). **No `discovery` source change; no `discovery.NewService` signature change.**
- **daily_quotas:** subscription owns read+write; one ON CONFLICT upsert for increment; UTC date key; discovery's old `swipes`-derived `GetDailyQuota` becomes unreached-but-retained (document, do not delete).
- **Tier:** live DB lookup is authoritative; JWT `tier` claim is advisory only; no `auth`/JWT change. `effectiveTier` rules (newest row, status, lazy `current_period_end` expiry → free).
- **Webhook:** `RegisterPublic` on the `authPublic` group only; `ConstantTimeCompare` mock-signature check; bad sig → 400; convergent idempotent upsert in a txn → 200 always; document the chosen config secret source.
- **402:** not introduced. Over-quota = discovery's existing `ErrQuotaExceeded` mapping, unchanged. Add only a one-line code comment noting the future-cleanup recommendation; do not touch httpx or discovery's error contract.
- **No migration** (`subscriptions`/`daily_quotas` columns exactly as in §"Current architecture"). No new dependency. Mirror chat's handler/error/swagger idioms and `getUserID(c)`.
- Do **not** fix open pre-existing bugs #1/#2/#5/#6.
