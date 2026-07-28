# pairly.fit Backend — Implementation Plan

## App Concept
Tinder/Bumble-style gym-buddy matching app. Go + Gin + GORM + PostgreSQL + Supabase Realtime (chat) + JWT auth + Firebase FCM + Swagger. Docker on port 8080.

---

## Package Layout

```
pairly-fit-backend/
├── cmd/
│   ├── api/main.go
│   └── migrate/main.go
├── internal/
│   ├── config/config.go
│   ├── server/server.go
│   ├── middleware/
│   │   ├── auth.go
│   │   ├── cors.go
│   │   ├── rate_limit.go
│   │   ├── recovery.go
│   │   └── request_id.go
│   ├── auth/          (signup, login, refresh, logout, OAuth, face-scan)
│   ├── user/          (profile, photos, location, interests, timings, goals)
│   ├── discovery/     (feed, swipe, boost)
│   ├── match/         (list matches, unmatch)
│   ├── chat/          (conversations, messages — DB only; Supabase Realtime delivers)
│   ├── event/         (events, partner requests, RSVP)
│   ├── qr/            (QR token generation + meetup verification)
│   ├── upgrade/       (upgrade request submission + admin approval)
│   ├── coach/         (coach profile, availability)
│   ├── nutritionist/  (nutritionist profile, diet plans)
│   ├── booking/       (session bookings, meeting links)
│   ├── subscription/  (premium tiers, daily quotas)
│   ├── notification/  (in-app feed + push)
│   ├── push/          (Firebase Admin SDK wrapper)
│   ├── admin/         (user management, reports, upgrade approvals)
│   ├── moderation/    (reports, blocks)
│   ├── storage/       (BlobStore interface: S3 + Supabase Storage)
│   ├── supabase/      (Supabase client wrapper)
│   ├── domain/        (shared enums/types)
│   └── platform/
│       ├── db/db.go
│       ├── geo/geo.go
│       ├── httpx/errors.go + response.go
│       ├── logger/logger.go
│       └── validator/validator.go
├── migrations/        (SQL up/down files — golang-migrate)
├── docs/              (swaggo output — generated)
├── Dockerfile
├── docker-compose.yml
├── .env.example
├── Makefile
└── go.mod
```

---

## Domain Model (All Tables)

### Identity & Profile
- **users**: id, email, password_hash, oauth_provider, oauth_subject, verified_gender (male|female|unverified), gender_verified_at, role (user|coach|nutritionist|admin), is_email_verified, is_banned, last_seen_at, created_at, updated_at, deleted_at
- **profiles**: user_id PK, display_name, birthdate, bio, lat, lng, location_geohash, city, country, fitness_level, women_only_mode, is_discoverable, onboarding_completed, created_at, updated_at
- **photos**: id, user_id, url, position (0-5), is_primary, created_at — UNIQUE(user_id, position)
- **interests**: id, slug UNIQUE, label, category — seed table
- **user_interests**: user_id, interest_id — PK(user_id, interest_id)
- **workout_timings**: user_id, slot (morning|afternoon|evening|night) — PK(user_id, slot)
- **fitness_goals**: user_id, goal_slug — PK(user_id, goal_slug)

### Auth
- **refresh_tokens**: id, user_id, token_hash UNIQUE, expires_at, revoked_at, replaced_by, user_agent, ip, created_at

### Discovery & Match
- **swipes**: id, swiper_id, target_id, action (like|pass|superlike), created_at — UNIQUE(swiper_id, target_id)
- **matches**: id, user_a_id, user_b_id, created_at, unmatched_at, unmatched_by — UNIQUE(user_a_id, user_b_id)
- **boosts**: id, user_id, kind, started_at, expires_at
- **daily_quotas**: user_id, day, swipes_used, superlikes_used — PK(user_id, day)

