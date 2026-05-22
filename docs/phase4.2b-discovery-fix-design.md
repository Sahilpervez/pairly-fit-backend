# Phase 4.2b — Discovery Bug-Fix Design

Status: design (atlas) — for @quill to plan, @forge to implement, @trace to verify.
Scope: two pre-existing discovery bugs found by @trace during Phase 4.2 verification.
These are surgical bug fixes — no refactor, no migration, no new deps, no behavior
change beyond fixing the two bugs.

---

## Goal

Restore the core swipe→match→chat flow through the public API:

- **BUG #4 (HIGH):** a mutual like must create a `matches` row and a `conversations`
  row API-natively (HTTP 200), instead of returning 500. Without this, no match —
  and therefore no conversation, no chat — can ever exist via the API.
- **BUG #3 (medium):** `GET /api/v1/discovery/feed` must not 500 for a brand-new
  user who has no `profiles` row yet (every user is profile-less until onboarding).

---

## Current architecture (verified, with file:line)

Flow: `discovery.Handler` → `discovery.Service` → `discovery.DiscoveryRepository`
(GORM/Postgres). Cross-domain reads go through adapters wired in `cmd/api/main.go`.

- `internal/discovery/service.go:126` `Swipe` — on a mutual like (reverse swipe
  found, `service.go:169-197`) it builds `Match{UserAID: swiperID, UserBID:
  req.TargetID}` (**service.go:175-179**, pair UNORDERED), then `CreateMatch`,
  then `CreateConversation`, then best-effort `matchRepo.NotifyMatch`.
- `internal/discovery/repository.go:112-113` `CreateMatch` — `db.Create(match)`;
  this is the **insert that raises `SQLSTATE 23514`**.
- `migrations/000005_create_discovery_tables.up.sql:13-22` `matches`:
  `UNIQUE(user_a_id, user_b_id)` **and** `CHECK (user_a_id < user_b_id)`.
  Both columns `NOT NULL REFERENCES users(id)`.
- `migrations/000006_create_chat_tables.up.sql:1-6` `conversations`:
  `match_id UUID UNIQUE NOT NULL REFERENCES matches(id) ON DELETE CASCADE`.
- `internal/discovery/service.go:68-72` `GetFeed` — calls
  `s.userRepo.FindUserByID(ctx, viewerID)` and **returns its error verbatim**.
- `cmd/api/main.go:245-266` `discoveryUserAdapter.FindUserByID` — calls
  `user.PGRepository.GetProfile` and **passes the error through unchanged**.
- `internal/user/repository.go:51-62` `GetProfile` — already distinguishes
  not-found: `errors.Is(err, gorm.ErrRecordNotFound)` → returns the sentinel
  `user.ErrNotFound` (`repository.go:14`); other errors are wrapped with `%w`.
- `internal/discovery/handler.go:96-101` `getFeed` — `err != nil` →
  `httpx.WriteError(c, err)`. `user.ErrNotFound` matches no `httpx` sentinel,
  so `WriteError` hits the `default` arm → **HTTP 500** (errors.go:45-47).

### Root-cause confirmation

- **BUG #4:** `service.go:175-179` constructs the match pair in *swipe order*
  (`UserAID = swiperID`, `UserBID = req.TargetID`). The DB enforces
  `CHECK (user_a_id < user_b_id)`. Whenever `swiperID >= req.TargetID` the insert
  at `repository.go:113` fails with `23514`; the error propagates as 500. Because
  swipe order is arbitrary, ~50% of mutual likes fail and the conversation is
  never created.
- **BUG #3:** a profile-less viewer makes `GetProfile` return `user.ErrNotFound`;
  `GetFeed` returns it verbatim; the handler maps unknown errors to 500. A new
  user legitimately has no profile, so the feed is unusable until onboarding.

---

## Match-creation site audit (the critical part of BUG #4)

The ordering fix is only safe if it is applied at **every** match-row insert.
Audit result (grep for all `Create(*Match)` / `CreateMatch` / `INSERT INTO
matches` across the repo):

| Site | Writes a `matches` row? | Notes |
|---|---|---|
| `internal/discovery/repository.go:112` `CreateMatch` | **YES — the only INSERT** | `db.Create(match)` |
| `internal/discovery/service.go:175` builds the `Match` | builds, doesn't insert | only caller of `CreateMatch` |
| `internal/match/repository.go` | NO | only `GetMatches` (SELECT), `GetMatch` (SELECT), `Unmatch` (UPDATE), `GetConversationByMatchID` (SELECT) |
| `internal/match/service.go` | NO | reads/unmatch only |
| `internal/chat/repository.go` | NO | reads `match.Match`/`match.Conversation`; never inserts a match |
| migrations / seeds | NO | no fixture inserts a `matches` row |

