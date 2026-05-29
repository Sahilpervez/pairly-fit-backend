# Phase 5 (Supabase Chat) — Deferred Features Ledger

**Purpose:** explicit record of everything we *consciously* deferred from the Phase 5 chat-on-Supabase work. Owner: whoever is shepherding chat at the time. Don't let any of these silently disappear.

**How to use this doc:**
- Each entry has a **trigger** — the signal that says "now is the time to do this."
- Each entry has a **why-deferred** — so future-us doesn't second-guess past-us.
- When an item ships, move it to a "Shipped" section at the bottom with a date + commit/PR reference. Don't delete.
- Add new deferred items here as Atlas/Quill/Forge/Trace surface them during Phase 5.

---

## Reliability & operations

### Durable webhook delivery (`webhook_outbox` + `pg_cron` retry)
**Status:** deferred to v1.x  
**Why deferred:** Pure `pg_net.http_post` is fire-and-forget — if our Go FCM endpoint is down, the push is lost. We accept this for v1 because the chat message itself is safe in Supabase and mobile resync covers correctness; only the *push notification* for that one message is lost.  
**Trigger to revisit:** first production FCM outage observed, OR before public launch — whichever comes first.  
**Sketch when we build it:**
- New table `webhook_outbox(id, event_type, payload, status, attempts, last_error, next_retry_at, created_at, sent_at)` in the Supabase project.
- Trigger writes a row *and* still fires `pg_net.http_post` (best-effort fast path).
- `pg_cron` job every 30s drains `webhook_outbox WHERE status='pending' AND next_retry_at <= now()`, exponential backoff, dead-letter after N attempts.
- Add metrics: outbox lag, dead-letter count.

### Asymmetric JWT signing (ES256 + JWKS)
**Status:** ✅ SHIPPED 2026-05-28 (sub-phase B4.5). No longer deferred — moved here for historical record. Design `docs/phase5-b4.5-asymmetric-jwt-design.md`, spec `docs/phase5-b4.5-asymmetric-jwt-spec.md`.  
**What shipped:** hard cutover from HS256 to ES256 (ECDSA P-256). `internal/auth/supabase_jwt.go` mints with `jwt.SigningMethodES256` + `kid` + `iss` (our API base URL). `internal/auth/jwks_handler.go` serves `GET /.well-known/jwks.json` AND `GET /.well-known/openid-configuration` on an auth-free route group. `cmd/supabase-setup` registers our issuer with the Supabase Management API (`POST /v1/projects/{ref}/config/auth/third-party-auth`) — no manual Dashboard step. `scripts/gen-supabase-jwt-key.sh` provisions the keypair into `secrets/` (gitignored, PEM chmod 600).  
**Smoke-verified end-to-end (2026-05-28, cloudflared tunnel):** valid ES256 token → Supabase REST HTTP 200 (RLS applied); tampered token → HTTP 401 `PGRST301`.  
**Gotcha worth remembering:** Supabase's Management API requires an OIDC discovery doc at `<issuer>/.well-known/openid-configuration` — it probes that FIRST and never touches the JWKS URL if discovery 404s, while the error message misleadingly blames the JWKS URL. Neither design nor spec anticipated this; the discovery handler was added during smoke.  
**Decision:** we use OUR OWN key, not Supabase's native GoTrue signing key (`6A4CC4C2-…`, ECC P-256). That native key's JWKS is `key_ops:["verify"]` only — the private half is never exposed, so we cannot mint with it; using it would mean delegating identity to Supabase Auth. Both coexist on the project; Supabase routes verification by `iss`.

**Follow-ups still open (NOT done in B4.5):**
- Remove the legacy `SUPABASE_JWT_SECRET` config field (`internal/config/config.go`) + stale HS256 Swagger `@Description` strings in `internal/auth/service.go` + `handler.go` — bundle into a post-deploy cleanup once all in-flight HS256 tokens have expired (~1h TTL).
- Multi-key rotation (see "Supabase JWT key rotation runbook" below) — B4.5 ships a single key.

### Supabase JWT key rotation runbook
**Status:** deferred  
**Why deferred:** Will only matter if/when we have an active production user base. For dev we just rotate by editing `.env` and restarting both Go services.  
**Trigger to revisit:** production launch.  
**Notes:** Supabase docs recommend ≥20 minute overlap window when standby signing keys are introduced. We'll need a two-step rollout: enable new key alongside old → migrate Go to mint with new → revoke old.

