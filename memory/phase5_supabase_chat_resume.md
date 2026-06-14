# Phase 5 — Supabase Chat: Resume / Progress Doc

**Purpose:** self-contained continuation point for cross-session Phase 5 work. Read this FIRST in any new session that picks up Phase 5.

**Last updated:** 2026-06-14 (B8 — legacy chat removal — implemented, trace-hardened zero-defect, live-smoke PASS; committing now. **Phase 5 complete.**)

---

## Phase 5 status board

| Sub-phase | Status | Owner | Notes |
|---|---|---|---|
| Design (Atlas) | ✅ DONE | atlas → user-reviewed | `docs/phase5-supabase-chat-design.md`, decisions locked §J.2 on 2026-05-25 |
| Deferred ledger | ✅ DONE | claude (parent) | `docs/supabase-chat-deferred-features.md`, includes mute v1.1 entry |
| Brief (re-spawn doc) | ✅ DONE | claude (parent) | `docs/phase5-supabase-chat-brief.md` |
| **B1 — Foundation** | ✅ DONE (uncommitted) | quill → forge (clipped) → claude (took over) | see below |
| B2 — Outbox + cmd/worker | ✅ IMPL DONE (uncommitted) | quill → forge (clipped 2×) → claude (took over) | spec at docs/phase5-b2-spec.md; see B2 block below |
| B3 — Webhook (pg_net + HMAC + Vault) | ✅ IMPL DONE (uncommitted) | quill → forge (no truncation!) → claude (linter cleanups + HMAC bug fix) | spec at docs/phase5-b3-spec.md; see B3 block below |
| B4 — Storage (bucket, RLS, presign) | ✅ IMPL DONE (uncommitted) | quill → forge (no truncation) → claude (linter cleanup) | spec at docs/phase5-b4-spec.md; see B4 block below |
| **B4.5 — Asymmetric JWT (ES256 + JWKS)** | ✅ IMPL+HARDEN+SMOKE DONE (uncommitted) | quill → forge → claude (deprecation fix) → trace → claude (OIDC discovery fix + smoke) | spec at docs/phase5-b4.5-asymmetric-jwt-spec.md; see B4.5 block below |
| **B5 — Match → conversation provisioning (dm)** | ✅ IMPL+HARDEN+SMOKE DONE (uncommitted) | quill → forge → claude (3 spec bug fixes) → trace → claude (security fix + smoke) | spec at docs/phase5-b5-spec.md; see B5 block below |
| **B6 — Booking → coach_dm provisioning** | ✅ IMPL+HARDEN+SMOKE DONE (uncommitted) | quill → forge → trace (zero defects) → claude (smoke) | spec at docs/phase5-b6-spec.md; see B6 block below |
| **B7 — Presence (chat_presence FCM filter)** | ✅ IMPL+UNIT+SMOKE DONE (code committed in B3 df402c9) | built ahead by forge during B3; live smoke by claude | live presence smoke PASS 2026-06-13 — see B7 block below |
| **B8 — Legacy chat removal (hard cutover)** | ✅ IMPL+HARDEN+SMOKE DONE | quill → forge → trace (zero defects) → claude (smoke) | spec at docs/phase5-b8-spec.md; see B8 block below. **Phase 5 done.** |

---

## B1 — what landed (2026-05-25)

