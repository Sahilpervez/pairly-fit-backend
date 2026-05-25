---
name: phase4-resume-state
description: Self-contained resume point for Phase 4 — read this FIRST if continuing in a fresh session/model
metadata:
  type: project
---

# RESUME HERE — Phase 4, pairly.fit backend

**Fresh model/session: read this file + `memory/project_pairlyfit.md` + `memory/feedback_operating_protocol.md` + `memory/feedback_subagents.md` + `docs/phase4-plan.md`. That is enough to continue with zero prior conversation context.** This file is the recovery path for the `400 Invalid signature in thinking block` model-switch error: if it occurs, start a fresh chat and resume from here.

Working dir: `/home/sahilpervez/Desktop/work/pairly-fit-backend`. Module `github.com/pairly/fit-backend`. Go 1.26 host. Gin + GORM + Postgres + Supabase + JWT(HS256) + FCM + swaggo + Docker. Not a git repo; all changes live on disk, nothing committed.

## Progress (2026-05-24)

| Phase | Status |
|---|---|
| Phase 3 (9 domains wired) | ✅ COMPLETE & docker-verified |
| 4.1 notification | ✅ COMPLETE & verified |
| 4.2 chat | ✅ COMPLETE & verified (upload e2e env-blocked: no `pairly-fit-media` Supabase bucket — not a code defect) |
| 4.2b discovery bugs #3+#4 | ✅ COMPLETE & verified |
| 4.3 subscription | ✅ COMPLETE & verified |
| 4.4 booking | ✅ COMPLETE & verified (2026-05-17). `HasConfirmedDietPlanAccess` on `booking.PGRepository` satisfies `nutritionist.BookingAccessChecker` (the 4.5 seam). Docs `docs/phase4.4-booking-{design,spec}.md`. |
| 4.5 nutritionist | ✅ COMPLETE & verified. Docs `docs/phase4.5-nutritionist-{design,spec}.md`. |
| 4.6 admin | ✅ COMPLETE & verified (2026-05-18). 5 routes, 403 via existing `RequireRole(admin)` group. Docs `docs/phase4.6-admin-{design,spec}.md`. |
| 4.7 swagger sweep + adapter swap | ✅ COMPLETE & verified (2026-05-18). `matchNotifierAdapter` now lives (calls `notif.Notify(...,domain.NotifMatch,...)`); 60+ phantom httpx refs fixed; nutritionist handler got 8 missing swagger blocks; `docs/{docs.go,swagger.json,swagger.yaml}` regenerated (55 paths). |
| **Post-4.7 auth-OTP** (NEW 2026-05-23/24) | **✅ COMPLETE & docker-verified by @trace 2026-05-24** — see section below. |

`go build ./...` ✅, `go vet ./...` ✅, `go test ./...` ✅ (fresh, count=1: email 0.007s, auth 0.027s), `go mod tidy` stable. Docker boot 12/12 migrations applied; tear-down preserves `pg_data`.

## NEXT ACTION (2026-05-24, post-trace)
**Await user direction.** The auth-OTP feature is verified end-to-end and the two flagged risks are addressed (R1 documented, R2 hardened with operator checklist). No new defects. Nothing else queued.

## Discovery feed algorithm — IMPLEMENTED & docker-verified (2026-05-24, user request: "never empty, distance-tolerant")
Previously `internal/discovery/service.go` `getBoostedUserIDs` + `buildFeedCards` were stubs returning empty; `GET /api/v1/discovery/feed` returned `[]` for every user. Now:

**repository.go** — added `ListCandidates(ctx, viewerID, CandidateQuery)` + `GetActiveBoostedUserIDs(ctx)` (also added to the `DiscoveryRepository` interface; `discoveryQuotaAdapter` satisfies via embedded `*PGRepository` → no main.go change). Single SQL: `profiles p JOIN users u LEFT JOIN LATERAL primary photo`. Hard safety filters (NEVER relaxed): `u.is_banned=false AND u.deleted_at IS NULL AND p.is_discoverable=true AND p.onboarding_completed=true AND p.user_id <> viewer AND p.user_id NOT IN swipes(swiper=viewer)`. Optional via `CandidateQuery`: geohash `ANY(?)` (`pq.Array`), birthdate window for min/max age, women-only (`p.women_only_mode=true AND u.verified_gender='female'`). Order: `u.last_seen_at DESC NULLS LAST, p.created_at DESC`.