**Conclusion:** there is exactly **one** match-insert path:
`discovery.Service.Swipe` → `DiscoveryRepository.CreateMatch`. No second path
exists (this materially de-risks the fix — see "What complicates the fix").
`conversations` is likewise written only at `discovery/repository.go:117`
(`CreateConversation`), reachable only right after a successful `CreateMatch`.

---

## Proposed system design

### Decision 1 — BUG #4: where to canonically order the pair, and the rule

**Chosen site: `discovery.Service.Swipe`, immediately before constructing the
`Match`** (the lines currently at service.go:175-179). Build the `Match` from an
already-ordered `(low, high)` pair via a tiny unexported helper in the
`discovery` package.

Rationale for the site:

- The audit proves `Swipe` is the *single* code path that ever creates a match.
  Ordering here guarantees every insert is ordered without touching the
  repository's generic `db.Create`. "A little copying is better than a little
  dependency" — no need to push ordering into the persistence layer that other
  models share.
- It keeps the invariant visible next to the domain logic that also needs the
  ordered pair for the duplicate guard (Decision: guard interaction below). One
  ordering, used by both the guard lookup and the insert — they cannot drift.
- Repository stays a thin pass-through (matches the existing repo style:
  `CreateMatch` is one line). Putting ordering in `CreateMatch` would also work
  for the insert, but the guard still needs the ordered pair, so the helper has
  to live at service scope anyway — doing it once in `Swipe` avoids ordering
  twice.

**Ordering rule:** canonical pair = sort the two `uuid.UUID` values by their
raw 16-byte representation using `bytes.Compare` on the underlying `[16]byte`
(`uuid.UUID` *is* `[16]byte`). `user_a_id` = the smaller, `user_b_id` = the
larger. `bytes.Compare` over the 16 bytes is a total order consistent with
Postgres `uuid` comparison semantics (Postgres compares UUIDs as the 16-byte
value), so the Go-side `a < b` matches the DB `CHECK (user_a_id < user_b_id)`.

Helper shape (design only, ≤12 lines, lives in `discovery` package, unexported):

- `orderUserPair(x, y uuid.UUID) (a, b uuid.UUID)` — returns the two ids such
  that `bytes.Compare(a[:], b[:]) < 0`. Stable for `x == y` (returns `x, x`),
  though A==B is already excluded upstream (see edge cases).

Use it in two places inside `Swipe`:

1. The mutual-like branch: `a, b := orderUserPair(swiperID, req.TargetID)` →
   `Match{ID: uuid.New(), UserAID: a, UserBID: b}`.
2. The duplicate/reverse-match guard (Decision below).

### Decision: reverse-match / duplicate-guard interaction

Current dedup relies on **two** layers:

1. `HasSwiped(swiperID, req.TargetID)` (service.go:127-133) backed by
   `swipes UNIQUE(swiper_id, target_id)` — prevents the *same direction* swipe
   twice. Unaffected by ordering (swipes are directional and stay directional —
   do **not** order swipe rows).
2. The mutual-like detection: `FindReverseSwipe(req.TargetID, swiperID, …)`
   (service.go:169) — also directional, unaffected by ordering.

Why a duplicate `matches` row is still possible without care: the very first
swipe A→B records a swipe and finds no reverse → no match (correct). Later B→A:
`HasSwiped(B,A)` is false (different direction), `FindReverseSwipe(A,B)` finds
A's like → mutual. After ordering, A→B-first and B→A-first both yield the **same
ordered `(low,high)`** pair. The flow only creates the match on the *second*
swipe, so in the normal single-threaded request flow there is exactly one
insert. But to be defensive (retries, double-tap, concurrent requests) and to
honor the existing "already matched" intent, the design adds an idempotent guard:

- **Before `CreateMatch`, look up an existing match by the ordered pair.** Add a
  repository method `FindMatch(ctx, userAID, userBID uuid.UUID) (*Match, error)`
  that queries `WHERE user_a_id = ? AND user_b_id = ?` using the **ordered**
  ids (matching how rows are stored), returning `(nil, nil)` on
  `gorm.ErrRecordNotFound` (same pattern as `GetBoost`/`FindReverseSwipe`).
  - If a match already exists: skip `CreateMatch`/`CreateConversation`, look up
    its conversation is **not** required for the response — return
    `SwipeResponse{Matched: true, MatchID: &existing.ID}` (idempotent success;
    chat already has its conversation row). Best-effort `NotifyMatch` is skipped
    to avoid duplicate match notifications.
  - If no match exists: proceed with ordered `CreateMatch` + `CreateConversation`.

