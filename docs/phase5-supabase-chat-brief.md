# Phase 5 — Supabase Chat: Atlas Design Brief

**Purpose:** self-contained brief for spawning @atlas to design Phase 5. Re-spawning Atlas in any future session should be one line:
> "Spawn @atlas with the brief in `docs/phase5-supabase-chat-brief.md`. Output to `docs/phase5-supabase-chat-design.md`. Read `docs/supabase-chat-deferred-features.md` first — don't design anything listed there."

This brief captures every constraint, scope, and deliverable agreed in the planning conversation. Atlas reads this brief + the deferred-features ledger + the listed source files; produces one design doc; does not write code or migrations.

---

## Phase goal

Move chat ownership to **Supabase entirely** — schema, RLS, realtime fan-out, storage. Drop the existing in-Postgres chat code (`internal/chat/*` + `migrations/000006_create_chat_tables.up.sql` tables) in a final cleanup step. Coordinate the two systems via three thin seams:

1. **Outbox sync** Go → Supabase (eventually consistent, write-behind).
2. **HMAC-signed DB webhook** Supabase → Go (fires FCM when recipient is offline).
3. **Dual JWT** — Go mints a Supabase HS256 JWT alongside its app JWT on login.

---

## Context (Atlas: read these in full before designing)

- **Repo root:** `/home/sahilpervez/Desktop/work/pairly-fit-backend`
- **Stack:** Go 1.24, module `github.com/pairly/fit-backend`, Gin + GORM + PostgreSQL + JWT(HS256) + FCM + Supabase + swaggo + Docker. 5-file-per-domain convention (`model.go`, `dto.go`, `repository.go`, `service.go`, `handler.go`).
- **Existing chat (to be deleted):** `internal/chat/{model,dto,repository,service,handler}.go`. Tables `conversations`, `messages`, `message_reads` live in the app's local Postgres via `migrations/000006_create_chat_tables.up.sql`. That migration's `ALTER PUBLICATION supabase_realtime ADD TABLE ...` block is a confirmed no-op against our local PG (no such publication on a plain Postgres).
- **Supabase wiring (currently dead-code):**
  - `internal/supabase/client.go` — only a `Ping` method, never called.
  - `internal/storage/supabase.go` — BlobStore impl never invoked because the `pairly-fit-media` bucket doesn't exist in the hosted project (empirically verified).
- **Hosted Supabase project ref:** `zhuqlquisogwhnlpnrwx` (full URL in `.env`).
- **Env config to extend:** `internal/config/config.go` already loads `SUPABASE_URL`, `SUPABASE_SERVICE_ROLE_KEY`, `SUPABASE_ANON_KEY`, `SUPABASE_JWT_SECRET` (the last two loaded but unused — `SUPABASE_JWT_SECRET` exists for exactly the JWT-minting use this design unlocks). New vars introduced by this phase: `SUPABASE_WEBHOOK_SECRET`, `SUPABASE_DB_URL` (for the worker).
- **Handler wiring:** `cmd/api/main.go:160-262`.
- **Existing FCM path:** `internal/notification/` + `internal/push/` package, already wired for match push.
- **Deferred ledger (mandatory pre-read):** `docs/supabase-chat-deferred-features.md` — Atlas references it where relevant ("future: see deferred ledger §X"), but does NOT design anything listed there.
- **Reference design style:** `docs/phase4.6-admin-design.md` (Atlas tone/format), `docs/phase4-plan.md` (breadth).
- **Resume protocol:** `memory/phase5_supabase_chat_resume.md` will be created by Quill *after* Atlas's design lands. Atlas does NOT create it.

---

## Hard constraints (LOCKED — do NOT re-litigate)

