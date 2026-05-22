# Phase 4.2b — Discovery Bug-Fix Implementation Spec

Status: spec (quill) — derived from `docs/phase4.2b-discovery-fix-design.md`
(authoritative, already signature-verified). For @forge to implement, @trace to
verify.

Scope: two surgical bug fixes in the `discovery` flow. **No migration, no new
dependency, no refactor, no behavior change beyond the two bugs.** `SwipeResponse`
shape, all handler/`httpx` contracts, and the `user`/`match`/`chat` packages stay
identical.

---

## Goal

Restore the public-API swipe→match→chat flow:

- **BUG #4 (HIGH):** a mutual like must create an ordered `matches` row + a
  `conversations` row API-natively (HTTP 200) regardless of swipe order, instead
  of 500 (`SQLSTATE 23514` on `CHECK (user_a_id < user_b_id)`).
- **BUG #3 (medium):** `GET /api/v1/discovery/feed` must return `{"data":[]}`
  HTTP 200 for a profile-less user instead of 500.

---

## Current state (verified against code on disk, 2026-05-16)

- `internal/discovery/service.go:175-179` builds the match pair in **swipe
  order** (`UserAID: swiperID, UserBID: req.TargetID`), then `CreateMatch`
  (`service.go:180`), `CreateConversation` (`service.go:188`), best-effort
  `NotifyMatch` (`service.go:193`).
- `internal/discovery/repository.go:112-114` `CreateMatch` = single
  `db.WithContext(ctx).Create(match).Error` — **the only `matches` INSERT in the
  repo** (audit re-confirmed below).
- `internal/discovery/repository.go:12-22` `DiscoveryRepository` interface — no
  `FindMatch` method yet. `var _ DiscoveryRepository = (*PGRepository)(nil)` at
  line 43 enforces implementation completeness.
- `internal/discovery/model.go:29-34` `Match{ID, UserAID, UserBID, CreatedAt}`.
- `internal/discovery/service.go:69-72` `GetFeed` calls
  `s.userRepo.FindUserByID(ctx, viewerID)` and `return nil, err` verbatim.
- `cmd/api/main.go:245-249` `discoveryUserAdapter.FindUserByID` calls
  `a.inner.GetProfile(ctx, id)` and passes the error through unchanged.
- `internal/user/repository.go:14` `var ErrNotFound = errors.New("not found")`;
  `repository.go:51-62` `GetProfile` returns `ErrNotFound` on
  `errors.Is(err, gorm.ErrRecordNotFound)`, wraps other errors with `%w`.
- `internal/discovery/handler.go:96-101` `getFeed` → `httpx.WriteError(c, err)`
  on any error; `httpx.WriteError` (`internal/platform/httpx/errors.go:31-47`)
  uses `errors.Is` and maps unknown errors to **HTTP 500** (`default` arm).
- `migrations/000005_create_discovery_tables.up.sql:13-22` `matches`:
  `UNIQUE(user_a_id, user_b_id)` **and** `CHECK (user_a_id < user_b_id)`. Both
  bug fixes are pure code logic; the constraint is correct and **unchanged**.
- `cmd/api/main.go` already imports `errors` (line 22), `discovery` (line 40),
  `user` (line 56) — no import edits needed for the adapter change.

### Match-insert audit re-confirmation (BUG #4 completeness)

The single-site ordering fix is provably complete:

| Site | Inserts a `matches` row? | Verified |
|---|---|---|
| `internal/discovery/repository.go:113` `CreateMatch` | **YES — the only INSERT** | `db.Create(match)` |
| `internal/discovery/service.go:175` builds `&Match{}` | builds only; sole caller of `CreateMatch` | line 180 |
| `internal/match/repository.go:70-89` | NO | `First`/`Updates` only (SELECT/UPDATE) |
| `internal/moderation/repository.go:95-114` `RemoveMatchesBetween` | NO | `Delete(&Match{})` against a *different* stub model (`liker_id`/`liked_id` columns), never an insert |
| `internal/chat/repository.go` | NO | reads `match.Match`/`Conversation` only |
| migrations / seeds | NO | no fixture inserts a `matches` row |

