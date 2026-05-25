---
name: docker-verification-env
description: Fixed environment facts for verifying pairly-fit-backend domains against the live docker compose stack
metadata:
  type: reference
---

Verifying a Go domain against the live stack in `/home/sahilpervez/Desktop/work/pairly-fit-backend`.

- Recipe: `docker compose down >/dev/null 2>&1; docker compose build --progress=plain; docker compose up -d --wait --wait-timeout 180; docker compose ps`. Healthy = postgres+api healthy, migrate exits 0. Health: `curl -s localhost:8080/healthz` / `/readyz`.
- Auth envelope: `{"data":{"access_token":...,"user":{"id":...}}}`. JWT → `Authorization: Bearer <t>`. API base `/api/v1`. Signup/login: `{"email","password"}`, password min 8.
- DB: `docker compose exec -T postgres psql -U pairly -d pairly -tAc "<SQL>"`.
- Auth rate-limit is 10/min per-IP, in-memory; `docker compose restart api` resets it. Budget signups+logins carefully; prefer seeding fixtures via psql.
- Seeding role users for booking tests: signup a normal user, then `UPDATE users SET role='coach'|'nutritionist' WHERE id=...` via psql (API role-upgrade path has a pre-existing bug). Published diet plan: `INSERT INTO diet_plans (id,nutritionist_id,title,price_cents,content_url,is_published) VALUES (...,true)`.
- Pre-existing bugs out of scope for 4.4 verification: #1/#2/#5/#6/#7 (role-upgrade API, onboarding empty bio, self-swipe, boost 500). Mark occurrences "blocked-by-preexisting", not new defects.
- Bash tool access can be revoked mid-run. If so: STOP, report only steps actually executed with real output, never fabricate remaining steps.
- Migrate binary (`cmd/migrate/main.go`) accepts only `up`, `down`, `version` (no `down N`). To exercise a single down without rolling the whole schema, paste the migration's down SQL into a `BEGIN ... ROLLBACK` block via `docker compose exec -T postgres psql -v ON_ERROR_STOP=1` — fails-loud on the offending statement, leaves no schema damage.
- Swag regen: plain `swag init -g cmd/api/main.go --output docs` fails parsing `notification.NotificationResponse` (uses `json.RawMessage`). Always add `--parseDependency --parseInternal` to get the dependency-tree types resolved.
