# Phase 5 — Supabase Chat: System Design

Status: design only (no code, no SQL). Next: `@quill` turns this into a file-by-file spec, then `@forge` implements, then `@trace` hardens.

Companion docs (read in this order):
1. `docs/phase5-supabase-chat-brief.md` — the contract Atlas is satisfying.
2. `docs/supabase-chat-deferred-features.md` — anything listed there is *out of scope* for this design. References below are tagged `[DEFERRED §<section>]`.

---

## A. Architecture

### A.1 Top-level diagram

```
                       ┌──────────────────────────────┐
                       │            Mobile             │
                       │   (Go JWT + Supabase JWT)     │
                       └─────┬──────────────┬──────────┘
                             │              │
                  HTTPS+JWT  │              │ Supabase PostgREST
                 (app data,  │              │  + Realtime WS
                 chat admin) │              │  + Storage HTTPS
                             ▼              ▼
        ┌────────────────────────────┐   ┌──────────────────────────────────┐
        │       Go API (cmd/api)     │   │     Hosted Supabase (zhuq…)      │
        │  ──────────────────────    │   │  ──────────────────────────      │
        │  auth, users, matches,     │   │  chat_users, conversations,      │
        │  bookings, blocks, push,   │   │  chat_participants, messages,    │
        │  subscriptions, presigns   │   │  message_reads, chat_blocks,     │
        │                            │   │  chat_presence, storage          │
        │  WRITES supabase_outbox    │   │  ───────── seams ─────────       │
        │  in same txn as the        │   │  pg_net + pgcrypto + Vault       │
        │  domain mutation           │   │  → fires HMAC webhook to Go      │
        └────┬───────────────────────┘   └────┬─────────────────────────────┘
             │                                │
             │ (1) drains outbox              │ (2) HMAC webhook on
             │     via service_role           │     messages INSERT
             ▼                                │
        ┌────────────────────────────┐        │
        │     Go Worker (cmd/worker) │        │
        │  ──────────────────────    │        │
        │  loops over supabase_outbox│        │
        │  FOR UPDATE SKIP LOCKED,   │        │
        │  applies each event via    │        │
        │  Supabase service_role     │        │
        └────────────────────────────┘        │
                                              │
                                              ▼
                                  ┌────────────────────────┐
                                  │ Go API webhook handler │
                                  │ /internal/webhooks/    │
                                  │  supabase/new-message  │
                                  │  → verifies HMAC       │
                                  │  → decides FCM         │
                                  │  → calls push.Pusher   │
                                  └────────────────────────┘
                                              │
                                              ▼
                                          FCM → device

      (3) on auth login/signup/refresh, Go mints a Supabase JWT (HS256
          over SUPABASE_JWT_SECRET) and returns it alongside the app JWT
          so the mobile client can talk to Supabase with auth.uid()=user.id.
```

Three seams, each owning a single concern:

| Seam | Direction | Mechanism | Consistency | Owns |
| --- | --- | --- | --- | --- |
| 1. Outbox | Go → Supabase | `cmd/worker` drain | eventually consistent | Mirroring users/blocks; provisioning conversations |
| 2. Webhook | Supabase → Go | `pg_net.http_post` + HMAC | fire-and-forget (v1) | FCM push for new messages |
| 3. Dual JWT | Go → Mobile → Supabase | HS256 minting + JWKS-free | minted per session | Identity (`auth.uid()`) inside Supabase RLS |

### A.2 Data ownership table

| Entity | Owner DB | Source of truth | Sync direction | Sync mechanism | Replication notes |
| --- | --- | --- | --- | --- | --- |
| `users` | App PG | App PG | App → Supabase | outbox `user.upsert` / `user.delete` | RLS predicates read mirror; on conflict update on `id` |
| `profiles` (display_name, avatar_url, etc.) | App PG | App PG | App → Supabase | folded into `user.upsert` payload | Only the *visible* subset goes to `chat_users` |
| `matches` | App PG | App PG | none | n/a | App-only entity; conversation gets `source_id=match.id` and a `kind='dm'` |
| `bookings` | App PG | App PG | none | n/a | App-only entity; conversation gets `source_id=booking.id` and `kind='coach_dm'` |
| `conversations` (Supabase) | Supabase | Supabase | App → Supabase (create only) | outbox `conversation.create.{dm,coach_dm}` / `conversation.archive` | Lifecycle ops (archive on unmatch) flow via outbox |
| `messages` | Supabase | Supabase | mobile writes direct via PostgREST | none (Go never writes) | RLS-gated INSERT/SELECT; UPDATE/DELETE blocked v1 |
| `chat_users` (Supabase mirror) | Supabase | App PG (mirrored) | App → Supabase | outbox `user.upsert` | RLS uses this for ban/delete checks; mobile reads it for display name/avatar |
| `message_reads` | Supabase | Supabase | mobile writes direct | none | RLS: participant-only |
| `chat_attachments` (storage bucket) | Supabase Storage | Supabase Storage | mobile uploads via signed URL | none (Go presigns) | Bucket private; RLS on `storage.objects` |
| `chat_presence` | Supabase | Supabase (mobile-authored) | mobile writes direct | none (Go reads via service_role in webhook) | TTL'd via `joined_at < now() - 5m` |
| `chat_blocks` | Supabase (mirror) | App PG (`blocks` table from moderation) | App → Supabase | outbox `block.upsert` / `block.delete` | RLS: symmetric — A blocks B implies B cannot insert to a conv with A |
| `device_tokens` (`push_tokens`) | App PG | App PG | none | n/a | Webhook reads via Go's local DB; FCM delivery stays in Go |
| `notifications` (in-app feed) | App PG | App PG | none | n/a | Webhook writes a feed row before pushing; same path as today |
| `users.last_seen_at` | App PG | App PG | none | n/a | Webhook reads it via Go's local DB during the "should I push?" decision |
| `auth.users` (Supabase Auth) | unused | n/a | n/a | n/a | We do not use Supabase Auth; we mint JWTs ourselves |

### A.3 Identity model

Every API call from mobile carries **two** bearer tokens:

- `Authorization: Bearer <app_jwt>` for Go endpoints (existing).
- `Authorization: Bearer <supabase_jwt>` for Supabase PostgREST / Realtime / Storage (new).