---

## Chat features (product surface)

### Group chats — event meetup rooms
**Status:** deferred  
**Why deferred:** v1 product scope is 1:1 only (DM from match + coach DM from booking). Schema is *prepared* for groups (`conversations.kind` enum already includes future values, `chat_participants` is already an N:N junction).  
**Trigger to revisit:** product asks for event meetup chat (likely paired with the existing `events` domain).  
**Sketch when we build it:**
- Add `'event_meetup'` to `conversations.kind` enum.
- Provisioning trigger: when a user RSVPs (accepted) to an event, outbox event `participant.add` to the conversation belonging to that event.
- New conversation lifecycle: created when event is published, archived when event ends.
- RLS still works (same `auth.uid() IN chat_participants` predicate). New flow for add/remove participants.

### Group chats — coach group programs
**Status:** deferred  
**Why deferred:** Coach group programs (e.g. "30-day bootcamp" with N clients) aren't a product feature yet. Only 1:1 coach DM ships in v1.  
**Trigger to revisit:** product introduces multi-client coach programs.  
**Sketch when we build it:**
- Add `'coach_group'` to `conversations.kind` enum.
- New `coach_programs` entity in Go (or extend existing booking model) that owns the participant list.
- Add an "admin" capability to `chat_participants` so the coach can remove disruptive clients.

### Message reactions
**Status:** deferred  
**Why deferred:** Not in initial product spec. Pure-additive Supabase migration — zero Go changes.  
**Trigger to revisit:** product asks for it.  
**Sketch:** `message_reactions(message_id, user_id, emoji, created_at)` table + RLS (only participants can react/read) + add to realtime publication. Mobile renders aggregations.

### Threads / replies
**Status:** deferred  
**Why deferred:** Not in initial product spec. Additive.  
**Trigger to revisit:** product asks for it.  
**Sketch:** add `messages.parent_id UUID NULL REFERENCES messages(id)`. RLS unchanged (parent enforces conversation_id constraint). Mobile rendering becomes nested.

### Typing indicators
**Status:** deferred  
**Why deferred:** Realtime broadcast channels (not persisted) handle this with zero migration. Just not in initial UI spec.  
**Trigger to revisit:** mobile asks for it.  
**Sketch:** mobile sends `{user_id, typing: true}` to a Realtime broadcast channel scoped to the conversation. Other client's UI subscribes. No DB writes, no FCM, no Go involvement.

### Message editing
**Status:** deferred  
**Why deferred:** `messages.edited_at` column exists in the v1 schema but no flow yet. Mobile spec is "send only, no edits" initially.  
**Trigger to revisit:** mobile asks for edits.  
**Sketch:** PATCH-equivalent UPDATE on `messages` with RLS clause `sender_id = auth.uid()`. Add an `edited_at = NOW()` setter, and a stricter time window (e.g. "can only edit within 15 minutes") via an `UPDATE` trigger.

### Message soft-deletion
**Status:** deferred  
**Why deferred:** `messages.deleted_at` column exists but no user-facing flow yet.  
**Trigger to revisit:** product asks for "unsend".  
**Sketch:** trigger sets `deleted_at` when sender deletes. RLS for SELECT excludes `deleted_at IS NOT NULL` (or returns a "this message was deleted" placeholder, depending on UX choice).

### Per-conversation mute table
**Status:** deferred to v1.1  
**Why deferred:** Phase 5 webhook decision tree currently asks only "does this user have any device tokens?" before dispatching FCM. A mute table would let users silence a specific conversation without blocking the other party. Not in v1 product spec.  
**Trigger to revisit:** mobile/product asks for per-conversation mute, OR first user complaint about noisy group conversations (whichever comes first).  
**Sketch when we build it:**
- New table `chat_conversation_mutes(conversation_id, user_id, muted_until TIMESTAMPTZ NULL, created_at)` — `muted_until=NULL` means muted forever; non-null = temporary snooze.
- Webhook decision tree (§E.6 in the design doc) gains a new step before FCM dispatch: skip if recipient has an unexpired mute row for `conversation_id`.
- Mobile contract: PATCH-style endpoint to set/clear mute; reflected in chat list UI as a small bell-off icon.
- No Realtime / Supabase coordination needed — mute is purely an FCM-suppression signal on the Go side.

