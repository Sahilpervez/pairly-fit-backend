# Phase 4.6 — Admin Handler Design

Status: design only (no code). Next: @quill turns this into a file-by-file spec.

## Goal

Add `internal/admin/handler.go` and wire the existing `internal/admin`
domain into `cmd/api/main.go` (repo → service → handler → routes). The
domain (`dto.go`, `repository.go`, `service.go`) already exists and is
fully implemented; only the HTTP adapter and composition-root wiring are
missing.

Acceptance: a non-admin caller gets 403; an admin can list users,
ban/unban, list reports, resolve reports.

## Current architecture (verified)

- `internal/admin/service.go`: `*Service` over consumer-owned
  `AdminRepository` (interface at line 12). Methods: `ListUsers`,
  `BanUser`, `UnbanUser`, `ListReports`, `ResolveReport`. One package
  sentinel: `var ErrNotFound = errors.New("not found")` — **declared but
  never returned** by `service.go` or `repository.go` (see Risks).
- `internal/admin/repository.go`: constructor is `NewPGRepository(db
  *gorm.DB) *PGRepository` (verified — matches the brief's guess).
  Ban/unban/resolve use GORM `.Update(...)` with no rows-affected check,
  so an unknown id returns `nil` (no error).
- `internal/admin/dto.go`: `ListUsersRequest`, `ListReportsRequest`,
  `BanRequest`, `ResolveReportRequest`, `UserListItem`, `PaginatedUsers`,
  `ReportListItem`, `PaginatedReports` all present with the exact fields
  reproduced in the route table below.
- The admin route group already exists in `wireRoutes`
  (`cmd/api/main.go:221`): `admin := authed.Group("/admin",
  middleware.RequireRole(domain.RoleAdmin))`. `RequireRole`
  (`internal/middleware/auth.go:45-65`) does the correct
  `role.(domain.Role)` type assertion and aborts with 403
  (`httpx.Forbidden`) for non-admins. **The 403 acceptance is satisfied
  entirely by the group middleware.**
- `upgrade.Handler.RegisterAdmin` already mounts
  `/admin/upgrade-requests/*` on that same group. Admin's new handler
  mounts sibling routes — no conflict.

## Proposed system design

A thin Gin handler mirroring `internal/chat/handler.go` exactly:
`Handler struct{ svc *Service }`, `NewHandler(svc *Service) *Handler`,
`Register(admin *gin.RouterGroup)`, per-handler param/query/body parsing,
a small `writeAdminError` sentinel translator. No new abstractions, no
schema/migration changes, no new dependencies.

### Components / responsibilities

| Component | Responsibility |
| --- | --- |
| `admin.Handler` (new) | HTTP adapter: parse `:id` UUIDs, bind query/body, validate, call `*Service`, translate errors, write envelopes |
| `admin.Service` (exists) | Pure passthrough to `AdminRepository` — unchanged |
| `admin.PGRepository` (exists) | GORM persistence — unchanged |
| `cmd/api/main.go` (edit) | Construct repo/service/handler, thread `adminH` through `wireRoutes`, call `adminH.Register(admin)` |

### Data flow

```
client → RequireAuth(jwt) → RequireRole(RoleAdmin)  // 403 here for non-admin
       → admin.Handler.<method>  (parse :id / bind query / bind+validate body)
       → admin.Service.<Method>  (passthrough)
       → admin.PGRepository       (gorm)
       → httpx envelope (200 list / 204 mutation / 4xx error)
```

State ownership: all state is in Postgres (`users`, `reports`). The
handler is stateless. No caching. Pagination state (`limit`/`offset`) is
client-supplied and echoed back in `PaginatedUsers` /
`PaginatedReports`.

## (a) handler.go route table + body sketch

All routes mount on the **existing** `admin` group
(`RequireRole(domain.RoleAdmin)` already applied). The handler does
**no** in-handler role check (that exact `role != string(...)` pattern
was the always-403 bug fixed in coach/nutritionist — do not reintroduce
it). Defaults: `limit=20`, `offset=0`. Parse `limit`/`offset` with
`strconv.Atoi` and clamp non-positive `limit` back to 20, negative
`offset` to 0 (mirrors the tolerant `strconv.Atoi`-then-default pattern
in chat/coach; the `form:"...,default=20"` tags only apply to
`ShouldBindQuery`, so explicit clamping keeps GORM from receiving
`LIMIT 0`).

| Method | Path | Handler | Parse | Service call | Success |
| --- | --- | --- | --- | --- | --- |
| GET | `/admin/users` | `listUsers` | query `q,limit,offset` | `ListUsers(ctx,q,limit,offset)` | 200 `PaginatedUsers` |
| POST | `/admin/users/:id/ban` | `banUser` | path `:id`→uuid | `BanUser(ctx,id)` | 204 |
| POST | `/admin/users/:id/unban` | `unbanUser` | path `:id`→uuid | `UnbanUser(ctx,id)` | 204 |
| GET | `/admin/reports` | `listReports` | query `status,limit,offset` | `ListReports(ctx,status,limit,offset)` | 200 `PaginatedReports` |
| POST | `/admin/reports/:id/resolve` | `resolveReport` | path `:id`→uuid, body `ResolveReportRequest` | `ResolveReport(ctx,id,req.Status)` | 204 |

`Register`:

```go
func (h *Handler) Register(admin *gin.RouterGroup) {
    users := admin.Group("/users")
    {
        users.GET("", h.listUsers)
        users.POST("/:id/ban", h.banUser)
        users.POST("/:id/unban", h.unbanUser)
    }
    reports := admin.Group("/reports")
    {
        reports.GET("", h.listReports)
        reports.POST("/:id/resolve", h.resolveReport)
    }
}
```

Body sketches (early-return, errors-first, ≤4 args, named bools where
relevant):

```go
// GET /admin/users
func (h *Handler) listUsers(c *gin.Context) {
    q := c.Query("q")
    limit, _ := strconv.Atoi(c.Query("limit"))
    offset, _ := strconv.Atoi(c.Query("offset"))
    if limit <= 0 {
        limit = 20
    }
    if offset < 0 {
        offset = 0
    }
    users, total, err := h.svc.ListUsers(c.Request.Context(), q, limit, offset)
    if err != nil {
        writeAdminError(c, err)
        return
    }
    httpx.OK(c, PaginatedUsers{
        Users:  users,
        Total:  total,
        Limit:  limit,
        Offset: offset,
    })
}

// POST /admin/users/:id/ban   (unban is identical, calls UnbanUser)
func (h *Handler) banUser(c *gin.Context) {
    id, err := uuid.Parse(c.Param("id"))
    if err != nil {
        httpx.BadRequest(c, "invalid user id", nil)
        return
    }
    if err := h.svc.BanUser(c.Request.Context(), id); err != nil {
        writeAdminError(c, err)
        return
    }
    httpx.NoContent(c)
}

// GET /admin/reports
func (h *Handler) listReports(c *gin.Context) {
    status := c.Query("status")
    limit, _ := strconv.Atoi(c.Query("limit"))
    offset, _ := strconv.Atoi(c.Query("offset"))
    if limit <= 0 {
        limit = 20
    }
    if offset < 0 {
        offset = 0
    }
    reports, total, err := h.svc.ListReports(c.Request.Context(), status, limit, offset)
    if err != nil {
        writeAdminError(c, err)
        return
    }
    httpx.OK(c, PaginatedReports{
        Reports: reports,
        Total:   total,
        Limit:   limit,
        Offset:  offset,
    })
}

// POST /admin/reports/:id/resolve
func (h *Handler) resolveReport(c *gin.Context) {
    id, err := uuid.Parse(c.Param("id"))
    if err != nil {
        httpx.BadRequest(c, "invalid report id", nil)
        return
    }
    var req ResolveReportRequest
    if err := c.ShouldBindJSON(&req); err != nil {
        httpx.BadRequest(c, "invalid request body", nil)
        return
    }
    if err := validator.Validate(req); err != nil {
        httpx.ValidationError(c, err.Error())
        return
    }
    if err := h.svc.ResolveReport(c.Request.Context(), id, req.Status); err != nil {
        writeAdminError(c, err)
        return
    }
    httpx.NoContent(c)
}
```

Notes:
- `listUsers`/`listReports` return `httpx.OK` with the domain's own
  `PaginatedUsers`/`PaginatedReports` envelope (the brief asks for
  `PaginatedUsers`). Not `httpx.Paginated` — that helper expects
  `PaginationMeta{HasMore,Total}`, whereas the admin DTOs already model
  `{Total,Limit,Offset}`. Using the domain DTO keeps the contract
  self-describing and matches what `dto.go` was written for.
- `status` for `listReports` is passed through raw (empty = all). Do not
  bind `ListReportsRequest` for the list endpoints — its
  `oneof=open reviewed dismissed` tag is inconsistent with
  `ResolveReportRequest`'s `oneof=reviewed dismissed` (see Risks); the
  service/repo treat `status == ""` as "no filter" and any non-empty
  value as an equality filter, so raw passthrough is the honest
  behavior. Validation of the *resolve* status still happens via
  `validator.Validate(req)` against `ResolveReportRequest`.
- Use `BanRequest` only if a future body-based ban is added; the brief's
  endpoints are path-param based, so `BanRequest` is unused by this
  handler (leave it in `dto.go`, do not delete — out of scope).

## (b) Error mapping decision: `writeAdminError`

Define a small package-local translator (mirrors
`writeChatError`/`writeNutritionistError`). Rationale: never pass raw
domain sentinels straight to `httpx.WriteError` — package-local
`admin.ErrNotFound` (`"not found"`) is a *different* error value than
`httpx.ErrNotFound` (`"not_found"`), so `errors.Is` inside
`httpx.WriteError` would not match and it would fall through to 500
(bug-class #1/#8). The translator maps explicitly:

```go
func writeAdminError(c *gin.Context, err error) {
    switch {
    case errors.Is(err, ErrNotFound):
        httpx.WriteError(c, httpx.ErrNotFound) // 404
    default:
        httpx.WriteError(c, err) // unknown → 500 (correct: DB/infra failure)
    }
}
```

Mapping table:

| Source | Maps to | HTTP |
| --- | --- | --- |
| `admin.ErrNotFound` | `httpx.ErrNotFound` | 404 |
| bad `:id` UUID (handler-level) | `httpx.BadRequest` | 400 |
| `ShouldBindJSON` failure | `httpx.BadRequest` | 400 |
| `validator.Validate` failure | `httpx.ValidationError` | 422 |
| anything else (gorm/infra) | default → `internal_error` | 500 |

There is no "bad input" sentinel from the admin service (input
validation is fully handler-side), so the mapping is intentionally
minimal: only `ErrNotFound` → 404 plus the default passthrough. Keep
`writeAdminError` even though the service does not yet return
`ErrNotFound` — it is defensive and zero-cost, and it documents intent
if the repo later adds rows-affected checks (see Risks / future work).

## (c) cmd/api/main.go wiring diff

No new import needed for the package itself **unless** `admin` is not
yet imported — verify: `admin` is **not** in the import block (lines
36-58). Add it in alpha order (after `auth`, before `booking`):

```go
 "github.com/pairly/fit-backend/internal/auth"
+"github.com/pairly/fit-backend/internal/admin"
 "github.com/pairly/fit-backend/internal/booking"
```

(Strict gofmt/goimports ordering: `admin` sorts before `auth`
alphabetically — place it as the first internal import, before
`internal/auth`. @quill: emit the exact ordered block; goimports will
enforce it.)

Repos block (after line 114, `bookingRepo`):

```go
 bookingRepo := booking.NewPGRepository(database)
+adminRepo := admin.NewPGRepository(database)
```

Services block (after line 142-143 area; no cross-domain adapter
needed — `AdminRepository` is satisfied directly by `*PGRepository`):

```go
+adminSvc := admin.NewService(adminRepo)
```

Handlers block (after line 159, `nutritionistH`):

```go
 nutritionistH := nutritionist.NewHandler(nutritionistSvc)
+adminH := admin.NewHandler(adminSvc)
```

`wireRoutes` call-site (line 169) — append `adminH`:

```go
wireRoutes(rg, jwt, authH, userH, discoveryH, matchH, eventH, qrH,
    upgradeH, coachH, moderationH, notificationH, chatH,
    subscriptionH, bookingH, nutritionistH, adminH)
```

`wireRoutes` signature (after line 212, `nutritionistH *nutritionist.Handler,`):

```go
 nutritionistH *nutritionist.Handler,
+adminH *admin.Handler,
) {
```

`wireRoutes` body — register on the **existing** `admin` group var
(declared at line 221), alongside `upgradeH.RegisterAdmin(admin)`:

```go
 upgradeH.RegisterUser(authed)
 upgradeH.RegisterAdmin(admin)
+adminH.Register(admin)
```

That is the complete wiring delta: 1 import + 1 repo + 1 service + 1
handler + 1 call-site arg + 1 signature param + 1 `Register` call.
Mirrors exactly how `bookingH`/`nutritionistH` were threaded.

## (d) ServiceI interface — NOT needed

Decision: `admin.NewHandler` takes the concrete `*admin.Service`
(mirrors chat/booking/match/coach), **not** a `ServiceI` interface.

Reasoning:
- `upgrade` has a `ServiceI` because its handler has a historical reason
  (it predates the convention); the *current* canonical pattern (chat,
  booking, nutritionist, match, coach, moderation) is `svc *Service`.
- The CLAUDE rule is "don't introduce new abstractions unless clearly
  justified" and "discover interfaces, don't design them." There is one
  consumer (`main.go`) and one implementation. A handler-side interface
  would be a premature single-impl abstraction.
- `admin.Service` is a pure passthrough; there is no behavior to fake
  that the repo interface (`AdminRepository`, already consumer-owned in
  `service.go`) doesn't already make testable. Service-level tests, if
  ever needed, inject a fake `AdminRepository`; handler tests use
  `httptest` + a real `Service` over a fake repo.
- Consistency beats local cleverness: matching the majority pattern
  keeps the codebase uniform and the blast radius minimal.

Keep the existing `var _ AdminRepository = (*PGRepository)(nil)`
compile-time check in `service.go` (already present). No new
compile-time check needed for the handler.

## Risks / tradeoffs

1. **`missing report 404` acceptance is not currently achievable.**
   `PGRepository.ResolveReport`/`BanUser`/`UnbanUser` use GORM
   `.Update(...)` with **no `RowsAffected` check**, so resolving/banning
   a non-existent id returns `nil` → handler returns **204**, not 404.
   `admin.ErrNotFound` is declared but never returned. Options for
   @quill to surface to the user:
   - (preferred, in-scope-minimal) **handler stays correct as designed**
     and `writeAdminError` is wired defensively; treat the 404 line of
     the acceptance checklist as *aspirational* and document that
     mutations are idempotent (unknown id → 204). This is a real,
     defensible REST choice and requires zero repo change.
   - (out of scope, flag only) add `RowsAffected == 0 → ErrNotFound` in
     the three repo mutators. This is a behavior change to an existing,
     working file — recommend deferring unless the user explicitly wants
     strict 404. **Do not silently make this change in 4.6.**
   Recommendation: ship the idempotent-204 behavior, note the
   discrepancy in the handoff and acceptance checklist.
2. **Report status vocabulary is internally inconsistent in `dto.go`**
   (`ListReportsRequest`: `open|reviewed|dismissed`;
   `ResolveReportRequest`: `reviewed|dismissed`; repo default `'open'`).
   Design avoids the trap by *not* binding `ListReportsRequest` and
   passing `status` through raw, while still validating the resolve body
   against `ResolveReportRequest`. No code change to `dto.go` in 4.6;
   flag the inconsistency to the user as a separate cleanup.
3. **`q` is an unbounded `ILIKE %q%`** — acceptable for an admin-only,
   role-gated endpoint at expected admin data volumes; not a public
   surface. No index work in scope. Note for future if user count grows.
4. Returning the domain's `PaginatedUsers` instead of the generic
   `httpx.Paginated` envelope means the admin list responses have a
   slightly different JSON shape than chat's paginated responses. This
   is intentional (the DTO was purpose-built) and self-consistent within
   the admin domain; tradeoff is cross-domain response-shape uniformity,
   which we accept for contract clarity.

## Migration / rollout plan

No DB migration (all tables exist since Phase 0). No data backfill.
Single-PR, revert-friendly (new file + additive main.go lines only):

1. Add `internal/admin/handler.go` (`Handler`, `NewHandler`,
   `Register`, 5 handlers, `writeAdminError`). Compiles standalone.
2. Wire `cmd/api/main.go` (import, repo, service, handler, call-site,
   signature, `Register`). `go build ./...` green.
3. `make swagger` regen optional — handler may carry swagger annotations
   in the chat style for consistency (recommended, low cost); not
   load-bearing for acceptance.
4. Curl-verify acceptance (below). Revert = delete handler.go + 7
   additive main.go lines.

Feature flag: not needed — endpoints are role-gated and additive; no
existing behavior changes.

## Acceptance checklist (verifier-runnable)

Pre: one admin JWT (`role=admin`), one normal-user JWT.

1. **Non-admin 403** — `GET /api/v1/admin/users` with user JWT →
   `403 {"error":{"code":"forbidden",...}}` (enforced by group
   `RequireRole`, not handler).
2. **No/invalid token** — same path, no `Authorization` → `401`
   (group `RequireAuth`).
3. **Admin list users** — `GET /api/v1/admin/users` admin JWT → `200`,
   body has `users[]`, `total`, `limit:20`, `offset:0`.
   - `?q=<substr>&limit=5&offset=0` → filtered, `limit:5`.
4. **Admin ban/unban** — `POST /admin/users/<validUUID>/ban` → `204`;
   `.../unban` → `204`. Re-GET users shows `is_banned` toggled for a
   real user.
5. **Bad UUID 400** — `POST /admin/users/not-a-uuid/ban` → `400`
   `{"error":{"code":"bad_request",...}}`.
6. **Admin list reports** — `GET /admin/reports` → `200` with
   `reports[]`,`total`,`limit`,`offset`; `?status=open` filters.
7. **Resolve report** — `POST /admin/reports/<id>/resolve` body
   `{"status":"reviewed"}` → `204`; `{"status":"bogus"}` → `422`
   validation_error; missing body → `400`.
8. **Unknown report id** — `POST /admin/reports/<randomUUID>/resolve`
   `{"status":"reviewed"}` → **204** (idempotent, per Risk #1 — *not*
   404 unless the user opts into the out-of-scope repo change).

## Handoff to Quill

Implement as a single PR:

- New file `internal/admin/handler.go` per section (a):
  `Handler struct{ svc *Service }`, `NewHandler(svc *Service) *Handler`,
  `Register(admin *gin.RouterGroup)` with `/users` and `/reports`
  subgroups, 5 handlers, `writeAdminError` per section (b). Imports:
  `errors`, `strconv`, `github.com/gin-gonic/gin`,
  `github.com/google/uuid`, `internal/platform/httpx`,
  `internal/platform/validator`. Swagger annotations in the chat-handler
  style recommended (Tag `admin`), not required for acceptance.
- `cmd/api/main.go`: apply the 7 additive edits in section (c) verbatim;
  goimports will fix the import ordering (`admin` sorts first among
  internal imports).
- Do **not** add a `ServiceI` (section d). Do **not** modify
  `dto.go`/`service.go`/`repository.go`.
- Surface two discrepancies to the user before/with the PR (Risks #1 and
  #2): the `missing-report-404` acceptance line resolves to idempotent
  204 unless they explicitly approve the out-of-scope repo
  rows-affected change; and the `dto.go` report-status vocabulary is
  internally inconsistent (separate cleanup, not 4.6).