### Chat
- **conversations**: id, match_id UNIQUE, last_message_at, created_at
- **messages**: id, conversation_id, sender_id, kind (text|image|gif), body, created_at, deleted_at
- **message_reads**: message_id, user_id, read_at — PK(message_id, user_id)

### Events & QR
- **events**: id, host_id, kind (event|partner_request), sport, title, description, lat, lng, location_geohash, address, starts_at, max_participants, status (open|closed|cancelled), created_at, updated_at
- **event_participants**: event_id, user_id, status (requested|accepted|declined|cancelled), joined_at — PK(event_id, user_id)
- **meetups**: id, event_id, host_id, attendee_id, qr_token UNIQUE, qr_expires_at, verified_at, created_at

### Coach / Nutritionist
- **upgrade_requests**: id, user_id, requested_role, certifications JSONB, specialties TEXT[], hourly_rate_cents, bio, status (pending|approved|rejected), reviewed_by, reviewed_at, rejection_reason, created_at, updated_at
- **coach_profiles**: user_id PK, specialties TEXT[], certifications JSONB, session_modes TEXT[], hourly_rate_cents, bio, is_active, created_at, updated_at
- **coach_availability**: id, coach_id, weekday (0-6), start_time, end_time, tz
- **nutritionist_profiles**: user_id PK, specialties TEXT[], certifications JSONB, plan_price_cents, bio, is_active, created_at, updated_at
- **diet_plans**: id, nutritionist_id, title, description, price_cents, content_url, is_published, created_at, updated_at

### Bookings & Subscriptions
- **bookings**: id, client_id, provider_id, kind (coach_session_online|coach_session_offline|diet_plan), diet_plan_id, scheduled_at, duration_minutes, location_address, meeting_url, status (pending|confirmed|completed|cancelled|refunded), price_cents, currency, payment_provider_ref, created_at, updated_at
- **subscriptions**: id, user_id, tier (free|plus|gold), status (active|cancelled|expired), started_at, current_period_end, provider, provider_ref, created_at, updated_at

### Notifications & Moderation
- **notifications**: id, user_id, kind, payload JSONB, read_at, created_at
- **push_tokens**: id, user_id, platform (ios|android), token UNIQUE, last_used_at, created_at
- **reports**: id, reporter_id, target_user_id, reason, details, status (open|reviewed|dismissed), created_at
- **blocks**: blocker_id, blocked_id, created_at — PK(blocker_id, blocked_id)
- **audit_logs**: id, actor_id, action, target_type, target_id, meta JSONB, created_at

---

## API Endpoints

### Auth (public)
- POST /api/v1/auth/signup
- POST /api/v1/auth/login
- POST /api/v1/auth/refresh
- POST /api/v1/auth/logout (auth)
- POST /api/v1/auth/oauth/google
- POST /api/v1/auth/oauth/apple
- POST /api/v1/auth/face-scan/verify (auth)
- GET  /api/v1/auth/me (auth)

### Onboarding & Profile
- POST /api/v1/onboarding/profile
- POST /api/v1/onboarding/interests
- POST /api/v1/onboarding/timings
- POST /api/v1/onboarding/goals
- POST /api/v1/onboarding/photos
- POST /api/v1/onboarding/complete
- GET  /api/v1/profile/me
- PATCH /api/v1/profile/me
- PUT  /api/v1/profile/me/location
- PATCH /api/v1/profile/me/women-only
- GET  /api/v1/profile/:id
- DELETE /api/v1/profile/me/photos/:photoId
- PATCH /api/v1/profile/me/photos/reorder

### Discovery
- GET  /api/v1/discovery/feed
- POST /api/v1/discovery/swipe
- GET  /api/v1/discovery/who-liked-me (premium)
- POST /api/v1/discovery/boost (premium)

### Matches
- GET  /api/v1/matches
- DELETE /api/v1/matches/:id

### Chat
- GET  /api/v1/conversations
- GET  /api/v1/conversations/:id/messages
- POST /api/v1/conversations/:id/messages
- POST /api/v1/conversations/:id/read
- POST /api/v1/conversations/:id/upload