1. **Hard cutover.** Dev phase. Drop `internal/chat/` + the three tables in the final phase step. No feature flag, no phased rollout.
2. **Hosted Supabase only.** No local Supabase stack in docker. No `supabase start`.
3. **No manual dashboard work, ever.** Schema, RLS, triggers, webhooks, buckets, bucket policies, Vault placeholders — all live in `supabase/migrations/` SQL files applied by Supabase CLI (`supabase db push`) in CI. Vault *values* get pushed by a new one-shot `cmd/supabase-setup` Go program reading from env (so secrets never land in git).
4. **Separate `cmd/worker` service.** Outbox drain is its own binary + container, not a goroutine inside the API process.
5. **JWT minting.** Go signs HS256 with the existing `SUPABASE_JWT_SECRET`. Claims: `sub=user_id`, `aud="authenticated"`, `role="authenticated"`, `exp=now+1h`. Login / signup / refresh responses gain a `supabase_token` + `supabase_token_expires_in` field. New endpoint `POST /api/v1/auth/supabase-token` refreshes just the Supabase JWT.
6. **Webhook security — pure SQL.** Trigger uses `pg_net.http_post` + `pgcrypto.hmac()` + Supabase Vault for the secret. HMAC-SHA256 hex in `X-Pairly-Signature` header. Migration creates Vault placeholder rows; real values pushed by `cmd/supabase-setup`. **NO Edge Function for v1.**
7. **Webhook delivery — fire-and-forget for v1.** Lost FCM on Go-side downtime is acceptable (chat itself is durable in Supabase, mobile resyncs on next open). Durable `webhook_outbox` + `pg_cron` retry is in the deferred ledger.
8. **Presence — option B.** Mobile client writes to a `chat_presence` table on Realtime channel join. Webhook reads from there; `users.last_seen_at` (already in our schema) is the backup signal.
9. **Chat scope v1 = `dm` + `coach_dm`.** Both 1:1, exactly 2 participants.
   - `dm` provisioned from a `matches` row (existing flow).
   - `coach_dm` provisioned from a confirmed `bookings` row (one coach can have many isolated 1:1s with different clients — these are NOT groups).
   - `conversations.kind` is a string column so future kinds (group, event meetup, coach group program — all in deferred ledger) slot in.
10. **Storage layout:**
    - `chat-attachments` — NEW bucket, private, RLS gated by `chat_participants` — for chat images / GIFs.
    - User avatars STAY in current `pairly-fit-media` Supabase Storage path under our existing BlobStore (no change to user/photo paths).
    - Egress mitigations: image transforms for thumbnails in chat lists, signed URLs with 1h TTL, `cacheControl: '86400'` on uploads.
11. **Edge Functions skipped for v1.** Bootstrap an empty `supabase/functions/` directory with `config.toml` so future Edge Functions slot in without restructuring.

---

## Deliverables (Atlas writes ALL of this into `docs/phase5-supabase-chat-design.md`)

### A. Architecture (top of doc)
- Top-level diagram of the two-data-plane system + the three seams (outbox / webhook / dual-JWT).
- **Data ownership table** — for every entity (users, profiles, matches, blocks, conversations, messages, chat_users, message_reads, chat_attachments, chat_presence, device_tokens, notifications): owner DB, sync direction, sync mechanism.
- **Identity model** — how Go's `user_id` flows into Supabase's `auth.uid()` via the minted JWT, with claim shape.

### B. The outbox
- `supabase_outbox` table schema in app Postgres.
- **Event-type catalogue** with payload shape for each (minimum: `user.upsert`, `user.delete`, `conversation.create.dm`, `conversation.create.coach_dm`, `block.upsert`, `block.delete` — Atlas adds what they find).
- Worker drain loop pseudocode: `FOR UPDATE SKIP LOCKED`, exponential backoff, dead-letter at N attempts, idempotency strategy.
- How `cmd/worker` shares config / DB connection with `cmd/api` without duplicating wiring (probably `internal/platform/db` + `internal/config`).