This guard is mandatory because it must look up by the **ordered** pair. A
naive guard querying `(swiperID, req.TargetID)` would miss the existing row
(stored ordered) and re-attempt the insert, hitting `UNIQUE(user_a_id,
user_b_id)` → 500 — i.e. fixing the CHECK bug would expose a UNIQUE bug. Same
ordering, used for both the guard lookup and the insert, closes both.

> Minimal alternative considered: rely solely on the existing `HasSwiped`
> directional guard and accept that the duplicate path is unreachable in the
> happy single-request flow. Rejected: it leaves a latent
> `SQLSTATE 23505` (UNIQUE) 500 under retry/concurrency and contradicts the
> task's explicit "don't introduce a duplicate-key error or a double match"
> constraint. The `FindMatch` guard is small, idiomatic, and uses an existing
> index (`UNIQUE(user_a_id,user_b_id)`).

### Decision 2 — BUG #3: feed behavior for a profile-less user

**Chosen behavior: return an empty feed with HTTP 200** —
`{"data": []}` (envelope per `httpx.OK`, response.go:16-18; existing
`buildFeedCards` already returns `[]DiscoveryCard{}`).

Rationale (dating/gym app product reasoning):

- A profile-less user cannot be matched and has no location/age/interests to
  filter on — there is genuinely nothing to show. An empty list is the
  *truthful* representation of "no candidates," not an error.
- Least surprising for the client: the feed endpoint always returns the same
  shape (`data: []DiscoveryCard`). The mobile client renders an empty/onboarding
  state from an empty list without special-casing a 409/422/404 status. New
  users hit the feed before completing onboarding; making that a hard error
  creates a confusing first-run experience and forces client error handling for
  a normal state.
- 409/422 "complete onboarding first" conflates "you must act" with a transport
  error and would require the client to branch on status codes for an expected
  state. 404 is semantically wrong (the *endpoint* exists; the user exists; only
  the profile row is absent). Rejected both.

**Where the tolerance lives: in `discovery.Service.GetFeed`** (service.go,
the `FindUserByID` error check at lines 69-72), not the handler. Reasons:

- Keeps the HTTP layer dumb (handler already just does
  `httpx.WriteError(c, err)`); business decision "no profile ⇒ empty feed"
  is domain logic.
- The service can short-circuit cleanly: on profile-not-found, return
  `[]DiscoveryCard{}, nil` before any geohash/boost work.

**Detecting not-found without coupling discovery to the `user` package:**
`discovery` must not import `user` (it deliberately defines its own
`UserRepository`/`UserProfile` stubs — see service.go:21-42). Two layers:

1. `user.GetProfile` **already** returns the sentinel `user.ErrNotFound`
   distinct from real errors (verified: repository.go:56-60). No change to
   `user`.
2. **Translate at the adapter boundary** in `cmd/api/main.go`
   `discoveryUserAdapter.FindUserByID` (main.go:245-266): when
   `errors.Is(err, user.ErrNotFound)`, return discovery's own sentinel.
   Add a new exported sentinel in the `discovery` package, e.g.
   `discovery.ErrProfileNotFound = errors.New("user profile not found")`,
   and have the adapter return that for the not-found case (other errors pass
   through unchanged). `GetFeed` then does
   `if errors.Is(err, ErrProfileNotFound) { return []DiscoveryCard{}, nil }`
   and only returns real errors.

This preserves the existing seam (discovery owns its interface; the adapter
owns the cross-domain translation, exactly like the other adapters in main.go)
and keeps not-found vs real-error distinct end to end — a DB outage during
`GetProfile` still 500s correctly; only a missing profile yields an empty feed.

### Decision 3 — no schema/migration change

Confirmed. Both bugs are code-logic defects:

- The `CHECK (user_a_id < user_b_id)` constraint is *correct* and intentional —
  it canonicalizes the unordered "match" relation so `UNIQUE(user_a_id,
  user_b_id)` actually dedupes a pair regardless of who swiped first, and so
  `match`/`chat` "other user = CASE WHEN user_a_id = ? …" logic is sound. The
  bug is the code violating a good constraint, not a bad constraint. It **stays
  unchanged**.