**service.go** — `buildFeedCards` now does a **3-tier fallback** to guarantee never-empty when any discoverable user exists:
- T1 local: 9-cell geohash neighborhood + caller filters
- T2 global: drop geohash, keep caller filters
- T3 floor: drop caller filters too (only safety filters remain)

Boosted users get a stable Go-side promotion to the front. Haversine `distance_km` when both sides have lat/lng (else 0). `GetFeed` no longer early-returns empty for profile-less viewers — it synthesizes `UserProfile{ID:viewerID}` and lets T3 fall through. `getBoostedUserIDs` and the `boosts` query are now real. Removed unused `filterWomenOnly` (logic moved into SQL); `calcAge` now actually used.

**Verified scenarios:** (a) no-profile viewer → 2 cards via T3; (b) London viewer w/ only LA candidates → 2 cards via T2 with `distance_km=8755` (correct great-circle); (c) `?min_age=99&max_age=99` → 2 cards via T3; (d) self/banned/already-swiped all correctly excluded; 0 panics, build/vet 0.

**Known follow-ups (out of scope of this fix):**
- `DiscoveryCard.Interests` always `[]` — needs a `user_interests` join when the table is populated.
- Handler accepts `?radius_km` and `?cursor` but the new algorithm ignores them (geohash neighbors already encode the local radius; cursor pagination not yet implemented).

## Trace verification — auth-OTP (2026-05-24)
Punch list (all PASS unless noted):
- Docker boot: clean build, all containers healthy, `schema_migrations` at version 12 (000001–000012 applied on first start).
- `POST /auth/email/otp/request`: unknown email → 200 `{}` no log (T3), existing → 200 + stub log line `email otp (stub) to=... code=NNNNNN` (T2), already-`is_email_verified` → 200 no log no new row (T12), bad body → 400 (T4), missing email → 422 (T5), invalid email → 422 (T6).
- `POST /auth/email/otp/verify`: wrong code → 400 + `attempts++` (T7), hits MaxAttempts=5 cap, attempt 6 returns 400 *without* incrementing (DB shows attempts=5 — early-return path), correct code after cap → still 400 (T9), bad body → 400, missing code → 422, unknown email → 400 (T7e), correct code → 200 with tokens + `email_otps.consumed_at` set + `users.is_email_verified=t` (T11), re-request → prior OTP consumed + new row attempts=0 (T10).
- `POST /auth/phone/firebase`: empty `id_token` → 422 (T13), malformed JSON → 401 (T14), empty `phone_number` → 400 (T15), new phone → creates phone-only user (`email IS NULL`, `phone_verified=t`, `phone_verified_at` set, role=user), returns 200 + `user.email:""` (T16), repeat phone → finds existing, same `user.id`, no new row (T17, count=1).
- Email-pointer cascade no-regressions: existing signup → 201 (T18), login → 200 (T19), `/auth/me` with phone-only token → 200 with `email:""` (T20b), admin `/admin/users` list with NULL-email row present → 200, NULL renders as `""` via GORM scan (T21, 53 rows).
- `go test ./...` (count=1): PASS.
- Stub-gating: `StubFirebaseVerifier.Verify` checks `os.Getenv("APP_ENV") != "development"` and errors out — code path read-verified (`internal/auth/firebase.go:64`).

### R1 — SMTP goroutine leak: DOCUMENTED, no code fix
- Confirmed scope: leak is bounded by stdlib `net.Dial` + OS TCP connect timeout (~75s default on Linux, up to a few minutes under retries). Worst-case lifetime: minutes, not unbounded.
- A one-line fix is not possible: `net/smtp.SendMail` is not context-aware and cannot be hooked without reimplementing the full SMTP handshake (Hello/StartTLS/Auth/Mail/Rcpt/Data/Quit) over `net.DialContext`. Rejected per spec §risks (low-volume OTP path, anti-enumeration + 10/min IP rate-limit upstream).
- Action taken: expanded the comment block above `(*SMTPEmailer).SendOTP` (`internal/email/email.go`) documenting the bounded leak, the volume context, and the explicit reason the context-aware rewrite was rejected. Future maintainers will see the trade-off without re-deriving it.