### Voice / video calls
**Status:** deferred — out of Supabase scope  
**Why deferred:** Supabase doesn't do WebRTC. Bring in a dedicated provider when needed (Daily, LiveKit, Twilio Video).  
**Trigger to revisit:** product asks for voice/video chat.  
**Sketch:** separate microservice for signalling + TURN. Chat stays Supabase. Add `messages.kind='call_event'` for call-start/call-end markers in chat history.

### Full-text message search
**Status:** deferred  
**Why deferred:** Mobile UI doesn't search messages in v1.  
**Trigger to revisit:** mobile/product asks for search.  
**Sketch:** add `messages.body_tsv tsvector` column + GIN index + trigger to populate. Supabase PostgREST query: `messages?body_tsv=fts.search_term`. RLS still applies.

---

## Edge Functions

### Image / content moderation pipeline
**Status:** deferred  
**Why deferred:** No moderation provider chosen yet. Phase 5 ships without auto-moderation; existing `internal/moderation/` package handles user reports.  
**Trigger to revisit:** first abuse incident at scale, OR product mandates pre-publish moderation.  
**Sketch:** new Edge Function `moderate-attachment` triggered by Storage object-create (or by `messages` insert with `kind='image'`). Calls third-party (Cloudinary / Hive / Rekognition), flags or quarantines. Updates `messages.moderation_status`.

### Pre-send profanity / spam filter
**Status:** deferred  
**Why deferred:** No filter library/provider chosen. Reactive moderation only in v1.  
**Trigger to revisit:** spam complaints OR product mandate.  
**Sketch:** Edge Function intercepts message INSERTs (via a `BEFORE INSERT` trigger that calls the function synchronously). Reject or rewrite content.

### Auth Hooks
**Status:** deferred  
**Why deferred:** We mint JWTs in our Go service, not via Supabase Auth. Auth Hooks are a Supabase Auth feature.  
**Trigger to revisit:** only if we ever migrate to Supabase Auth (very unlikely — we have a richer auth flow).

---

## Operations & dev experience

### Local Supabase stack (`supabase start`)
**Status:** deferred — explicitly chosen against  
**Why deferred:** Hosted shared Supabase project is the single source of truth for dev. Local stack adds compose complexity and another DB to migrate.  
**Trigger to revisit:** offline-dev becomes a recurring pain point, OR per-developer-isolated test data is needed.

### Supabase Management API automation
**Status:** deferred  
**Why deferred:** Everything we need (schema, RLS, triggers, webhooks, buckets, bucket policies) is doable in SQL migrations via the Supabase CLI. Management API only becomes interesting for project-level config like database upgrades, custom domains, log drains.  
**Trigger to revisit:** we want to programmatically provision new Supabase projects (e.g. per-tenant), or set up log drains to Datadog/etc.

### Metrics / alerting for the outbox + worker
**Status:** lightweight in v1, expanded later  
**Why deferred:** v1 ships with structured slog logs only. Proper Prometheus metrics + alerts come when we wire observability across the whole stack.  
**Trigger to revisit:** observability sweep (probably its own phase).  
**Notes:** at minimum we should add `outbox_pending_count`, `outbox_drain_lag_seconds`, `webhook_send_errors_total`.

---

## Data export & compliance

### GDPR / CCPA data export tooling
**Status:** deferred  
**Why deferred:** No active legal request and no public launch yet.  
**Trigger to revisit:** first DSAR (Data Subject Access Request), or before public launch with EU users.  
**Sketch:** new Go endpoint that aggregates: own DB (users, profile, matches, bookings) + Supabase via service_role (chat_users, messages, attachments). Returns a JSON bundle + signed download.

### Account deletion cascade across Supabase
**Status:** partial — v1 sets `chat_users.deleted_at`, full cascade later  
**Why deferred:** Soft-delete is enough for v1 (RLS hides their content). Hard-delete of historical messages is a compliance feature we'll add when needed.  
**Trigger to revisit:** GDPR right-to-erasure request, or product requirement.

---

## Anything not on this list

…either belongs in the Phase 5 design itself (then Atlas captures it) or hasn't been thought of yet. If you discover a "let's do that later" item during implementation, **add it here** in the same shape before moving on.

---

## Shipped — moved out of "deferred"

*(empty — first entry will appear after the first deferred item gets built.)*
