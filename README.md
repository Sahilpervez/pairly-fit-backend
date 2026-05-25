# pairly.fit — Backend

Go backend for **Pairly Fit**, a gym-buddy matchmaking app with social discovery, in-app chat, premium subscriptions, real-world meetup verification, and a coach/nutritionist marketplace.

Built with Go + Gin + GORM + PostgreSQL. JWT auth, Firebase phone/FCM, Supabase Realtime (chat delivery), Swagger-documented HTTP API. Containerised with Docker Compose for local development.

---

## Tech stack

| Layer            | Choice                                                              |
|------------------|---------------------------------------------------------------------|
| Language         | Go 1.24 (module `github.com/pairly/fit-backend`)                    |
| HTTP             | Gin                                                                 |
| ORM / DB         | GORM + PostgreSQL 16                                                |
| Auth             | JWT (HS256, access + refresh) + OAuth (Google, Apple) + Firebase phone + email OTP |
| Realtime chat    | Supabase Realtime (messages stored in our DB, fan-out via Supabase) |
| Push             | Firebase Admin SDK (FCM)                                            |
| Storage          | Pluggable blob store: Supabase Storage or S3-compatible             |
| Migrations       | `golang-migrate` (file-driven SQL)                                  |
| API docs         | swaggo/swag — `/swagger/index.html`                                 |
| Container        | Docker + docker compose (Postgres + migrate + api)                  |

---

## Quick start (Docker)

Prerequisites: Docker + Docker Compose v2.

```bash
git clone <repo-url> pairly-fit-backend
cd pairly-fit-backend
cp .env.example .env

# Generate at least JWT_ACCESS_SECRET, JWT_REFRESH_PEPPER, and QR_HMAC_SECRET.
# All three must be set to non-default random strings, e.g.:
#   openssl rand -hex 32

docker compose up --build
```

The first boot will:
1. Bring up Postgres.
2. Run all migrations in `migrations/` (currently 12).
3. Start the API on `http://localhost:8080`.

Sanity checks:

```bash
curl http://localhost:8080/healthz   # liveness  -> 200 ok
curl http://localhost:8080/readyz    # readiness -> 200 ok
open  http://localhost:8080/swagger/index.html
```

Tear down (preserves `pg_data` volume):

```bash
docker compose down
```

Full reset (drops the database volume too):

```bash
docker compose down -v
```

---

## Running locally without Docker

Prerequisites: Go 1.24+, a running PostgreSQL 16 reachable via `DATABASE_URL`.

```bash
# 1. Install deps
go mod download

# 2. Apply migrations
make migrate-up        # or: go run ./cmd/migrate up

# 3. Run the API
make run               # or: go run ./cmd/api

# 4. Build static binaries
make build             # -> ./bin/api, ./bin/migrate
```

Other useful Make targets: `make test`, `make lint`, `make swagger`, `make docker-build`, `make docker-down`.

---

## Configuration

All configuration is via environment variables, loaded by `internal/config/config.go`. Start from `.env.example`. Key groups:

| Block             | Required?            | Notes |
|-------------------|----------------------|-------|
| `APP_*`           | Required             | `APP_PORT` (default 8080), `APP_ENV`, `LOG_LEVEL`. |
| `DATABASE_URL`    | Required             | Postgres DSN. |
| `JWT_*`           | Required             | `ACCESS_SECRET`, `REFRESH_PEPPER` — must each be 32+ chars and unique. |
| `OAUTH_*`         | Optional             | Google + Apple sign-in. Leave blank to disable. |
| `SUPABASE_*`      | Required for chat realtime + Supabase storage |
| `BLOB_STORE`      | Required             | `supabase` or `s3`. S3 group only required when `BLOB_STORE=s3`. |
| `FCM_CREDENTIALS_PATH` | Optional        | Path to Firebase service-account JSON (push). |
| `FIREBASE_CREDENTIALS_PATH` | Optional   | Path to Firebase service-account JSON for **phone auth verification**. Falls back to `FCM_CREDENTIALS_PATH` when empty. Leave blank to use the dev stub. |
| `SMTP_*`          | Optional             | Email OTP transport. Leave `SMTP_HOST` empty to use the dev stub (logs the OTP code to stdout). |
| `OTP_*`           | Optional             | `OTP_LENGTH` (6), `OTP_TTL` (10m), `OTP_MAX_ATTEMPTS` (5). |
| `QR_HMAC_SECRET`  | Required             | Used to sign meetup QR codes. |
| `FACE_SCAN_*`     | Required (or `stub`) | Gender-verification provider. `FACE_SCAN_PROVIDER=stub` for local dev. |
| Feature flags     | Optional             | `AUTO_APPROVE_UPGRADES`, `FREE_SWIPES_PER_DAY`, `FREE_SUPERLIKES_PER_DAY`. |

