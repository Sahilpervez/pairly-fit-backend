# GAPS.md — Honest audit of weaknesses

> Ordered by severity, most important first. Each item: what, where, why it matters, and a
> fix scoped small enough to execute as a single task. Written 2026-07-07.
>
> **Status as of 2026-07-28: items 1–16 and 19–20 are all CLOSED.** Items 17 and 18 were
> never defects — they are informational entries recording accepted design and secrets
> hygiene, and they stay. Item 21 was opened during the 2026-07-28 sweep.
> Each closed item keeps its original description below the STATUS block, because the
> "why it mattered" is the part worth reading later.

## 1. Payment webhook accepts an EMPTY signature when the secret is unset — CRITICAL (security)

**STATUS: CLOSED (2026-07-27, Phase 9 batch 9.A/A1).** `subscription.Handler.webhook` now
verifies `HMAC-SHA256(raw body, SUBSCRIPTION_WEBHOOK_SECRET)` against the `X-Pairly-Signature`
header before any body is unmarshalled or the service is invoked. An unconfigured secret
fails closed with **503** (not the 401 this item originally suggested) — the correct
"retry later, don't re-authenticate" signal, since the caller is a payment provider, not a
user. A present-but-wrong signature is **400** (also not 401 — the request is malformed, not
an expired credential). See `docs/phase9-a-spec.md` §2 D1 for why 9.A introduces
`httpx.ServiceUnavailable`/`httpx.UnauthorizedCoded` instead of reusing `ErrInvalidSignature`'s
old 401 mapping, and §4 for the full acceptance criteria (including the exact GAPS #1
regression case: empty secret + empty header → 503, not 200).

Batch 9.A also closed two related, previously-uncatalogued gaps in the same pass: a
deleted/banned account could keep authenticating for the remaining life of its JWT (up to
15m) until the cache-backed revocation check in `internal/platform/authstatus` +
`middleware.RequireAuth` landed (A2); and a deleted user's photos, interests, workout
timings, push tokens, and profile row survived in Postgres and leaked through cross-user
reads (coach/nutritionist catalogs, public profile) until the cascade-purge in
`user.PGRepository.DeleteAccount` / `admin.PGRepository.DeleteUser` plus the `EXISTS`
read-path filters landed (A3). See `docs/phase9-a-spec.md` for the full design/decision
record of both.

**What (original, for history):** `subscription.Service.HandleWebhook` validated the
signature by constant-time comparing it against `cfg.FaceScan.HMACSecret` (yes — the
*face-scan* secret was reused as the payment webhook secret). `FACE_SCAN_HMAC_SECRET` is
optional with default `""`. If unset, a request with `"signature": ""` passed validation and
could set any user to any tier (`plus`/`gold`) via the public, un-rate-limited
`POST /api/v1/subscriptions/webhook`.
**Where:** `internal/subscription/handler.go` (`verifyWebhookSignature`, `webhook`),
`internal/subscription/service.go` (`HandleWebhook`, now signature-agnostic), route
registered public in `cmd/api/main.go` `wireRoutes`.
**Why it mattered:** Free premium for anyone who found the endpoint; also the old signature
was a raw shared-secret compare, not an HMAC of the body, so it was replayable by design.

## 2. `POST /events/:id` cancel is a silent no-op — HIGH (correctness)

**STATUS: CLOSED (2026-07-28, Phase 9 batch 9.B/B3).** `EventRepository.UpdateEventStatus`
was added (host-check inside the repo, single round trip); `CancelEvent` now writes
`domain.EventStatusCancelled`, and `JoinEvent`/`CreateMeetup` reject a non-open event with
`ErrEventCancelled`. Regression test `TestCancelEvent_WritesStatusCancelled` asserts the
status write. Original description retained below.

**What:** `event.Service.CancelEvent` fetches the event, checks the caller is the host,
then `return nil` — it never sets `status='cancelled'` or persists anything. The API
returns success and nothing happens.
**Where:** `internal/event/service.go:158-170`.
**Why it matters:** Hosts believe events are cancelled; participants still see them open.
**Fix (single task):** Add `UpdateEventStatus(ctx, eventID, status)` to `EventRepository`
(+ GORM impl), call it with `domain.EventStatusCancelled` in `CancelEvent`, and add a
service test with a fake repo asserting the status write.

## 3. `JWT_REFRESH_PEPPER` is required config but never used — HIGH (security/consistency)