**Conclusion:** exactly one match-insert path —
`discovery.Service.Swipe` → `DiscoveryRepository.CreateMatch`. Ordering at
`Swipe` scope guarantees every insert is ordered.

---

## Files to change (modifies only — 4 files)

1. `internal/discovery/service.go` — `orderUserPair` helper; ordered pair used in
   `Swipe` for the guard lookup AND `CreateMatch`; `GetFeed` tolerates
   `ErrProfileNotFound`.
2. `internal/discovery/repository.go` — add `FindMatch` to the
   `DiscoveryRepository` interface + `PGRepository` implementation.
3. `internal/discovery/errors.go` (**add the sentinel to the existing `var ()`
   block in `service.go`** — no new file; see §1) plus the exported
   `ErrProfileNotFound`.
4. `cmd/api/main.go` — `discoveryUserAdapter.FindUserByID` translates
   `user.ErrNotFound` → `discovery.ErrProfileNotFound`.

> Note on file 3: the design (design.md:217-221, 250) requires an exported
> `discovery.ErrProfileNotFound`. It is added to the **existing `var (...)`
> sentinel block at `service.go:14-19`** — no new file is created. So the real
> modified-file set is **3 files**: `service.go`, `repository.go`,
> `cmd/api/main.go`. The "4" above lists the sentinel separately only for
> traceability.

**Do NOT modify:** `internal/user/*`, `internal/match/*`, `internal/chat/*`,
`internal/discovery/handler.go`, `internal/discovery/model.go`, any `migrations/*`,
any `internal/platform/httpx/*`.

> Why handler.go is untouched: design Decision 2 (design.md:198-205) puts the
> BUG #3 tolerance in the **service** (`GetFeed`), not the handler. The handler
> stays the dumb `httpx.WriteError(c, err)` pass-through. The not-found *signal*
> is translated at the `discoveryUserAdapter` seam in main.go, because
> `discovery` must not import `user` (design.md:207-227, 348). The handler needs
> no change.

---

## Ordering rule (exactly as the design states — design.md:111-122)

Canonical pair = sort the two `uuid.UUID` values by their **raw 16-byte
representation** using `bytes.Compare` on the underlying `[16]byte`
(`uuid.UUID` *is* `[16]byte`). `user_a_id` = the smaller, `user_b_id` = the
larger. `bytes.Compare` over the 16 bytes is a total order consistent with
Postgres `uuid` comparison, so Go-side `a < b` matches the DB
`CHECK (user_a_id < user_b_id)`.

Helper (unexported, ≤12 lines, lives in `discovery` package, in `service.go`
near `Swipe`):

```go
// orderUserPair returns the two ids ordered so that bytes.Compare(a[:], b[:]) < 0,
// matching the matches.CHECK (user_a_id < user_b_id) constraint. Stable for x == y.
func orderUserPair(x, y uuid.UUID) (a, b uuid.UUID) {
	if bytes.Compare(x[:], y[:]) <= 0 {
		return x, y
	}
	return y, x
}
```