- BUG #3 is pure error-mapping/flow. No column, index, or constraint is
  involved. No new migration, no `down` migration.

---

## Components / responsibilities (after fix)

- `discovery.Service.Swipe` — owns pair canonicalization (via `orderUserPair`),
  the ordered duplicate guard (`FindMatch`), and ordered `Match` construction.
- `discovery.Service.GetFeed` — owns the "profile-less ⇒ empty feed" decision.
- `discovery` package — gains unexported `orderUserPair` helper and exported
  `ErrProfileNotFound` sentinel; `DiscoveryRepository` gains `FindMatch`.
- `discovery.PGRepository.FindMatch` — thin SELECT by ordered pair, nil-on-
  not-found (mirrors existing repo methods). `CreateMatch` unchanged.
- `cmd/api/main.go discoveryUserAdapter` — translates `user.ErrNotFound` →
  `discovery.ErrProfileNotFound`; passes all other errors through.
- `discovery.Handler` — unchanged (still `httpx.WriteError`/`httpx.OK`).
- `user`, `match`, `chat` packages — **unchanged**.

---

## Data flow (after fix)

Mutual like, A swipes B (B already liked A):

1. `Swipe`: `HasSwiped(A,B)` false; quota ok; `RecordSwipe`; `IncrementSwipes`.
2. `FindReverseSwipe(B,A,[like,superlike])` → found.
3. `a,b := orderUserPair(A,B)` (canonical low/high).
4. `FindMatch(a,b)` → nil (first time) → `CreateMatch(Match{a,b})`
   (CHECK satisfied, UNIQUE satisfied) → `CreateConversation(match.ID)`.
5. best-effort `NotifyMatch(A,B,match.ID)`.
6. `SwipeResponse{Matched:true, MatchID:&match.ID}` → handler `httpx.OK` → 200.
7. Chat: `conversations` row now exists; `match.Match` row ordered; chat's
   `CASE WHEN user_a_id = ?` participant resolution and
   `GetOtherUserID` (chat/repository.go:185-188) work unchanged.

Feed, profile-less viewer:

1. `getFeed` → `GetFeed(viewerID)`.
2. `FindUserByID` → adapter → `GetProfile` → `user.ErrNotFound` → adapter maps
   to `discovery.ErrProfileNotFound`.
3. `GetFeed`: `errors.Is(err, ErrProfileNotFound)` → return
   `[]DiscoveryCard{}, nil`.
4. Handler `httpx.OK(c, [])` → `{"data":[]}` 200.

---

## Interfaces / contracts

- New: `discovery.ErrProfileNotFound` (exported sentinel).
- New: `DiscoveryRepository.FindMatch(ctx, userAID, userBID uuid.UUID)
  (*Match, error)` — added to the interface and `PGRepository`; nil,nil on
  not-found. The `var _ DiscoveryRepository = (*PGRepository)(nil)` check
  (repository.go:43) enforces implementation.
- New: unexported `orderUserPair(x, y uuid.UUID) (a, b uuid.UUID)` in
  `discovery`.
- Unchanged signatures: `Swipe`, `GetFeed`, `CreateMatch`, `CreateConversation`,
  `UserRepository.FindUserByID`, `MatchNotifier.NotifyMatch`, all handlers,
  all `httpx` helpers. `SwipeResponse`/`SwipeRequest` unchanged. HTTP contract
  unchanged (200 on success, 409 already-swiped, 422 validation).

---

## Risks / tradeoffs / blast radius

**Blast-radius verdict: contained to `discovery` + the one adapter in main.go.
`match`, `chat`, `notification` are read/forward-only on match data and benefit
(not break) from correct ordering.**

- **`match` list display (`match/repository.go:41-67`):** uses
  `CASE WHEN user_a_id = ? THEN user_b_id ELSE user_a_id` — order-independent;
  works whether the pair is ordered or not. Ordering only makes existing rows
  consistent; no behavior change. ✓ no regression.
- **chat's `match.Conversation` alias (`chat/model.go:66`
  `type Conversation = match.Conversation`):** chat depends on a `conversations`
  *row existing*. Pre-fix, ~50% of mutual likes created no row (500 before
  `CreateConversation`); chat had nothing to operate on. Post-fix, rows are
  created reliably → chat works *more*, not less. The alias and schema are
  untouched. ✓ strictly improved.