**STATUS: CLOSED (2026-07-28).** Took option (a), not the smaller (b): refresh-token
hashes are now `HMAC-SHA256(JWT_REFRESH_PEPPER, raw_token)` via `auth.HashRefreshToken`,
used by `GenerateRefreshToken`, `RefreshToken` and `Logout`. Rotating the pepper now does
what the config always claimed. `sha256Hash` stays for the email-OTP hashes, which are a
different thing. **Migration note: every refresh token already in the database stops
matching** — one forced re-login per live session, no dual-read fallback on purpose.
Covered by `internal/auth/jwt_test.go`.

**What:** Config hard-fails at boot without `JWT_REFRESH_PEPPER`, but refresh tokens are
hashed with plain unsalted SHA-256 (`GenerateRefreshToken`, `sha256Hash`) — the pepper is
never mixed in. A DB leak lets an attacker use stolen hashes only if they also had raws
(SHA-256 of a 256-bit random token is fine cryptographically), but the config lies about
the security property, and rotating the "pepper" does nothing.
**Where:** `internal/auth/jwt.go` (`GenerateRefreshToken`), `internal/auth/service.go`
(`sha256Hash` usage in `RefreshToken`/`Logout`), `internal/config/config.go:134`.
**Why it matters:** Misleading security posture; future maintainers will assume peppering
exists. Changing the hash later invalidates all sessions, so decide now.
**Fix (single task):** Either (a) actually pepper: `sha256(raw + pepper)` in both hash
sites behind a helper in `auth`, with a migration note that existing tokens are
invalidated; or (b) remove the required-check and the config field with a comment
explaining SHA-256 of high-entropy tokens needs no pepper. (b) is smaller and honest.

## 4. Access-token TTL hardcoded to 15m; config and response disagree — HIGH (correctness)

**STATUS: CLOSED (2026-07-28).** `JWTService` stores `accessTTL` from
`cfg.JWT.AccessTTL` (falling back to 15m only when the config value is zero, which is
reachable only from a zero-valued test config) and `SignAccessToken` uses it, so the
signed `exp` and the advertised `expires_in` cannot drift apart again.
`TestSignAccessToken_UsesConfiguredTTL` asserts `exp-iat == 3600` at TTL=1h.

**What:** `SignAccessToken` hardcodes `now.Add(15 * time.Minute)`, but every
`AuthResponse.ExpiresIn` reports `cfg.JWT.AccessTTL` (the local `.env` sets 30m). Clients
told 1800s hold tokens that die at 900s.
**Where:** `internal/auth/jwt.go:45`; consumers in `internal/auth/service.go`.
**Why it matters:** Random 401s halfway through the advertised token lifetime.
**Fix (single task):** Store `accessTTL time.Duration` on `JWTService` (from
`cfg.JWT.AccessTTL` in `NewJWTService`) and use it in `SignAccessToken`. Add a test that a
token minted with TTL=1h has `exp-iat == 3600`.

## 5. JWT `tier` claim is always `"free"` — HIGH (correctness, dormant feature)

**STATUS: CLOSED (2026-07-28) by deletion, the safer of the two options.** The `tier`
claim is gone from `auth.Claims`, `SignAccessToken` no longer takes a tier argument,
`TokenVerifier.VerifyToken` no longer returns one, and `middleware.PremiumTierKey` is
deleted — there is nothing left to accidentally trust. Premium is resolved live via
`subscription.Service.IsPremium` (and `discoveryUserAdapter` already enriches
`IsPremium` from it). `TestVerifyToken_NoTierClaimEmitted` asserts the raw claim set has
no `tier` key. Wiring the real tier was considered and rejected in Phase 9 (decision D3):
it adds an uncached Postgres read to every login/refresh to fix a claim that stays
advisory, since the server cannot force a client to re-mint.

**What:** Every `SignAccessToken` call site passes `string(domain.TierFree)` regardless of
the user's real subscription. `middleware.PremiumTierKey` is set from this dead claim.
Premium checks work only because services re-query `subscription.Service.IsPremium`.
**Where:** `internal/auth/service.go` (3 call sites), `internal/auth/jwt.go`,
`internal/middleware/auth.go`.
**Why it matters:** Anyone who trusts `PremiumTierKey` from the context introduces a bug
that testing with free accounts won't catch.
**Fix (single task):** Either wire the real tier (auth.Service needs a consumer-local
`TierLookup` interface satisfied by subscription.Service via an adapter in `main.go`), or —
smaller — delete the `tier` claim and `PremiumTierKey` entirely and document that premium
is always resolved live. Deleting is safer; nothing reads it today.