See `.env.example` for the complete list with defaults.

---

## Secrets handling

`.env`, service-account JSONs, and the `secrets/` directory are gitignored and **must never be committed**. Each developer either keeps their own copy locally or fetches them via a shared password manager.

Firebase service-account JSON (used for phone-auth verification and FCM push):

1. Firebase Console → ⚙️ → **Project settings → Service accounts → Generate new private key**.
2. Save the file to `./secrets/firebase-admin.json` on your host (this path is gitignored).
3. The container reads it at `/run/secrets/firebase-admin.json` — mounted via `docker-compose.override.yml`:

   ```yaml
   services:
     api:
       volumes:
         - ./secrets/firebase-admin.json:/run/secrets/firebase-admin.json:ro
       environment:
         FIREBASE_CREDENTIALS_PATH: /run/secrets/firebase-admin.json
   ```

The same key can be reused for FCM push — leave `FIREBASE_CREDENTIALS_PATH` empty and the code falls back to `FCM_CREDENTIALS_PATH`. To onboard a teammate, either invite them to the Firebase project so they can generate their own key, or share one via a password manager / encrypted channel. Never paste keys into chat or git.

---

## Project layout

```
pairly-fit-backend/
├── cmd/
│   ├── api/        # HTTP server entrypoint
│   └── migrate/    # CLI wrapper around golang-migrate
├── internal/
│   ├── auth/             # signup, login, refresh, OAuth, phone OTP, email OTP, face-scan
│   ├── user/             # profile, photos, location, interests, timings, goals
│   ├── discovery/        # feed (3-tier fallback), swipe, boost
│   ├── match/            # list matches, unmatch
│   ├── chat/             # conversations, messages (DB; delivery via Supabase Realtime)
│   ├── event/            # events, partner requests, RSVP
│   ├── qr/               # meetup QR token generation + verification
│   ├── booking/          # 1:1 session bookings, meeting links
│   ├── coach/            # coach profile, availability
│   ├── nutritionist/     # nutritionist profile, diet plans
│   ├── upgrade/          # role-upgrade request → admin approval
│   ├── subscription/     # premium tiers, webhooks, quotas
│   ├── notification/     # in-app feed + push fan-out
│   ├── moderation/       # reports, blocks
│   ├── admin/            # user management, reports, upgrade approvals
│   ├── email/            # OTP email transport (SMTP + dev stub)
│   ├── push/             # FCM wrapper
│   ├── storage/          # BlobStore interface (S3 + Supabase Storage)
│   ├── supabase/         # Supabase admin client
│   ├── domain/           # cross-cutting enums (Role, Gender, NotifKind, …)
│   ├── config/           # env loader
│   ├── middleware/       # auth, CORS, rate-limit, recovery, request-id
│   ├── server/           # Gin bootstrap, health, swagger mount
│   └── platform/         # db, httpx, logger, validator, geo helpers
├── migrations/           # golang-migrate .up.sql / .down.sql files
├── docs/                 # generated swagger.{json,yaml} + design/spec docs
├── docker-compose.yml
├── docker-compose.override.yml
├── Dockerfile
└── Makefile
```

Each domain follows the same 5-file pattern: `model.go` (GORM types), `dto.go` (request/response shapes + sentinel errors), `repository.go` (DB access interface + Postgres impl), `service.go` (business logic), `handler.go` (Gin routes + DTO validation + error translation).