- **chat participant resolution (`GetOtherUserID`,
  `ListConversations` `CASE WHEN matches.user_a_id = ?`):** order-independent
  CASE logic; correct for ordered pairs. ✓ no regression.
- **`matchNotifierAdapter` (main.go:271-276):** still called best-effort with
  `(swiperID, req.TargetID, match.ID)` — unordered user ids in the *notify*
  call are fine (it only logs / will push; it does not write the match). We do
  **not** reorder the NotifyMatch args (no behavioral need; keeps the change
  minimal). On the idempotent-existing-match path we skip NotifyMatch to avoid
  a duplicate match push. ✓ acceptable.
- **who-liked-me / `WhoLikedMe` (service.go:241-244):** stub returning nil;
  reads no match rows. ✓ unaffected.
- **unmatch (`match.Service.Unmatch`):** operates by `match.ID`, sets
  `unmatched_at`/`unmatched_by`; pair order irrelevant. ✓ unaffected.
- **Pre-existing rows:** there are none with a violating order (the CHECK has
  always rejected them — that *is* the bug). So no data backfill is needed; the
  constraint guarantees the table only ever held ordered rows.
- **Tradeoff:** one extra SELECT (`FindMatch`) per mutual like. Negligible
  (mutual likes are rare relative to swipes; query uses the existing
  `UNIQUE(user_a_id,user_b_id)` index). Accepted for idempotency/correctness.

### What complicates the fix (call-outs for @quill/@forge)

1. **The reverse-swipe lookup needs the same ordering as the insert.** This is
   the subtle part: fixing only the CHECK (ordering the insert) without an
   ordered duplicate guard converts a `23514` 500 into a latent `23505`
   (UNIQUE) 500 under retry/concurrency. The `FindMatch`-by-ordered-pair guard
   is therefore part of the fix, not optional polish.
2. **`discovery` must not import `user`.** The not-found signal has to be
   translated at the `discoveryUserAdapter` seam in main.go (introducing
   `discovery.ErrProfileNotFound`), not by importing `user.ErrNotFound` into
   the discovery package. Keeps the dependency direction clean.
3. **No second match-insert path** (audited) — this is a *de-risking* finding:
   the single-site ordering fix is provably complete. Recorded so a reviewer
   doesn't have to re-derive it.

---

## Edge cases

- **Self-swipe / A == B:** out of scope to add new validation, but note: if
  `swiperID == req.TargetID`, `HasSwiped` / `FindReverseSwipe` semantics make a
  mutual self-match effectively unreachable in normal flow; `orderUserPair`
  returns `(x,x)` which would violate `CHECK (a < b)` (strict `<`). This path is
  not introduced by this fix and not newly reachable. Do **not** add handling
  unless @trace shows it reachable — keep the change minimal. (Flagged for
  awareness only.)
- **A→B then B→A (either order first):** both reduce to the same ordered
  `(low,high)`. First swipe: no reverse → no match. Second swipe: reverse found,
  `FindMatch` nil → exactly one ordered insert. ✓
- **Already-matched / re-swipe after match:** `HasSwiped` blocks the same
  direction with `ErrAlreadySwiped` (409). If somehow reached (reverse
  direction after match), `FindMatch` finds the existing ordered row →
  idempotent `Matched:true` with existing `MatchID`, no second insert. ✓
- **swiperID < targetID (the ~50% that "worked" pre-fix):** `orderUserPair`
  is a no-op for already-ordered input → identical behavior, no regression for
  the previously-working half. ✓
- **Profile-less viewer with location query params:** params are ignored
  because we short-circuit before `buildFeedCards`; returns `[]`. ✓
- **`GetProfile` real DB error (e.g. connection lost):** `user.ErrNotFound`
  is NOT matched (sentinel is distinct), adapter passes the wrapped error
  through, `GetFeed` returns it, handler → 500. Correct: a real outage is
  still a 500, only missing-profile is an empty 200. ✓

---

## Acceptance criteria

1. `POST /api/v1/discovery/swipe` producing a mutual like returns **HTTP 200**
   with `{"data":{"matched":true,"match_id":"<uuid>"}}` regardless of the
   relative order of swiper/target UUIDs (test both `swiper < target` and
   `swiper > target`).
2. After (1), a `matches` row exists with `user_a_id < user_b_id`, and a
   `conversations` row exists with `match_id` = that match — both created via
   the API (no psql/manual insert).
3. Re-triggering the mutual-like path for the same pair (idempotency) returns
   200 `matched:true` with the same `match_id` and does **not** create a second
   `matches`/`conversations` row and does **not** return 409/500.
