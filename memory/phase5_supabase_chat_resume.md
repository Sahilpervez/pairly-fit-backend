# Phase 5 — Supabase Chat: Resume / Progress Doc

**Purpose:** self-contained continuation point for cross-session Phase 5 work. Read this FIRST in any new session that picks up Phase 5.

**Last updated:** 2026-05-25 (after B1 implementation landed locally — uncommitted).

---

## Phase 5 status board

| Sub-phase | Status | Owner | Notes |
|---|---|---|---|
| Design (Atlas) | ✅ DONE | atlas → user-reviewed | `docs/phase5-supabase-chat-design.md`, decisions locked §J.2 on 2026-05-25 |
| Deferred ledger | ✅ DONE | claude (parent) | `docs/supabase-chat-deferred-features.md`, includes mute v1.1 entry |
| Brief (re-spawn doc) | ✅ DONE | claude (parent) | `docs/phase5-supabase-chat-brief.md` |
| **B1 — Foundation** | ✅ DONE (uncommitted) | quill → forge (clipped) → claude (took over) | see below |
| B2 — Outbox + cmd/worker | ✅ IMPL DONE (uncommitted) | quill → forge (clipped 2×) → claude (took over) | spec at docs/phase5-b2-spec.md; see B2 block below |
| B3 — Webhook (pg_net + HMAC + Vault) | ⏳ pending | quill → forge | parallelizable with B2 |
| B4 — Storage (bucket, RLS, presign) | ⏳ pending | quill → forge | depends on B1, B2 |
| B5 — Match → conversation provisioning (dm) | ⏳ pending | quill → forge | depends on B1, B2, B3 |
| B6 — Booking → conversation provisioning (coach_dm) | ⏳ pending | quill → forge | depends on B5 |
| B7 — Presence (chat_presence FCM filter) | ⏳ pending | quill → forge | depends on B3, B5 |
| B8 — Legacy chat removal | ⏳ pending | quill → forge | LAST step; depends on B5 + B6 verified |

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

## Outstanding before B3 starts

B1 (closed):
- [x] B1 implementation + tests committed (`6cf4e36` + `62b7552`)
- [x] Hosted Supabase deploy + docker smoke (2026-05-25)

B2 (closed):
- [x] Spec landed (2026-05-26, `docs/phase5-b2-spec.md`)
- [x] Implementation committed (`ca1226c` — feat(chat): phase 5 B2 — outbox + worker drain)
- [x] Docker smoke against hosted Supabase (2026-05-26, both event types drain in 2s; deleted_at populated; SIGTERM clean; /healthz live)
- [x] Unit tests landed (2026-05-26 via trace — 30 new tests across 3 files; see "B2 unit tests landed" block above)
- [ ] Test commit (suggested header: `test(chat): phase 5 B2 unit tests for outbox drain + supabase REST client`)

When the test commit lands → spawn quill for B3 (webhook + pg_net + HMAC + Vault per design §K-B3).