### C. Supabase schema (narrative — SQL is Quill's job)
- Tables: `chat_users` (Go user mirror), `conversations`, `chat_participants`, `messages`, `message_reads`, `chat_blocks`, `chat_presence`. Columns, types, FKs, indexes.
- **RLS policies** for every table × every operation (SELECT / INSERT / UPDATE / DELETE). Show predicate logic including how `chat_blocks` and `chat_users.is_banned` / `deleted_at` enter the picture.
- Realtime publication membership (`ALTER PUBLICATION supabase_realtime ADD TABLE ...`).
- Storage bucket entry in `storage.buckets` + bucket-level RLS in `storage.objects` for `chat-attachments`.
- Triggers:
  - `messages` AFTER INSERT → HMAC-signed webhook to Go's `/internal/webhooks/supabase/new-message`.
  - Any others Atlas identifies (e.g. `chat_users` audit).

### D. JWT + auth flow
- Exact claim shape for the minted Supabase JWT.
- `MintSupabaseToken(userID) (string, error)` signature + home (`internal/auth/supabase_jwt.go`).
- Modified auth handler responses (login / signup / refresh).
- Refresh endpoint contract (`POST /api/v1/auth/supabase-token`).
- Staleness window if a user is banned / deleted in Go after a JWT is minted — mitigation.

### E. Webhook flow (the FCM seam)
- SQL skeleton for the trigger (`pg_net.http_post`, `pgcrypto.hmac`, Vault).
- Header schema (`X-Pairly-Signature`, `X-Pairly-Event`, `Content-Type`).
- Go endpoint contract: path, method, headers validated, body shape, response codes (incl. idempotency 200).
- Idempotency strategy (dedupe table or Redis with `message_id` — Atlas picks one).
- Recipient resolution (how Go finds the other participant from the webhook payload).
- "Should I send FCM?" decision tree: check `chat_presence` → fall back to `users.last_seen_at` → respect `notification_preferences` / mute → send.
- HMAC validation in Go (constant-time compare).

### F. Presence flow
- `chat_presence` table schema.
- Mobile contract: when to INSERT / UPSERT, when to DELETE.
- Stale-row cleanup strategy (probably `pg_cron`; v1 might just predicate on `joined_at < NOW() - interval '5m'`).
- Interaction with `users.last_seen_at` (Go-owned, NOT synced; webhook reads it via local DB query in Go).

### G. Migration tooling
- Repo layout: `supabase/{config.toml, migrations/, functions/, seed.sql}`.
- CI workflow (GitHub Actions) for `supabase db push` — auth via `SUPABASE_ACCESS_TOKEN` + project ref.
- `cmd/supabase-setup` — what it does (push Vault secret values, ensure buckets if not idempotent in SQL), idempotent, run post-migrate.
- Migration file naming (timestamped). Initial migration list:
  1. Chat schema baseline (tables, FKs, indexes)
  2. RLS policies
  3. Realtime publication
  4. Storage bucket + bucket RLS
  5. Webhook trigger + Vault placeholders
  6. `chat_presence` + stale-cleanup helper
  - (more if Atlas sees them)
- How devs run migrations against the hosted project from their laptop (`supabase link` + `supabase db push`). Guardrails against accidental prod pushes.

### H. Code structure in the Go repo

New packages:
- `internal/chatadmin/` (replaces `internal/chat/`) — admin-side: creating conversations on match/booking, mirroring users, presigned uploads.
- `internal/outbox/` — model, repository, worker loop, dispatchers.
- `internal/auth/supabase_jwt.go` — token minting.
- `cmd/worker/main.go` — outbox drain binary.
- `cmd/supabase-setup/main.go` — one-shot Vault + bucket bootstrap.

Modified:
- `internal/auth/handler.go`, `internal/auth/service.go` (return `supabase_token`).
- `internal/notification/` (new webhook receiver handler).
- `cmd/api/main.go` (handler wiring).
- `internal/config/config.go` (new env vars).
- `.env.example` (new env vars).