4. `GET /api/v1/discovery/feed` for a user with **no** `profiles` row returns
   **HTTP 200** with `{"data":[]}` (not 500).
5. `GET /api/v1/discovery/feed` for a fully-onboarded user still returns 200
   with its normal payload (no regression).
6. A simulated real `GetProfile` failure still surfaces as 500 (not masked into
   an empty feed).
7. `go build ./...` and `go vet ./...` exit 0.
8. No migration files added/changed; `matches` CHECK/UNIQUE unchanged.
9. No new third-party dependency (`bytes`, `errors` are stdlib).
10. Chat on the newly created conversation works: send message → list
    conversations → unmatch — all succeed against the API-created rows.

---

## @trace docker smoke checklist (API-native, no psql fallback)

Run against the docker-compose API + Postgres. All assertions via HTTP unless
verifying DB state (read-only `SELECT` allowed only to *confirm* row creation;
all *writes* must go through the API).

1. **Setup:** register + verify users A and B; complete onboarding for both
   (so both have `profiles` rows, locations, etc.).
2. **BUG #3 graceful (profile-less):** register user C, do **not** onboard;
   `GET /api/v1/discovery/feed` as C → expect **200** `{"data":[]}`
   (pre-fix: 500).
3. **BUG #3 profiled:** `GET /api/v1/discovery/feed` as A → expect **200**,
   normal envelope (regression check).
4. **BUG #4 ordering both directions:**
   - Case a (`A.id < B.id`): A likes B, then B likes A → second call
     **200** `matched:true`, `match_id` present.
   - Case b (pick a pair where `swiper.id > target.id`): D likes E, then
     E likes D → second call **200** `matched:true` (pre-fix: 500 here).
5. **DB confirm (read-only):** `SELECT user_a_id,user_b_id FROM matches`
   for both pairs → `user_a_id < user_b_id` holds; one `conversations` row per
   match with matching `match_id`. (Confirms API-native creation, no manual
   insert used anywhere.)
6. **Idempotency:** replay the mutual-like trigger for one pair (e.g. via the
   reverse direction path) → **200** `matched:true`, same `match_id`; confirm
   `COUNT(*)` of `matches`/`conversations` for that pair is still 1; no 409/500.
7. **Chat on new conversation:** as A, `POST` a message to the new
   conversation → 2xx; `GET` chat conversation list → conversation present with
   correct other-user; as B, read it; then `POST` unmatch → 2xx; subsequent
   chat list no longer shows it / behaves per existing unmatch contract.
8. **Notification not regressed:** confirm the match-notify stub log line
   (`match_notify_stub`) is emitted exactly once per *new* match and **not**
   on the idempotent replay; notification domain endpoints unaffected.
9. **Phase-3 + chat + notification regression sweep:** smoke the 9 wired
   Phase-3 domains (auth, user, discovery, match, event, qr, coach,
   nutritionist/upgrade, notification) plus chat — each domain's primary
   happy-path endpoint returns its expected 2xx (no collateral breakage from
   the discovery change).
10. **Build gate:** `go build ./...` and `go vet ./...` exit 0 in the
    container build.

---

## Handoff to Quill

@quill: turn this into a step-by-step implementation plan. Key constraints to
carry forward:

- Surgical only. Touch: `internal/discovery/service.go` (Swipe ordering + guard,
  GetFeed tolerance), `internal/discovery/repository.go`
  (`FindMatch` + interface entry), `internal/discovery/model.go` only if a
  helper file is cleaner (prefer adding `orderUserPair` near `Swipe` or a small
  `discovery` helper — your call, keep ≤12-line funcs), and
  `cmd/api/main.go` (`discoveryUserAdapter` not-found translation +
  `discovery.ErrProfileNotFound`). Do **not** modify `user`, `match`, `chat`,
  migrations, or `httpx`.
- Ordering rule is fixed: `bytes.Compare` on the UUID's 16 bytes; smaller →
  `user_a_id`.
- The `FindMatch` guard must query by the **ordered** pair and be used both to
  dedupe and to drive the idempotent 200 response (skip NotifyMatch on the
  existing-match path).
- `errors.Is`, not `==`, for sentinel checks (httpx uses `errors.Is`; the new
  code must too — keeps wrapped errors working).
- No behavior change beyond the two bugs. Keep `SwipeResponse` shape identical.
- Acceptance criteria and the @trace checklist above define "done."
