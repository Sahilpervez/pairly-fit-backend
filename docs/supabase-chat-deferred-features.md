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

### Asymmetric JWT signing (RS256 / ES256 + JWKS)
**Status:** ELEVATED 2026-05-27 — was "deferred indefinitely"; now **blocking mobile chat access**.  
**Why deferred (original):** HS256 with a shared `SUPABASE_JWT_SECRET` is the cheapest path; asymmetric was framed as a compliance-only need (SOC2/HIPAA/PCI-DSS).  
**Why now blocking (empirical, B4 smoke 2026-05-27):** The hosted project `zhuqlquisogwhnlpnrwx` exposes a JWKS endpoint with **one ES256 (EC P-256) key** at `<SUPABASE_URL>/auth/v1/.well-known/jwks.json`. Modern Supabase projects default to JWKS-based verification for end-user JWTs and only retain HS256 verification for the perpetual `service_role` + `anon` keys. Our `MintSupabaseToken` (B1) signs HS256 with `SUPABASE_JWT_SECRET`, but Supabase Storage / Realtime / PostgREST verify USER tokens via the ES256 JWKS key — so every user-side request to Supabase fails with `{"statusCode":"403","error":"Unauthorized","message":"signature verification failed"}` regardless of what we set `SUPABASE_JWT_SECRET` to. **This makes mobile-driven chat unusable until we ship asymmetric minting.**  
**Trigger to revisit:** NOW, before B5 ships (B5 lights up real DM provisioning; mobile will start hitting Supabase Realtime + Storage; users will see signature errors).  
**Sketch when we build it (revised):**
- Generate an ES256 EC P-256 keypair (private key kept by Go; public key published).
- `internal/auth/supabase_jwt.go`: replace HS256 signing with ES256 using `golang-jwt/jwt/v5`'s `jwt.SigningMethodES256`. Add a `kid` claim matching the JWKS entry.
- New endpoint `GET /.well-known/jwks.json` that publishes our public key in JWKS format (single rotating key sufficient for v1; key rotation runbook deferred).
- Configure the Supabase project's JWT-signing-keys settings to **trust our JWKS URL** as a third-party issuer (Supabase Dashboard → Project Settings → API → JWT keys → Add third-party signing key with `jwks_url`). Document this in a one-time `cmd/supabase-setup`-style binary or just as a deploy step.
- Alternative if Supabase doesn't support third-party JWKS: roll back the hosted project's user-JWT setting to HS256 (legacy mode). Newer projects may not expose this toggle — check before pursuing.
- Mobile contract unchanged: still receives `supabase_token` from `/auth/login`/`signup`; signing algorithm switch is transparent.
**Workaround until shipped:** smoke tests that need user-level Supabase access use service_role + RPC to verify RLS predicates directly (`SELECT chat_is_participant(...)` works); end-to-end mobile→Supabase flow is unverifiable until asymmetric lands.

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