Deleted in cleanup step:
- `internal/chat/` entirely.
- Migration to drop `conversations`, `messages`, `message_reads` from app Postgres.

### I. Sequence diagrams (mandatory, mermaid)

Cover at minimum these 16 scenarios, grouped:

**Onboarding / lifecycle**
1. New user signup → outbox `user.upsert` → worker upserts `chat_users` → mobile receives Supabase JWT on login response.
2. User updates display name / avatar → outbox → `chat_users` updated.
3. User soft-deletes account → outbox → `chat_users.deleted_at` set → RLS hides their messages.
4. Admin bans user → outbox → `chat_users.is_banned=true` → RLS denies their inserts.

**Conversation lifecycle**
5. Mutual swipe → match in Go → outbox `conversation.create.dm` → worker creates `conversations` + 2 `chat_participants` in Supabase.
6. Confirmed booking → outbox `conversation.create.coach_dm` → same flow with `kind='coach_dm'`.
7. User blocks another → outbox → `chat_blocks` row → RLS denies inserts between the pair.
8. User unmatches → outbox → conversation archived (soft-delete via `deleted_at`).

**Message flow**
9. Mobile sends text → INSERT into `messages` via Supabase PostgREST directly (RLS validates) → Realtime fans out → trigger fires HMAC webhook → Go validates HMAC → checks `chat_presence` + `last_seen_at` → FCM push if recipient offline.
10. Mobile sends image → asks Go for presigned upload + new message_id → PUTs to `chat-attachments` → INSERTs message with `kind='image'`, `attachment_key=...` → same fan-out + webhook path.
11. Mobile marks message read → INSERT into `message_reads` → Realtime updates sender's UI (no push).
12. Realtime drops, message arrives, mobile reconnects → fetches `messages WHERE conversation_id=? AND created_at > last_seen` via PostgREST (RLS still applies).

**Presence**
13. Mobile opens chat → subscribes to Realtime channel + UPSERTs `chat_presence` row → webhook reads it for future messages.

**Failure modes**
14. Go's FCM endpoint is down when webhook fires → push lost (acceptable v1, mobile resyncs on next open). Reference deferred-ledger `webhook_outbox` entry.
15. Outbox worker is down for 10 min → profile/conversation creates queue → alert when `outbox.pending > threshold` → drain catches up.
16. Vault secret rotation mid-flight → in-flight HMAC computed with old secret arrives at Go after env rotation → request fails 401 → mobile-side retries are unaffected (different message_id). Document the rotation runbook.

### J. Failure modes / open questions (mandatory)
- Explicit table of failure modes × detection × recovery × blast radius.
- Open questions where Atlas couldn't decide without product/user input.

### K. Internal phase breakdown (B1–B8)

For each phase: scope, primary deliverables, exit criteria. Mark which can run in parallel.

- **B1.** Foundation — Supabase CLI bootstrap, baseline schema migration, RLS skeleton, JWT minting.
- **B2.** Outbox + `cmd/worker`.
- **B3.** Webhook (pg_net + HMAC + Vault + Go receiver).
- **B4.** Storage (bucket, RLS, presign endpoint).
- **B5.** Match → conversation provisioning (`dm`).
- **B6.** Booking → conversation provisioning (`coach_dm`).
- **B7.** Presence (`chat_presence` table + trigger + FCM filter).
- **B8.** Legacy chat removal (drop tables, delete `internal/chat/`, swagger regen).

---

## Out of scope for this design pass

Everything in `docs/supabase-chat-deferred-features.md`. Atlas references it where appropriate but does NOT design those features.

---

## Atlas output contract

- One file: `docs/phase5-supabase-chat-design.md`.
- No SQL files, no Go files, no migration files — those are Quill's job after Atlas.
- Match the depth of `docs/phase4.6-admin-design.md` × the breadth of `docs/phase4-plan.md`.
- On completion: return a short (≤200 word) summary + the list of open questions for the user.