---

## API surface

All routes are prefixed `/api/v1`. Full reference lives in Swagger UI at `http://localhost:8080/swagger/index.html` once the API is running.

Public endpoints (no JWT, rate-limited):

| Method | Path |
|--------|------|
| POST | `/api/v1/auth/signup` |
| POST | `/api/v1/auth/login` |
| POST | `/api/v1/auth/refresh` |
| POST | `/api/v1/auth/oauth/google` |
| POST | `/api/v1/auth/oauth/apple` |
| POST | `/api/v1/auth/email/otp/request` |
| POST | `/api/v1/auth/email/otp/verify` |
| POST | `/api/v1/auth/phone/firebase` |
| POST | `/api/v1/subscriptions/webhook` *(HMAC-verified, not rate-limited)* |

Authenticated endpoints (require `Authorization: Bearer <jwt>`):

- `auth` — `/logout`, `/me`, `/face-scan/verify`
- `user` — profile / photos / location / interests / timings / goals
- `discovery` — `/feed`, `/swipe`, `/boost`, `/who-liked-me`
- `match` — `/matches`, `/matches/{id}`
- `chat` — conversations + messages
- `event` — events, participants, meetups
- `qr` — `/meetups/{id}/qr`, `/meetups/verify`
- `booking` — sessions + meeting links
- `coach`, `nutritionist` — public listing + (provider-only) profile management + diet plans
- `subscription` — checkout, status, quotas
- `notification` — list, mark-read, device registration
- `moderation` — report, block, unblock
- `upgrade` — submit role-upgrade request, list mine
- `admin` (admin role only) — user list / ban / unban, reports / resolve, upgrade approval

The discovery feed uses a **3-tier fallback** so a viewer is never given an empty deck while any discoverable user exists: local geohash → global → no-filter floor. Safety filters (self, banned, soft-deleted, not-discoverable, not-onboarded, already-swiped) are never relaxed.

Health endpoints (no auth, no version prefix):

| Method | Path | |
|--------|------|--|
| GET | `/healthz` | liveness |
| GET | `/readyz`  | readiness (DB ping) |
| GET | `/swagger/*` | Swagger UI |

---

## Database migrations

Migrations live in `migrations/` and are applied by the `migrate` service in compose, or manually:

```bash
make migrate-up                # apply all
make migrate-down              # roll back one step
go run ./cmd/migrate force <v> # recover from a dirty migration
```

The API performs a startup preflight against `schema_migrations` — if the table is `dirty`, the process exits.

When adding a new migration, follow the existing naming convention `NNNNNN_<snake_case>.{up,down}.sql`, and **write the down file** even for additive changes. See `migrations/000012_add_phone_and_email_otp.down.sql` for an example of an operator-checklist style down migration when a clean rollback can't be guaranteed.

---

## Regenerating Swagger

After changing any `@Router`/`@Summary`/DTO annotation:

```bash
make swagger
# -> rewrites docs/{docs.go,swagger.json,swagger.yaml}
```

The generated files **are** checked in so containers built from clean clones serve current docs without needing the `swag` CLI.

---

## Testing

```bash
make test                     # go test ./... -v -race
go test ./internal/auth/...   # one package
```

Unit tests live next to the code they cover (`*_test.go`). End-to-end / Docker smokes are run by hand against the compose stack — see the design/spec docs under `docs/` for the procedure used to verify each feature.

---

## Development workflow

1. Open an issue or write a design doc in `docs/` (see existing `phase4.x-*-design.md` examples).
2. Implement against the spec — small commits, conventional-commits style:
   ```
   feat(<scope>): short summary

   <body explaining the why, then the what>
   ```
3. Keep changes small and testable. Each domain should remain self-contained — adapters at `cmd/api/main.go` are the only place where domains know about each other.
4. Run `make lint`, `make test`, and `make swagger` before pushing.
5. Verify in Docker (`docker compose up --build`) — health checks, swagger UI, and at minimum the happy path of whatever you changed.

---

## License

Proprietary. All rights reserved.