## 6. Swipe flow: non-atomic duplicate check and quota-before-write ordering — MEDIUM (concurrency)

**STATUS: CLOSED (2026-07-28)** with the "smallest correct version" from the fix note.
`UNIQUE(swiper_id, target_id)` already existed (`migrations/000005`), so no migration was
needed; `PGRepository.RecordSwipe` now translates pg `23505` to `ErrAlreadySwiped`
(same `pgconn.PgError` pattern as `booking.PGRepository.CreateFeedback`), which the
handler already maps to 409. The ordering is deliberately unchanged: the loser of a
double-tap race burns one quota unit, which is accepted; a duplicate swipe row is not.

**What:** `discovery.Service.Swipe` does `HasSwiped` (read) → `TryConsumeQuota` (consumes)
→ `RecordSwipe` (write). Two concurrent identical swipes can both pass `HasSwiped` and
both consume quota; if `RecordSwipe` has a unique constraint one request errors *after*
quota was burned; if it doesn't, you get duplicate swipe rows. Also any `RecordSwipe`
failure wastes a quota unit (Valkey + PG already incremented).
**Where:** `internal/discovery/service.go:328-357`.
**Why it matters:** Quota is the paywall; users double-tapping the like button are the
common case, not the edge case.
**Fix (single task):** Verify/add a UNIQUE(swiper_id, target_id) constraint in a new
migration, translate the pq unique-violation in `RecordSwipe` to `ErrAlreadySwiped`, and
move `RecordSwipe` *before* quota consumption is committed OR decrement/compensate on
unique-violation. Smallest correct version: keep order, but on unique-violation return
`ErrAlreadySwiped` without treating it as 500 (quota loss of 1 on a race is acceptable,
duplicate rows are not).

## 7. Zero tests on several user-facing domains — MEDIUM (test coverage)

**STATUS: CLOSED (2026-07-28).** (a) `.github/workflows/go-ci.yml` runs `go build`,
`go vet`, `go test ./... -race`, a gofmt check scoped to changed files, and
`golangci-lint` on every push to main/master and every PR. No database service is
provisioned — the suite is hermetic (hand-rolled fakes only). The 24 pre-existing lint
findings were fixed so CI is green on arrival rather than red-on-day-one. (b) `event` and
`qr` gained tests in Phase 9 batch 9.B; `moderation`, `upgrade` and `platform/geo` gained
service tests here. `storage` and `push` picked up tests in earlier phases.
Remaining test-free packages are `internal/server`, `internal/platform/{db,logger,validator}`
and the `cmd/` mains — thin wiring, where a real-Postgres integration job would be worth
more than unit tests.

**What:** No `_test.go` at all in: `internal/event`, `internal/qr`, `internal/moderation`,
`internal/upgrade`, `internal/storage`, `internal/push`, `internal/server`,
`internal/config`. Handlers are untested in nearly every package (tests concentrate on
services + caching). The gap 2 bug (CancelEvent no-op) survived precisely because event
has no tests. Also there is **no Go CI at all** — `.github/workflows/` only contains the
Supabase migration workflow; `make test`/`make lint` never run automatically.
**Where:** see package list; `.github/workflows/supabase-migrate.yml`.
**Why it matters:** Regressions ship silently; the repo's own workflow docs claim
"small, testable changes".
**Fix (single task each):** (a) Add `.github/workflows/go-ci.yml` running
`go build ./...`, `go test ./... -race`, `golangci-lint run` on PR — half a day, highest
leverage. (b) Then add table-driven service tests for `event` (cancel, join, meetup) and
`qr` (verify paths) using hand-rolled fake repos like `internal/booking/service_test.go`
does.

## 8. `GET /qr/:id/image` returns raw token bytes labeled as a PNG — MEDIUM (correctness)

**STATUS: CLOSED (2026-07-28, Phase 9 batch 9.B/B7).** The endpoint now returns JSON
`{qr_token, qr_expires_at}` with `Content-Type: application/json` (via `GetQRPayload` →
`QRTokenResponse`); the `X-QR-Token` response header is kept because the shipped mobile
client binds to it. No QR-encoding library was added — the client renders the QR. Swagger
annotation updated. Original description retained below.

