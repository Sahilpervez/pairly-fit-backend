# CLAUDE.md — pairly.fit backend (Go)

Read `PROJECT.md` for the full architecture narrative (what talks to what, why, critical
paths). Read `GAPS.md` for known bugs/debt ordered by severity — check it before
"fixing" something that is already catalogued there.

The team workflow (atlas → quill → forge → trace agents) lives in `.claude/CLAUDE.md` and
still applies.

## Commands

```bash
make run          # go run ./cmd/api (needs Postgres + .env)
make build        # -> bin/api, bin/migrate
make test         # go test ./... -v -race   (ALWAYS run with -race)
make lint         # golangci-lint run ./...
make migrate-up   # golang-migrate against DATABASE_URL
make swagger      # regenerate docs/ after changing handler annotations
make docker-up    # full stack: postgres + valkey + migrate + api(:8080) + worker(:9090)
go test ./internal/subscription/...   # single package
```

No deploy pipeline exists. Only CI is `.github/workflows/supabase-migrate.yml`
(Supabase migrations diff on PR, push on merge). Go build/test do NOT run in CI.

## Non-negotiable rules

1. **Never add an import between two `internal/<domain>` packages.** Cross-domain needs =
   consumer-local interface in the consuming package + adapter struct in
   `cmd/api/main.go`. See `discoveryQuotaAdapter` / `OutboxEnqueuer` for the pattern.
2. **Generated files — never hand-edit:** `docs/docs.go`, `docs/swagger.json`,
   `docs/swagger.yaml` (run `make swagger`).
3. **Cache is fail-open.** Any Valkey error must be swallowed (Warn log) and the caller
   must fall back to Postgres/in-memory. Follow the existing `(value, ok, err)` shape in
   `internal/platform/cache`. A cache outage must never produce a 5xx.
4. **Postgres→Supabase writes go through the outbox** (`Enqueue` inside the same GORM
   transaction; the worker dispatches). Never call Supabase mutation endpoints from
   `cmd/api` request handlers. All Supabase-side ops must stay idempotent.
5. **Two migration systems.** App DB: `migrations/NNNNNN_name.{up,down}.sql`
   (always write the down file). Supabase: `supabase/migrations/<timestamp>_name.sql` +
   manual rollback script in `supabase/down-migrations/`.
6. **Supabase JWT minting is soft-fail.** Missing ES256 key must never break boot or
   login — log Warn, return empty `supabase_token`.
7. **Don't rate-limit the webhook routes** (`/subscriptions/webhook`,
   `/internal/webhooks/supabase/new-message`) — providers retry on 429 or drop silently.
8. Commit messages: Conventional Commits v1.0.0.

## Conventions

- Package layout per domain: `dto.go` (request/response + `validate` tags), `handler.go`
  (thin Gin), `service.go` (logic), `repository.go` (interface + `PGRepository`),
  `model.go` (GORM models). Compile-time check: `var _ Repo = (*PGRepository)(nil)`.
- Errors: sentinel `errors.New` per package (`ErrQuotaExceeded`); wrap with
  `fmt.Errorf("doing x: %w", err)`; handlers map sentinels to `platform/httpx` helpers.
  Error body shape: `{"error":{"code","message","details?"}}`; success:
  `{"data":...,"meta":...}`.
- Logging: `log/slog` only; side effects that shouldn't fail the request (email, push,
  outbox on login, cache) log Warn and continue ("soft-fail" in comments).
- Cache keys: `pf:<domain>:<thing>:<id>:v1` — bump `v1` when the cached struct changes.
- Enums: string types + consts in `internal/domain/types.go`.
- Tests: table-driven, hand-rolled fake repos (no mock library except testify asserts);
  Valkey tests use `internal/platform/cache/cachetest`.
- Config: env vars only, loaded in `internal/config/config.go`; document new vars in
  `.env.example` with a comment block.

## Gotchas (things that look wrong-way-round)

- **Quota ownership:** daily swipe quotas live in `internal/subscription`
  (Valkey Lua + PG write-through), reached via `discoveryQuotaAdapter` in
  `cmd/api/main.go`. Discovery's own `GetDailyQuota`/`IncrementSwipes` were deleted as
  dead code (GAPS #15) — don't reintroduce them.
- **`verified_gender` comes from the JWT claim, not the DB**, and is stamped onto cached
  profile responses. Never store it in the cache.
- **There is no JWT `tier` claim and no `middleware.PremiumTierKey`** — both were deleted
  (GAPS #5) because the claim was always signed as `"free"`. Resolve premium via
  `subscription.Service.IsPremium`; do not reintroduce a tier claim.
- **Refresh tokens are stored as `HMAC-SHA256(JWT_REFRESH_PEPPER, raw)`**
  (`auth.HashRefreshToken`). Changing that derivation invalidates every live session.
- Chat is in **Supabase**, not this repo's Postgres; mobile talks to Supabase directly
  with the ES256 token this API mints.
- **`internal/qr` owns the `meetups` table outright** (GAPS #10). `internal/event` reaches
  meetups only through `event.MeetupService` + `eventMeetupAdapter` in `cmd/api/main.go`.
  Do not add meetup models, repo methods or sentinels back to `internal/event`.
- **`internal/upgrade` imports `internal/auth`** — the one live rule-#1 violation, tracked
  as GAPS #21. Don't copy the pattern; use an adapter.
- If the public URL/tunnel changes, run `./scripts/supabase-tpa.sh sync <url>` and update
  `SUPABASE_JWKS_ISSUER`, or all Supabase tokens are rejected.
- Compose: Postgres has no host port (override file); in-network DSN host is
  `postgres:5432`. Secrets (`secrets/`) are mounted read-only, must be chmod 644.
- API refuses to boot if `schema_migrations` is dirty; run
  `go run ./cmd/migrate force <version>` to recover.
- Feed cache (45s TTL) is intentionally NOT invalidated on swipe — read
  `docs/caching-valkey-design.md` before changing.
- **`CORS_ALLOWED_ORIGINS` is required unless `APP_ENV=development`** — boot fails
  otherwise rather than falling back to the wildcard (GAPS #9).
- Malformed int/bool env values **fail boot** (GAPS #13), like the duration vars — they no
  longer fall back to defaults silently.

## Where to look

- Architecture + data flow: `PROJECT.md`
- Known bugs/debt (severity-ordered, with scoped fixes): `GAPS.md`
- Why a subsystem is shaped the way it is: `docs/*-design.md` / `docs/*-spec.md`
  (phase-tagged; code comments cite them, e.g. "§J.2 #4")
- Outbox event catalogue: comment table at the bottom of `internal/outbox/dispatchers.go`
- All DI wiring + cross-domain adapters: `cmd/api/main.go`