### Events & QR
- POST /api/v1/events
- GET  /api/v1/events
- GET  /api/v1/events/:id
- POST /api/v1/events/:id/join
- POST /api/v1/events/:id/participants/:userId/accept
- POST /api/v1/events/:id/participants/:userId/decline
- DELETE /api/v1/events/:id
- POST /api/v1/events/:id/meetups
- GET  /api/v1/meetups/:id/qr
- POST /api/v1/meetups/verify

### Upgrade
- POST /api/v1/upgrade-requests
- GET  /api/v1/upgrade-requests/me

### Coach
- GET  /api/v1/coaches
- GET  /api/v1/coaches/:id
- PATCH /api/v1/coaches/me
- PUT  /api/v1/coaches/me/availability

### Nutritionist & Diet Plans
- GET  /api/v1/nutritionists
- GET  /api/v1/nutritionists/:id
- PATCH /api/v1/nutritionists/me
- GET  /api/v1/diet-plans
- POST /api/v1/diet-plans
- PATCH /api/v1/diet-plans/:id
- DELETE /api/v1/diet-plans/:id
- GET  /api/v1/diet-plans/:id/content

### Bookings
- POST /api/v1/bookings
- GET  /api/v1/bookings/me
- GET  /api/v1/bookings/incoming
- POST /api/v1/bookings/:id/confirm
- POST /api/v1/bookings/:id/cancel
- POST /api/v1/bookings/:id/complete
- GET  /api/v1/bookings/:id/meeting-link

### Subscriptions
- GET  /api/v1/subscriptions/me
- POST /api/v1/subscriptions/checkout
- POST /api/v1/subscriptions/webhook
- GET  /api/v1/subscriptions/quota/today

### Notifications
- GET  /api/v1/notifications
- POST /api/v1/notifications/:id/read
- POST /api/v1/notifications/read-all
- POST /api/v1/push-tokens
- DELETE /api/v1/push-tokens/:id

### Moderation
- POST /api/v1/reports
- POST /api/v1/blocks
- DELETE /api/v1/blocks/:userId
- GET  /api/v1/blocks

### Admin (role=admin)
- GET  /api/v1/admin/users
- POST /api/v1/admin/users/:id/ban
- POST /api/v1/admin/users/:id/unban
- GET  /api/v1/admin/reports
- POST /api/v1/admin/reports/:id/resolve
- GET  /api/v1/admin/upgrade-requests
- POST /api/v1/admin/upgrade-requests/:id/approve
- POST /api/v1/admin/upgrade-requests/:id/reject