Both JWTs are HS256, both have `sub=user_id` (Go's `uuid` cast to text). The Supabase JWT additionally carries:

```jsonc
{
  "sub":  "<user_uuid>",          // = users.id in Go
  "aud":  "authenticated",
  "role": "authenticated",        // PostgREST routes this to the row-level-secured "authenticated" role
  "iss":  "pairly-fit-api",       // identifies our minter; useful in audit logs
  "iat":  <unix-now>,
  "exp":  <unix-now + 1h>
}
```

Signed with `SUPABASE_JWT_SECRET` (already loaded in `internal/config/config.go:127`, never used until now). Supabase verifies the signature against the same secret stored in its project settings and surfaces the user id as `auth.uid()` in every RLS predicate.

Staleness window (1h max): see §D.5.

---

## B. The outbox

### B.1 Why an outbox at all

Two failure modes we refuse to ship into prod:
1. **Distributed transaction**: writing to App PG and Supabase in the same handler creates a no-rollback hole. If Supabase 500s after the App PG commit, mobile sees a user but the chat mirror is missing.
2. **Best-effort post-commit call**: same hole inverted — if the API process crashes between commit and the Supabase POST, the mirror is permanently inconsistent.

The outbox solves both: the domain mutation and the outbox row commit together. A separate worker drains the outbox at-least-once, with idempotent payloads.

### B.2 Table schema (App PG)

`supabase_outbox`:

| Column | Type | Notes |
| --- | --- | --- |
| `id` | `UUID` PK | `gen_random_uuid()` |
| `event_type` | `TEXT` NOT NULL | enum-shaped string (see §B.3); index for backfill / metrics |
| `aggregate_id` | `UUID` NOT NULL | the primary entity the event mutates (user_id, match_id, booking_id, block pair hash) |
| `payload` | `JSONB` NOT NULL | event-specific (see §B.3) |
| `status` | `TEXT` NOT NULL DEFAULT `'pending'` | `pending` / `sent` / `dead` |
| `attempts` | `INT` NOT NULL DEFAULT `0` | incremented on each drain attempt |
| `last_error` | `TEXT` | last error string (truncated to 1KB) |
| `next_retry_at` | `TIMESTAMPTZ` NOT NULL DEFAULT `now()` | exponential backoff target |
| `created_at` | `TIMESTAMPTZ` NOT NULL DEFAULT `now()` | |
| `sent_at` | `TIMESTAMPTZ` | set on success |

Indexes:
- `idx_outbox_drain` on `(status, next_retry_at)` partial `WHERE status = 'pending'` — the worker's hot path.
- `idx_outbox_aggregate` on `(aggregate_id, event_type)` — for backfill scripts and ad-hoc queries.

### B.3 Event catalogue

All payloads are versionless v1; introducing v2 means a new `event_type` string (`user.upsert.v2`). Worker switches on `event_type`.

| `event_type` | Producer site | Payload shape | Worker action (Supabase target) |
| --- | --- | --- | --- |
| `user.upsert` | `auth.Service` (signup, oauth, face-scan), `user.Service` (profile/avatar update), `admin.Service` (ban/unban) | `{ "user_id": uuid, "display_name": string, "avatar_url": string\|null, "verified_gender": string, "is_banned": bool, "deleted_at": ts\|null }` | `INSERT INTO chat_users (...) ON CONFLICT (id) DO UPDATE …` |
| `user.delete` | account-deletion path (post-Phase 5) | `{ "user_id": uuid }` | `UPDATE chat_users SET deleted_at = now() WHERE id = ?` |
| `conversation.create.dm` | `discovery.Service` mutual-match path (existing call site that creates `conversations` row today) | `{ "conversation_id": uuid, "match_id": uuid, "user_a_id": uuid, "user_b_id": uuid, "created_at": ts }` | one `conversations` INSERT (`kind='dm'`, `source_id=match_id`) + two `chat_participants` INSERTs in a Supabase txn |
| `conversation.create.coach_dm` | `booking.Service.Confirm` (only on `pending → confirmed`) | `{ "conversation_id": uuid, "booking_id": uuid, "client_id": uuid, "provider_id": uuid, "created_at": ts }` | one `conversations` INSERT (`kind='coach_dm'`, `source_id=booking_id`) + two `chat_participants` INSERTs |
| `conversation.archive` | `match.Service.Unmatch` (existing); cancel/complete on `booking.Service` if product wants chat to close — TBD §J | `{ "conversation_id": uuid, "reason": "unmatched"\|"booking_closed" }` | `UPDATE conversations SET deleted_at = now() WHERE id = ?` |
| `block.upsert` | `moderation.Service` (existing `blocks` table writes) | `{ "blocker_id": uuid, "blocked_id": uuid, "created_at": ts }` | `INSERT INTO chat_blocks ON CONFLICT DO NOTHING` |
| `block.delete` | `moderation.Service` (unblock) | `{ "blocker_id": uuid, "blocked_id": uuid }` | `DELETE FROM chat_blocks WHERE blocker = ? AND blocked = ?` |

`aggregate_id` is the per-event natural key (user_id for `user.*`, conversation_id for `conversation.*`, hash(`blocker‖blocked`) for `block.*`). Used for idempotency dedupe and metrics.

**Idempotency strategy.** Every worker action is an UPSERT against a Supabase primary key (user_id, conversation_id, (blocker_id, blocked_id), …). Re-applying an event is a no-op. We do *not* keep a "processed events" dedupe table; UPSERT semantics give us idempotency for free. The dead-letter case (§B.5) is the only place we leave footprint.

### B.4 Worker drain loop (pseudocode)

```
loop:
  ctx := background-with-timeout(30s)
  begin txn
    rows := SELECT * FROM supabase_outbox
            WHERE status = 'pending' AND next_retry_at <= now()
            ORDER BY created_at
            LIMIT 50
            FOR UPDATE SKIP LOCKED
  if rows is empty:
      commit txn
      sleep(poll_interval)  // 2s
      continue

  for each row:
      result := dispatchers[row.event_type](row.payload)
      if result.ok:
          UPDATE supabase_outbox
            SET status = 'sent', sent_at = now(), last_error = NULL, attempts = attempts + 1
            WHERE id = row.id
      else if attempts + 1 >= MAX_ATTEMPTS (10):
          UPDATE supabase_outbox
            SET status = 'dead', last_error = result.err, attempts = attempts + 1
            WHERE id = row.id
          slog.Error("outbox dead-letter", event_type, aggregate_id, err)
      else:
          UPDATE supabase_outbox
            SET attempts = attempts + 1,
                last_error = result.err,
                next_retry_at = now() + jitter(backoff(attempts + 1))
            WHERE id = row.id
  commit txn
```

- **`FOR UPDATE SKIP LOCKED`** lets us scale workers horizontally without a leader (only one needed for v1, but the loop is multi-worker-safe).
- **Backoff:** `min(30s * 2^attempts, 30m)` with ±20% jitter.
- **Poll interval:** 2s when idle, 0s when the previous batch was non-empty (i.e. drain until empty before sleeping).
- **Per-batch txn:** keep batches small (50). A single bad event with a partial Supabase failure rolls back the *row update*, not the Supabase call. The row stays pending and is retried.
- **Graceful shutdown:** on `SIGTERM`, finish the current batch, then exit. Loop checks `ctx.Done()` between batches.

### B.5 Dead-letter handling (v1, lean)

A row in `status='dead'` is a manual-intervention case. v1 surfaces it via:
- `slog.Error` with `event_type`, `aggregate_id`, `attempts`, `last_error`.
- A periodic count `SELECT COUNT(*) WHERE status='dead'` exposed at `/health/outbox` on the worker's tiny HTTP endpoint (just a `pprof`-style minimal server — no Prometheus until [DEFERRED §Metrics / alerting for the outbox + worker]).

### B.6 cmd/worker shares config + DB with cmd/api

`cmd/worker/main.go` reuses:
- `internal/config.Load()` — same env (with the new `SUPABASE_DB_URL` for the worker's connection; falls back to `DATABASE_URL` if unset and the schemas live in the same PG, but per the brief the worker runs as its own binary/container).
- `internal/platform/db.New(...)` — same constructor, same pool settings.
- `internal/supabase.Client` — the dead-code `internal/supabase/client.go` becomes the real Supabase HTTP client (adds `Upsert`, `Insert`, `Delete` helpers over `/rest/v1/{table}` with `apikey: service_role`).

No DI library; same manual constructor injection as `cmd/api/main.go`. `cmd/worker/main.go` is ~80 lines: load config → init logger → init db → init supabase client → start drain loop → wait on SIGTERM.

### B.6.1 Where the outbox row is written (call sites)

The outbox is a **shared platform package** consumed by domain services. To avoid a fan-out of cross-domain imports we expose a single `outbox.Enqueuer` interface (defined by each consumer locally, satisfied by `*outbox.Service` at the composition root — exactly the pattern `chat.ChatNotifier` and `booking.BookingNotifier` already use):

```go
// consumer-local interface (e.g. defined in internal/auth/service.go)
type OutboxEnqueuer interface {
    Enqueue(ctx context.Context, eventType string, aggregateID uuid.UUID, payload any) error
}
```

`*outbox.Service.Enqueue(ctx, ...)` MUST run inside the caller's `*gorm.DB` transaction. Two integration patterns, choose per call site:

1. **Service-owned txn** (preferred — match the existing `chat.PGRepository.SendMessage` pattern):
   the domain service starts a transaction, runs its domain insert + `outbox.Enqueue` inside it, commits. Atomic by construction.
2. **Repository helper**: for sites where the service does not currently own a txn (e.g. `discovery.Service` mutual-match path), the repo gains a `CreateMatchWithOutbox(ctx, match, evt)` method that wraps both writes. Same one-txn guarantee, just packaged differently.

Call site map:

| Producer | Trigger | Pattern |
| --- | --- | --- |
| `auth.Service.SignUp` / `OAuthLogin` / `PhoneFirebaseLogin` | new user row created | service-owned txn (wrap `CreateUser` + `outbox.Enqueue("user.upsert", ...)`) |
| `auth.Service.VerifyFaceScan` | `verified_gender` updated | service-owned txn |
| `user.Service.UpdateProfile` / avatar upload finalize | profile mutation | service-owned txn |
| `admin.Service.BanUser` / `UnbanUser` | `is_banned` flipped | service-owned txn (and emit `user.upsert` with the new flag) |
| `discovery.Service` mutual-match | new `matches` + `conversations` row | repository helper `CreateMatchWithOutbox` (emits `conversation.create.dm`) |
| `match.Service.Unmatch` | `unmatched_at` set | service-owned txn (emits `conversation.archive`) |
| `booking.Service.Confirm` | `pending → confirmed` | service-owned txn (allocate `conversation_id` UUID in Go; emit `conversation.create.coach_dm`) |
| `moderation.Service.Block` / `Unblock` | `blocks` row created/deleted | service-owned txn |

Account-deletion (`user.delete`) and any future `participant.add`/`participant.remove` flow the same way.

---

## C. Supabase schema (narrative)

SQL is Quill's deliverable. This section is the contract Quill writes against.

### C.1 Tables

#### `chat_users` (Go user mirror)

| Column | Type | Notes |
| --- | --- | --- |
| `id` | `UUID` PK | matches `users.id` in App PG. **No FK** (cross-DB) |
| `display_name` | `TEXT` NOT NULL | from `profiles.display_name`, default to `''` for very new users |
| `avatar_url` | `TEXT` | nullable |
| `verified_gender` | `TEXT` NOT NULL DEFAULT `'unverified'` | mirrors App enum |
| `is_banned` | `BOOL` NOT NULL DEFAULT `false` | RLS denies INSERTs from banned users |
| `deleted_at` | `TIMESTAMPTZ` | RLS hides their content when set |
| `updated_at` | `TIMESTAMPTZ` NOT NULL DEFAULT `now()` | bumped by worker on every upsert |

Indexes: PK on `id`. Optional `idx_chat_users_active` partial on `WHERE deleted_at IS NULL` for join cost.

#### `conversations`

| Column | Type | Notes |
| --- | --- | --- |
| `id` | `UUID` PK | allocated in Go (so outbox payload is self-describing) |
| `kind` | `TEXT` NOT NULL | **`'dm'` or `'coach_dm'`** in v1; CHECK constraint allows future values |
| `source_id` | `UUID` NOT NULL | `match.id` for `dm`, `booking.id` for `coach_dm`. **No FK** (cross-DB) |
| `created_at` | `TIMESTAMPTZ` NOT NULL DEFAULT `now()` | |
| `last_message_at` | `TIMESTAMPTZ` | bumped by AFTER INSERT trigger on `messages` |
| `deleted_at` | `TIMESTAMPTZ` | soft-delete on unmatch / booking close |

Constraint: `UNIQUE (kind, source_id)` — one chat per match, one chat per booking. Worker's UPSERT relies on this.

Indexes: PK on `id`; UNIQUE on `(kind, source_id)`; `idx_conversations_last_msg` on `last_message_at DESC NULLS LAST`.

#### `chat_participants`

Junction. v1 always has exactly 2 rows per conversation; the table is N:N-ready for [DEFERRED §Group chats].

| Column | Type | Notes |
| --- | --- | --- |
| `conversation_id` | `UUID` NOT NULL REFERENCES `conversations(id) ON DELETE CASCADE` | |
| `user_id` | `UUID` NOT NULL | mirrors `chat_users.id`; no FK (mirror table, but FK is fine here — both live in Supabase) → actually use `REFERENCES chat_users(id) ON DELETE CASCADE` |
| `joined_at` | `TIMESTAMPTZ` NOT NULL DEFAULT `now()` | |
| `role` | `TEXT` NOT NULL DEFAULT `'member'` | reserved for [DEFERRED §coach_group] (`'admin'`) |

PK: `(conversation_id, user_id)`. Indexes: `idx_chat_participants_user` on `(user_id)` for the hot-path RLS check.

#### `messages`

| Column | Type | Notes |
| --- | --- | --- |
| `id` | `UUID` PK DEFAULT `gen_random_uuid()` | |
| `conversation_id` | `UUID` NOT NULL REFERENCES `conversations(id) ON DELETE CASCADE` | |
| `sender_id` | `UUID` NOT NULL REFERENCES `chat_users(id)` | |
| `kind` | `TEXT` NOT NULL DEFAULT `'text'` CHECK (`kind IN ('text','image','gif')`) | future `'call_event'` etc. → [DEFERRED §Voice/video] |
| `body` | `TEXT` NOT NULL | for `text` kind; for `image`/`gif` this is the caption (may be `''`) |
| `attachment_key` | `TEXT` | storage key in `chat-attachments` bucket; non-null when `kind='image'` |
| `created_at` | `TIMESTAMPTZ` NOT NULL DEFAULT `now()` | |
| `edited_at` | `TIMESTAMPTZ` | column reserved for [DEFERRED §Message editing] |
| `deleted_at` | `TIMESTAMPTZ` | column reserved for [DEFERRED §Message soft-deletion] |

Indexes: PK on `id`; `idx_messages_conv_created` on `(conversation_id, created_at DESC)` — covers list + cursor scans.

#### `message_reads`

| Column | Type | Notes |
| --- | --- | --- |
| `message_id` | `UUID` NOT NULL REFERENCES `messages(id) ON DELETE CASCADE` | |
| `user_id` | `UUID` NOT NULL REFERENCES `chat_users(id)` | |
| `read_at` | `TIMESTAMPTZ` NOT NULL DEFAULT `now()` | |

PK: `(message_id, user_id)`.

#### `chat_blocks`

Symmetric block mirror. Worker writes both `(A,B)` and `(B,A)` rows? **No** — we mirror the App PG `blocks` table 1:1 (`(blocker, blocked)`), and the RLS predicate (§C.2) does the symmetry check by EXISTS in both directions. This keeps the worker straightforward.

| Column | Type | Notes |
| --- | --- | --- |
| `blocker_id` | `UUID` NOT NULL REFERENCES `chat_users(id) ON DELETE CASCADE` | |
| `blocked_id` | `UUID` NOT NULL REFERENCES `chat_users(id) ON DELETE CASCADE` | |
| `created_at` | `TIMESTAMPTZ` NOT NULL DEFAULT `now()` | |

PK: `(blocker_id, blocked_id)`. Indexes: `idx_chat_blocks_blocked` on `(blocked_id)`.

#### `chat_presence`

| Column | Type | Notes |
| --- | --- | --- |
| `user_id` | `UUID` NOT NULL REFERENCES `chat_users(id) ON DELETE CASCADE` | |
| `conversation_id` | `UUID` NOT NULL REFERENCES `conversations(id) ON DELETE CASCADE` | |
| `joined_at` | `TIMESTAMPTZ` NOT NULL DEFAULT `now()` | |

PK: `(user_id, conversation_id)`. Mobile UPSERTs on Realtime channel join, DELETEs on leave (best-effort). Webhook predicate excludes rows older than 5 minutes — they are treated as stale.

### C.2 RLS policies

Every table has `ENABLE ROW LEVEL SECURITY;` then `FORCE ROW LEVEL SECURITY;` so service_role bypasses but no other role can. Helper SQL function (created in migration 1):

```
chat_is_participant(conv_id UUID, user_id UUID) RETURNS BOOL
  = SELECT EXISTS (
      SELECT 1 FROM chat_participants
      WHERE conversation_id = conv_id AND user_id = user_id
    );

chat_users_active(user_id UUID) RETURNS BOOL
  = SELECT EXISTS (
      SELECT 1 FROM chat_users
      WHERE id = user_id AND deleted_at IS NULL AND is_banned = false
    );

chat_blocked_either(a UUID, b UUID) RETURNS BOOL
  = SELECT EXISTS (
      SELECT 1 FROM chat_blocks
      WHERE (blocker_id = a AND blocked_id = b)
         OR (blocker_id = b AND blocked_id = a)
    );
```

Both functions are `SECURITY DEFINER STABLE`. Cost: a primary-key probe per call; the participant check is repeated inside the policy, but Postgres caches stable-function results within a single statement.

| Table | Op | Policy (predicate) | Notes |
| --- | --- | --- | --- |
| `chat_users` | SELECT | `true` | Public-readable mirror (display_name + avatar). Mobile needs other-user info |
| `chat_users` | INSERT/UPDATE/DELETE | `false` | Only service_role (worker) writes |
| `conversations` | SELECT | `chat_is_participant(id, auth.uid()) AND deleted_at IS NULL` | |
| `conversations` | INSERT/UPDATE/DELETE | `false` | Worker only |
| `chat_participants` | SELECT | `user_id = auth.uid() OR chat_is_participant(conversation_id, auth.uid())` | Caller sees self + their convo's other side |
| `chat_participants` | INSERT/UPDATE/DELETE | `false` | Worker only |
| `messages` | SELECT | `chat_is_participant(conversation_id, auth.uid())` | Always. Soft-deleted rows still returned with body cleared on the client until [DEFERRED §Message soft-deletion] ships server-side filtering |
| `messages` | INSERT | `sender_id = auth.uid()` AND `chat_is_participant(conversation_id, auth.uid())` AND `chat_users_active(auth.uid())` AND NOT `chat_blocked_either(auth.uid(), other_participant_id(conversation_id, auth.uid()))` | Sender = caller; caller is participant; caller is not banned/deleted; neither side has blocked the other |
| `messages` | UPDATE/DELETE | `false` | Reserved for [DEFERRED §Message editing/soft-delete] |
| `message_reads` | SELECT | `user_id = auth.uid() OR chat_is_participant((SELECT conversation_id FROM messages WHERE id = message_id), auth.uid())` | Caller sees own reads + sender sees who-read-what for their convos |
| `message_reads` | INSERT | `user_id = auth.uid()` AND caller is a participant of the parent message's convo | |
| `message_reads` | UPDATE/DELETE | `false` | |
| `chat_blocks` | SELECT | `blocker_id = auth.uid() OR blocked_id = auth.uid()` | A user can see who they have blocked / who has blocked them; useful for mobile UX |
| `chat_blocks` | INSERT/UPDATE/DELETE | `false` | Worker only (mirror of App PG `blocks`) |
| `chat_presence` | SELECT | `chat_is_participant(conversation_id, auth.uid())` | |
| `chat_presence` | INSERT | `user_id = auth.uid()` AND `chat_is_participant(conversation_id, auth.uid())` | |
| `chat_presence` | UPDATE | `user_id = auth.uid()` | bump `joined_at` |
| `chat_presence` | DELETE | `user_id = auth.uid()` | on channel leave |

The `other_participant_id(conv_id, me)` helper is a small `LIMIT 1` lookup on `chat_participants` — works because we know v1 conversations have exactly 2 participants. For v2 (groups), the messages-INSERT block predicate becomes `NOT EXISTS (SELECT 1 FROM chat_participants p WHERE p.conversation_id = NEW.conversation_id AND p.user_id <> auth.uid() AND chat_blocked_either(auth.uid(), p.user_id))`. Document this in §J open question 3.

### C.3 Realtime publication

```
ALTER PUBLICATION supabase_realtime ADD TABLE
  messages,
  message_reads,
  chat_presence;
```

`conversations` is *not* in the publication — its updates are infrequent and mobile re-pulls on app open. Adding it later is purely additive.

### C.4 Storage bucket

```
INSERT INTO storage.buckets (id, name, public, file_size_limit, allowed_mime_types)
VALUES ('chat-attachments', 'chat-attachments', false, 10*1024*1024,
        ARRAY['image/jpeg','image/png','image/webp','image/gif']);
```

Bucket-level RLS (on `storage.objects WHERE bucket_id = 'chat-attachments'`):

| Op | Predicate |
| --- | --- |
| SELECT | caller is a participant in the conversation derived from the storage key (`chat/<conv_id>/<file>`); we extract `conv_id` via `split_part(name, '/', 2)::uuid` and call `chat_is_participant(...)` |
| INSERT | same predicate + `chat_users_active(auth.uid())` |
| UPDATE | `false` |
| DELETE | sender of the referencing message OR `false` v1 (simpler — until [DEFERRED §Message soft-deletion] needs it) |

Egress mitigations baked into the bucket policy / upload contract:
- Storage transform endpoint (`/render/image/...`) used for thumbnails in conversation lists.
- Signed-URL TTL is 1h.
- Uploads set `cacheControl: '86400'` (24h on the CDN).

User avatars stay in the *existing* `pairly-fit-media` Supabase Storage path under our existing `BlobStore`. Phase 5 does not touch user/photo upload paths.

### C.5 Triggers

#### Trigger 1: `messages` AFTER INSERT → HMAC webhook to Go

Single trigger, single function. Pseudocode of the SQL function (Quill writes the exact PLPGSQL):

```
CREATE OR REPLACE FUNCTION fn_message_inserted_notify() RETURNS TRIGGER AS $$
DECLARE
  secret    text;
  signature text;
  body      text;
BEGIN
  -- pull the current webhook secret from Vault
  SELECT decrypted_secret INTO secret
  FROM vault.decrypted_secrets
  WHERE name = 'pairly_webhook_secret';

  -- compact JSON body (no whitespace — keeps HMAC stable)
  body := jsonb_build_object(
    'event',           'message.new',
    'message_id',      NEW.id,
    'conversation_id', NEW.conversation_id,
    'sender_id',       NEW.sender_id,
    'kind',            NEW.kind,
    'created_at',      NEW.created_at
  )::text;

  signature := encode(hmac(body, secret, 'sha256'), 'hex');

  PERFORM net.http_post(
    url     := 'https://api.pairly.fit/internal/webhooks/supabase/new-message',
    headers := jsonb_build_object(
        'Content-Type',       'application/json',
        'X-Pairly-Signature', signature,
        'X-Pairly-Event',     'message.new'
    ),
    body    := body::jsonb,
    timeout_milliseconds := 2000
  );

  RETURN NULL;  -- AFTER trigger, return value is ignored
END;
$$ LANGUAGE plpgsql SECURITY DEFINER;

CREATE TRIGGER trg_messages_after_insert
AFTER INSERT ON messages
FOR EACH ROW EXECUTE FUNCTION fn_message_inserted_notify();
```

Webhook URL: read from Vault too — `pairly_webhook_url` — so dev/staging/prod don't need separate migrations.

#### Trigger 2: `messages` AFTER INSERT → bump `conversations.last_message_at`

A second `AFTER INSERT` trigger (separate function, same row) sets `UPDATE conversations SET last_message_at = NEW.created_at WHERE id = NEW.conversation_id`. Keeps the conversation-list ordering correct without Go intervention.

#### Trigger 3: `chat_users` audit (optional, v1.x)

Skipped v1 — keeps the migration tight. If audit becomes a need, an `AFTER INSERT/UPDATE` trigger writing to an `chat_users_audit` table is a clean drop-in.

---

## D. JWT + auth flow

### D.1 Claim shape

See §A.3. Implementation: HS256 over `cfg.Supabase.JWTSecret`. JWT library: reuse `github.com/golang-jwt/jwt/v5` (already in `internal/auth/jwt.go:10`).

### D.2 Signature + home

New file: `internal/auth/supabase_jwt.go`.

```go
// SupabaseJWTService mints HS256 tokens for Supabase PostgREST / Realtime / Storage.
// Separate from JWTService so the two secrets and TTLs never get confused.
type SupabaseJWTService struct {
    secret []byte
    ttl    time.Duration  // 1h (constant; not configurable v1)
    issuer string         // "pairly-fit-api"
}

func NewSupabaseJWTService(cfg *config.Config) *SupabaseJWTService { ... }

// MintToken returns a signed Supabase JWT and the seconds-until-expiry.
func (s *SupabaseJWTService) MintToken(userID uuid.UUID) (token string, expiresIn int64, err error)
```

No `Verify` method — Go does not consume Supabase JWTs (the webhook uses HMAC). Verification is Supabase's job.

### D.3 Modified auth handler responses

`AuthResponse` (in `internal/auth/dto.go`) gains two fields:

```go
type AuthResponse struct {
    AccessToken            string        `json:"access_token"`
    RefreshToken           string        `json:"refresh_token"`
    ExpiresIn              int64         `json:"expires_in"`
    SupabaseToken          string        `json:"supabase_token"`
    SupabaseTokenExpiresIn int64         `json:"supabase_token_expires_in"`
    User                   *UserResponse `json:"user"`
}
```

`auth.Service.issueTokens` (and the `VerifyFaceScan` path, which mints an access token directly) gains a `MintToken(user.ID)` call. Failure-mode: a Supabase JWT mint failure does **not** fail the login — we log and return empty strings for the Supabase fields. The mobile client will then fall back to calling `/auth/supabase-token` on its next chat-screen open. (See §J open question 4 for the alternative: fail-hard on mint failure.)

`SignUp`, `Login`, `RefreshToken`, `OAuthLogin`, `VerifyEmailOTP`, `PhoneFirebaseLogin`, `VerifyFaceScan` all return `AuthResponse` → all gain the two fields automatically once `issueTokens` does the mint.

### D.4 Refresh endpoint contract

New route: `POST /api/v1/auth/supabase-token`, registered on the `authed` group in `auth.Handler.RegisterAuthed`.

| Field | Value |
| --- | --- |
| Method | `POST` |
| Path | `/api/v1/auth/supabase-token` |
| Auth | `Bearer <app_jwt>` (existing middleware) |
| Body | none |
| Success 200 | `{ "supabase_token": "...", "supabase_token_expires_in": 3600 }` |
| 401 | invalid/missing app JWT |
| 500 | mint failure (slog at error level) |

Service method: `auth.Service.MintSupabaseToken(ctx, userID) (string, int64, error)`. Pure passthrough to `SupabaseJWTService.MintToken`. No DB write — the JWT is self-contained.

### D.5 Staleness window (ban / delete vs in-flight JWT)

A Supabase JWT is valid for up to 1h. If a user is banned or soft-deleted in App PG immediately after a mint, that JWT remains technically valid for up to ~1h. Two layers of defense:

1. **RLS uses the mirror, not the JWT.** Every write predicate calls `chat_users_active(auth.uid())`, which reads `chat_users.is_banned` and `chat_users.deleted_at` — the worker propagates the ban/delete to the mirror eventually (typically <5s). Once the mirror flips, RLS denies the INSERT regardless of JWT validity. SELECT still works (we want banned users to be able to read their existing convos), but they cannot send new messages.
2. **Realtime channel reconnect-on-401.** Supabase Realtime re-evaluates JWT validity on disconnect. A force-logout on Go's side (revoking the app refresh token) doesn't immediately kill the Supabase connection, but the next reconnect within 1h fails because the next /auth/supabase-token call will be 401'd. Worst case window: 1h of read access after a force-logout.

That worst case is acceptable for v1 (no chat-message *writes* leak out, only reads of already-visible messages). Tightening the window means shorter TTL (cost: more refresh calls) or asymmetric JWTs with a revocation endpoint ([DEFERRED §Asymmetric JWT signing]). Document this tradeoff in §J open question 5.

---

## E. Webhook flow (the FCM seam)

### E.1 SQL skeleton

See §C.5 Trigger 1.

### E.2 Header schema

Inbound at `POST /internal/webhooks/supabase/new-message`:

| Header | Value | Purpose |
| --- | --- | --- |
| `Content-Type` | `application/json` | enforced |
| `X-Pairly-Signature` | hex-encoded HMAC-SHA256 of the raw request body, using `SUPABASE_WEBHOOK_SECRET` | constant-time verified |
| `X-Pairly-Event` | `message.new` (only event v1) | routes future events to the right handler |

### E.3 Go endpoint contract

| Field | Value |
| --- | --- |
| Method | `POST` |
| Path | `/internal/webhooks/supabase/new-message` |
| Mounted on | a *new* group `internal := rg.Group("/internal")` in `wireRoutes` — **not** under `authed`, **not** under any rate limiter (pg_net retries must not be 429'd) |
| Auth | HMAC only, no JWT |
| Body | `{ "event": "message.new", "message_id": uuid, "conversation_id": uuid, "sender_id": uuid, "kind": string, "created_at": ts }` |
| 200 | success (FCM dispatched OR intentionally skipped) — **idempotency: same response for replays** |
| 400 | missing/invalid headers, malformed body |
| 401 | HMAC mismatch |
| 500 | unexpected internal failure (slog error; pg_net will not retry without [DEFERRED §webhook_outbox]) |

The handler always returns `200` once HMAC passes — even if FCM is unavailable or the recipient has push muted. The push is best-effort by design.

### E.4 Idempotency strategy

In-memory LRU + TTL by `message_id` is the simplest correct choice for v1:
- `lru.New[uuid.UUID, struct{}](2048)` with a 5-minute TTL via `lru.NewWithExpire` (or hand-rolled — Go's stdlib doesn't have an LRU but `github.com/hashicorp/golang-lru/v2` is already in the indirect graph via FCM SDK; if not, we add it).
- On webhook receipt: `if cache.Contains(message_id) { return 200 }`; else `cache.Add(message_id, struct{}{})` and proceed.
- Trade-off: a webhook re-fire >5 minutes after the original sends a duplicate push. Acceptable v1 (pg_net does not retry in our v1 setup — see deferred ledger §webhook_outbox). When that ledger item ships, the durable retry path will need a real dedupe (probably a `webhook_dedupe(message_id, processed_at)` table with a 24h purge).

No Redis — App API and worker do not share state, and Redis is not in the stack. If we ever scale Go API horizontally to multiple instances, two instances can each deliver the FCM once for the same message → double-push. v1 runs single-instance behind the load balancer; horizontal scaling is a v1.x problem.

### E.5 Recipient resolution

The webhook payload carries `conversation_id` and `sender_id`. Recipient = the *other* participant. Go resolves this with a single query against its **local** state, **not** Supabase:

For `kind='dm'`: `SELECT user_a_id, user_b_id FROM matches WHERE id = (SELECT source_id FROM ??)` — wait, we don't have `conversations` in App PG anymore after cleanup. Two options:

- **(chosen)** The webhook payload includes the recipient. Update the SQL trigger to also pull the participant list and include `recipient_id` in the payload. This eliminates the cross-DB lookup entirely.
- (rejected) Go calls Supabase via service_role to look up `chat_participants` — adds a round-trip and a circular dependency at process startup.

Updated trigger body (Quill writes the SQL):

```
SELECT user_id INTO recipient_id
FROM chat_participants
WHERE conversation_id = NEW.conversation_id AND user_id <> NEW.sender_id
LIMIT 1;
```

…and `recipient_id` joins the JSON body. (v2 of the payload when group chats arrive emits an array of recipients.)

### E.6 Should-I-send-FCM decision tree

```
1. HMAC valid?              → no  → 401
2. message_id seen?         → yes → 200 (idempotency cache hit)
3. presence check:
     SELECT 1 FROM Supabase.chat_presence
     WHERE user_id = recipient_id AND conversation_id = $conv
       AND joined_at >= now() - interval '5 minutes'
     LIMIT 1
   → row exists → recipient is "in the chat" → SKIP push (mark message_id in cache, return 200)
4. recent activity check (App PG):
     SELECT last_seen_at FROM users WHERE id = recipient_id
   → if last_seen_at >= now() - interval '90 seconds' → SKIP push (heuristic: app is open)
5. mute / notification_preferences:
   v1 has no per-conversation mute table (see §J open question 6).
   For now: if recipient has zero device tokens → SKIP and return 200.
6. dispatch:
     - INSERT into App PG `notifications` (kind='chat_message', payload includes conv+msg+sender)
     - notification.Service.SendToTokens(...) — fire-and-forget, existing path
   → return 200
```

Step 3 requires the webhook handler to talk to Supabase. We reuse the worker's pattern: a `internal/supabase.Client` method `IsPresent(ctx, userID, convID) (bool, error)` that issues `GET /rest/v1/chat_presence?user_id=eq.<uid>&conversation_id=eq.<cid>&joined_at=gte.<5min-ago>&limit=1` with the service_role apikey. Cheap (single PK probe through PostgREST), low-latency (~30ms p99 to Supabase).

### E.7 HMAC validation in Go

```go
func verifySignature(secret, body []byte, header string) bool {
    mac := hmac.New(sha256.New, secret)
    mac.Write(body)
    expected := hex.EncodeToString(mac.Sum(nil))
    return subtle.ConstantTimeCompare([]byte(expected), []byte(header)) == 1
}
```

Use `c.GetRawData()` to read the body *once*, validate, then `json.Unmarshal`. Never read+rebuild — re-marshaling can change byte order and break the HMAC.

---

## F. Presence flow

### F.1 Table

See §C.1 `chat_presence`. Three columns; PK `(user_id, conversation_id)`.

### F.2 Mobile contract

| Mobile event | DB op |
| --- | --- |
| Open conversation screen → subscribe to Realtime channel | `UPSERT INTO chat_presence (user_id, conversation_id, joined_at) VALUES (..., now()) ON CONFLICT (user_id, conversation_id) DO UPDATE SET joined_at = now()` |
| Tap-foreground heartbeat (every 60s while screen active) | same UPSERT |
| Close conversation screen / app backgrounds | `DELETE FROM chat_presence WHERE user_id = me AND conversation_id = ?` (best-effort, no retry) |
| Logout | `DELETE FROM chat_presence WHERE user_id = me` |

The 60s heartbeat is the resilience knob — if mobile crashes, the row is automatically stale within 5 minutes (webhook predicate, §E.6 step 3). No server cron needed for v1.

### F.3 Stale-row cleanup

Not needed for correctness — the webhook's `joined_at >= now() - interval '5 minutes'` predicate filters out stale rows transparently. The table grows by one row per `(user, convo)` first-open; size bound is `O(active_users × distinct_convos_recently_opened)`. For Pairly's expected scale (≤100K active users, ≤10 active convos each), upper bound is ~1M rows — well within Postgres comfort.

If physical cleanup becomes desirable (e.g. table bloat in v1.x), a `pg_cron` job every 6h running `DELETE FROM chat_presence WHERE joined_at < now() - interval '24 hours'` is a one-line migration add — flagged but skipped for v1.

### F.4 Interaction with `users.last_seen_at`

- `users.last_seen_at` is Go-owned (already exists, bumped on every login). Webhook reads it via Go's local DB — no Supabase round trip.
- `chat_presence.joined_at` is Supabase-owned (mobile writes direct).
- They are **not** synced. They answer different questions:
  - `last_seen_at`: "is this user's app open at all?" — 90s threshold (E.6 step 4).
  - `chat_presence`: "is this user actively looking at THIS conversation?" — 5min threshold (E.6 step 3).

Both checks happen on every webhook. Presence wins (more specific). If presence is empty but `last_seen_at` is recent, we still skip push to avoid double-notification (the foreground in-app feed shows the chat preview).

---

## G. Migration tooling

### G.1 Repo layout

```
supabase/
├── config.toml                  # project_id="zhuqlquisogwhnlpnrwx", linked at first `supabase link`
├── seed.sql                     # empty stub for v1
├── functions/                   # empty stub — Edge Functions skipped v1 (§Brief constraint 11)
│   └── .gitkeep
└── migrations/
    ├── 20260601000001_chat_schema_baseline.sql       # tables, FKs, indexes, helpers
    ├── 20260601000002_chat_rls.sql                   # ENABLE+FORCE RLS + every policy
    ├── 20260601000003_realtime_publication.sql       # ALTER PUBLICATION supabase_realtime ADD ...
    ├── 20260601000004_chat_attachments_bucket.sql    # storage.buckets + storage.objects RLS
    ├── 20260601000005_message_webhook_trigger.sql    # vault placeholders + pg_net trigger
    └── 20260601000006_chat_presence.sql              # chat_presence table + helpers
```

(Plus the cleanup migration in `migrations/` on the App PG side — see §K B8.)

Naming: `YYYYMMDDHHMMSS_<snake_case>.sql`, the Supabase CLI convention. Quill emits with the actual phase-5 date.

### G.2 CI workflow

`.github/workflows/supabase-migrate.yml` (sketch — Quill writes the YAML):

```yaml
on:
  push:
    branches: [main]
    paths: [supabase/migrations/**]
  pull_request:
    paths: [supabase/migrations/**]

jobs:
  push:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: supabase/setup-cli@v1
        with:
          version: latest
      - run: supabase link --project-ref ${{ secrets.SUPABASE_PROJECT_REF }}
        env: { SUPABASE_ACCESS_TOKEN: ${{ secrets.SUPABASE_ACCESS_TOKEN }} }
      - name: dry-run on PR
        if: github.event_name == 'pull_request'
        run: supabase db diff --linked
      - name: apply on main
        if: github.event_name == 'push'
        run: supabase db push --linked
```

Required GitHub secrets:
- `SUPABASE_ACCESS_TOKEN` — personal access token of a service-owner account.
- `SUPABASE_PROJECT_REF` — `zhuqlquisogwhnlpnrwx`.

### G.3 `cmd/supabase-setup`

One-shot Go program. Runs **after** `supabase db push`. Responsibilities:

1. Read `SUPABASE_WEBHOOK_SECRET` and `SUPABASE_WEBHOOK_URL` from env.
2. UPSERT them into the Vault rows the schema migration created as placeholders:
   ```sql
   UPDATE vault.secrets SET secret = $1 WHERE name = 'pairly_webhook_secret';
   UPDATE vault.secrets SET secret = $1 WHERE name = 'pairly_webhook_url';
   ```
3. Verify the `chat-attachments` bucket exists (it is created by migration 4, but this is defense-in-depth).
4. Exit 0 on success, non-zero with a clear `slog` error on failure.

Run via `make supabase-setup` locally and via a one-step in the CI workflow above (after `supabase db push`, before the API/worker deploys).

Idempotent: re-running it does the exact same UPDATE — Vault doesn't care.

### G.4 Local dev workflow

```
# one-time setup
supabase login                                # interactive, OAuth
supabase link --project-ref zhuqlquisogwhnlpnrwx

# create a new migration
supabase migration new <name>                 # writes timestamped file

# preview against linked project
supabase db diff --linked                     # shows what would change

# apply
supabase db push --linked                     # pushes to hosted project
```

**Guardrail against accidental prod push.** Two layers:
1. The link file (`.supabase/config.toml`, gitignored) ties each laptop to whichever project they linked to. Since v1 we have a single hosted project, every `db push` lands on prod. If/when a staging project exists, the link is the boundary.
2. `make` targets: `make supabase-push-dev` and `make supabase-push-prod` both call `supabase db push --linked` but prod prompts for confirmation (`read -p "type the project ref to confirm: " && [ "$REPLY" = "<prod-ref>" ]`).

Until the staging project lands, every dev push *is* a prod push. Document this loudly in the repo README and the Phase 5 resume doc.

### G.5 New env vars

| Var | Used by | Notes |
| --- | --- | --- |
| `SUPABASE_WEBHOOK_SECRET` | Go API (webhook validation), `cmd/supabase-setup` (Vault upload) | random 32-byte hex |
| `SUPABASE_WEBHOOK_URL` | `cmd/supabase-setup` (Vault upload) | full URL incl. scheme + path; allows per-env URLs without per-env migrations |
| `SUPABASE_DB_URL` | `cmd/worker` if/when it talks directly to Supabase's PG (it does not in v1 — worker uses PostgREST via `internal/supabase.Client`) | reserved; load it now to avoid a follow-up env churn when we add direct DB access |
| `SUPABASE_JWT_SECRET` | Go API (mint), `internal/auth.SupabaseJWTService` | already loaded; previously unused |

Update `.env.example` and `internal/config/config.go` accordingly.

---

## H. Code structure in the Go repo

### H.1 New packages

```
internal/
├── chatadmin/                 # replaces internal/chat
│   ├── model.go               # request/response shapes for the presigned-upload + chat-mirror admin
│   ├── dto.go                 # same; thin if model carries it
│   ├── repository.go          # only repos needed for cross-DB read-paths Go still owns
│   ├── service.go             # provisioning helpers (called by discovery/booking/match), presign upload
│   └── handler.go             # POST /api/v1/conversations/:id/upload  (sole surviving chat endpoint in Go)
├── outbox/
│   ├── model.go               # OutboxEvent struct, status constants
│   ├── repository.go          # CRUD on supabase_outbox (Enqueue, Claim, MarkSent, MarkRetry, MarkDead)
│   ├── service.go             # Enqueuer + worker types; defines Dispatcher interface
│   └── dispatchers.go         # one function per event_type; consumes internal/supabase.Client
└── auth/
    └── supabase_jwt.go        # SupabaseJWTService (see §D.2)

cmd/
├── worker/
│   └── main.go                # bootstraps config, db, supabase client, outbox.Service, runs drain loop
└── supabase-setup/
    └── main.go                # one-shot Vault uploader (see §G.3)
```

`internal/supabase/client.go` is *extended* — not replaced — with methods used by the worker and the webhook handler:

| Method | Purpose |
| --- | --- |
| `UpsertChatUser(ctx, payload) error` | worker `user.upsert` |
| `CreateConversationDM(ctx, payload) error` | worker `conversation.create.dm` |
| `CreateConversationCoachDM(ctx, payload) error` | worker `conversation.create.coach_dm` |
| `ArchiveConversation(ctx, convID, reason) error` | worker `conversation.archive` |
| `UpsertChatBlock(ctx, payload) error` / `DeleteChatBlock(ctx, payload) error` | worker `block.*` |
| `IsPresent(ctx, userID, convID) (bool, error)` | webhook handler step 3 |

All methods go through `/rest/v1/{table}` with the service_role apikey — Supabase RLS bypasses for service_role.

### H.2 Modified files

| File | Change |
| --- | --- |
| `internal/auth/handler.go` | new route `POST /auth/supabase-token` in `RegisterAuthed` |
| `internal/auth/service.go` | `issueTokens` mints Supabase JWT; new `MintSupabaseToken(ctx, userID)` method |
| `internal/auth/dto.go` | `AuthResponse` gains `SupabaseToken` + `SupabaseTokenExpiresIn` |
| `internal/auth/service.go` (constructor) | `NewService(... , supabaseJWT *SupabaseJWTService)` |
| `internal/notification/handler.go` | new route on a *new* `/internal/webhooks/supabase/new-message` group registered from `wireRoutes` (NOT under `Register(authed)` because no JWT) |
| `internal/notification/service.go` | new method `HandleNewMessageWebhook(ctx, payload)` that orchestrates §E.6 |
| `internal/config/config.go` | three new env reads (`SUPABASE_WEBHOOK_SECRET`, `SUPABASE_WEBHOOK_URL`, `SUPABASE_DB_URL`) |
| `.env.example` | mirror the three new vars |
| `cmd/api/main.go` | wire `SupabaseJWTService`, `outbox.Service` (Enqueuer-only, no worker), `chatadmin.Handler`; register the new webhook + supabase-token routes; *drop* `chatH` |
| `internal/discovery/service.go` (mutual-match call site) | also enqueue `conversation.create.dm` in the same txn; allocate the `conversation_id` UUID in Go so the outbox payload is complete |
| `internal/match/service.go` (Unmatch path) | enqueue `conversation.archive` |
| `internal/booking/service.go` (Confirm path) | enqueue `conversation.create.coach_dm` |
| `internal/moderation/service.go` (block/unblock) | enqueue `block.upsert` / `block.delete` |
| `internal/admin/service.go` (ban/unban) | enqueue `user.upsert` with the new flag |
| `internal/user/service.go` (profile update / avatar) | enqueue `user.upsert` |

### H.3 Deleted files (in B8 cleanup)

```
internal/chat/             # entire directory
migrations/000006_create_chat_tables.up.sql       # superseded by drop migration
migrations/000006_create_chat_tables.down.sql
```

And a new App PG migration `migrations/000013_drop_legacy_chat_tables.up.sql` doing `DROP TABLE messages, message_reads, conversations CASCADE`. (Naming preserves the existing numbering convention used by `golang-migrate`.)

The new presign-upload handler lives in `internal/chatadmin/handler.go` and re-registers `POST /api/v1/conversations/:id/upload` so the mobile contract doesn't break. Conversation provisioning still happens automatically (via outbox) on match/booking; the route exists only for the upload presign — mobile reads everything else direct from Supabase.

### H.4 Why `chatadmin` instead of keeping `chat`

`chat` as it exists today is *the chat domain*: list/list/send/read/upload. After Phase 5, Go owns **none of that** except presign-upload. Keeping the package name would mislead future readers into thinking Go still owns chat. `chatadmin` says exactly what's left: thin admin-only helpers that prepare Supabase for the mobile direct-write flow.

---

## I. Sequence diagrams

### I.1 Onboarding / lifecycle

#### 1. New user signup → outbox → mirror → JWT

```mermaid
sequenceDiagram
    autonumber
    participant M as Mobile
    participant API as Go API
    participant DB as App PG
    participant W as Worker
    participant SB as Supabase

    M->>API: POST /auth/signup
    API->>DB: BEGIN
    API->>DB: INSERT INTO users (...)
    API->>DB: INSERT INTO supabase_outbox (event_type='user.upsert', payload)
    API->>DB: COMMIT
    API->>API: Mint app JWT + Supabase JWT
    API-->>M: 201 { access_token, refresh_token, supabase_token, ... }

    par async drain
        W->>DB: SELECT ... FOR UPDATE SKIP LOCKED LIMIT 50
        W->>SB: POST /rest/v1/chat_users (upsert)
        SB-->>W: 201
        W->>DB: UPDATE supabase_outbox SET status='sent'
    end
```

#### 2. User updates display name / avatar

```mermaid
sequenceDiagram
    autonumber
    participant M as Mobile
    participant API as Go API
    participant DB as App PG
    participant W as Worker
    participant SB as Supabase

    M->>API: PATCH /users/me (display_name, avatar_url)
    API->>DB: BEGIN
    API->>DB: UPDATE users / profiles
    API->>DB: INSERT INTO supabase_outbox (user.upsert)
    API->>DB: COMMIT
    API-->>M: 200
    W->>DB: claim
    W->>SB: PATCH /rest/v1/chat_users (upsert by id)
```

#### 3. User soft-deletes account

```mermaid
sequenceDiagram
    autonumber
    participant API as Go API
    participant DB as App PG
    participant W as Worker
    participant SB as Supabase
    Note over API: existing account-deletion flow
    API->>DB: BEGIN
    API->>DB: UPDATE users SET deleted_at = now()
    API->>DB: INSERT INTO supabase_outbox (user.delete)
    API->>DB: COMMIT
    W->>SB: UPDATE chat_users SET deleted_at = now() WHERE id = ?
    Note over SB: RLS predicate chat_users_active(uid) flips false → new INSERTs blocked
```

#### 4. Admin bans user

```mermaid
sequenceDiagram
    autonumber
    participant Adm as Admin
    participant API as Go API
    participant DB as App PG
    participant W as Worker
    participant SB as Supabase
    Adm->>API: POST /admin/users/:id/ban
    API->>DB: BEGIN; UPDATE users SET is_banned=true; INSERT outbox (user.upsert); COMMIT
    API-->>Adm: 204
    W->>SB: UPSERT chat_users SET is_banned=true
    Note over SB: RLS denies INSERT on messages from this uid
```

### I.2 Conversation lifecycle

#### 5. Mutual swipe → match → DM conversation

```mermaid
sequenceDiagram
    autonumber
    participant M as Mobile (user A)
    participant API as Go API
    participant DB as App PG
    participant W as Worker
    participant SB as Supabase

    M->>API: POST /discovery/swipe (target=B, dir=like)
    API->>DB: BEGIN
    API->>DB: INSERT swipes; detect mutual; INSERT matches
    API->>API: convID = uuid.New()
    API->>DB: INSERT supabase_outbox (conversation.create.dm, payload={convID, matchID, A, B})
    API->>DB: COMMIT
    API-->>M: 200 { match: ..., conversation_id: convID }   # mobile can pre-render the chat tile
    W->>SB: BEGIN
    W->>SB: INSERT conversations (id=convID, kind='dm', source_id=matchID)
    W->>SB: INSERT chat_participants (convID, A), (convID, B)
    W->>SB: COMMIT
```

The conversation row is **not** visible to mobile until the worker runs, but the mobile UI can use the locally-known `conversation_id` as a target. If mobile tries to subscribe to its Realtime channel before the row exists, the channel is empty until the row appears — no errors, just empty state. Worst-case lag in v1: 2-3s (worker poll interval + Supabase round trip).

#### 6. Confirmed booking → coach_dm conversation

```mermaid
sequenceDiagram
    autonumber
    participant Prov as Provider (coach)
    participant API as Go API
    participant DB as App PG
    participant W as Worker
    participant SB as Supabase

    Prov->>API: POST /bookings/:id/confirm
    API->>DB: BEGIN
    API->>DB: UPDATE bookings SET status='confirmed'  (only on pending→confirmed)
    API->>API: convID = uuid.New()
    API->>DB: INSERT supabase_outbox (conversation.create.coach_dm, payload={convID, bookingID, client, provider})
    API->>DB: COMMIT
    API-->>Prov: 200 BookingResponse
    W->>SB: INSERT conversations (id=convID, kind='coach_dm', source_id=bookingID)
    W->>SB: INSERT chat_participants (convID, client), (convID, provider)
```

Idempotency: the worker UPSERT uses the `UNIQUE (kind, source_id)` constraint. If the booking is confirmed → cancelled → re-confirmed (rare), we still end up with one conversation.

#### 7. User blocks another → block mirror → RLS denies

```mermaid
sequenceDiagram
    autonumber
    participant M as Mobile (A)
    participant API as Go API
    participant DB as App PG
    participant W as Worker
    participant SB as Supabase

    M->>API: POST /moderation/block (target=B)
    API->>DB: BEGIN; INSERT blocks (A, B); INSERT outbox (block.upsert); COMMIT
    API-->>M: 204
    W->>SB: UPSERT chat_blocks (A, B)
    Note over SB: RLS messages-INSERT predicate evaluates chat_blocked_either(A, B) → true → DENY for both directions
```

#### 8. User unmatches → conversation archived

```mermaid
sequenceDiagram
    autonumber
    participant M as Mobile (A)
    participant API as Go API
    participant DB as App PG
    participant W as Worker
    participant SB as Supabase

    M->>API: DELETE /matches/:id  (unmatch)
    API->>DB: BEGIN; UPDATE matches SET unmatched_at=now(), unmatched_by=A; INSERT outbox (conversation.archive); COMMIT
    API-->>M: 204
    W->>SB: UPDATE conversations SET deleted_at = now() WHERE id = ?
    Note over SB: conversations SELECT predicate filters deleted_at IS NOT NULL → invisible to both participants
```

### I.3 Message flow

#### 9. Mobile sends text → message → realtime fan-out → webhook → FCM

```mermaid
sequenceDiagram
    autonumber
    participant MA as Mobile (sender A)
    participant MB as Mobile (recipient B)
    participant SB as Supabase
    participant T as Trigger fn
    participant API as Go API
    participant DB as App PG
    participant FCM as FCM

    MA->>SB: POST /rest/v1/messages  (Bearer: supabase_jwt)
    Note over SB: RLS messages-INSERT predicate evaluated; allowed
    SB-->>MA: 201 { id, ... }
    SB-->>MB: Realtime payload (if subscribed)
    SB->>T: AFTER INSERT trigger fires
    T->>API: POST /internal/webhooks/supabase/new-message (HMAC-signed)
    API->>API: verify HMAC; check idempotency LRU
    API->>SB: GET /rest/v1/chat_presence?user_id=B&conversation_id=conv&joined_at=gte:5min
    alt B is present
        SB-->>API: [{ ... }]
        API-->>T: 200 (no push)
    else B not present
        SB-->>API: []
        API->>DB: SELECT last_seen_at FROM users WHERE id=B
        API->>DB: SELECT token FROM push_tokens WHERE user_id=B
        API->>DB: INSERT INTO notifications (kind='chat_message', payload, user_id=B)
        API->>FCM: SendToTokens (fire-and-forget goroutine)
        API-->>T: 200
    end
```

#### 10. Mobile sends image

```mermaid
sequenceDiagram
    autonumber
    participant MA as Mobile (sender)
    participant API as Go API
    participant SBSTOR as Supabase Storage
    participant SB as Supabase PostgREST
    participant T as Trigger fn

    MA->>API: POST /conversations/:id/upload  (Bearer: app_jwt, body={ content_type: "image/jpeg" })
    API->>API: chatadmin.Service authorizes (caller in chat_participants? round-trip to Supabase or precomputed?)
    Note over API: authz here REQUIRES Supabase lookup since participants live in Supabase
    API->>SB: GET /rest/v1/chat_participants?conversation_id=eq.:id&user_id=eq.<me>
    alt not a participant
        API-->>MA: 404
    else
        API->>SBSTOR: POST /storage/v1/object/upload/sign/chat-attachments/chat/:convID/<uuid>.jpg?expiresIn=600
        SBSTOR-->>API: { url, token }
        API-->>MA: 200 { url, key, host }
    end
    MA->>SBSTOR: PUT bytes (Authorization: Bearer <returned token>)
    SBSTOR-->>MA: 200
    MA->>SB: POST /rest/v1/messages  (kind='image', attachment_key='chat/:convID/<uuid>.jpg', body='')
    Note over SB,T: same path as scenario 9 from here
```

#### 11. Mobile marks message read

```mermaid
sequenceDiagram
    autonumber
    participant MB as Mobile (recipient)
    participant SB as Supabase
    participant MA as Mobile (sender)

    MB->>SB: POST /rest/v1/message_reads  (message_id, user_id=me)
    Note over SB: RLS INSERT predicate: user_id=auth.uid() AND chat_is_participant(...)
    SB-->>MB: 201
    SB-->>MA: Realtime payload (sender's UI updates "read" tick)
    Note over MA: no push (only sender's UI updates; FCM is for new content, not read receipts)
```

#### 12. Realtime drops, mobile reconnects, fetches missed messages

```mermaid
sequenceDiagram
    autonumber
    participant M as Mobile
    participant SB as Supabase

    Note over M: WebSocket dies (cellular hiccup)
    Note over SB: messages keep landing
    M->>SB: WS reconnect
    M->>SB: GET /rest/v1/messages?conversation_id=eq.:id&created_at=gt.<last_seen>&order=created_at.asc&limit=200
    Note over SB: same RLS SELECT predicate applies
    SB-->>M: missed rows
    M->>SB: re-subscribe to Realtime channel
```

No Go involvement. Pure Supabase + RLS.

### I.4 Presence

#### 13. Mobile opens chat → presence upsert → webhook reads

```mermaid
sequenceDiagram
    autonumber
    participant M as Mobile
    participant SB as Supabase
    participant T as Trigger fn
    participant API as Go API

    M->>SB: subscribe to Realtime channel for conv X
    M->>SB: UPSERT chat_presence (user, conv, now())
    Note over M: starts 60s heartbeat
    par
        loop every 60s
            M->>SB: UPSERT chat_presence (joined_at = now())
        end
    and a new message arrives
        SB->>T: AFTER INSERT trigger fires
        T->>API: webhook
        API->>SB: GET /rest/v1/chat_presence?... → row present
        API-->>T: 200 (no push)
    end
    Note over M: app backgrounds
    M->>SB: DELETE chat_presence WHERE user, conv
```

### I.5 Failure modes

#### 14. Go's FCM endpoint is down when webhook fires

```mermaid
sequenceDiagram
    autonumber
    participant SB as Supabase
    participant T as Trigger fn
    participant API as Go API

    SB->>T: AFTER INSERT
    T->>API: POST /internal/webhooks/... (pg_net, 2s timeout)
    Note over API: process down / 502 / timeout
    Note over T: pg_net does not retry in v1
    Note over SB: message itself is durably in Supabase
    Note over T: push for this one message is lost
```

When the recipient next opens the app, they pull missed messages (scenario 12) and the in-Supabase row is correct. We lost the FCM banner, not the data. v1.x: [DEFERRED §Durable webhook delivery] adds `webhook_outbox` + pg_cron retry.

#### 15. Outbox worker is down for 10 min

```mermaid
sequenceDiagram
    autonumber
    participant API as Go API
    participant DB as App PG
    participant W as Worker
    participant SB as Supabase

    Note over W: crashed at t=0
    loop 10 min of traffic
        API->>DB: BEGIN; domain mutation; INSERT supabase_outbox; COMMIT
    end
    Note over W: redeployed at t=10m
    W->>DB: SELECT ... LIMIT 50 FOR UPDATE SKIP LOCKED
    loop drain
        W->>SB: apply event
        W->>DB: mark sent
    end
    Note over API,SB: catches up; eventual consistency
```

Observable lag = (time worker was down) + (drain throughput). Alert threshold: `SELECT COUNT(*) FROM supabase_outbox WHERE status='pending' AND created_at < now() - interval '5 min' > 100`. Reactor: scale workers or page on-call.

#### 16. Vault secret rotation mid-flight

```mermaid
sequenceDiagram
    autonumber
    participant Op as Operator
    participant SB as Supabase
    participant T as Trigger fn
    participant API as Go API

    Note over Op: rotation runbook
    Op->>API: deploy new webhook_secret as SUPABASE_WEBHOOK_SECRET env
    Op->>SB: run cmd/supabase-setup (or UPDATE vault.secrets directly)
    Note over SB: any trigger that already started (with old secret) is in flight
    SB->>T: trigger uses old secret to compute HMAC
    T->>API: POST /webhooks/... (X-Pairly-Signature = HMAC(old_secret))
    API->>API: verify with NEW secret → mismatch → 401
    Note over API: that one webhook fails; chat message is still durable in Supabase
    Note over Op: subsequent triggers use new secret (vault is hot-read every trigger fire)
```

Runbook (document in resume doc):
1. Stop drain workers (`scale to 0`). Why: webhook delivery is unaffected, but workers writing to Supabase don't depend on the secret — actually optional, can skip.
2. Update env var on API process (rolling restart).
3. Update Vault on Supabase (`cmd/supabase-setup` re-run).
4. Window: ~5-30s of webhooks in flight may 401. Mobile resync covers correctness.

---

## J. Failure modes / open questions

### J.1 Failure modes table

| Failure | Detection | Recovery | Blast radius |
| --- | --- | --- | --- |
| Worker process down | `outbox.pending` count > threshold; `slog` worker-startup error | Restart worker; backlog drains naturally | Eventual consistency lag (no data loss). User-visible: new conversations don't appear for ≤(downtime + drain time) |
| Worker can't reach Supabase (rest 5xx, network) | repeated dispatcher errors on same event | Per-event exponential backoff; dead-letter at 10 attempts | Same as above + dead-letter pollution if persistent |
| Supabase rejects an outbox INSERT (e.g. unique violation because the row already exists) | dispatcher error decoded | Treat duplicate-key errors as success (idempotent re-apply) | None |
| Webhook process down at moment of message | pg_net 5xx (no surfaced metric in v1) | None — push lost; data safe | One push lost per message during downtime |
| HMAC mismatch (rotation, attacker) | 401 logged | Operator runs rotation runbook; mobile resync covers UX | If attacker forges body: blocked. If rotation in flight: temporary 401s |
| Mobile sends message but Realtime is dropped | mobile's own error handler | Reconnect + paginate by `created_at > last_seen` | None — message lands in DB regardless |
| Outbox row reaches dead-letter | `status='dead'` count | Manual: inspect `last_error`, fix root cause, re-enqueue via SQL | Per-event: a user mirror or conversation isn't reflected in Supabase. Manual remediation |
| Worker double-applies an event (crash after Supabase write, before mark-sent) | None directly | UPSERT idempotency makes it a no-op | None — designed for it |
| Two API instances both deliver FCM for same message (LRU is per-process) | Duplicate push in user inbox | Single-instance API in v1; horizontal scale = v1.x problem | Duplicate banner; non-corrupting |
| Mobile sends message with stale Supabase JWT (>1h) | Supabase returns 401 | Mobile calls `POST /auth/supabase-token`, retries | UX hiccup, no data loss |
| User banned in Go but Supabase JWT still valid (<5s mirror lag) | RLS denies INSERT once mirror flips; window = mirror lag | Mirror flip is automatic | <5s window where banned user can still send. Acceptable; not a security issue (admin already prevented it on the App side) |
| User blocked but `chat_blocks` mirror not yet replicated | RLS doesn't deny yet | Mirror flips within outbox drain time | <5s window where blocked sender can still send. Same severity profile as ban |
| Storage bucket missing or RLS broken | 4xx on PUT from mobile | `cmd/supabase-setup` verifies bucket; CI catches RLS regressions via test-deploy diff | All chat images broken until fixed |
| Vault secret missing | trigger throws; SELECT on `vault.decrypted_secrets` returns NULL → HMAC of NULL = garbage → 401 at Go | `cmd/supabase-setup` failed; re-run | All webhooks fail; pushes lost. Chat itself unaffected |
| Conversation provisioning lag exceeds user patience | mobile shows empty Realtime channel for ~3s | Real fix: drop poll interval; UX fix: optimistic local conversation tile | Cosmetic; never data loss |

### J.2 Open questions (resolved 2026-05-25)

1. **Booking close → chat archive?** Brief says conversations are provisioned on `booking.Confirm`. Should `booking.Cancel` and `booking.Complete` archive the `coach_dm`? Three reasonable defaults:
   - (a) Keep coach_dm open forever after confirm — coach and client may still want to follow up.
   - (b) Archive on `Cancel`, keep open on `Complete`.
   - (c) Archive on both, leaving a "this thread is closed" UX.

   **RESOLVED → (b).** `booking.Cancel` enqueues `conversation.archive`; `booking.Complete` does not. Coach-client follow-up after a completed session is valuable; a cancelled booking implies no relationship to preserve. See revised §K-B6.

2. **`user.delete` source.** We have no account-deletion endpoint in Go today (verified by absence of any `DeleteAccount` service method in the auth/user packages). `user.delete` outbox event is *defined* but no producer is wired. Acceptable to ship empty; flag clearly.

   **RESOLVED → add BOTH endpoints in B1.** Self-service account deletion is a hard requirement for App Store and Play Store submission, so it can't ship empty. Scope addition to B1:
   - `DELETE /api/v1/users/me` (authenticated) — user deletes own account; soft-deletes in App PG, enqueues `user.delete` (no-op until B2 lands the dispatcher).
   - `DELETE /api/v1/admin/users/:id` (admin role) — admin deletion path for moderation.
   - New service methods on `user.Service` and `admin.Service`.
   - Both operations are soft-delete (`users.deleted_at = NOW()`); hard-delete cascade across Supabase is tracked under the deferred ledger "account-deletion cascade" entry.

3. **Group-chat readiness for messages-INSERT RLS.** The v1 INSERT predicate uses an `other_participant_id(conv, me)` helper that assumes exactly one "other". When group chats arrive, the predicate needs to change to `NOT EXISTS (SELECT 1 FROM chat_participants p WHERE p.conversation_id = NEW.conversation_id AND p.user_id <> auth.uid() AND chat_blocked_either(auth.uid(), p.user_id))`.

   **RESOLVED → ship v2 (group-chat-ready) predicate now.** RLS migrations against live data with subquery rewrites are painful; pay the cost upfront. B5 lands the `NOT EXISTS` form. The `other_participant_id` helper still exists for non-RLS use (e.g. webhook recipient resolution).

4. **Supabase mint failure on login: soft-fail or hard-fail?** Currently designed soft-fail (login succeeds, Supabase JWT empty, mobile recovers via `/auth/supabase-token`). Alternative: hard-fail returns 500 if mint fails.

   **RESOLVED → soft-fail.** Login is the critical path; chat is not. A Supabase Vault outage must not block non-chat UX. Mobile recovers via `/auth/supabase-token` retry on next chat interaction.

5. **Supabase JWT TTL.** 1h is the brief-locked default. Considered 15m (matches our app access token TTL) — fewer stale-ban windows, but 4x the refresh traffic.

   **RESOLVED → 1h.** Stale-ban risk is already mitigated by the `chat_users.is_banned` RLS check (the JWT remains valid, but RLS denies inserts).

6. **Per-conversation mute table.** Brief mentions "respect `notification_preferences` / mute" in §E.6 step 5. We have no such table today. Design defers this — webhook only checks "do they have any tokens?" v1.

   **RESOLVED → defer to v1.1.** Acceptable for v1; ledger entry added under `docs/supabase-chat-deferred-features.md` → "Per-conversation mute table".

7. **`SUPABASE_DB_URL` env now or later?** Worker v1 talks to Supabase via PostgREST (HTTPS). Adding direct PG access to Supabase (via `SUPABASE_DB_URL`) is unnecessary for v1 but cheap to load now.

   **RESOLVED → load now.** Designed and confirmed: loaded in `internal/config/config.go` and `.env.example` during B3. Cheap insurance against env churn when direct-PG paths arrive (e.g. backfill jobs).

---

## K. Internal phase breakdown (B1–B8)

Each phase is shippable on its own (compiles + tests + at least one smoke check). Parallelism noted below.

### B1 — Foundation
**Scope:** Supabase CLI bootstrap; baseline schema migration (tables + indexes + helper SQL functions); RLS skeleton (`ENABLE/FORCE RLS` + minimal policies — no message-INSERT predicate yet); JWT minting; **account-deletion endpoints (user-self + admin)** for App Store / Play Store compliance.

**Deliverables:**
- `supabase/config.toml`, `supabase/migrations/<ts>_chat_schema_baseline.sql`, `supabase/migrations/<ts>_chat_rls.sql` (with `SELECT *: true` placeholders for chat_users; `INSERT messages: false` so nothing writes until the real predicate lands in B5).
- `internal/auth/supabase_jwt.go` + new env var + `AuthResponse` fields + `/auth/supabase-token` route (soft-fail on mint error per §J.2 #4).
- `.github/workflows/supabase-migrate.yml` (PR diff + push apply).
- **Account deletion (App Store / Play Store compliance):**
  - `user.Service.DeleteAccount(ctx, userID)` — soft-deletes (`users.deleted_at = NOW()`); enqueues `user.delete` outbox event (placeholder until B2 wires the dispatcher).
  - `admin.Service.DeleteUser(ctx, adminID, targetID, reason)` — same soft-delete path with admin actor audit.
  - `DELETE /api/v1/users/me` (authenticated, no body) and `DELETE /api/v1/admin/users/:id` (admin role).
  - 5-file domain pattern updates: `internal/user/{service,handler}.go` and `internal/admin/{service,handler}.go`.
  - Swagger annotations on both routes; `make swagger` regen.

**Exit:** `supabase db push` clean against hosted project; `go build ./...` clean; manual test: login returns a Supabase JWT that `jwt.io` decodes with `SUPABASE_JWT_SECRET`; `DELETE /api/v1/users/me` with valid auth flips `users.deleted_at` and returns 204 (full Supabase mirror cleanup follows in B2).

### B2 — Outbox + `cmd/worker`
**Scope:** `supabase_outbox` table migration in App PG; `internal/outbox` package; `cmd/worker/main.go`; one event-type dispatcher (`user.upsert`) end-to-end.

**Deliverables:**
- `migrations/000013_create_supabase_outbox.up.sql` + `.down.sql`.
- `internal/outbox/{model,repository,service,dispatchers}.go`.
- `cmd/worker/main.go` + Dockerfile entry + `docker-compose.override.yml` adds the worker service.
- `internal/auth/service.go` enqueues `user.upsert` on SignUp.

**Exit:** SignUp produces a row in `supabase_outbox`; worker drains it; `chat_users` row appears in Supabase. Worker `SIGTERM` shuts down cleanly mid-drain.

**Parallel with:** B3 (the worker and the webhook are independent paths).

### B3 — Webhook (pg_net + HMAC + Vault + Go receiver)
**Scope:** Vault placeholders migration; `cmd/supabase-setup`; trigger function migration; Go webhook handler with HMAC + idempotency LRU + presence check + FCM dispatch.

**Deliverables:**
- `supabase/migrations/<ts>_message_webhook_trigger.sql` (creates trigger + Vault placeholder rows).
- `cmd/supabase-setup/main.go`.
- `internal/notification/service.go.HandleNewMessageWebhook` + handler at `/internal/webhooks/supabase/new-message`.
- `internal/supabase.Client.IsPresent`.
- New env vars (`SUPABASE_WEBHOOK_SECRET`, `SUPABASE_WEBHOOK_URL`, `SUPABASE_DB_URL`) in config + `.env.example`.

**Exit:** Manually INSERT a row into `messages` via service_role psql; verify Go receives the webhook, validates HMAC, returns 200; recipient gets FCM (or doesn't, depending on presence row).

**Parallel with:** B2.

### B4 — Storage (bucket, RLS, presign endpoint)
**Scope:** `chat-attachments` bucket migration; storage.objects RLS; `chatadmin` package (replacing `chat`) with the presign-upload route.

**Deliverables:**
- `supabase/migrations/<ts>_chat_attachments_bucket.sql`.
- `internal/chatadmin/{model,dto,repository,service,handler}.go`.
- `cmd/api/main.go` swaps `chat.Handler` for `chatadmin.Handler` (delete chat wiring; keep route path).

**Exit:** Mobile (or curl) can POST to `/conversations/:id/upload`, get a signed URL, PUT bytes, then INSERT a `messages` row with `kind='image'` via PostgREST. RLS on `storage.objects` denies non-participants.

**Depends on:** B1 (RLS infra), B2 (chat_users mirror exists so participant check works).

### B5 — Match → conversation provisioning (dm)
**Scope:** Two new outbox event types (`conversation.create.dm`, `conversation.archive`); wire `discovery.Service` mutual-match path and `match.Service.Unmatch` to enqueue. Realtime publication on `messages` (so receivers actually receive). Tighten messages-INSERT RLS to the full predicate — **v2 (group-chat-ready) shape per §J.2 #3**.

**Deliverables:**
- New dispatchers in `internal/outbox/dispatchers.go`.
- `internal/discovery/service.go` + `internal/match/service.go` edits.
- `supabase/migrations/<ts>_realtime_publication.sql`.
- `supabase/migrations/<ts>_chat_rls_messages_insert.sql` — replace the placeholder `false` predicate with the full participant + active + blocks predicate in **v2 form**: `NOT EXISTS (SELECT 1 FROM chat_participants p WHERE p.conversation_id = NEW.conversation_id AND p.user_id <> auth.uid() AND chat_blocked_either(auth.uid(), p.user_id))`. Handles N participants natively; no future migration required when group chats land.

**Exit:** Two test users mutual-swipe → conversation appears in Supabase within 3s → both can INSERT messages → Realtime delivers → webhook fires → FCM delivered (or skipped per presence).

**Depends on:** B1, B2, B3.

### B6 — Booking → conversation provisioning (coach_dm)
**Scope:** Add `conversation.create.coach_dm` dispatcher; wire `booking.Service.Confirm` and `booking.Service.Cancel` per §J.2 #1.

**Deliverables:**
- Outbox dispatcher.
- `internal/booking/service.go` edits:
  - `Confirm` enqueues `conversation.create.coach_dm`.
  - `Cancel` enqueues `conversation.archive` (idempotent on `conversation_id`).
  - `Complete` does NOT archive — coach and client may follow up after a session.

**Exit:** Confirming a booking creates a `coach_dm` conversation in Supabase; client and provider can chat. Cancelling a booking archives the conversation (mobile sees a "this thread is closed" state); completing a booking leaves it open.

**Depends on:** B1, B2, B3, B5 (the RLS predicate landed in B5 covers `coach_dm` too — `kind` is irrelevant to RLS).

### B7 — Presence (`chat_presence` table + FCM filter)
**Scope:** Migration for the table + RLS; webhook decision tree gains the presence check (step 3) and `last_seen_at` check (step 4). Mobile is not in scope here (mobile team consumes the contract).

**Deliverables:**
- `supabase/migrations/<ts>_chat_presence.sql` (table + RLS + realtime publication membership).
- Webhook handler updates (already stubbed in B3; flesh out the decision tree).

**Exit:** Manual test: mark recipient "present" via service_role UPSERT; send a message; verify webhook returns 200 without dispatching FCM. Delete presence row; send another; verify FCM dispatches.

**Depends on:** B3, B5.

**Parallel with:** B6.

### B8 — Legacy chat removal
**Scope:** Delete `internal/chat/` package; drop App PG chat tables; remove chat wiring from `cmd/api/main.go`; regen swagger.

**Deliverables:**
- Delete `internal/chat/*`.
- New `migrations/000014_drop_legacy_chat_tables.up.sql` + `.down.sql`.
- `cmd/api/main.go` cleanup (drop chat repo/service/handler vars).
- `make swagger`.

**Exit:** `go build ./...` clean; `docker compose up --build` lands clean; no `internal/chat` import survives; `messages`, `message_reads`, `conversations` no longer exist in App PG; chat endpoints in swagger now point to chatadmin (presign-upload only).

**Depends on:** ALL prior phases verified end-to-end on a non-trivial smoke (B5 + B6 happy paths).

### Parallelism summary

```
B1 ──┬── B2 ────┬── B5 ── B6
     │          ├── B7
     └── B3 ────┴── B4
                              \
                               ── B8 (last)
```

Critical path: B1 → B2 → B3 → B5 → B6 → B8 (six sequential beats).

---

## Risks / tradeoffs (cross-cutting, beyond §J table)

1. **Two systems of record for "who the user is."** App PG owns the canonical user; Supabase has a mirror. Every code path that reads `chat_users` from Supabase must accept it can be ≤5s stale. Bug-class shape to watch: code that ban/deletes a user and *immediately* expects Supabase RLS to reflect it.
2. **No backfill plan in v1.** Existing users in App PG are not pre-mirrored — they get a `user.upsert` row written on their next login (issueTokens path needs to enqueue defensively, not only on SignUp). Quill should make `issueTokens` enqueue on every call. Cost: extra outbox traffic on login. Benefit: convergence without a one-shot backfill job.
3. **Storage authz for presign requires a Supabase round-trip.** `chatadmin.Service.PresignUpload` cannot authorize from App PG alone (participants live in Supabase). The round-trip is single-PK and acceptable, but it makes the presign path slightly slower than today's.
4. **Hard cutover.** No feature flag. If B8 lands and Supabase chat is broken, mobile sees nothing. Mitigation: B5–B7 must each carry a verifiable smoke test, and B8 is the *last* step.
5. **Hosted-only Supabase.** Local dev runs against the prod project. Every dev with credentials can push schema changes. Guardrail: PRs go through CI, and CI runs `supabase db diff --linked` before merge.
6. **HS256 with shared secret.** [DEFERRED §Asymmetric JWT signing] tracks the upgrade path. v1 ships symmetric.
7. **No durable webhook delivery.** [DEFERRED §webhook_outbox]. v1 accepts lost pushes during Go-API downtime.
8. **`chatadmin/repository.go` is mostly empty.** The package has one job (presign + authz read of `chat_participants` via Supabase). The repository file may be a thin compile-time-checked wrapper or we can drop the 5-file convention here (4 files, no `repository.go`). Recommend keeping the 5-file convention for consistency — the repo file holds the Supabase-client-backed `IsParticipant(ctx, conv, user) (bool, error)` helper.

---

## Migration / rollout plan

Dev phase. Single project. Hard cutover. No feature flag.

Each B phase merges to `main` after:
- Local `go build ./...` + `go vet ./...` clean.
- `docker compose up --build` clean.
- The phase-specific exit-criteria smoke is verified by hand (Quill writes the exact curl/psql commands per phase).
- Supabase migrations applied via CI on merge-to-main.

Revert plan per phase: each migration has a `.down.sql`; each Go change is additive until B8. B8 is the only destructive phase and must run last, after a final smoke of B5 and B6.

Resume doc: `memory/phase5_supabase_chat_resume.md` — created by **Quill** after this design lands. Atlas does not create it.

---

## Handoff to Quill

Implement as eight separate PRs, one per phase. For each phase:

1. **Read this design top-to-bottom** before opening the PR. Cite the section number in the PR description.
2. **Resolve the open question** for that phase before code:
   - B6 needs §J.2 #1 resolved.
   - B1 needs §J.2 #4 (mint fail behaviour) and §J.2 #5 (TTL) resolved.
3. **Mirror the existing 5-file domain convention** (`model.go`, `dto.go`, `repository.go`, `service.go`, `handler.go`) for new packages.
4. **Match the consumer-owned-interface convention** for cross-domain seams: `chat.ChatNotifier`-style interfaces declared in the consumer package, satisfied structurally by the producer.
5. **Reuse the detached-goroutine-with-recover pattern** for fire-and-forget paths (FCM dispatch in the webhook handler) — copy the shape from `internal/notification/service.go:107-124` and `internal/booking/service.go:163-179`.
6. **Wire outbox enqueue inside the caller's existing txn** — do NOT introduce a separate `tx.Commit` then `outbox.Enqueue`; that's the hole the outbox exists to plug.
7. **Surface to the user** before opening B8: confirm chat data on the local Postgres can be irrecoverably destroyed (or pre-export it if mobile QA still needs it).

---