`bytes` is stdlib (no new dependency — design.md:403, AC #9). For `x == y`,
`Compare` returns 0, `<= 0` is true, returns `(x, x)` — stable; A==B is already
unreachable upstream and not newly introduced (design.md:357-363, edge case —
do NOT add new validation).

### The subtle correctness point (design.md:130-174, 338-344)

The ordered pair must feed **both** the duplicate/existing-match guard lookup
**and** `CreateMatch`. Fixing only the insert converts the `23514` (CHECK) 500
into a latent `23505` (UNIQUE `(user_a_id, user_b_id)`) 500 under
retry/concurrency: a naive guard querying `(swiperID, req.TargetID)` would miss
the row stored in ordered form and re-attempt the insert. **One ordering, used
by both lookup and insert — they cannot drift.** The `FindMatch`-by-ordered-pair
guard is therefore part of the fix, not optional polish.

`HasSwiped` and `FindReverseSwipe` stay **directional and unchanged** — swipe
rows are directional by design (`swipes UNIQUE(swiper_id, target_id)`); do NOT
order swipe rows.

---

## File-by-file changes

### File 1 — `internal/discovery/repository.go`

#### 1a. Add `FindMatch` to the `DiscoveryRepository` interface

Anchor (current `repository.go:12-22`):

```go
// DiscoveryRepository defines data access for discovery operations.
type DiscoveryRepository interface {
	RecordSwipe(ctx context.Context, swipe *Swipe) error
	HasSwiped(ctx context.Context, swiperID, targetID uuid.UUID) (bool, error)
	FindReverseSwipe(ctx context.Context, swiperID, targetID uuid.UUID, actions []string) (*Swipe, error)
	GetDailyQuota(ctx context.Context, userID uuid.UUID, day time.Time) (*DailyQuota, error)
	IncrementSwipes(ctx context.Context, userID uuid.UUID, day time.Time, isSuperlike bool) error
	CreateMatch(ctx context.Context, match *Match) error
	CreateConversation(ctx context.Context, conv *Conversation) error
	GetBoost(ctx context.Context, userID uuid.UUID) (*Boost, error)
	CreateBoost(ctx context.Context, boost *Boost) error
}
```

**Change:** add one line after `FindReverseSwipe` (logically grouped with the
match read/write methods; placement before `CreateMatch` reads well):

After:

```go
	FindReverseSwipe(ctx context.Context, swiperID, targetID uuid.UUID, actions []string) (*Swipe, error)
	GetDailyQuota(ctx context.Context, userID uuid.UUID, day time.Time) (*DailyQuota, error)
	IncrementSwipes(ctx context.Context, userID uuid.UUID, day time.Time, isSuperlike bool) error
	FindMatch(ctx context.Context, userAID, userBID uuid.UUID) (*Match, error)
	CreateMatch(ctx context.Context, match *Match) error
```

**Why:** the idempotent guard needs a repo method to look up an existing match
by the ordered pair. The `var _ DiscoveryRepository = (*PGRepository)(nil)`
check at `repository.go:43` will fail the build until 1b is added — this is the
desired compile-time completeness enforcement.

#### 1b. Implement `FindMatch` on `PGRepository`

Anchor — insert immediately **before** `CreateMatch` (current
`repository.go:112-114`):

```go
func (r *PGRepository) CreateMatch(ctx context.Context, match *Match) error {
	return r.db.WithContext(ctx).Create(match).Error
}
```

**Change:** add this method directly above `CreateMatch`:

```go
func (r *PGRepository) FindMatch(ctx context.Context, userAID, userBID uuid.UUID) (*Match, error) {
	var match Match
	err := r.db.WithContext(ctx).
		Where("user_a_id = ? AND user_b_id = ?", userAID, userBID).
		First(&match).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, err
	}
	return &match, nil
}
```

**Why:** thin SELECT by the **ordered** pair, returning `(nil, nil)` on
not-found — mirrors the existing `FindReverseSwipe` (repository.go:64-76) and
`GetBoost` (repository.go:120-133) patterns exactly (`err == gorm.ErrRecordNotFound`,
not `errors.Is` — match the established repo style in this file). It must be
called with the **ordered** ids so it matches how rows are stored
(`UNIQUE(user_a_id, user_b_id)` with `user_a_id < user_b_id`). No new imports
(`gorm` already imported at repository.go:8).

### File 2 — `internal/discovery/service.go`

#### 2a. Add `bytes` import + `ErrProfileNotFound` sentinel + `orderUserPair`

Anchor (current `service.go:3-19`):

```go
import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/mmcloughlin/geohash"
	"github.com/pairly/fit-backend/internal/config"
	"github.com/pairly/fit-backend/internal/domain"
)

var (
	ErrQuotaExceeded   = errors.New("daily swipe quota exceeded")
	ErrAlreadySwiped   = errors.New("already swiped on this user")
	ErrNoActiveBoost   = errors.New("no active boost")
	ErrPremiumRequired = errors.New("premium subscription required")
)
```

**Change A — add `bytes` to imports** (stdlib, ordered before `context`):

```go
import (
	"bytes"
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/mmcloughlin/geohash"
	"github.com/pairly/fit-backend/internal/config"
	"github.com/pairly/fit-backend/internal/domain"
)
```

**Change B — add the exported sentinel to the existing `var (...)` block:**

```go
var (
	ErrQuotaExceeded   = errors.New("daily swipe quota exceeded")
	ErrAlreadySwiped   = errors.New("already swiped on this user")
	ErrNoActiveBoost   = errors.New("no active boost")
	ErrPremiumRequired = errors.New("premium subscription required")
	ErrProfileNotFound = errors.New("user profile not found")
)
```

**Change C — add `orderUserPair` helper.** Place it immediately above `Swipe`
(current `service.go:125`, just before
`// Swipe records a swipe action ...`):

```go
// orderUserPair returns the two ids ordered so that bytes.Compare(a[:], b[:]) < 0,
// matching the matches CHECK (user_a_id < user_b_id) constraint. Stable for x == y.
func orderUserPair(x, y uuid.UUID) (a, b uuid.UUID) {
	if bytes.Compare(x[:], y[:]) <= 0 {
		return x, y
	}
	return y, x
}
```

**Why:** `ErrProfileNotFound` is discovery's own sentinel (design.md:217-221) so
the not-found signal crosses the adapter boundary without `discovery` importing
`user`. `orderUserPair` is the single canonicalization point. `bytes` is stdlib
(AC #9 — no new dependency). `errors` already imported.

#### 2b. `Swipe` — order the pair once, use it for the guard AND `CreateMatch`

Anchor (current `service.go:168-198`):

```go
	if req.Action == "like" || req.Action == "superlike" {
		reverse, err := s.repo.FindReverseSwipe(ctx, req.TargetID, swiperID, []string{"like", "superlike"})
		if err != nil {
			return nil, err
		}
		if reverse != nil {
			// Mutual like — create match and conversation.
			match := &Match{
				ID:      uuid.New(),
				UserAID: swiperID,
				UserBID: req.TargetID,
			}
			if err := s.repo.CreateMatch(ctx, match); err != nil {
				return nil, err
			}

			conv := &Conversation{
				ID:      uuid.New(),
				MatchID: match.ID,
			}
			if err := s.repo.CreateConversation(ctx, conv); err != nil {
				return nil, err
			}

			if s.matchRepo != nil {
				_ = s.matchRepo.NotifyMatch(ctx, swiperID, req.TargetID, match.ID)
			}

			return &SwipeResponse{Matched: true, MatchID: &match.ID}, nil
		}
	}
```

**Change — replace the `if reverse != nil { ... }` body** with the ordered +
idempotent-guarded version:

```go
	if req.Action == "like" || req.Action == "superlike" {
		reverse, err := s.repo.FindReverseSwipe(ctx, req.TargetID, swiperID, []string{"like", "superlike"})
		if err != nil {
			return nil, err
		}
		if reverse != nil {
			// Mutual like — canonically order the pair ONCE so the duplicate
			// guard lookup and the insert cannot drift, and the insert
			// satisfies matches CHECK (user_a_id < user_b_id) + UNIQUE.
			userAID, userBID := orderUserPair(swiperID, req.TargetID)

			// Idempotent guard: if a match for this ordered pair already
			// exists, return it without a second insert or notify.
			existing, err := s.repo.FindMatch(ctx, userAID, userBID)
			if err != nil {
				return nil, err
			}
			if existing != nil {
				return &SwipeResponse{Matched: true, MatchID: &existing.ID}, nil
			}

			match := &Match{
				ID:      uuid.New(),
				UserAID: userAID,
				UserBID: userBID,
			}
			if err := s.repo.CreateMatch(ctx, match); err != nil {
				return nil, err
			}

			conv := &Conversation{
				ID:      uuid.New(),
				MatchID: match.ID,
			}
			if err := s.repo.CreateConversation(ctx, conv); err != nil {
				return nil, err
			}

			if s.matchRepo != nil {
				_ = s.matchRepo.NotifyMatch(ctx, swiperID, req.TargetID, match.ID)
			}

			return &SwipeResponse{Matched: true, MatchID: &match.ID}, nil
		}
	}
```

**Why each piece:**

- `userAID, userBID := orderUserPair(swiperID, req.TargetID)` — single
  canonicalization (design Decision 1, design.md:88-128). For the ~50% where
  `swiper < target` this is a no-op → no regression for the previously-working
  half (design.md:371-373).
- `FindMatch(ctx, userAID, userBID)` uses the **same ordered pair** → matches
  the stored row. This closes both the CHECK bug and the latent UNIQUE bug
  (design.md:162-166, 338-344). Skipped insert/notify on the existing-match path
  → idempotent `Matched:true` with the existing `MatchID`, no duplicate match
  notification (design.md:155-159, 326).
- `Match{UserAID: userAID, UserBID: userBID}` — ordered insert; CHECK + UNIQUE
  satisfied.
- `NotifyMatch(ctx, swiperID, req.TargetID, match.ID)` — args **NOT reordered**
  (design.md:323-326, constraint): no behavioral need, the notifier only logs;
  keeping original args minimizes the diff. It is only reached on the *new*
  match path (after the `existing != nil` early return), so it fires exactly
  once per new match and **not** on idempotent replay (smoke step 8).
- `SwipeResponse` shape unchanged (`{Matched, MatchID}`) — HTTP contract intact.

#### 2c. `GetFeed` — tolerate `ErrProfileNotFound` → empty feed 200

Anchor (current `service.go:67-72`):

```go
// GetFeed returns discovery cards filtered by location, age, interests, and pagination.
func (s *Service) GetFeed(ctx context.Context, viewerID uuid.UUID, params FeedParams) ([]DiscoveryCard, error) {
	viewer, err := s.userRepo.FindUserByID(ctx, viewerID)
	if err != nil {
		return nil, err
	}
```

**Change — replace the error check:**

```go
// GetFeed returns discovery cards filtered by location, age, interests, and pagination.
func (s *Service) GetFeed(ctx context.Context, viewerID uuid.UUID, params FeedParams) ([]DiscoveryCard, error) {
	viewer, err := s.userRepo.FindUserByID(ctx, viewerID)
	if err != nil {
		if errors.Is(err, ErrProfileNotFound) {
			// A profile-less user has no candidates and cannot be matched —
			// an empty feed is the truthful representation, not an error.
			return []DiscoveryCard{}, nil
		}
		return nil, err
	}
```

**Why:** design Decision 2 (design.md:176-227) — empty feed HTTP 200 for a
profile-less user; the tolerance lives in the service (keeps the handler dumb).
`errors.Is` (not `==`) per design.md:469 so wrapped errors still match. **Only**
`ErrProfileNotFound` is tolerated — a real `GetProfile` DB error (e.g.
connection loss) is wrapped with `%w` by `user.GetProfile` (repository.go:59),
is **not** `errors.Is(_, user.ErrNotFound)` at the adapter, passes through as a
real error, and still 500s correctly (design.md:376-379, AC #6). Returning
`[]DiscoveryCard{}` (non-nil empty slice) → handler `httpx.OK(c, cards)` →
`{"data":[]}`.

### File 3 — `cmd/api/main.go`

#### 3a. `discoveryUserAdapter.FindUserByID` — translate `user.ErrNotFound`

Anchor (current `main.go:245-249`):

```go
func (a *discoveryUserAdapter) FindUserByID(ctx context.Context, id uuid.UUID) (*discovery.UserProfile, error) {
	p, err := a.inner.GetProfile(ctx, id)
	if err != nil {
		return nil, err
	}
```

**Change — translate not-found at the adapter seam:**

```go
func (a *discoveryUserAdapter) FindUserByID(ctx context.Context, id uuid.UUID) (*discovery.UserProfile, error) {
	p, err := a.inner.GetProfile(ctx, id)
	if err != nil {
		if errors.Is(err, user.ErrNotFound) {
			return nil, discovery.ErrProfileNotFound
		}
		return nil, err
	}
```

**Why:** the dependency-direction-clean seam (design.md:207-227, 348).
`discovery` must not import `user`; the adapter (which already imports both)
maps `user.ErrNotFound` → `discovery.ErrProfileNotFound`. All other errors
(including the `%w`-wrapped real DB errors from `GetProfile`) pass through
unchanged so real outages still 500. `errors`, `user`, `discovery` are already
imported in main.go (lines 22, 56, 40) — **no import edits**. No other adapter
or wiring changes.

---

## @forge implementation order

Each step must end with `go build ./... && go vet ./...` exit 0. Ordered
smallest-blast-radius first; the build-break between steps 1 and 2 is expected
and intentional (interface vs implementation completeness).

> Steps 1 and 2 should be done as **one commit/iteration** if @forge runs the
> build only at the end of each numbered step: adding the interface method
> (1a) without the implementation (1b) breaks
> `var _ DiscoveryRepository = (*PGRepository)(nil)`. Do **1a + 1b together**,
> then build.

1. **`internal/discovery/repository.go`** — add `FindMatch` to the
   `DiscoveryRepository` interface (1a) **and** the `PGRepository`
   implementation (1b) together. → `go build ./... && go vet ./...` exit 0
   (interface + impl in sync; `FindMatch` unused by callers yet but that is not
   a build error for a method).
2. **`internal/discovery/service.go`** — add `bytes` import,
   `ErrProfileNotFound` sentinel, `orderUserPair` helper (2a); wire the ordered
   pair + `FindMatch` guard into `Swipe` (2b); add `ErrProfileNotFound`
   tolerance in `GetFeed` (2c). → `go build ./... && go vet ./...` exit 0
   (`FindMatch` now consumed; `ErrProfileNotFound` referenced).
3. **`cmd/api/main.go`** — `discoveryUserAdapter.FindUserByID` not-found
   translation (3a). → `go build ./... && go vet ./...` exit 0 (end-to-end
   BUG #3 path now wired; `ErrProfileNotFound` produced by adapter, consumed by
   `GetFeed`).

After step 3 the full diff is complete; run `go build ./... && go vet ./...`
once more for the final gate (AC #7).

---

## Acceptance criteria

1. `POST /api/v1/discovery/swipe` producing a mutual like → **HTTP 200**
   `{"data":{"matched":true,"match_id":"<uuid>"}}` for both `swiper < target`
   and `swiper > target`.
2. After (1): a `matches` row with `user_a_id < user_b_id` and a
   `conversations` row with `match_id` = that match — both API-created (no
   psql/manual insert).
3. Re-triggering the mutual-like path for the same pair → 200 `matched:true`,
   **same** `match_id`, no second `matches`/`conversations` row, no 409/500.
4. `GET /api/v1/discovery/feed` for a user with no `profiles` row → **HTTP 200**
   `{"data":[]}` (not 500).
5. `GET /api/v1/discovery/feed` for a fully-onboarded user → 200 normal payload
   (no regression).
6. A real `GetProfile` failure still surfaces as 500 (not masked into an empty
   feed).
7. `go build ./...` and `go vet ./...` exit 0.
8. No migration files added/changed; `matches` CHECK/UNIQUE unchanged.
9. No new third-party dependency (`bytes`, `errors` are stdlib).
10. Chat on the newly created conversation works: send message → list
    conversations → unmatch — all succeed against the API-created rows.

---

## Test plan / @trace docker smoke checklist (API-native, NO psql fallback)

Run against docker-compose API + Postgres. All **writes** go through HTTP;
read-only `SELECT` allowed **only** to confirm row creation/ordering.

1. **Setup:** register + verify users A and B; complete onboarding for both
   (both have `profiles` rows + locations).
2. **BUG #3 graceful (profile-less):** register user C, do **not** onboard;
   `GET /api/v1/discovery/feed` as C → expect **200** `{"data":[]}`
   (pre-fix: 500).
3. **BUG #3 profiled (regression):** `GET /api/v1/discovery/feed` as A →
   **200**, normal envelope.
4. **BUG #4 ordering, both directions:**
   - Case a (`A.id < B.id`): A likes B, then B likes A → second call **200**
     `matched:true`, `match_id` present.
   - Case b (pick D, E with `swiper.id > target.id`): D likes E, then E likes
     D → second call **200** `matched:true` (pre-fix: 500 here).
5. **DB confirm (read-only SELECT):**
   `SELECT user_a_id, user_b_id FROM matches` for both pairs →
   `user_a_id < user_b_id` holds for every row; exactly one `conversations`
   row per match with matching `match_id`. Confirms API-native creation, no
   manual insert anywhere.
6. **Idempotency:** replay the mutual-like trigger for one pair (reverse
   direction path) → **200** `matched:true`, **same** `match_id`;
   `SELECT COUNT(*)` of `matches` and `conversations` for that pair = 1; no
   409/500.
7. **Chat on the new conversation:** as A, `POST` a message to the new
   conversation → 2xx; `GET` chat conversation list → conversation present with
   correct other-user; as B, read it; then `POST` unmatch → 2xx; subsequent
   chat list reflects the existing unmatch contract.
8. **Notification not regressed:** `match_notify_stub` log line emitted exactly
   **once per new match** and **not** on the idempotent replay (step 6);
   notification domain endpoints unaffected.
9. **Phase-3 + chat + notification regression sweep:** smoke the 9 wired
   Phase-3 domains (auth, user, discovery, match, event, qr, coach,
   nutritionist/upgrade, notification) plus chat — each domain's primary
   happy-path endpoint returns its expected 2xx (no collateral breakage).
10. **Build gate:** `go build ./...` and `go vet ./...` exit 0 in the
    container build.

---

## Risks / open questions

- **Self-swipe / A == B (design.md:357-363):** out of scope. `orderUserPair`
  returns `(x, x)` which would violate `CHECK (a < b)`, but this path is not
  newly reachable (`HasSwiped`/`FindReverseSwipe` make a mutual self-match
  effectively unreachable). **Do NOT add new validation** unless @trace shows
  it reachable — keep the change minimal.
- **One extra SELECT per mutual like** (`FindMatch`). Negligible: mutual likes
  are rare vs swipes; query hits the existing `UNIQUE(user_a_id, user_b_id)`
  index (design.md:334-336). Accepted for idempotency/correctness.
- **`gorm.ErrRecordNotFound` comparison style:** `FindMatch` uses
  `err == gorm.ErrRecordNotFound` to match the established style of
  `FindReverseSwipe`/`GetBoost` in the **same file**, not `errors.Is`. Service-
  and adapter-level sentinel checks use `errors.Is` per design.md:469. This
  split is intentional (consistency within each layer); flagged for reviewer
  awareness, not a defect.
- **No pre-existing data backfill needed:** the CHECK has always rejected
  mis-ordered rows, so the table only ever held ordered rows
  (design.md:331-333).

---

## Handoff to Forge

Implement in the 3-step order above (steps 1a+1b together). Hard constraints:

- Ordering rule is fixed: `bytes.Compare` on the UUID's 16 bytes; smaller →
  `user_a_id`. Single `orderUserPair` call in `Swipe`.
- The `FindMatch` guard **must** query by the **ordered** pair and drive both
  dedupe and the idempotent 200 (skip `CreateMatch`/`CreateConversation`/
  `NotifyMatch` on the existing-match path).
- Do **not** reorder `NotifyMatch` args.
- BUG #3: empty feed `{"data":[]}` 200; tolerate **only**
  `discovery.ErrProfileNotFound` (via `errors.Is`) in `GetFeed`; the adapter
  maps **only** `user.ErrNotFound`; real errors still 500.
- Touch only `internal/discovery/service.go`,
  `internal/discovery/repository.go`, `cmd/api/main.go`. No `user`/`match`/
  `chat`/`handler.go`/`model.go`/migration/`httpx` edits. No new deps, no
  schema change, no refactor.
- `go build ./... && go vet ./...` exit 0 after each step. No unit tests —
  verification is the @trace docker+curl smoke checklist above.