### Files created
- `supabase/config.toml` — minimal, hosted-only project ref `zhuqlquisogwhnlpnrwx`
- `supabase/seed.sql` — empty v1 placeholder
- `supabase/functions/.gitkeep` — bootstraps Edge Functions dir (Edge Functions deferred)
- `supabase/migrations/20260525000001_chat_schema_baseline.sql` — 7 tables + 4 helper functions + `fn_set_updated_at` + `fn_messages_bump_last_message_at`
- `supabase/migrations/20260525000001_chat_schema_baseline_down.sql` — reverse drop (marked `approved-destructive`)
- `supabase/migrations/20260525000002_chat_rls.sql` — RLS enable+force, skeletal policies, `messages_insert_placeholder` with `WITH CHECK (false)` (B5 will replace with v2 group-chat-ready predicate per §J.2 #3)
- `supabase/migrations/20260525000002_chat_rls_down.sql` — drops all chat policies + disables RLS
- `.github/workflows/supabase-migrate.yml` — PR diff + main push apply, with destructive-migration gate
- `internal/auth/supabase_jwt.go` — `SupabaseJWTService` struct + `MintToken` method (HS256, 1h TTL default)
- `internal/outbox/stub.go` — `OutboxEnqueuer` interface + `StubEnqueuer` (no-op + slog) for B1

### Files modified
- `.env.example` — added `SUPABASE_JWT_TOKEN_TTL=1h`
- `.gitignore` — added `.branches/`, `.temp/`, `supabase/.temp/`
- `cmd/api/main.go` — constructs `supabaseJWT` (soft-fail) + `outboxStub` before service wiring; passes them to `auth.NewService`, `user.NewService`, `admin.NewService`; new `outbox` import
- `internal/auth/dto.go` — `AuthResponse` gained `supabase_token` + `supabase_token_expires_in`
- `internal/auth/handler.go` — `POST /api/v1/auth/supabase-token` route + handler + swagger annotation
- `internal/auth/service.go` — `NewService` signature gained `supabaseJWT *SupabaseJWTService` as 3rd arg; `issueTokens` populates new fields with soft-fail
- `internal/config/config.go` — added `Supabase.JWTTokenTTL` field + env loader
- `internal/user/service.go` — local `OutboxEnqueuer` interface + `DeleteAccount` method
- `internal/user/repository.go` — `DeleteAccount` impl: single tx soft-delete + null email/phone + revoke refresh tokens + stub enqueue
- `internal/user/handler.go` — `DELETE /api/v1/users/me` route + `deleteMe` handler + swagger annotation
- `internal/admin/service.go` — local `OutboxEnqueuer` interface + extended `AdminRepository` interface + `DeleteUser` method + `NewService(repo, outbox)`
- `internal/admin/repository.go` — `DeleteUser` impl: single tx soft-delete + null email/phone + revoke refresh tokens + audit_logs row (`action='admin.delete_user'`) + stub enqueue
- `internal/admin/handler.go` — `DELETE /api/v1/admin/users/:id` route + `deleteUser` handler + swagger annotation
- `docs/{docs.go,swagger.json,swagger.yaml}` — regenerated via `make swagger`

### Verification
**Local Go-side (pre-deploy):**
- `go build ./...` → clean
- `go vet ./...` → clean
- `go test ./internal/auth/... -race -count=1` → ok (existing auth tests pass; no new tests added — see "known gaps" below)
- `make swagger` → regenerated cleanly
- Swagger picks up: `/api/v1/auth/supabase-token`, `/api/v1/users/me` (DELETE), `/admin/users/{id}` (DELETE)

**Hosted Supabase deploy (2026-05-25, ~21:05 UTC):**
- `supabase link --project-ref zhuqlquisogwhnlpnrwx` → linked
- `supabase db push --linked` → both migrations applied cleanly
- 7 chat tables exposed via PostgREST (`chat_users`, `conversations`, `chat_participants`, `messages`, `message_reads`, `chat_blocks`, `chat_presence`)
- RLS verified behaviorally: anon INSERT into `chat_users` → `42501 row violates RLS`; service_role INSERT → 201; cleanup DELETE → 204
- Note: down migrations moved to `supabase/down-migrations/` (CLI was treating `*_down.sql` as up migrations); CI workflow may need pathname adjustment to match if down migrations are ever needed

**Docker smoke (2026-05-25, ~21:10 UTC):**
- Signup → app token + 281-char supabase_token + 3600s TTL
- Supabase JWT verified: HS256, aud=`['authenticated']`, role=`authenticated`, sub=user_id, iss=`pairly-fit-api`, HMAC signature valid
- `POST /auth/supabase-token` → fresh token, same TTL
- `DELETE /users/me` → 204; `users.deleted_at` set, `email`/`phone` NULL, `refresh_tokens.revoked_at` set (active count = 0)
- Idempotent re-DELETE → 204
- `DELETE /admin/users/:id?reason=...` (admin role) → 204; target soft-deleted; `audit_logs` row written with `action='admin.delete_user'`, `meta={"reason":"b1-smoke-test"}`
- StubEnqueuer log line appears for both user-self and admin paths: `outbox.Enqueue (stub — B2 will make this real) event_type=user.delete aggregate_id=<uuid>`
- Soft-fail verified: with `SUPABASE_JWT_SECRET=""`, login returns `supabase_token=""` + warning logged; non-chat UX unaffected

### Known gaps in B1 implementation (vs spec)
1. ~~**No new test files**~~ ✅ CLOSED 2026-05-26 via trace pass — see "B1 unit tests landed" block below.
2. **No `cmd/supabase-setup`** — spec §K-B1 was ambiguous on whether this binary lands in B1 or B3; design §G placed it in B3 alongside the Vault webhook. Treating as B3 deliverable.
3. **Pre-existing `docker-compose.override.yml` change** in tree (Firebase mount from earlier session) is unrelated to B1; left untouched.

### B1 unit tests landed (2026-05-26, via trace)
- `internal/auth/supabase_jwt_test.go` (168 lines, 5 tests): RequiresSecret guard, DefaultsTTL, MintToken claims (sub/aud/role/iss/iat/exp), HS256 signature parse + tamper detection, ExpiresInSeconds parity.
- `internal/outbox/stub_test.go` (70 lines, 3 tests): AlwaysNil return, LogsCallSite (load-bearing — slog output captured into buffer, asserts event_type + aggregate_id present), NilPayloadOK.
- `internal/user/service_delete_test.go` (165 lines, 3 tests): HappyPath, PropagatesRepoError, EnqueuesUserDelete (verifies service forwards its OutboxEnqueuer pointer to repo via `assert.Same`).
- `internal/admin/service_delete_test.go` (122 lines, 3 tests): HappyPath, PropagatesRepoError, PassesEnqueuerToRepo (mirror shape).
- Pattern: hand-written fakes matching `email_otp_test.go fakeRepo` style (no testify/mock in go.sum).
- Repository methods (`*PGRepository.DeleteAccount`/`DeleteUser`) are integration-level — no `repository_test.go` files exist anywhere in the repo today, so coverage lives in the docker smoke layer (which already passes per the B1 verification block).
- `go test ./internal/{auth,user,admin,outbox}/... -race -count=1` → all green (~1s per package).
- Zero production-code bugs caught — implementation was clean.

### Forge truncation incident (for the operational record)
- Spawned forge with `acb3ec435074bf9e1` → clipped mid-step-8 (registering `deleteMe` route).
- Initial diagnostics showed 4 compile errors (1 in supabase_jwt.go, 2 in main.go, 1 in user/service.go). All resolved by the time I read state on disk — forge had partially recovered before the clip.
- Remaining gap was much larger than the truncation message suggested: entire Supabase dir (config + 2 migrations + downs), full admin side (service + repo + handler), main.go wiring for supabaseJWT + outboxStub + admin signature change, CI workflow, swagger regen, .gitignore entry.
- Per `feedback_subagents.md` ("verify artifacts on disk, one resume then take over"), took over directly — single resume attempt would have been a coin-flip given the scope, and the work was deterministic from the spec.
- Pattern reinforces "lean orchestration" memory: when truncation lands in a spec-driven implementation phase, take over with the spec as ground truth.

---

## How to resume Phase 5 in a new session

If picking up cold (no in-conversation context):

1. **Read** these in order:
   - `memory/phase5_supabase_chat_resume.md` (this file)
   - `docs/phase5-supabase-chat-design.md` §A (architecture), §J.2 (resolved decisions), §K (phase breakdown)
   - `docs/phase5-b1-spec.md` if B1 needs verification or test writing
   - `docs/supabase-chat-deferred-features.md` to know what's NOT in scope
2. **Verify** B1 still builds: `go build ./... && go vet ./... && make swagger`. If `make swagger` produces a diff, commit it.
3. **Decide** next step (one of):
   - Add B1 tests (see known gap #1) — spawn trace or do inline
   - Apply B1 Supabase migrations to hosted project (`supabase link --project-ref zhuqlquisogwhnlpnrwx && supabase db push --linked`) — needs `SUPABASE_ACCESS_TOKEN` set
   - Move to B2 — spawn quill with brief: "B2 implementation spec per `docs/phase5-supabase-chat-design.md` §K-B2 (outbox + cmd/worker). Output to `docs/phase5-b2-spec.md`."

### Standing user instructions for this phase
- **Per-phase confirmation**: do NOT spawn quill/forge/trace for the next phase without explicit user "go".
- **Hard cutover**: no feature flags or phased rollout (dev phase, not released).
- **No manual dashboard work**: everything in migrations / SQL. See deferred-features ledger if asked to add something post-design.
- **Conventional Commits format** for any commit (per `feedback_commit_messages.md` memory).
- **Resume doc discipline**: update this doc after every quill/forge/trace task (per `feedback_operating_protocol.md` memory).

---

## B2 — what landed (2026-05-26, partial Forge + parent take-over)

### Files created
- `migrations/000013_create_supabase_outbox.up.sql` + `.down.sql` — `supabase_outbox` table with `id, event_type, aggregate_id, payload jsonb, status, attempts, last_error, next_retry_at, created_at, sent_at` + partial index on pending + index on (aggregate_id, event_type).
- `internal/outbox/model.go` — `Outbox` GORM model + status constants (`StatusPending`, `StatusSent`, `StatusDead`).
- `internal/outbox/repository.go` — `OutboxRepository` interface + `*PGRepository`: `Insert(ctx, tx)`, `ClaimBatch(ctx, limit)` with `FOR UPDATE SKIP LOCKED`, `MarkSent`, `MarkRetry`, `MarkDead`, `CountByStatus`.
- `internal/outbox/service.go` — `Service` struct, `NewService(repo, db, dispatch, log, pollInterval, batchSize, maxAttempts)`, `Enqueue(ctx, tx, eventType, aggregateID, payload)` (in-tx), `Run(ctx)` drain loop with exponential backoff + jitter + dead-letter at max attempts.
- `internal/outbox/dispatchers.go` — `Dispatcher` interface + `Registry` (skip-on-unknown-type with warn log) + `UserUpsertPayload` / `UserDeletePayload` types + `NewUserUpsertHandler` + `NewUserDeleteHandler` (Q4 — both end-to-end). `SupabaseRestClient` consumer-local interface.
- `cmd/worker/main.go` — drain binary; signal-aware ctx via `signal.NotifyContext`; `/healthz` on :9090 reporting pending+dead counts; graceful shutdown with 2s health drain.

### Files modified
- `internal/outbox/stub.go` + `stub_test.go` — gained `tx *gorm.DB` param per Q1; tests updated to match.
- `internal/auth/service.go` — `NewService` gained `outbox` + `db` args (Q2); `issueTokens` enqueues `user.upsert` (covers signup AND login per design risk #2); `issueTokens` tolerant of nil db for B1 test path (parent fix: branch on `s.db != nil`, run inner closure directly if nil).
- `internal/user/{service,repository,service_delete_test}.go` — local OutboxEnqueuer gained `tx *gorm.DB` param (Q1); repo passes `tx` to enqueue; tests updated.
- `internal/admin/{service,repository,service_delete_test}.go` — same shape as user side.
- `internal/supabase/client.go` — added `UpsertChatUser(ctx, payload)` (POST /rest/v1/chat_users with `Prefer: resolution=merge-duplicates`) and `SoftDeleteChatUser(ctx, userID)` (PATCH /rest/v1/chat_users?id=eq.<uuid> with `deleted_at=now()`).
- `internal/config/config.go` + `.env.example` — `Outbox.PollInterval` / `BatchSize` / `MaxAttempts` config block + `OUTBOX_*` env vars (defaults 2s / 50 / 10).
- `cmd/api/main.go` — constructs real `outbox.NewService` + empty `outbox.NewRegistry` (API only enqueues; worker dispatches); threads through `auth.NewService` (3rd arg, plus db as 9th), `user.NewService` (4th arg), `admin.NewService` (2nd arg).
- `Dockerfile` — multi-binary build now produces `/api`, `/migrate`, AND `/worker`; exposes 8080 + 9090.
- `docker-compose.yml` — new `worker` service: same image, `entrypoint: ["/worker"]`, depends_on migrate (completed) + postgres (healthy), `restart: unless-stopped`, healthcheck on :9090.

### Verification
**Local Go-side:**
- `go build ./...` → clean (including new `cmd/worker`).
- `go vet ./...` → clean.
- `go test ./internal/{auth,user,admin,outbox}/... -race -count=1` → all 4 packages PASS (auth 37 / user 3 / admin 3 / outbox 3 tests).

**Docker smoke (2026-05-26, end-to-end against hosted Supabase):**
- Migration 000013 applied cleanly on `docker compose up` (`to_regclass('supabase_outbox') IS NOT NULL` → t).
- Worker started with config: `poll_interval=2s batch_size=50 max_attempts=10`.
- Signup `b2smoke+<ts>@test.io` → `supabase_outbox` row inserted with `event_type=user.upsert, status=pending, attempts=0`.
- Worker drained within **2s** → row flipped to `status=sent, attempts=1, sent_at=<ts>`.
- Hosted Supabase `chat_users` row appeared: `id=<user_id>, display_name='b2smoke+<ts>', verified_gender='unverified', is_banned=false, deleted_at=null` (Q3 email-prefix fallback working).
- `DELETE /users/me` → 204; second outbox row `event_type=user.delete` enqueued; worker drained within 2s; hosted Supabase `chat_users.deleted_at` populated with timestamp.
- Worker `/healthz` (on :9090): `{"status":"ok","pending":0,"dead":0}` — both gauges live and accurate.
- SIGTERM via `docker compose stop worker`: clean shutdown in 0s with explicit "outbox worker shutting down (signal received)" log line.
- Cleanup: smoke `chat_users` row deleted from hosted Supabase via `DELETE` on `display_name LIKE 'b2smoke%'`.

### Forge truncation incident (operational record, 2nd of phase 5)
- Forge clipped mid-flight again, this time with `cmd/worker/main.go`, Dockerfile, docker-compose.yml worker service, .env.example OUTBOX_* vars, and the auth-test nil-db tolerance all missing.
- Compile state at clip: build was actually clean (IDE diagnostic was stale — dispatchers.go had been written), but tests panicked on the new `issueTokens` path because `s.db` was nil in B1 test scaffolding.
- Per `feedback_subagents.md` (second truncation in a phase → no resume, take over): parent took over directly. Fixed:
  - `internal/auth/service.go` `issueTokens` — branch on `s.db != nil` to make the existing fake-repo-based auth tests pass without modification.
  - Wrote `cmd/worker/main.go`, updated Dockerfile (third binary), updated docker-compose.yml (worker service), updated .env.example (OUTBOX_* vars).
  - Cleaned up a stray `worker` ELF binary at repo root (not gitignored explicitly but won't recur once committed).

### Known gaps to flag for trace
1. ~~No new unit tests for the outbox package's real implementation~~ ✅ CLOSED 2026-05-26 via trace pass — see "B2 unit tests landed" block below.
2. ~~No docker smoke yet for B2~~ ✅ CLOSED 2026-05-26 by parent before commit (smoke results captured in the Verification block above).
3. Dockerfile builds 3 binaries — image size grows. Acceptable for v1; ledger-worthy if it doubles again.

### B2 unit tests landed (2026-05-26, via trace + parent cleanup)
- `internal/outbox/service_test.go` (421 lines, 11 tests): NewService defaults + override; Enqueue write + JSON round-trip + repo-error propagation; drainOnce decision tree (happy path, MarkRetry below cap, MarkDead at cap, ctx-cancel exit); backoffWithJitter monotonic growth (25-sample majority) + 30-min cap (50-sample bounded).
- `internal/outbox/dispatchers_test.go` (261 lines, 9 tests): Registry (known event dispatches, unknown event skip-with-warn returns nil, handler error propagates); UserUpsertHandler (happy path, malformed JSON, client error); UserDeleteHandler (mirror).
- `internal/supabase/client_test.go` (247 lines, 10 tests): UpsertChatUser via httptest server — verifies URL, method, apikey + Authorization + Content-Type + Prefer headers, 201/204 success, 4xx/5xx error propagation, ctx forwarding; SoftDeleteChatUser — verifies PATCH path with query filter, body shape, 204 success, error paths.
- Repository PG methods stay integration-level — neither `dockertest` nor `testcontainers-go` is in go.sum; coverage lives in docker smoke (verified GREEN at `ca1226c` time).
- Pattern: hand-written fakes per consumer-local style; `fakeWarnLogger` captures slog `Warn(msg, args...)` calls for kv-arg assertions.
- Parent cleanup: removed unused `claimCallCount` helper + modernized two `for i := 0; i < N; i++` loops to `for range N` (Go 1.22+ idiom, matches linter expectation).
- Zero production-code bugs caught.

## B3 — what landed (2026-05-26, Forge clean + parent linter cleanup + HMAC bug fix)

### Files created
- `supabase/migrations/20260526000001_webhook_vault_placeholders.sql` — idempotent INSERT into `vault.secrets` for `pairly_webhook_secret` and `pairly_webhook_url` placeholders.
- `supabase/migrations/20260526000002_message_webhook_trigger.sql` — `pgcrypto` + `pg_net` extensions (guarded), `fn_notify_new_message()` PL/pgSQL trigger function (recipient resolved in SQL via `other_participant_id`-style subquery; **canonical `jsonb_build_object(...)::text` payload for byte-stable HMAC** — see Bug Fix block below), HMAC-SHA256 hex header, `net.http_post` fire-and-forget; AFTER INSERT trigger on `public.messages`.
- Down migrations under `supabase/down-migrations/` (operator-only).
- `cmd/supabase-setup/main.go` — one-shot binary using `database/sql` + `lib/pq` (NOT GORM); probes `pg_proc` for `vault.update_secret` helper, branches to either the helper or raw `UPDATE vault.secrets`; idempotent; logs secret length + URL host (never plaintext).
- `cmd/supabase-setup/main_test.go` — basic missing-row error test (36 lines, 1 test).
- `internal/notification/webhook_test.go` — 332 lines, 16 tests covering: HMAC verify (valid/invalid/missing), idempotent replay returns 200 without 2nd FCM, presence true → skip, last_seen<90s → skip, no tokens → in-app feed row still written, full dispatch path with deeplink, MessageIDCache happy path + eviction + concurrent.
- `internal/supabase/client_test.go` — extended with 7 tests for `IsPresent` (URL+params + empty/non-empty array + ctx forwarding + error propagation) and `GetConversationParticipants` (verifies 2-element response unmarshals correctly).

### Files modified
- `internal/notification/model.go` — added `SupabaseMessageWebhookPayload` DTO + `MessageIDCache` (map+mutex+evict-oldest-half, no external dep).
- `internal/notification/repository.go` — added `GetLastSeenAt(ctx, userID) (time.Time, error)` reading App PG.
- `internal/notification/service.go` — `NewService` gained `PresenceChecker` + `*MessageIDCache` + `participantsLooker` deps; new `HandleNewMessageWebhook` with the 7-step decision tree per OQ-5 (feed row written BEFORE device-token check).
- `internal/notification/handler.go` — `webhookSecret` field on Handler; new `RegisterWebhook(rg)` + `supabaseNewMessageWebhook` handler + package-level `verifyWebhookSignature` using `crypto/subtle.ConstantTimeCompare`; 64KB body cap.
- `internal/supabase/client.go` — added `IsPresent(ctx, convID, userID) (bool, error)` (PostgREST query with `joined_at >= now - 5m`) + `GetConversationParticipants(ctx, convID) ([]uuid.UUID, error)`.
- `internal/config/config.go` — three new REQUIRED fields: `Supabase.WebhookSecret`, `Supabase.WebhookURL`, `Supabase.DBUrl`. Service fails to start if any is unset.
- `.env.example` — three new env vars with comments + generation hints.
- `cmd/api/main.go` — constructs `MessageIDCache`, passes to `notification.NewService`; threads `*supabase.Client` (for IsPresent + GetConversationParticipants); mounts `notificationH.RegisterWebhook(webhookPublic)` on the existing un-throttled group alongside the subscription webhook.
- `Dockerfile` — adds `/supabase-setup` binary (now produces 4 binaries: api, migrate, worker, supabase-setup).

### Vault API path
`cmd/supabase-setup` probes `pg_proc` at runtime to detect `vault.update_secret`. Logs the chosen path (`method=vault.update_secret helper` or `method=raw UPDATE vault.secrets`). Both implementations live in the binary; CI / dev / prod all work without code changes regardless of which Supabase Vault version is deployed.

### OQ-5 — feed row before token check
Per spec/OQ-5: the in-app `notifications` row is written BEFORE the device-token lookup. Recipients with no FCM tokens still see the message in their app on next open; only the proactive push is skipped. Implementation order is documented in `HandleNewMessageWebhook` step comments.

### Forge truncation incident — none this round
First B3 forge pass completed without truncation. Parent cleanup limited to:
- 3 linter diagnostics: `unused log param` in `cmd/supabase-setup/main.go updateVaultSecret` (param removed + slog import dropped from main_test.go), 2× `for i := 0; i < N; i++` modernized to `for range N` in `webhook_test.go` (Go 1.22+ idiom, matches B2 style).

### HMAC byte-stability bug (parent fix)
Quill explicitly flagged a spec inconsistency: §2 SQL skeleton used `json_build_object(...)::text` then `::jsonb` for `net.http_post.body`, but §2 body bullet called for `jsonb_build_object` (compact). Forge followed the SQL skeleton verbatim. Parent caught it before smoke:
- **Why it's a bug:** `json_build_object` returns Postgres `json` type which preserves build order and may include whitespace. Casting `::jsonb` then back to wire bytes via `pg_net` re-canonicalizes (jsonb sorts keys and strips whitespace). The HMAC computed on `v_body` (json text form) would NOT match the bytes pg_net actually sends. Go's HMAC check would 401 every webhook.
- **Fix:** Changed to `jsonb_build_object(...)::text` in trigger function. jsonb's text form IS its canonical wire form, so HMAC bytes match pg_net output. Comment in the SQL explains the gotcha for future readers.
- **Verification:** Locally only via build/vet/test (the bug only manifests in the docker smoke layer — fix-by-inspection is the safer path).

### Verification
**Local Go-side:**
- `go build ./...` → clean (4 binaries: api, migrate, worker, supabase-setup).
- `go vet ./...` → clean.
- `go test ./internal/{auth,user,admin,outbox,supabase,notification}/... ./cmd/supabase-setup/... -race -count=1` → 7/7 packages PASS. New tests: webhook_test 16 + supabase client_test +7 (extending B2's 10 → 17) + supabase-setup main_test 1 = 24 new tests.

**Migration fix during deploy (2026-05-26):**
- First `supabase db push --linked` failed with `permission denied for function _crypto_aead_det_noncegen (SQLSTATE 42501)` — direct `INSERT INTO vault.secrets` triggers pgsodium internals the migration role can't execute on modern hosted Supabase.
- Fix: rewrote `20260526000001_webhook_vault_placeholders.sql` to use `vault.create_secret()` SECURITY DEFINER helper inside a DO block guarded by `NOT EXISTS` checks. Re-push succeeded cleanly.
- Both B3 migrations now applied to project `zhuqlquisogwhnlpnrwx`.

**Smoke Option B (Go-side HMAC verify, 2026-05-26):**
- Built `cmd/supabase-setup` locally; ran against `db.zhuqlquisogwhnlpnrwx.supabase.co:5432` (the project's direct hostname — note: the `aws-0-ap-south-1.pooler.supabase.com` pooler returned "tenant/user not found"; the direct hostname works).
- `vault.update_secret` helper IS available on this project — binary logged `method=vault.update_secret helper`. Fallback path unused.
- Vault now holds `pairly_webhook_secret` (64 hex chars) and `pairly_webhook_url`.
- Docker compose `api` up with temporary override (FIREBASE_CREDENTIALS_PATH="", SUPABASE_WEBHOOK_SECRET=<generated>). Worker not needed for option B.
- Webhook route confirmed live at `/api/v1/internal/webhooks/supabase/new-message` (note: under v1 group; tunnel URL in Vault must include the `/api/v1/` prefix).
- Hand-crafted POST with Python-canonicalized JSON (sorted keys, compact separators — matches Postgres jsonb wire form):
  - Valid HMAC → HTTP 200 ✓
  - Invalid HMAC → HTTP 401 `{"error":{"code":"unauthorized","message":"invalid signature"}}` ✓
  - Missing X-Pairly-Signature → HTTP 401 `{"error":{"code":"unauthorized","message":"missing signature"}}` ✓
  - Replay same message_id → HTTP 200 in **0ms** (LRU cache hit; full decision tree at first call took 1643ms) ✓
- Bonus: FK violation `notifications_user_id_fkey` on synthetic recipient correctly soft-failed with a WARN log; handler continued to the token check and returned 200. Confirms the soft-fail pattern works.

**Smoke Option A (full tunnel + real trigger fire, 2026-05-26):**
- Installed `cloudflared` (~30MB binary, no signup required for quick tunnels).
- Started `cloudflared tunnel --url http://localhost:8080` → public URL `https://careful-bones-students-lanka.trycloudflare.com` (ephemeral; new on each session).
- Verified `<tunnel>/healthz → 200` (forwarding works).
- Re-ran `cmd/supabase-setup` with `SUPABASE_WEBHOOK_URL=<tunnel>/api/v1/internal/webhooks/supabase/new-message` to update Vault.
- Seeded minimal test data in hosted Supabase via service-role: 2 `chat_users` + 1 `conversation` (kind='dm') + 2 `chat_participants`.
- INSERTed a `messages` row via service-role (bypasses the `WITH CHECK (false)` placeholder).
- **The hosted Supabase trigger fired**, `pg_net.http_post` delivered the payload through the tunnel, the API received the POST. Log evidence (the smoking gun):
  - `path=/api/v1/internal/webhooks/supabase/new-message status=200 duration_ms=1257 client_ip=2406:da12:557:f802:3a1f:6838:4e0d:b56f` — IPv6 outbound from Supabase's infrastructure, NOT localhost.
  - No "webhook HMAC mismatch" warning anywhere in logs — confirms `jsonb_build_object` fix produced byte-stable HMAC.
- Cleanup: deleted test message + conversation + 2 chat_users via service-role (all → 204). Tunnel killed.
- `docker-compose.override.yml` restored to original Firebase-mount state.

**Conclusion:** Both halves of the webhook seam (SQL trigger → wire bytes → Go HMAC) are empirically verified end-to-end through real network. The `pgcrypto`/`pg_net`/`vault.create_secret`/`vault.update_secret` stack works on the hosted project as designed.

### Known gaps to flag for trace / smoke
1. **Smoke requires a public URL for Supabase to POST to.** Local dev needs ngrok / cloudflared / similar tunnel. Parent should set up tunnel before smoke or stub it differently (e.g. INSERT a `messages` row, verify the outbound `net.http_post` queued via `pg_net._http_response` audit table).
2. The HMAC fix (jsonb_build_object) is unverified end-to-end. Smoke is the proof.
3. No unit tests for the trigger SQL itself — only Go-side covered. Integration coverage lives in smoke.

## B4 — what landed (2026-05-27, Forge clean + parent linter cleanup)

### Files created
- `supabase/migrations/20260527000001_chat_attachments_bucket.sql` + `_down.sql` — `chat-attachments` private bucket (10MB cap, image/jpeg|png|webp|gif allowlist, idempotent via `ON CONFLICT (id) DO NOTHING`) + 4 RLS policies on `storage.objects` scoped to `bucket_id='chat-attachments'`: SELECT (`split_part(name,'/',2)::uuid` + `chat_is_participant`), INSERT (same predicate), UPDATE (deny), DELETE (sender-only subquery into `messages`). Key format: `chat/<conv_id>/<message_id>.<ext>`.
- `internal/chatadmin/{model,dto,repository,service,handler}.go` — 5-file domain:
  - `model.go` — consumer-local `SupabaseClient` interface (`GetConversationParticipants`, `CreatePresignedUploadURL`).
  - `dto.go` — `PresignAttachmentUploadRequest` (with `validate:"required" + oneof=..."`) and `PresignAttachmentUploadResponse`.
  - `repository.go` — `isParticipant` helper (now `slices.Contains`-based).
  - `service.go` — `PresignAttachmentUpload(ctx, userID, convID, contentType)` 5-step: GetConversationParticipants → check membership (ErrForbidden if not) → generate message_id → derive ext → build key `chat/<conv>/<msg>.<ext>` → `CreatePresignedUploadURL` ttl=1h → return DTO.
  - `handler.go` — `POST /api/v1/conversations/:id/attachments/presign` mounted on authed group; `writeChatAdminError` translates `ErrForbidden`→403, `ErrInvalidContentType`→422.
- `internal/chatadmin/service_test.go` (6 tests) + `handler_test.go` (7 tests) — 13 new chatadmin tests.

### Files modified
- `internal/supabase/client.go` — added `CreatePresignedUploadURL(ctx, bucket, key, ttl)` POSTing to `/storage/v1/object/upload/sign/<bucket>/<key>?expiresIn=<seconds>` with service-role auth; returns fully-constructed URL only (raw token NOT exposed per OQ-5).
- `internal/supabase/client_test.go` — extended with 3 httptest-driven tests for the new method (URL, method=POST, expiresIn=3600 query, headers).
- `cmd/api/main.go` — constructs `chatadmin.NewService(supabaseClient, slogger)` + `chatadminH.Register(authed)` alongside the existing `chatH.Register(authed)`. Both packages compile and serve in parallel (B8 will remove `internal/chat/`).

### Quill's 3 caught discrepancies — all addressed
- **Storage key format**: spec used `split_part(name,'/',2)::uuid` (NOT `storage.foldername(name)[N]` — that would extract wrong segment given the `chat/` prefix). Migration uses `split_part` ✓.
- **`expiresIn=3600`** (1h) authoritative — not `600` from a stale sequence diagram. Migration + Go use 3600 ✓.
- **Avatar `GET`-vs-`POST` bug** in `internal/storage/supabase.go` left untouched (out of B4 scope, TODO).

### Forge spec deviations (called out + accepted)
- **DTO tag split**: `binding:"required"` separated from `validate:"oneof=..."` so gin returns 400 for missing field and 422 for wrong content_type — matches acceptance criteria (422 on invalid content_type).
- **Compile-time interface check dropped** for `var _ chatadmin.SupabaseClient = (*supabase.Client)(nil)` — would create import cycle. Documented inline.
- **HandlerNoJWT test**: returns 500 in unit-test scaffold (no real auth middleware); in production the auth middleware would return 401 before the handler ever runs. Acceptable as a unit-level proxy; trace can harden later.

### Parent linter cleanup
- `internal/chatadmin/repository.go`: `for...range` participant check → `slices.Contains` (Go 1.22+ idiom, stdlib `slices` package).

### Verification
- `go build ./...` → clean.
- `go vet ./...` → clean.
- `go test ./internal/chatadmin/... ./internal/supabase/... ./internal/notification/... ./internal/auth/... ./internal/user/... ./internal/admin/... ./internal/outbox/... -race -count=1` → 7/7 packages PASS. New tests: chatadmin 13 + supabase +3 (extending B3's 17 → 20).
- NOT yet verified: hosted Supabase migration (`supabase db push --linked`), end-to-end smoke (presign → PUT bytes → RLS-denied SELECT).

### Known gaps to flag for trace / smoke
1. The B4 migration uses `split_part(name,'/',2)` — verify against hosted Supabase's `storage.objects.name` shape (the leading `chat/` segment must produce array index 2 as expected).
2. DELETE policy uses a subquery to `messages.sender_id`. If the subquery has performance issues in production, fall back to `USING (false)` per spec §2.1.
3. `chatadmin.Handler` test for "no JWT" returns 500 in unit-test (no middleware); real-world is 401 (middleware short-circuits). Document this nuance for any future test refactor.

### B4 smoke (2026-05-27, end-to-end against hosted Supabase)
**Migration:**
- `supabase db push --linked` applied `20260527000001_chat_attachments_bucket.sql` cleanly.
- Verified bucket `chat-attachments` exists with `public=false`, `file_size_limit=10485760`, `allowed_mime_types=[image/jpeg, image/png, image/webp, image/gif]`.

**Presign endpoint (5 cases via curl with App JWT):**
- Alice (participant) + `content_type=image/jpeg` → **200** with `upload_url`, `attachment_key=chat/<conv>/<msg>.jpg`, `message_id`, `expires_in=3600`. ✅
- Bob (non-participant) → **403** `{"error":{"code":"forbidden","message":"forbidden"}}`. ✅
- Alice + `content_type=application/pdf` → **422** validation error. ✅
- Alice + empty body → **400** `invalid request body`. ✅
- Anonymous (no Authorization header) → **401**. ✅

**Real bug caught by smoke: upload_url missing `/storage/v1` prefix.**
- PUT to the AS-IS upload_url returned `HTTP 404 {"error":"requested path is invalid"}`.
- PUT to the URL with `/storage/v1/` inserted returned **HTTP 200 + `{"Key":"chat-attachments/chat/<conv>/<msg>.jpg"}`**.
- Root cause: Supabase Storage's POST `/storage/v1/object/upload/sign/...` response returns `url` field as `"/object/upload/sign/<bucket>/<key>?token=..."` — relative to `/storage/v1`, NOT absolute from root. `internal/supabase/client.go CreatePresignedUploadURL` concatenated `baseURL + url` directly, producing a URL missing the `/storage/v1` segment.
- **Fix (parent, in-place)**: defensively prepend `/storage/v1` to `result.URL` when missing in `CreatePresignedUploadURL`. Doc comment updated to reflect the actual API behavior. Existing unit test still passes (test fixture used a `/storage/v1`-prefixed URL).
- Post-fix smoke: re-presigned → re-PUT → **HTTP 200** with file landing in bucket (verified via `/storage/v1/object/list/chat-attachments` listing: name, size=285, mimetype=image/jpeg).

**RLS predicate verified via service-role RPC:**
- `chat_is_participant(conv, alice_id)` → **true** ✓
- `chat_is_participant(conv, non_participant_id)` → **false** ✓
- `split_part('chat/<conv>/<msg>.jpg', '/', 2)` correctly extracts `<conv>` ✓
- So storage.objects RLS policies will deny non-participants correctly when called from a real user JWT.

**RLS-denial via user JWT — INITIALLY FAILED, then verified after .env fix (2026-05-27):**
- First attempt: GET `/storage/v1/object/authenticated/chat-attachments/<key>` with both Alice's and Carol's Supabase JWT both returned `HTTP 400 {"statusCode":"403","error":"Unauthorized","message":"signature verification failed"}`.
- INITIAL (wrong) diagnosis: assumed ES256 JWKS was the only path on the hosted project; elevated "Asymmetric JWT signing" ledger entry to "blocking mobile chat access".
- ROOT CAUSE (correct, post-user-clarification): `.env`'s `SUPABASE_JWT_SECRET` had `your-` placeholder prefix from the example template (`your-6otR8...AA==` rather than just the secret). Local mint produced HS256 signature with the wrong secret; Supabase rejected. Legacy HS256 mode IS active on the project — confirmed by user — coexisting with the published ES256 JWKS key.
- RETRY (after .env correction): Alice (participant) GET → **HTTP 200, 285 bytes returned** ✓; Carol (non-participant) GET → **HTTP 400** with body `{"statusCode":"404","error":"not_found","message":"Object not found"}` ✓ — that's the standard RLS-denial pattern (Supabase returns 404 to avoid leaking object existence to unauthorized callers).
- Local-verify of Alice's token: HMAC-SHA256(payload, secret) matches the JWT signature byte-for-byte, claims correct (sub, aud=['authenticated'], role=authenticated, iss=pairly-fit-api).
- LEDGER CORRECTED 2026-05-27: "Asymmetric JWT signing" reverted from "blocking" to "scheduled — long-run quality". User explicitly chose to ship asymmetric anyway (Plan A from the discussion) as the next sub-phase for compliance + key-rotation + reduced-blast-radius posture.

**Tear-down:**
- Storage objects deleted (2 files cleaned via `DELETE /storage/v1/object/chat-attachments/<full-path>`).
- Conversation row deleted (cascades to chat_participants).
- chat_users smoke rows deleted via `display_name LIKE 'b4-%'`.
- `docker-compose.override.yml` restored.
- `docker compose down` clean.

## Outstanding before B5 starts

B1 (closed):
- [x] Implementation + tests committed (`6cf4e36` + `62b7552`)
- [x] Hosted Supabase deploy + docker smoke (2026-05-25)

B2 (closed):
- [x] Spec landed (`docs/phase5-b2-spec.md`)
- [x] Implementation committed (`ee226de`)
- [x] Docker smoke against hosted Supabase (both event types drain in 2s; deleted_at populated; SIGTERM clean; /healthz live)
- [x] Unit tests committed (`d6928ec` — 30 tests across 3 files)

B3 (closed):
- [x] Spec + impl + Forge unit tests + 2 parent bug fixes + hosted Supabase deploy + Option B smoke + Option A smoke
- [x] Committed: `dbf3396` — feat(chat): phase 5 B3 — webhook + pg_net + HMAC + Vault

B4 (current):
- [x] Spec landed (`docs/phase5-b4-spec.md`, 2026-05-27)
- [x] Implementation: build clean, vet clean, 7/7 packages green
- [x] Forge wrote unit tests this pass (chatadmin 13 + supabase +3 = 16 new tests)
- [x] Parent linter cleanup: `for...range` → `slices.Contains` in chatadmin/repository.go
- [x] Migration applied to hosted Supabase (`supabase db push --linked` on `20260527000001_chat_attachments_bucket.sql`)
- [x] Smoke: 5 endpoint cases pass (200/403/422/400/401)
- [x] Parent fix (in-place during smoke): `/storage/v1` prefix bug in `CreatePresignedUploadURL` — PUT now succeeds and file lands in bucket
- [x] RLS predicate verified via service-role RPC (`chat_is_participant` true/false correctly)
- [x] **NEW BLOCKER discovered (separate from B4 code)**: project uses ES256 JWKS; HS256 user JWTs we mint fail signature verification. Logged + elevated in `docs/supabase-chat-deferred-features.md` → "Asymmetric JWT signing" entry.
- [ ] B4 commit (suggested header: `feat(chat): phase 5 B4 — chat-attachments storage + presign endpoint`)

B4 committed (`2fa928f`). RLS-denial verified (post-`.env` fix). HS256 path is fully working — asymmetric is NOT a blocker.

Next sub-phase: **asymmetric JWT (Plan A)** per user direction 2026-05-27 — long-run quality move (compliance, key rotation, reduced shared-secret risk). Workflow: atlas → quill → forge → smoke → commit, then on to B5.

---

## B4.5 — what landed (2026-05-28) — UNCOMMITTED

Hard cutover from HS256 to ES256 (ECDSA P-256) for the Supabase-delegated user JWT, plus a public JWKS endpoint registered with Supabase as a third-party JWT issuer.

### Files created
- `scripts/gen-supabase-jwt-key.sh` — generates ECDSA P-256 PKCS#8 PEM + UUID kid into `secrets/`; chmod 600 PEM; `-f` force-overwrite; uuidgen→python3 fallback for kid
- `internal/auth/jwks_handler.go` — `JWKSHandler` (nil-safe). Serves `GET /.well-known/jwks.json` AND `GET /.well-known/openid-configuration` (both `Cache-Control: public, max-age=3600`). On soft-fail (nil svc): JWKS → `{"keys":[]}`, openid-config → empty strings, both HTTP 200.
- `internal/auth/jwks_handler_test.go` — handler tests (shape, soft-fail, cache-control, content-type)
- `cmd/supabase-setup/main_test.go` — structural-mirror tests for third-party-auth (incl. unknown-field-name guard)

### Files modified
- `internal/auth/supabase_jwt.go` — REPLACED HS256 with ES256. `SupabaseJWTService` holds `*ecdsa.PrivateKey` + precomputed `jwk JWK`. `LoadECPrivateKey` accepts PKCS#8 + SEC1, rejects RSA + non-P256. `buildJWK` uses `x509.MarshalPKIXPublicKey` + DER-tail slice (Go 1.24-safe; avoids deprecated `pub.X/.Y`). `Kid()` exported for startup logging. NO HS256 fallback (hard cutover) — constructor errors if key/kid/issuer missing.
- `internal/auth/supabase_jwt_test.go` — full ES256 test suite (Trace + parent additions)
- `internal/server/server.go` — `RegisterPublicWellKnown(fn func(*gin.RouterGroup))` mounts routes on root group (no auth middleware)
- `cmd/api/main.go` — `NewSupabaseJWTService` soft-fail wiring; startup log `kid`; `JWKSHandler` registered via `RegisterPublicWellKnown`
- `cmd/supabase-setup/main.go` — Step 2 added: idempotent GET-then-POST to Supabase Management API `/v1/projects/{ref}/config/auth/third-party-auth` with `{jwks_url, oidc_issuer_url}`
- `internal/config/config.go` — added `Supabase` fields: `JWTPrivateKeyPEM`, `JWTPrivateKeyPath`, `JWTKid`, `JWTKidPath`, `JWKSIssuer`. Legacy `JWTSecret` kept for overlap window (loaded but NEVER read — remove post-deploy).
- `.env.example` — deprecated `SUPABASE_JWT_SECRET`; added ES256 + Management API vars

### CRITICAL smoke finding (NOT in design/spec)
Supabase's Management API silently requires `<issuer>/.well-known/openid-configuration` to exist. Its error message blames the JWKS URL ("could not fetch your JWKS URL") but the API actually probes the **OIDC discovery doc first** and never touches JWKS if discovery 404s. Fix: added `openidConfig` handler returning the 5 OIDC-Discovery-1.0-§3 required fields (`issuer`, `jwks_uri`, `response_types_supported`, `subject_types_supported`, `id_token_signing_alg_values_supported=["ES256"]`). **This handler has NO dedicated test yet — gap to close before/with commit.**

### Smoke result (2026-05-28, cloudflared tunnel)
End-to-end PASS:
- `GET /.well-known/jwks.json` (local + tunnel) → single JWK, kty=EC, crv=P-256, kid=`ffaf7472-da2f-49c3-9517-330b455e1086`
- `GET /.well-known/openid-configuration` (local + tunnel) → correct discovery doc
- `cmd/supabase-setup` → Vault secrets pushed + third-party auth issuer registered (Supabase fetched + accepted)
- signup + login → `supabase_token` minted: alg=ES256, kid matches, iss=tunnel URL, sub=App PG user_id, aud=[authenticated], role=authenticated, ttl=3600s
- Supabase REST `/rest/v1/conversations` with valid ES256 token → **HTTP 200 `[]`** (signature verified, RLS applied, new user has no rows)
- Same endpoint with tampered token → **HTTP 401 `PGRST301 No suitable key or wrong key type`** (signature actively checked)

### Architecture decision (2026-05-28)
User confirmed: **keep our own ES256 key**, do NOT use Supabase's native JWT signing key (`6A4CC4C2-F442-43AD-A9DD-1F559CCB9283`, ECC P-256, discovery at `…supabase.co/auth/v1/.well-known/jwks.json`). That native key is GoTrue's — its JWKS is `key_ops:["verify"]` only (private half not exposed), so we can't mint with it. Using it would mean delegating identity to Supabase Auth (abandoning custom auth handlers + making Supabase the identity authority). Both keys coexist on the project; Supabase routes verification by `iss` claim. Native key left untouched (GoTrue unused).

### Verification (Go-side)
- `go build ./...` clean; `go vet ./...` clean; `go test ./... -race` all OK
- `internal/auth/` coverage 31.9%; `LoadECPrivateKey` 100%; `jwks_handler.go` 100% (pre-openid-config addition)

### Known gaps before commit
1. `openidConfig` handler has no test (added during smoke, after Trace ran)
2. Stale HS256 doc-strings in `internal/auth/service.go:50,355` + `handler.go:398-399` (Swagger `@Description` still says HS256) — left for post-deploy follow-up that removes `JWTSecret`
3. `.env` holds an ephemeral trycloudflare URL (gitignored; rotate per smoke)

### Dev-loop notes for re-smoking B4.5
- API must run where it can read `secrets/` (host `go run`, not the container unless secrets/ is mounted). cloudflared tunnel → `cloudflared tunnel --url http://localhost:8080 --no-autoupdate`.
- Set `SUPABASE_JWKS_ISSUER` + `SUPABASE_JWKS_URL` to the tunnel URL BEFORE booting API (empty issuer → soft-fail → JWKS serves `{"keys":[]}`).
- `cmd/supabase-setup` also needs `SUPABASE_WEBHOOK_SECRET` + `SUPABASE_WEBHOOK_URL` (Vault step runs first); webhook isn't exercised in the ES256 smoke so any valid values work.
- `SUPABASE_DB_URL` direct conn: `postgresql://postgres:<SUPABASE_DB_PASSWORD>@db.zhuqlquisogwhnlpnrwx.supabase.co:5432/postgres`

---

## B5 — what landed (2026-05-29) — UNCOMMITTED

Match → DM conversation provisioning via the transactional outbox. Two new producers (mutual-match, unmatch), two new outbox events, an atomic provisioning RPC, the v2 messages-INSERT RLS, and the realtime publication on `messages`.

### Files created
- `supabase/migrations/20260528000001_provision_dm_rpc.sql` (+ down) — `provision_dm_conversation()` SECURITY DEFINER RPC: 1 conversations INSERT + 2 chat_participants INSERTs, all `ON CONFLICT DO NOTHING`. **Grant is service_role ONLY** (see security finding below).
- `supabase/migrations/20260528000002_realtime_publication.sql` (+ down) — idempotent DO-block adding `messages` to `supabase_realtime`.
- `supabase/migrations/20260528000003_messages_insert_rls_v2.sql` (+ down) — drops B1 `messages_insert_placeholder`, creates `messages_insert_v2`: `sender_id=auth.uid()` AND `chat_is_participant` AND `chat_user_active` AND not-blocked `NOT EXISTS` (group-chat-ready; refs `messages.conversation_id`, not `NEW.`).
- `internal/discovery/service_swipe_test.go`, `internal/match/service_test.go` (trace added/hardened these).

### Files modified
- `internal/supabase/client.go` — `CreateConversationDM` (POST /rest/v1/rpc/provision_dm_conversation) + `ArchiveConversation` (PATCH conversations.deleted_at). Imports outbox for payload types (same as B2's UpsertChatUser).
- `internal/outbox/dispatchers.go` — `ConversationCreateDMPayload`, `ConversationArchivePayload`, `NewConversationCreateDMHandler` (returns FK error → retry, does NOT swallow), `NewConversationArchiveHandler`; extended `SupabaseRestClient`.
- `internal/discovery/{service,repository,dto}.go` — `OutboxEnqueuer` iface (payload `any`); `CreateMatchWithOutbox` (match + legacy conv + enqueue in ONE gorm txn); Swipe allocates convID pre-txn, returns `SwipeResponse.ConversationID`.
- `internal/match/{service,repository}.go` — `OutboxEnqueuer` + local `ConversationArchivePayload`; `NewService(repo, enqueuer, db)`; `Unmatch` resolves conv read-only, skips+warns if nil, then `UnmatchTx`+archive enqueue in one txn.
- `cmd/api/main.go` (real outboxSvc+db into both services), `cmd/worker/main.go` (registers both handlers).

### SECURITY finding (caught in smoke — IMPORTANT, baked into migration + spec)
`REVOKE EXECUTE … FROM PUBLIC` is **NOT sufficient on Supabase**. Supabase ships `ALTER DEFAULT PRIVILEGES` that explicitly GRANT EXECUTE to `anon` + `authenticated` on every public-schema function — direct role grants, not PUBLIC, so they survive REVOKE FROM PUBLIC. After the original migration, `aclexplode(proacl)` showed `{postgres, anon, authenticated, service_role}` — meaning any user with a valid JWT could call the SECURITY DEFINER RPC and forge conversations / self-add as participant. Fix: `REVOKE EXECUTE … FROM PUBLIC, anon, authenticated;` (now in the migration + spec). Post-fix grant = `{postgres, service_role}`. **Re-verify this with aclexplode after any future function migration on Supabase.**

### Smoke result (2026-05-29, isolated PG on :5433 + cloudflared tunnel) — ALL PASS
- Migrations applied to hosted project via psql (no Supabase CLI installed).
- Mutual match (alice+bob) → outbox `conversation.create.dm status=sent attempts=1` → Supabase conversation `id`=Go-allocated convID, `kind=dm`, `source_id=match_id`, + 2 chat_participants (alice, bob). conversation_id is shared App-PG-local ↔ Supabase.
- RLS messages INSERT: participant-as-self → **201**; alice spoofing `sender_id=bob` → **403 42501**; non-participant carol → **403 42501**.
- Unmatch → outbox `conversation.archive sent attempts=1` → conversation `deleted_at` set.

### Other fixes during review (pre-trace)
3 spec bugs caught before Forge ran: RPC grant scope (the above), `NEW.conversation_id`→`messages.conversation_id` in RLS (would fail to apply), `chat_users_active`→`chat_user_active` (wrong fn name). Plus `map[string]interface{}`→`map[string]any` in match/repository.go UnmatchTx.

### Known gaps before commit
1. Pre-existing repo-wide gofmt churn (flags files B5 never touched, e.g. match/handler.go, cmd/api/main.go import order). NOT a B5 regression — left for a separate goimports cleanup commit. A goimports-enforcing CI would reject cmd/api/main.go import ordering.
2. `CreateMatchWithOutbox` + match.Unmatch txn closures have 0% unit coverage (no sqlite/sqlmock driver; only gorm postgres). Covered by the live smoke instead.

### Dev-loop notes for re-smoking B5
- Host PG occupies :5432 (not ours; rejects pairly). Run isolated smoke PG: `docker run -d --name pairly-smoke-pg -e POSTGRES_DB=pairly -e POSTGRES_USER=pairly -e POSTGRES_PASSWORD=pairly -p 5433:5432 postgres:16-alpine`, then `DATABASE_URL=postgres://pairly:pairly@localhost:5433/pairly?sslmode=disable go run ./cmd/migrate up`. Run API + worker with that DATABASE_URL.
- Apply Supabase migrations via `psql "$SUPABASE_DB_URL" -f <file>` (no supabase CLI on this box).
- RLS user-token check needs a live tunnel + `cmd/supabase-setup` re-registering the fresh issuer (same flow as B4.5).

---

## B6 — what landed (2026-06-13) — UNCOMMITTED

Booking → coach_dm conversation provisioning. Confirm provisions, Cancel archives, Complete keeps open (§J.2 #1). All booking kinds (incl. diet_plan) provision — user-confirmed.

### Files created
- `supabase/migrations/20260529000001_provision_coach_dm_rpc.sql` (+ down) — `provision_coach_dm_conversation` SECURITY DEFINER, kind='coach_dm', source_id=booking_id, ON CONFLICT DO NOTHING; **REVOKE FROM PUBLIC, anon, authenticated** + GRANT service_role (B5 lesson baked in — grant verified `{postgres,service_role}` first try).
- `migrations/000014_add_booking_conversation_id.{up,down}.sql` — nullable `bookings.conversation_id UUID`; set in Confirm's txn, read by Cancel for the archive payload.
- `internal/booking/service_test.go` — 8 tests.

### Files modified
- `internal/booking/{model,service,repository,dto}.go` — `OutboxEnqueuer` iface; `NewService(repo, notifier, log, enqueuer, db)`; `ConfirmTx` (CAS pending→confirmed + conversation_id + create.coach_dm enqueue, one txn; RowsAffected!=1→ErrInvalidTransition pre-enqueue); `CancelTx` (CAS + archive enqueue iff ConversationID!=nil, reason booking_cancelled); Complete unchanged (NO event); `BookingResponse.ConversationID *string` omitempty.
- `internal/supabase/client.go` — `CreateConversationCoachDM`; `internal/outbox/dispatchers.go` — payload + handler (returns errors → retry), SupabaseRestClient now 5 methods.
- `cmd/api/main.go:191` (outboxSvc+database wired), `cmd/worker/main.go:57` (handler registered).

### Notes
- Outbox `aggregate_id` for create.coach_dm is the **booking_id** (domain aggregate), unlike B5 where it was the conversation_id. Payload carries conversation_id. Query the outbox by booking_id, not conv_id.
- No new RLS / realtime migrations — B5's `messages_insert_v2` is kind-agnostic; `messages` already published.
- Trace hardening: zero defects, no spec drift.

### Smoke result (2026-06-13) — ALL PASS
- **Supabase project was AUTO-PAUSED** (INACTIVE; ~2 weeks idle). Restored via Management API `POST /v1/projects/{ref}/restore`; ACTIVE_HEALTHY in <1 min, DNS back ~10s later. **Expect this whenever the project sits idle ≥1 week** — check `GET /v1/projects/{ref}` status first if supabase.co hostnames NXDOMAIN.
- coach_dm RPC migration applied via psql; grant check `{postgres,service_role}` ✓.
- No tunnel needed (provisioning is worker/service_role-side only).
- Confirm: response carries conversation_id; bookings.conversation_id set; outbox sent attempts=1; Supabase conversation kind=coach_dm, source_id=booking_id, + 2 participants (client, coach) ✓.
- Cancel confirmed → archive sent reason=booking_cancelled, deleted_at set ✓.
- Cancel pending → HTTP 200, conv_id NULL, no archive row ✓.
- Complete → HTTP 200, outbox count unchanged, deleted_at stays null ✓.
- Dev shortcut: promote provider via `UPDATE users SET role='coach'` then re-login (JWT carries role).
- Remaining: B8 (legacy chat removal).

---

## B7 — Presence — ALREADY COMPLETE (no separate work; landed in B3 df402c9)

Investigated 2026-06-13 when picking up "B7 — presence." The full webhook decision tree
— including the presence skip and the last_seen_at backup — was built ahead by forge during
B3 and committed in `df402c9`. Nothing new to implement.

### What's already in place (all committed, building, green)
- **Table + RLS + realtime:** `chat_presence` table (`20260525000001` baseline), RLS policies
  (`20260525000002`), realtime publication membership (`20260528000002`). No new migration needed.
- **Client probe:** `internal/supabase/client.go:271` `IsPresent(ctx, conversationID, userID)` →
  `GET /rest/v1/chat_presence?...&joined_at=gte.<5m ago>&limit=1` with service_role apikey.
- **Trigger payload:** `20260526000002_message_webhook_trigger.sql` resolves `v_recipient_id` from
  `chat_participants` and includes `recipient_id` in the JSON body (design §E.6 chosen option).
- **Decision tree:** `internal/notification/service.go` `HandleNewMessageWebhook` — Step 2 presence
  (`s.presence.IsPresent`, fail-open on error), Step 3 last_seen_at <90s (`repo.GetLastSeenAt`),
  Step 4 feed row, Step 5 no-tokens skip, Step 6 FCM dispatch. `PresenceChecker` consumer-local
  interface (`service.go:16`) wired to the real `supabaseClient` at `cmd/api/main.go:164`.
- **Unit coverage:** `internal/notification/webhook_test.go` — `TestHandleWebhook_PresenceTrue_SkipFCM`,
  `TestHandleWebhook_LastSeenRecent_SkipFCM`, `TestHandleWebhook_NoTokens_SkipFCM`,
  `TestHandleWebhook_Dispatch`, `TestHandleWebhook_PresenceError_FailOpen`,
  `TestHandleWebhook_FeedRowWrittenBeforeTokenCheck`. All pass.

### Live presence smoke (2026-06-13) — ALL PASS
Ran the design §B7 exit test against **live Supabase** (project `zhuqlquisogwhnlpnrwx`, awake).
Method: real `cmd/api` bound to live Supabase + an isolated docker App PG on :5433 (migrated, recipient
`f12f895b…` seeded with a device token and `last_seen_at = now()-1h` so recency doesn't mask the result).
Drove the webhook with a correctly-HMAC-signed POST standing in for pg_net (the trigger's
recipient-resolution + HMAC + pg_net POST are already proven in B3/B5/B6; the tunnel/Vault is pure
plumbing). Toggled `chat_presence` rows in Supabase via service_role between cases. Asserted on the
`notifications` feed-row count — deterministic because the presence/last_seen skip branches return
**before** the Step-4 feed-row insert, while dispatch writes one. Each POST used a fresh `message_id`
to avoid the idempotency cache.

| Case | chat_presence | HTTP | notifications | Branch proven |
|---|---|---|---|---|
| A | fresh row (`joined_at = now()`) | 200 | 0 | presence skip — log `"recipient present, skipping FCM"` |
| B | no row | 200 | 1 | dispatch (real `IsPresent` → false) |
| C | stale row (`joined_at = now()-10m`) | 200 | 2 | dispatch — `joined_at >= now()-5m` filter excluded the stale row |

Case C is the key live-only proof: a stale presence row does **not** suppress the push, validating the
real PostgREST `IsPresent` query string + 5-minute freshness filter against hosted Supabase. Route note:
the webhook is mounted under the `/api/v1` prefix → `POST /api/v1/internal/webhooks/supabase/new-message`.
Teardown: API stopped, docker :5433 PG removed, Supabase `chat_presence` cleaned (count `*/0`).

**B7 is fully closed — implementation, unit tests, and live smoke all green. Only B8 remains.**

---

## B8 — Legacy chat removal / hard cutover (2026-06-14)

Final Phase 5 step. App-PG no longer owns chat — chat lives in Supabase; local Postgres only mirrors
`conversation_id` for outbox event emission. Hard cutover, **no feature flag**.

### What landed
- **DELETED** `internal/chat/` (dto, handler, model, repository, service) — the legacy local chat domain.
- **Migrations** (App-PG, golang-migrate via `cmd/migrate`):
  - `000015_add_match_conversation_id` — up: `ALTER TABLE matches ADD COLUMN conversation_id UUID` (nullable —
    legacy matches may have none) + backfill `UPDATE matches SET conversation_id = c.id FROM conversations c
    WHERE c.match_id = matches.id` (runs **while `conversations` still exists**, i.e. before 000016). down: DROP COLUMN.
  - `000016_drop_legacy_chat_tables` — up: `-- approved-destructive` marker (line 2) + DROP TABLE IF EXISTS in FK
    order `message_reads → messages → conversations`. down: recreate the 3 tables **byte-identical to 000006**
    (trace verified via diff: columns, types, FKs, ON DELETE CASCADE, indexes, supabase_realtime publication block).
- `internal/match` — Match gains `ConversationID *uuid.UUID`; old `Conversation` struct removed; `GetMatches` LEFT JOIN
  dropped; `MessagePreview`/`Preview` removed (**BREAKING: no `preview` key in GET /api/v1/matches**); `Unmatch` reads
  `m.ConversationID` directly (nil-guard preserved → no archive event for legacy null-conversation matches).
- `internal/discovery` — Match gains `ConversationID`; `Conversation` struct + `CreateConversation` removed;
  `CreateMatchWithOutbox(conv *Conversation)` → `(convID uuid.UUID)`, no local conversations write; Swipe sets
  `match.ConversationID = &convID`.
- `cmd/api/main.go` — chat import + chatRepo/chatSvc/chatH wiring removed (chatadmin presign retained).
- `docs/swagger.{json,yaml}` + `docs/docs.go` regenerated — no `/conversations` or `/messages` CRUD, no MessagePreview;
  chatadmin presign endpoint retained.

### Trace hardening (zero defects, no code changes)
`go build/vet/test ./... -race` all exit 0. No surviving live refs to deleted symbols. 000016 down == 000006 (diff-clean).
Note: the CI destructive-migration gate (`.github/workflows/supabase-migrate.yml`) scans `supabase/migrations/` only —
B8's destructive migration is in `migrations/` (App-PG, a different DB/migration system), so the gate neither blocks nor
needs to; the `-- approved-destructive` marker is harmless convention. Swipe→conversation_id and unmatch-null-conversation
no-archive both already unit-covered (`TestSwipe_MutualMatch_EnqueuesConversationCreateDM`, `TestUnmatch_NoConversation_SkipsEnqueue`).

### Live smoke — local docker stack (App-PG), 2026-06-14, ALL PASS
Stack brought up with migrations auto-applied; api preflight `version=16`. (Host 5432 occupied → dropped the postgres
host port via the existing override's `ports: !reset []`, used `docker compose exec` for psql; firebase secret temporarily
0644 to let the non-root container read it, restored 0600 at teardown.)

| # | Check | Result |
|---|---|---|
| 1 | Migrate to 000016: legacy tables gone, `matches.conversation_id uuid` nullable, version 16 clean | ✅ |
| 2 | Mutual swipe (A♥B, B♥A) → `matched:true` + `conversation_id` returned | ✅ |
| 2 | DB chain consistent: matches.conversation_id == outbox `conversation.create.dm` aggregate_id == payload.conversation_id == returned id; exactly 1 event; no conversations row (table gone) | ✅ |
| 3 | `GET /api/v1/matches` → 200, keys `created_at,id,other_user,user_a_id,user_b_id` — no `preview`/`last_message_at`/`last_message_text` | ✅ |
| 4 | Unmatch (conversation_id set) → 204 + exactly one `conversation.archive` event | ✅ |
| 5 | Unmatch legacy match (conversation_id NULL) → 204, archive count unchanged (no spurious event), row soft-deleted | ✅ |
| 6 | 000016 down SQL runs clean under `BEGIN…ROLLBACK` + ON_ERROR_STOP → recreates 3 tables, real schema untouched | ✅ |

Teardown: `docker compose down`; firebase secret restored 0600; override restored to original commented state.

**Phase 5 is COMPLETE.** All sub-phases B1–B8 implemented, hardened, and live-smoked. Remaining parked follow-ups
(not blockers): repo-wide goimports cleanup commit; post-deploy removal of the now-unused `SUPABASE_JWT_SECRET` config
field + stale HS256 Swagger doc-strings.