**What:** `qr.Service.GetQRImage` is documented "returns QR PNG bytes" but returns
`[]byte(m.QRToken)` — the hex token string, not an image. No QR encoding library is in
`go.mod`.
**Where:** `internal/qr/service.go:32-45`.
**Why it matters:** Mobile either renders the QR client-side (then the endpoint is
misleading dead weight) or expects a PNG and breaks.
**Fix (single task):** Decide with the mobile contract: either rename to `GetQRToken` and
fix the handler content-type to JSON, or add `github.com/skip2/go-qrcode` and return real
PNG bytes. Update the swagger annotation either way.

## 9. Wildcard CORS with `Authorization` allowed — MEDIUM (security)

**STATUS: CLOSED (2026-07-28).** `CORS_ALLOWED_ORIGINS` (comma-separated) is parsed
into `cfg.App.AllowedOrigins` and `middleware.CORS` takes the list: `*` keeps the
wildcard, otherwise the request `Origin` is echoed only on an exact match (with
`Vary: Origin`), and an unlisted origin gets no `Access-Control-Allow-Origin` at all.
The var is **optional in development** (defaults to `["*"]`) and **required for every
other `APP_ENV`** — boot fails rather than silently handing out the wildcard. Covered by
`internal/middleware/cors_test.go` and `internal/config/config_test.go`.

**What:** `Access-Control-Allow-Origin: *` on every response, with Authorization in
allowed headers.
**Where:** `internal/middleware/cors.go`.
**Why it matters:** Mobile apps don't care, but any browser-based consumer (admin panel,
Swagger on a public tunnel) gets zero origin protection. Bearer-token auth (not cookies)
limits practical CSRF, so this is medium, not high.
**Fix (single task):** Add `CORS_ALLOWED_ORIGINS` (comma-separated) to config, default
`*` in development, echo-match specific origins otherwise.

## 10. Duplicated meetup/QR logic between `event` and `qr` packages — LOW-MEDIUM (tech debt)