### R2 — Down-migration data loss: CONFIRMED + HARDENED
- Failure mode reproduced live: with one phone-only user (email IS NULL) present, running the 000012 down SQL inside a `BEGIN ... ROLLBACK` fails at `ALTER TABLE users ALTER COLUMN email SET NOT NULL` with `ERROR: column "email" of relation "users" contains null values`. Statements before that point (table/index drops) succeed and would commit absent the failure-stop — the SQL is *not* fully transactional under golang-migrate's runner (it applies statement-by-statement), so a partial-failure dirty state is a real concern.
- Action taken: added a prominent `ROLLBACK CAVEAT` comment block at the top of `migrations/000012_add_phone_and_email_otp.down.sql` with: (a) the exact error text, (b) an audit query to find affected rows, (c) two remediation options with their trade-offs (`DELETE` = hard discard incl. cascading rows, `UPDATE ... 'disabled-'||id||'@invalid'` = quarantine but preserve), (d) a note that duplicate non-NULL emails would also fail the UNIQUE constraint. Verified the recommended UPDATE clears the offending row (T-R2-verify, `UPDATE 1` then `count=0`). The migration itself remains non-destructive — operator must explicitly run the cleanup.

### Files touched by trace (uncommitted, like everything in this branch)
- `internal/email/email.go` — expanded R1 risk comment (no code change).
- `migrations/000012_add_phone_and_email_otp.down.sql` — added R2 operator checklist comment (no SQL change).
- `docs/{docs.go,swagger.json,swagger.yaml}` — regenerated with `swag init -g cmd/api/main.go --output docs --parseDependency --parseInternal` (the bare `swag init` form failed on `notification.NotificationResponse`'s `json.RawMessage` — pre-existing parse-depth limitation unrelated to OTP work). Confirmed `/api/v1/auth/email/otp/{request,verify}` and `/api/v1/auth/phone/firebase` present in swagger.json.

### Observations worth flagging but NOT defects
- `/api/v1/profile/me` returns 404 for a brand-new phone-only user. This is correct — `profile` is a separate domain that requires onboarding; the auth user record exists, but no `profile` row does yet. Confirmed via `/api/v1/auth/me` which returns 200 with `email:""`.
- The 10/min in-memory auth rate-limit is shared across all the new endpoints (they're on `authPublic`). Mass-attempting verify will hit 429 before MaxAttempts; this is the intended belt-and-braces behavior.

## POST-4.7 AUTH-OTP FEATURE — current state

Added 2026-05-23 atop the "Phase 4 complete" baseline. Two new auth flows for the mobile client: backend-generated email OTP + Firebase phone (verify client ID token, find-or-create phone-keyed user). No prior flow (signup/login/refresh/oauth/face-scan) changes behavior.

**Docs (approved):**
- `docs/auth-firebase-otp-design.md` (atlas)
- `docs/auth-firebase-otp-spec.md` (quill — 8 design open-questions resolved inline, see §"Resolved decisions")

**Disk state (forge complete, 2026-05-24):**
- NEW package: `internal/email/{email.go,email_test.go}` — `Emailer` iface, `StubEmailer` (logs code), `SMTPEmailer` (10s ctx timeout via goroutine+select), `New()` stub-by-default when host empty.
- NEW file: `internal/auth/firebase.go` (+ `firebase_test.go`) — `FirebaseVerifier` iface, `FirebaseAuthVerifier` (real, `firebase.google.com/go/v4/auth.Client.VerifyIDToken`), `StubFirebaseVerifier` (dev JSON `{"uid","phone_number"}`, gated on `APP_ENV=="development"` mirroring `facescan.go:StubVerifier`).
- NEW file: `internal/auth/email_otp.go` (+ `email_otp_test.go`) — `generateOTPCode` (crypto/rand), `Service.RequestEmailOTP`, `Service.VerifyEmailOTP` (uses `crypto/subtle.ConstantTimeCompare` over `sha256Hash`), `Service.PhoneFirebaseLogin` (find-or-create phone-keyed user; phone-only users get `Email=nil`).
- NEW file: `internal/auth/handler_otp_test.go`.
- EDITED `internal/auth/dto.go`: `User.Email string` → **`*string`** (the load-bearing ripple). Added `Phone *string`, `PhoneVerified bool`, `PhoneVerifiedAt *time.Time`. Added `EmailOTP` model + `TableName()`. Added 3 request DTOs.
- EDITED `internal/auth/repository.go`: added `FindUserByPhone`, `MarkEmailVerified`, `SetPhoneVerified`, `CreateEmailOTP`, `FindActiveEmailOTP`, `IncrementEmailOTPAttempts`, `ConsumeEmailOTP`, `ConsumeAllUserEmailOTPs` (interface + PGRepository impl + compile-time assert at L42).
- EDITED `internal/auth/service.go`: `NewService` signature now `(repo, jwt, cfg, faceVerif, email.Emailer, FirebaseVerifier)` — 6 params (was 4). Email-pointer cascade in signup/oauth user literals + `ToResponse` safe-deref.
- EDITED `internal/auth/handler.go`: 3 new public routes (`/auth/email/otp/request`, `/auth/email/otp/verify`, `/auth/phone/firebase`) on the `authPublic` group; `requestEmailOTP` always returns 200 `{}` (anti-enumeration).
- EDITED `internal/config/config.go`: added `SMTP{Host,Port,User,Pass,From}`, `OTP{Length,TTL,MaxAttempts}`, `Firebase{CredentialsPath}` blocks. `OTP_TTL` parse error fatal at startup. Firebase path falls back to `FCM_CREDENTIALS_PATH`.
- EDITED `.env.example`: 9 new keys (SMTP_*, OTP_*, FIREBASE_CREDENTIALS_PATH).
- EDITED `cmd/api/main.go`: `email.New` + `auth.NewFirebaseVerifier` constructed near `push.New`; passed into `auth.NewService`.
- EDITED `go.mod`/`go.sum`: `firebase.google.com/go/v4` flipped from `// indirect` → direct (the auth subpackage is now imported); `github.com/stretchr/testify` flipped from transitive → direct.
- NEW migration pair: `migrations/000012_add_phone_and_email_otp.{up,down}.sql`. Up: `email` nullable + partial unique index, phone cols + partial unique index, `email_otps` table + indexes. Down is lossy (see risk #2 above).

**Admin package intentionally NOT touched** — GORM scans SQL NULL→Go `""` without error, so admin listings show phone-only users with empty email. Acceptable for v1 (admin UI internal).

**Resolved design decisions (do not reopen):** no per-user OTP cooldown (rely on `AuthRateLimit`); plain `VerifyIDToken` (no revocation check); no account linking; no OTP cleanup job (re-request consumes prior codes); stub gated on `APP_ENV=development`; 10s SMTP timeout.

## Architecture notes carried forward from auth-OTP
- Phone-only users store SQL NULL email (empty string would defeat the partial unique index because `'' IS NOT NULL` is true) — hence `User.Email *string`.
- Cross-domain pattern: `admin` package's `Email string` reads NULL→`""` safely via GORM scan; do NOT change admin to `*string` without a separate decision.
- Both new constructors (`email.New`, `auth.NewFirebaseVerifier`) stub-by-default when their credential env is empty — same pattern as `push.New`.

Protocol reminder: no manual `/compact` hold at phase boundaries (autoCompact on); after each agent task update this doc (Rule 1); condense completed phase to one-liner before next (Rule 2).

## BUG LEDGER — ✅ FULLY CLEARED 2026-05-18 (all docker-verified, 0 panics, build/vet 0)
Every entry resolved. Per-bug fix (file → change → verified result):
1. `GET /upgrade-requests/me` 500→**404**: `upgrade/handler.go` getMyRequest maps `errors.Is(err, ErrNotFound)`→`httpx.ErrNotFound` (added `errors` import).
2. `POST /upgrade-requests` 500→**201**: `upgrade/model.go` `UpgradeRequest.Specialties` + `upgrade/service.go` `CoachProfile`/`NutritionistProfile` structs `*string`→`pq.StringArray gorm:"type:text[]"`; Submit write `pq.StringArray(req.Specialties)`; approve path `SessionModes: pq.StringArray{"online","offline"}`.
3,4. Fixed in Phase 4.2b.
5. `POST /onboarding/profile` no-bio 422→**204**: `user/dto.go:11` `Bio *string` tag `max=500`→`omitempty,max=500`.
6. self-swipe 500→**400**: `discovery/service.go` added `ErrSelfSwipe` + `if req.TargetID==swiperID` guard in `Swipe`; `discovery/handler.go` swipe switch maps it → `httpx.BadRequest`.
7. boost 500→**403**: `discovery/model.go` `Boost.CreatedAt`→`StartedAt gorm:"column:started_at"` (table had no created_at); `repository.go` `GetBoost` dropped non-existent `verified_at IS NULL`, order by `started_at`; `service.go` ActivateBoost sets `StartedAt`; `handler.go` maps `ErrPremiumRequired`→403, `ErrNoActiveBoost`→409.
8. bad login 500→**401**: `auth/handler.go` added `writeAuthError` translator (auth.ErrUnauthorized/ErrNotFound→401, ErrConflict→409, ErrBadRequest→400); login/signup/refresh now route through it.
9. `PATCH /nutritionists/me` 500→**204** (prior, 4.5 sweep): `nutritionist` `Specialties` `*string`→`pq.StringArray type:text[]`; service write/read drop JSON; round-trips.
10. `PATCH /diet-plans/:id` 422→**200** (prior): `UpdateDietPlanRequest.PriceCents *int` tag → `omitempty,min=0`.
11. `GET /nutritionists/:id` 500→**200**: `nutritionist/service.go` GetProfile `FindByID` now best-effort (log + degrade) like the list path.
12. `PATCH /coaches/me` + coach detail/list 500→**204/200**: `coach/model.go` `Specialties`+`SessionModes` `*string`→`pq.StringArray type:text[]`; `coach/service.go` GetProfile/ListCoaches reads `[]string(...)`, UpdateProfile write `pq.StringArray(...)`, and GetProfile `FindByID` made best-effort (same as #11). Coach role-gate twin (handler.go:79+111) also fixed earlier via `role.(domain.Role)` assertion.
NOTE: `cmd/api/main.go` `upgradeNutAdapter`/`upgradeCoachAdapter` now direct-copy `pq.StringArray` (the temporary #9 json-shim reverted; `encoding/json`+`lib/pq` imports removed from main.go). Cross-domain array representation is now uniformly `pq.StringArray`+`TEXT[]`; `certifications` stays `*string`/JSONB everywhere (valid).
(Note: `GET /api/v1/users/me` 404 = no such route — endpoints are `/profile/me`, `/onboarding/*`; not a bug.)

## Design decisions — ✅ ALL RESOLVED 2026-05-18 (docker-verified)
- ✅ Subscription webhook moved off the rate-limited `authPublic` to its own un-throttled `webhookPublic := rg.Group("")` in main.go wireRoutes (HMAC-verified; provider retries no longer risk 429).
- ✅ `POST /subscriptions/checkout {"tier":"free"}` now → 422 (moved `CheckoutRequest.Tier` tag `binding:`→`validate:`; handler's `validator.Validate` yields 422).
(No outstanding flagged decisions.)

## Architecture notes that carry forward (so later phases don't re-derive)
- 5-file domain pattern (model/dto/repository/service/handler) mirrors `internal/chat` / `internal/notification`. `getUserID(c)` idiom + sentinel→httpx translation at handler edge. Raw-SQL `Exec(... ON CONFLICT ...)` for idempotent upserts (chat `MarkRead` precedent). `db.Transaction` for multi-write.
- Cross-domain seams use decorators/adapters defined in `cmd/api/main.go` (e.g. `discoveryQuotaAdapter` embeds `*discovery.PGRepository`, overrides only quota methods → `subscription.Service`; `discoveryUserAdapter.IsPremium` is live from subscription). New domains must NOT create circular imports — keep interfaces in the consuming package, satisfy structurally, wire at main.go.
- Public (no-JWT) routes: split handler into `RegisterPublic(authPublic)` + `Register(authed)` like `auth`/`subscription`. Admin routes mount under the `admin` group (`RequireRole(domain.RoleAdmin)`).
- No new migrations (all 25 tables exist from Phase 0). Tier = live DB lookup, never trust JWT claims for entitlement.

## Docker recipe (verified)
```
docker compose down >/dev/null 2>&1
docker compose build --progress=plain          # stream; NEVER pipe a long build through `tail`
docker compose up -d --wait --wait-timeout 180  # bounded
docker compose ps
curl -s localhost:8080/healthz ; curl -s localhost:8080/readyz
docker compose down                             # preserves pg_data
```
`.env` has dev secrets. `docker-compose.override.yml` drops postgres host port via `!reset []`. Auth envelope `{"data":{access_token,refresh_token,expires_in,user{id}}}`. Webhook mock secret = `FACE_SCAN_HMAC_SECRET` in `.env` = `dev-only-face-scan-secret-not-for-production`. The 10/min auth rate-limit is per-IP, in-memory — `docker compose restart api` resets it; seed test fixtures via `docker compose exec -T postgres psql -U pairly -d pairly -tAc "..."` to avoid burning it with mass signups.

## Agent config (updated 2026-05-17 — root-cause fix for repeated truncation, see feedback_subagents.md)
`maxTurns`: atlas 40, quill 40, forge 60, trace 80. trace gained `permissionMode: bypassPermissions`. atlas skills trimmed 30→8. Still verify each agent's artifact on disk after spawn; one resume max, then take over directly.

## Task list
Phase 3 #1–4 done. Phase 4: #6(4.1)✅ #9(4.2)✅ #12(4.2b)✅ #10(4.3)✅ done; #7(4.4) NEXT, #11(4.5), #5(4.6), #8(4.7) pending.