### Health & Docs
- GET /healthz
- GET /readyz
- GET /swagger/*any

---

## Auth Architecture

- **Access token**: HS256 JWT, 15 min TTL. Claims: `{sub, role, gender_verified, premium_tier, iat, exp, jti}`
- **Refresh token**: opaque 256-bit, 30 days. Stored as SHA-256 hash in refresh_tokens table. Rotation with replay detection (revoke all tokens if revoked token presented again).
- **OAuth**: Google + Apple id_token verification via JWKS
- **Face-scan**: POST /auth/face-scan/verify — accepts provider proof, sets verified_gender. Provider interface (stub for dev, Veriff/etc for prod)
- **Women-only mode**: only togglable if verified_gender=female. Enforced server-side in discovery feed query.
- **JWT shared with Supabase**: same JWT secret used by Supabase Realtime RLS (auth.uid() = our user id)

## Supabase Realtime Chat
- Go backend writes messages to Postgres (via GORM)
- Supabase Realtime broadcasts INSERT on messages table to subscribed clients
- Clients connect directly to Supabase using our JWT (shared secret)
- RLS on messages: SELECT only if user is participant in the conversation's match
- No WebSocket server in our Go service

## QR Meetup Verification
- Token = HMAC-SHA256(secret, eventID+":"+attendeeID+":"+expiresUnix) as hex
- Short-lived (2h from event start)
- Host POST /meetups/verify → server verifies HMAC + expiry + ownership → marks verified_at

## User Upgrade Flow
- User submits upgrade request (coach or nutritionist)
- Admin approves → TX: update users.role + create coach_profiles or nutritionist_profiles row
- AUTO_APPROVE_UPGRADES=true skips admin gate (dev convenience)

---

## Implementation Phases

### Phase 0 — Foundation ✅ (current)
- go.mod, Makefile, Dockerfile, docker-compose.yml, .env.example
- All 11 migration files (up + down)
- internal/domain/types.go
- internal/platform/ (db, logger, httpx, validator, geo)
- internal/config/config.go
- internal/server/server.go
- internal/middleware/ (auth, cors, rate_limit, recovery, request_id)
- internal/supabase/client.go
- cmd/api/main.go, cmd/migrate/main.go
- GET /healthz, GET /readyz

### Phase 1 — Identity
- internal/auth/ (signup, login, refresh, logout, OAuth, face-scan, JWT)
- internal/user/ (profile, photos, location, interests, timings, goals, onboarding)
- internal/storage/ (BlobStore interface, S3 + Supabase impls)

### Phase 2 — All Domain Tracks (parallelizable)
1. Discovery & Match (internal/discovery/, internal/match/)
2. Events & QR (internal/event/, internal/qr/)
3. Coach + Nutritionist + Upgrade + Booking (internal/upgrade/, internal/coach/, internal/nutritionist/, internal/booking/)
4. Chat (internal/chat/)
5. Subscription & Quotas (internal/subscription/)
6. Notifications & Push (internal/notification/, internal/push/)
7. Moderation & Blocks (internal/moderation/)

### Phase 3 — Admin + Swagger
- internal/admin/
- Swagger annotations on all handlers, swaggo init

---

## Key Implementation Rules

1. No GORM AutoMigrate — schema managed exclusively by migration files
2. All handlers return `{"error": {"code": "...", "message": "..."}}` via httpx.WriteError
3. Every endpoint validates request body using platform/validator
4. Context-aware repositories — all repo methods accept context.Context
5. JWT claims extracted from gin.Context (set by middleware) — no re-parsing
6. Women-only filter in discovery/service.go, NOT middleware
7. Supabase Realtime: just insert the row — Postgres replication handles the rest
8. QR tokens: HMAC-SHA256(secret, eventID+":"+attendeeID+":"+expiresUnix) hex-encoded
9. Refresh token rotation with replay detection
10. Push notifications non-blocking (goroutine with timeout context)
11. All UUIDs: github.com/google/uuid
12. Soft-delete (deleted_at) only on: users, messages
13. Jitsi for v1 meeting URLs: "https://meet.jit.si/pairlyfit-" + bookingID

---

## Go Module Dependencies

```
github.com/gin-gonic/gin v1.10.0
gorm.io/gorm v1.25.12
gorm.io/driver/postgres v1.5.9
github.com/golang-jwt/jwt/v5 v5.2.1
github.com/google/uuid v1.6.0
github.com/golang-migrate/migrate/v4 v4.18.1
github.com/swaggo/swag v1.16.3
github.com/swaggo/gin-swagger v1.6.0
github.com/swaggo/files v1.0.1
github.com/go-playground/validator/v10 v10.22.1
firebase.google.com/go/v4 v4.14.1
github.com/skip2/go-qrcode v0.0.0-20200617195104-da1b6568686e
github.com/aws/aws-sdk-go-v2 v1.30.4
github.com/aws/aws-sdk-go-v2/config v1.27.31
github.com/aws/aws-sdk-go-v2/service/s3 v1.60.1
github.com/aws/aws-sdk-go-v2/credentials v1.17.30
github.com/joho/godotenv v1.5.1
golang.org/x/crypto v0.26.0
github.com/mmcloughlin/geohash v0.10.0
google.golang.org/api v0.191.0
```