**STATUS: CLOSED (2026-07-28).** `internal/qr` is now the sole owner of the meetups
table. It gained `CreateMeetup` (host + cancelled-event checks + token minting) and
`GetMeetupForAttendee`; `internal/event` lost its `Meetup` model, its five meetup repo
methods, its duplicate `ErrMeetupNotFound`/`ErrQRExpired`/`ErrAlreadyVerified` sentinels
and its copy of the HMAC helper, and now reaches meetups through the consumer-local
`event.MeetupService` interface satisfied by `eventMeetupAdapter` in `cmd/api/main.go`
(rule #1 preserved). `internal/platform/httpx/parity_test.go` — which existed only to
keep the duplicated sentinels in agreement — was deleted along with the duplication.

The "HMAC is security theater" part was fixed too, since after the merge there was
exactly one place to fix it: the token is now `<nonce>.<mac>` where
`mac = HMAC-SHA256(secret, event:attendee:expiry:nonce)`, and `VerifyQR` re-derives the
MAC from the stored row before accepting a scan. That makes `QR_HMAC_SECRET`
load-bearing (a token only redeems for the triple it was issued for) and makes every
issued token unique — the old derivation was deterministic, so re-issuing a meetup with
the same expiry produced a byte-identical token that collided with the unique index on
`meetups.qr_token`.

**What:** `event` and `qr` both define `ErrMeetupNotFound`, `ErrQRExpired`,
`ErrAlreadyVerified`, meetup creation/verification, and each has its own HMAC token
helper. Two sources of truth for the same table.
**Where:** `internal/event/service.go` (CreateMeetup, generateQRToken),
`internal/qr/service.go`.
**Why it matters:** A fix in one (e.g. token format) silently misses the other; the HMAC
token is never actually re-verified against the secret on the verify path (lookup is by
token string equality), so the HMAC is security theater in both.
**Fix (single task):** Move meetup creation + verification into `qr` only; have `event`
delegate through a consumer-local interface (pattern already used everywhere). Delete the
duplicated errors/helpers.

## 11. `ActivateBoost` misuses `ErrNoActiveBoost` and hardcodes rules — LOW (correctness/UX)

**STATUS: CLOSED (2026-07-28)** for the inverted semantics: `ErrBoostAlreadyActive`
exists and `ActivateBoost` returns it; `ErrNoActiveBoost` is now only the status-path
error. The handler maps them to distinct codes (`boost_already_active` 409,
`premium_required` 403). The hardcoded 15/30-minute durations and the absence of
boost quota/payment are **left as-is** — that is product configuration, not a defect,
and belongs with the monetization work.

**What:** When a boost already exists, `ActivateBoost` returns `ErrNoActiveBoost` ("no
active boost") — inverted semantics. Boost durations (15/30 min) and kinds are hardcoded;
no quota/payment attached to boosts.
**Where:** `internal/discovery/service.go:419-449`.
**Fix (single task):** Add `ErrBoostAlreadyActive` and return it; keep `ErrNoActiveBoost`
for the status path. Map both in the handler.

## 12. `WhoLikedMe` is a stub returning `nil` — LOW (half-finished work)

**STATUS: CLOSED (2026-07-28).** Implemented rather than removed. New repo method
`ListLikedBy` returns the profiles of users who liked/superliked the viewer and whom the
viewer has not swiped on yet — existing matches fall out by construction, since a match
requires a reciprocal swipe. Gated on `viewer.IsPremium`: a free viewer gets
`ErrPremiumRequired` → 403 `premium_required`, not an empty list, so the client shows
the upsell instead of "nobody likes you". Capped at 50.

**What:** Premium feature returns an empty list with no premium gate and no
implementation; comment says "Stub".
**Where:** `internal/discovery/service.go:456-460`.
**Fix (single task):** Implement the query (reverse likes not yet matched, gated on
`IsPremium`) or remove the route until it exists, so mobile doesn't build against a lie.

## 13. Silent config fallbacks on malformed int/bool env values — LOW (operability)

**STATUS: CLOSED (2026-07-28)** with the stronger of the two options: the int/bool
helpers now hard-fail boot like the duration vars, instead of only warning. They are
methods on an `envErrs` collector, so a misconfigured deploy sees **every** bad value at
once rather than fixing them one boot at a time. An unset var still takes its default —
only a present-but-unparseable value fails.

**What:** `getIntEnv`/`getBoolEnv` swallow parse errors and silently use defaults
(`FREE_SWIPES_PER_DAY=twenty` → 20 with no warning), while every duration var hard-fails.
Inconsistent and can mask misconfig in production.
**Where:** `internal/config/config.go:303-325`.
**Fix (single task):** Return an error from both helpers (matching duration handling) or
at minimum `slog.Warn` on parse failure.

## 14. In-memory rate limiter goroutine leaks tickers; per-instance state — LOW

**STATUS: CLOSED (2026-07-28).** `cleanup` uses `time.NewTicker` + `defer
ticker.Stop()` and selects on a `stop` channel; `rateLimiter.Stop()` (idempotent via
`sync.Once`) ends it. The production limiter is still a process-lifetime singleton that
never stops — that is fine and intended; what is fixed is that stopping is now *possible*,
so tests constructing many limiters no longer leak one goroutine each. The per-instance
in-memory fallback is unchanged (accepted design, as noted).

**What:** `newRateLimiter` starts a `time.Tick` cleanup goroutine that can never stop
(fine for the singleton, a leak in tests that construct many). The in-memory fallback is
also per-instance, so with N replicas the effective public-auth limit is N× when Valkey is
down (documented trade-off, but worth knowing).
**Where:** `internal/middleware/rate_limit.go:24-59`.
**Fix (single task):** Use `time.NewTicker` + a `stop` channel; accept the per-instance
fallback as designed.

## 15. Dead code / leftovers — LOW (hygiene)

**STATUS: CLOSED (2026-07-28)** — all five items resolved.

- ~~`internal/chat/` — empty directory; delete it.~~ **Done** (removed in an earlier phase).
- ~~`discovery.PGRepository.GetDailyQuota` / `IncrementSwipes` — dead.~~ **Done**: both are
  gone from the `DiscoveryRepository` interface *and* from `PGRepository`. Production
  quota has always come from `discoveryQuotaAdapter` (Valkey Lua + PG write-through in
  `internal/subscription`), which is unaffected.
- ~~`internal/storage/supabase.go` `PresignedUpload` uses GET…~~ **Already fixed** before
  this pass — it is POST with the `/storage/v1` prefix handling, matching
  `internal/supabase/client.go CreatePresignedUploadURL`. This entry was stale. (It does
  drop the returned `token`, which is harmless: Supabase embeds the token in the signed
  URL it returns.)
- ~~`config.Supabase.AnonKey`, `OAuth Apple team/key/private-key` loaded but unused.~~
  **Done**: all four config fields and their `getEnv` calls are deleted, and
  `VerifyAppleToken` no longer takes the three parameters it ignored. `.env.example`
  documents why (Apple verification is JWKS-only; those values are only needed for
  server-to-server token revocation, which this API does not do).
- ~~`PLAN.md` at repo root is materially out of date.~~ **Done**: moved to
  `docs/history/PLAN.md`; the two `MEMORY.md` links were repointed.

## 16. Login updates `last_seen_at` via a full-row `UpdateUser` — LOW (fragility)

**STATUS: CLOSED (2026-07-28).** `AuthRepository.TouchLastSeen(ctx, userID)` does a
single-column `UPDATE ... SET last_seen_at = NOW()`, and `Login` calls it instead of
mutating a stale `User` and `Save()`-ing the whole row back.
`TestLogin_TouchesLastSeenWithoutFullRowWrite` asserts `UpdateUser` is not called.

**What:** `Login` mutates one field then writes the whole user row back; any concurrent
change (e.g. admin ban between read and write) is clobbered.
**Where:** `internal/auth/service.go:168-172`.
**Fix (single task):** Add `TouchLastSeen(ctx, userID)` doing a single-column UPDATE.

## 17. Feed cache is not invalidated on swipe — INFORMATIONAL (accepted design)

Swiped/matched users can reappear in the feed for up to `CACHE_TTL_FEED` (45s) because
swipes don't `Del` the feed keys (they're per-viewer+params hash, so they can't cheaply).
This is an accepted trade-off from the caching design docs — do not "fix" it by
invalidating on every swipe without reading `docs/caching-valkey-design.md` first.

## 18. Secrets hygiene notes — INFORMATIONAL

`.env` and `secrets/` are correctly gitignored (verified via `git ls-files`); only
`.env.example` is tracked. But: the real `.env` currently holds production-looking
Supabase URLs/keys next to dev Postgres creds, `docker-compose.yml` hardcodes dev DB
credentials (fine for dev, don't reuse in prod), and the Supabase project ref
(`zhuqlquisogwhnlpnrwx`) appears in the CI workflow comment. None of this is exploitable
alone; just don't let the pattern drift into staging/production compose files.

## 19. `internal/user/model.go` `TableName()` overrides point at tables that don't exist — MEDIUM (correctness)

**STATUS: CLOSED (2026-07-28)** by renaming the Go side, as the fix note recommended:
`Photo` → `photos`, `WorkoutTiming` → `workout_timings`, `FitnessGoal` → `fitness_goals`.
The three hardcoded `.Table("user_...")` calls in `internal/user/repository.go`
(`GetWorkoutTimings`, `GetFitnessGoals`, and the workout-timings write path) were fixed
in the same pass. `internal/user/model_test.go` now parses every
`migrations/*.up.sql` `CREATE TABLE` and asserts each `TableName()` names one that
exists, so this cannot silently regress.

**What:** `Photo.TableName()` returns `"user_photos"`, `WorkoutTiming.TableName()` returns
`"user_workout_timings"`, and `FitnessGoal.TableName()` returns `"user_fitness_goals"`. None
of these tables exist — verified against every `migrations/*.up.sql` `CREATE TABLE`
statement (`Grep -n "CREATE TABLE"`). The real tables are `photos`, `workout_timings`, and
`fitness_goals`. Every GORM call routed through these three models
(`user.PGRepository.{GetPhotos,AddPhoto,DeletePhoto,ReorderPhotos}`, `{Set,Get}WorkoutTimings`,
`{Set,Get}FitnessGoals` — note `GetWorkoutTimings`/`GetFitnessGoals` also hardcode the same
wrong table name directly via `.Table(...)`) would fail against a real Postgres instance with
a "relation does not exist" error.
**Where:** `internal/user/model.go` (`Photo.TableName`, `WorkoutTiming.TableName`,
`FitnessGoal.TableName`); consumers in `internal/user/repository.go`.
**Why it matters:** This went undetected because this codebase's unit tests use hand-rolled
fake repos that never touch real SQL (see item #7's "no Go CI" gap for the direct cause).
Discovered during Phase 9 batch 9.A spec-writing (`docs/phase9-a-spec.md` §2 D2 / §6 R1)
while verifying the correct raw-SQL table names for the account-deletion cascade purge —
9.A's purge SQL uses the *real* table names directly and is unaffected, but the bug itself
was explicitly **out of scope for 9.A** (unrelated to the batch's three security items) and
is not fixed here.
**Fix (single task):** Decide whether to rename the Go-side `TableName()` overrides (cheap,
no migration, changes what every future GORM call targets) or add a migration renaming the
tables to match (expensive, meaningless churn just to agree with a bug). Renaming the Go side
is almost certainly correct — add a unit test asserting `TableName()` matches a real
migration-created table name, and/or add the "no Go CI" fix from #7 so a real-Postgres smoke
test would have caught this originally.

## 20. Chat-push `Data["kind"]` is the Supabase message subtype, not the notification kind — LOW (correctness, no live consumer)

**STATUS: CLOSED (2026-07-28).** `Data["kind"]` is now
`string(domain.NotifMessage)` (`"message"`), restoring the C2 invariant for chat
pushes; the Supabase message subtype moved to `Data["message_kind"]` so no information
is lost, mirroring the `booking_kind` precedent. Pinned by
`TestHandleWebhook_DataKindIsNotificationKind`.

**What:** The C2 push-payload invariant (every push's `Data["kind"]` must equal the
`NotificationKind` const, e.g. `"match"`, `"booking_new"`) is violated by chat pushes:
`notification.Service.HandleNewMessageWebhook` sets `"kind": payload.Kind`, where
`payload.Kind` is `SupabaseMessageWebhookPayload.Kind` — the Supabase message subtype
(`"text"`, `"image"`, etc.), not the notification kind `"message"`.
**Where:** `internal/notification/service.go` (`HandleNewMessageWebhook`'s `Data` map inside
the `SendToTokens` call, in the C1/C2 dispatch block).
**Why it matters:** Currently nothing is broken — mobile's push router for chat messages
routes off `data.conversation_id`, never `data.kind` (confirmed against
`docs/mobile-team-requirements/phase7-push.md`). But any future consumer that starts
branching on `data.kind` expecting `"message"` for chat pushes will silently get the wrong
value instead. Discovered during Phase 9 batch 9.C spec-writing (`docs/phase9-c-spec.md`
§2 D5) while formalizing the C2 invariant; explicitly out of scope for 9.C (C1's brief was
the `deeplink` string only) and not fixed there.
**Fix (single task):** Change the `Data` map's `"kind"` value to the literal
`string(domain.NotifMessage)` (`"message"`), and rename the existing Supabase-subtype value
to a differently-named key (e.g. `"message_kind"`) so no information is lost — mirrors the
`booking_kind` rename precedent from 9.C/D4. Add a `webhook_test.go` assertion pinning
`Data["kind"] == "message"`.

## 21. `internal/upgrade` imports `internal/auth` — MEDIUM (architecture, rule #1 violation)

**What:** `internal/upgrade/service.go` imports `github.com/pairly/fit-backend/internal/auth`
and threads `*auth.User` through its own `UserRepository` interface
(`FindByID(...) (*auth.User, error)`, `Update(ctx, *auth.User)`). That is a direct
`internal/<domain>` → `internal/<domain>` import, which CLAUDE.md rule #1 forbids
outright. It is the only one left in the tree: an audit of every `internal/*` package on
2026-07-28 found that all other cross-package imports target shared infrastructure
(`platform/*`, `domain`, `config`, `email`, `outbox`, `push`, `storage`, `supabase`,
`middleware`), which is the sanctioned pattern.
**Where:** `internal/upgrade/service.go` (import block, `UserRepository`,
`executeApproval`); the concrete implementation is wired in `cmd/api/main.go`.
**Why it matters:** It is the exact coupling the rule exists to prevent — `upgrade` now
depends on auth's storage model, so an `auth.User` field change can break a package that
has nothing to do with authentication, and it is the seed of an import cycle if `auth`
ever needs anything from `upgrade`. It also sets a precedent that makes the rule
unenforceable by example.
**Why it is only medium:** nothing is *broken* today, and the blast radius is one
package.
**Fix (single task):** Give `upgrade` a local projection of the two fields it actually
uses (the user ID and the role) — e.g. `type UpgradeUser struct { ID uuid.UUID; Role
string }` — restate `UserRepository` in terms of it, and satisfy the interface with an
`upgradeUserAdapter` in `cmd/api/main.go`, exactly as `discoveryUserAdapter`,
`bookingUserAdapter` and `eventMeetupAdapter` already do. `internal/upgrade` has service
tests as of 2026-07-28, so the refactor is verifiable.
