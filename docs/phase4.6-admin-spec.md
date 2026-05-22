# Phase 4.6 — Admin Handler: File-by-File Implementation Spec

Source of truth: `docs/phase4.6-admin-design.md` (read it; this spec
operationalizes it). Module: `github.com/pairly/fit-backend`. All
signatures below were re-verified against the real code on 2026-05-18.

## Goal

Add the missing HTTP adapter for the already-implemented `internal/admin`
domain and wire it into the composition root. Net delta: **1 new file**
(`internal/admin/handler.go`) + **7 additive edits** to
`cmd/api/main.go`. No migrations, no changes to
`dto.go`/`service.go`/`repository.go`, no `ServiceI`, no in-handler role
check.

Acceptance: non-admin → 403 (via existing group middleware); admin can
list users, ban/unban, list reports, resolve reports.

## Current state (verified, not assumed)

- `internal/admin/service.go` — `type Service struct{ repo AdminRepository }`,
  `func NewService(repo AdminRepository) *Service`. Methods (exact
  signatures, copy verbatim into handler call sites):
  - `ListUsers(ctx context.Context, q string, limit, offset int) ([]UserListItem, int64, error)`
  - `BanUser(ctx context.Context, userID uuid.UUID) error`
  - `UnbanUser(ctx context.Context, userID uuid.UUID) error`
  - `ListReports(ctx context.Context, status string, limit, offset int) ([]ReportListItem, int64, error)`
  - `ResolveReport(ctx context.Context, reportID uuid.UUID, status string) error`
  - Package sentinel `var ErrNotFound = errors.New("not found")` —
    declared, never returned by service/repo (see Risks #1).
- `internal/admin/dto.go` — exact field names (copy verbatim):
  - `ResolveReportRequest struct { Status string `json:"status" validate:"required,oneof=reviewed dismissed"` }`
  - `PaginatedUsers struct { Users []UserListItem `json:"users"`; Total int64 `json:"total"`; Limit int `json:"limit"`; Offset int `json:"offset"` }`
  - `PaginatedReports struct { Reports []ReportListItem `json:"reports"`; Total int64 `json:"total"`; Limit int `json:"limit"`; Offset int `json:"offset"` }`
  - `Total` is `int64` in both — the service returns `int64` totals, so
    assign directly (no conversion).
- `internal/admin/repository.go` — `func NewPGRepository(db *gorm.DB) *PGRepository`,
  `var _ AdminRepository = (*PGRepository)(nil)` already present. The
  three mutators (`BanUser`/`UnbanUser`/`ResolveReport`) use GORM
  `.Update(...)` with **no `RowsAffected` check** → unknown id returns
  `nil` (Risk #1).
- `internal/platform/httpx` — verified helpers/signatures:
  - `OK(c, data any)` → 200 `{data}`
  - `NoContent(c)` → 204
  - `BadRequest(c, msg string, details any)` → 400 (pass `nil` for details)
  - `ValidationError(c, details any)` → 422 `validation_error`
  - `WriteError(c, err error)` — maps `ErrNotFound` ("not_found") → 404,
    default → 500
  - `httpx.ErrNotFound = errors.New("not_found")` — a **different value**
    than `admin.ErrNotFound` ("not found"); confirms the design's
    translator rationale (raw passthrough would 500).
- `internal/platform/validator` — `func Validate(s any) error`.
- `internal/chat/handler.go` — canonical structure to mirror:
  `type Handler struct{ svc *Service }`, `NewHandler(svc *Service) *Handler`,
  package-local `writeXError` translator, `uuid.Parse(c.Param("id"))`
  → `httpx.BadRequest(c, "...", nil)`, body via `c.ShouldBindJSON` then
  `validator.Validate`, swagger annotations in chat style.
- `internal/coach/handler.go` — `strconv.Atoi(c.Query(...))`-then-default
  param precedent and `rg.Group("/...")` subgroup precedent.
- `cmd/api/main.go` — verified line anchors:
  - import block lines 36–59; **no** `admin` import present
  - `bookingRepo := booking.NewPGRepository(database)` at line 114 (last repo)
  - services block ends `upgradeSvc := ...` line 143
  - `nutritionistH := nutritionist.NewHandler(nutritionistSvc)` line 159 (last handler)
  - `wireRoutes(...)` call-site single line 169
  - `wireRoutes` signature params lines 197–213; last param
    `nutritionistH *nutritionist.Handler,` line 212, close `) {` line 213
  - `admin := authed.Group("/admin", middleware.RequireRole(domain.RoleAdmin))` **line 221**
  - `upgradeH.RegisterAdmin(admin)` **line 237** (last line of `wireRoutes` body) — admin's routes will be siblings on this same group var

## Proposed approach

Thin Gin handler, concrete `*admin.Service`, mirroring chat. Two
subgroups (`/users`, `/reports`) under the existing `admin` group.
Tolerant `strconv.Atoi` param parsing with explicit clamping. One
package-local `writeAdminError` translator. Then 7 additive main.go
edits threading `adminH` exactly as `nutritionistH` was threaded.

---

## FILE 1 (NEW): `internal/admin/handler.go`

Create this file with the following content **exactly**. Swagger
annotations included (chat style, Tag `admin`) — recommended, not
load-bearing.

```go
package admin

import (
	"errors"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/platform/httpx"
	"github.com/pairly/fit-backend/internal/platform/validator"
)

// Handler exposes admin endpoints via Gin.
type Handler struct{ svc *Service }

// NewHandler creates a new admin Handler.
func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

// Register mounts admin user- and report-management routes. The caller
// MUST mount this on a group already protected by
// RequireRole(domain.RoleAdmin); the handler performs no role check.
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

// writeAdminError translates admin domain sentinels to httpx errors.
// admin.ErrNotFound ("not found") is a different value than
// httpx.ErrNotFound ("not_found"), so it must be mapped explicitly —
// passing it raw to httpx.WriteError would fall through to 500.
func writeAdminError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, ErrNotFound):
		httpx.WriteError(c, httpx.ErrNotFound)
	default:
		httpx.WriteError(c, err)
	}
}

// listUsers handles GET /api/v1/admin/users.
//
//	@Summary		List users (admin)
//	@Description	Paginated user list with optional email substring filter. Admin-only.
//	@Tags			admin
//	@Produce		json
//	@Security		BearerAuth
//	@Param			q		query		string	false	"Email substring filter"
//	@Param			limit	query		int		false	"Max items (default 20)"
//	@Param			offset	query		int		false	"Pagination offset (default 0)"
//	@Success		200		{object}	httpx.envelope
//	@Failure		401		{object}	httpx.AppError
//	@Failure		403		{object}	httpx.AppError
//	@Router			/admin/users [get]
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

// banUser handles POST /api/v1/admin/users/:id/ban.
//
//	@Summary		Ban a user (admin)
//	@Description	Sets is_banned=true. Idempotent; unknown id returns 204 (see design Risk #1).
//	@Tags			admin
//	@Security		BearerAuth
//	@Param			id	path	string	true	"User ID (UUID)"
//	@Success		204
//	@Failure		400	{object}	httpx.AppError
//	@Failure		401	{object}	httpx.AppError
//	@Failure		403	{object}	httpx.AppError
//	@Router			/admin/users/{id}/ban [post]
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

// unbanUser handles POST /api/v1/admin/users/:id/unban.
//
//	@Summary		Unban a user (admin)
//	@Description	Sets is_banned=false. Idempotent; unknown id returns 204 (see design Risk #1).
//	@Tags			admin
//	@Security		BearerAuth
//	@Param			id	path	string	true	"User ID (UUID)"
//	@Success		204
//	@Failure		400	{object}	httpx.AppError
//	@Failure		401	{object}	httpx.AppError
//	@Failure		403	{object}	httpx.AppError
//	@Router			/admin/users/{id}/unban [post]
func (h *Handler) unbanUser(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.BadRequest(c, "invalid user id", nil)
		return
	}

	if err := h.svc.UnbanUser(c.Request.Context(), id); err != nil {
		writeAdminError(c, err)
		return
	}

	httpx.NoContent(c)
}

// listReports handles GET /api/v1/admin/reports.
//
//	@Summary		List reports (admin)
//	@Description	Paginated report list. Optional status equality filter (empty = all). Admin-only.
//	@Tags			admin
//	@Produce		json
//	@Security		BearerAuth
//	@Param			status	query		string	false	"Status equality filter (empty = all)"
//	@Param			limit	query		int		false	"Max items (default 20)"
//	@Param			offset	query		int		false	"Pagination offset (default 0)"
//	@Success		200		{object}	httpx.envelope
//	@Failure		401		{object}	httpx.AppError
//	@Failure		403		{object}	httpx.AppError
//	@Router			/admin/reports [get]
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

// resolveReport handles POST /api/v1/admin/reports/:id/resolve.
//
//	@Summary		Resolve a report (admin)
//	@Description	Sets report status to "reviewed" or "dismissed". Idempotent; unknown id returns 204 (see design Risk #1).
//	@Tags			admin
//	@Accept			json
//	@Security		BearerAuth
//	@Param			id		path	string					true	"Report ID (UUID)"
//	@Param			body	body	ResolveReportRequest	true	"Resolve payload"
//	@Success		204
//	@Failure		400	{object}	httpx.AppError
//	@Failure		401	{object}	httpx.AppError
//	@Failure		403	{object}	httpx.AppError
//	@Failure		422	{object}	httpx.AppError
//	@Router			/admin/reports/{id}/resolve [post]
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

Implementation notes for forge:
- Do **not** add an in-handler role check (`role.(domain.Role)` /
  `httpx.Forbidden`). The `admin` group already applies
  `RequireRole(domain.RoleAdmin)`. This is the always-403 bug class —
  not reintroducing it is deliberate. (Note: `domain` is therefore NOT
  imported by this file — do not add it.)
- Do **not** bind `ListReportsRequest` / `ListUsersRequest`. Their
  `form:"...,default=20"` tags only fire on `ShouldBindQuery`; we parse
  raw + clamp instead so GORM never receives `LIMIT 0`. `status` passes
  through raw (empty = no filter, matching the repo `if status != ""`).
- `BanRequest` in `dto.go` stays unused by this handler — do not delete it.
- `httpx.ValidationError(c, err.Error())` matches chat's call
  (`ValidationError` takes `details any`; passing the validator's error
  string is the established pattern).
- `Total` fields are `int64`; service returns `int64` — assign directly,
  no cast.
- Swagger `{object}` types use `httpx.AppError` / `httpx.envelope`
  (`envelope` is unexported but swag tolerates it as in chat); these are
  comments only and do not affect `go build`/`go vet`. If `make swagger`
  is not run, behavior is unaffected.

---

## FILE 2 (EDIT): `cmd/api/main.go` — 7 additive edits

Apply in order. Each shows the surrounding anchor so placement is
unambiguous. These mirror exactly how `bookingH`/`nutritionistH` were
threaded.

### Edit 1 — import (first internal import, before `internal/auth`)

`admin` sorts alphabetically before `auth`, so it is the FIRST internal
import. (Note: the design prose at lines 264–270 contradicts itself —
it first says "after auth, before booking" then self-corrects at lines
272–275 to "first internal import." The self-correction is right and is
what goimports enforces; spec follows the corrected ordering.)

Context (lines 35–37) — insert one line:

```go
	"github.com/pairly/fit-backend/internal/auth"
```
becomes:
```go
	"github.com/pairly/fit-backend/internal/admin"
	"github.com/pairly/fit-backend/internal/auth"
```

### Edit 2 — repo (after `bookingRepo`, line 114)

```go
	bookingRepo := booking.NewPGRepository(database)
```
becomes:
```go
	bookingRepo := booking.NewPGRepository(database)
	adminRepo := admin.NewPGRepository(database)
```

### Edit 3 — service (after `upgradeSvc`, line 143)

No cross-domain adapter needed: `*admin.PGRepository` satisfies
`admin.AdminRepository` directly (`var _ AdminRepository =
(*PGRepository)(nil)` already in repository.go — verified).

```go
	upgradeSvc := upgrade.NewService(upgradeRepo, upgradeUsers, upgradeCoach, upgradeNut, cfg, notifSvc, slogger)
```
becomes:
```go
	upgradeSvc := upgrade.NewService(upgradeRepo, upgradeUsers, upgradeCoach, upgradeNut, cfg, notifSvc, slogger)
	adminSvc := admin.NewService(adminRepo)
```

### Edit 4 — handler (after `nutritionistH`, line 159)

```go
	nutritionistH := nutritionist.NewHandler(nutritionistSvc)
```
becomes:
```go
	nutritionistH := nutritionist.NewHandler(nutritionistSvc)
	adminH := admin.NewHandler(adminSvc)
```

### Edit 5 — `wireRoutes` call-site (line 169)

```go
		wireRoutes(rg, jwt, authH, userH, discoveryH, matchH, eventH, qrH, upgradeH, coachH, moderationH, notificationH, chatH, subscriptionH, bookingH, nutritionistH)
```
becomes:
```go
		wireRoutes(rg, jwt, authH, userH, discoveryH, matchH, eventH, qrH, upgradeH, coachH, moderationH, notificationH, chatH, subscriptionH, bookingH, nutritionistH, adminH)
```

### Edit 6 — `wireRoutes` signature (lines 212–213)

```go
	nutritionistH *nutritionist.Handler,
) {
```
becomes:
```go
	nutritionistH *nutritionist.Handler,
	adminH *admin.Handler,
) {
```

### Edit 7 — `wireRoutes` body (after `upgradeH.RegisterAdmin(admin)`, line 237)

Registers on the **existing** `admin` group var (line 221), making
admin's routes siblings of `upgradeH.RegisterAdmin(admin)`'s
`/admin/upgrade-requests/*` — no conflict (distinct subpaths
`/admin/users`, `/admin/reports`).

```go
	upgradeH.RegisterAdmin(admin)
```
becomes:
```go
	upgradeH.RegisterAdmin(admin)
	adminH.Register(admin)
```

---

## Acceptance criteria

1. `go build ./...` exits 0.
2. `go vet ./...` exits 0.
3. Non-admin JWT → `GET /api/v1/admin/users` → 403 `{"error":{"code":"forbidden"}}` (group middleware, not handler).
4. No/invalid token → same path → 401.
5. Admin JWT → `GET /api/v1/admin/users` → 200, body `{data:{users:[],total,limit:20,offset:0}}`; `?q=&limit=5&offset=0` → `limit:5`.
6. `POST /admin/users/<uuid>/ban` → 204; `/unban` → 204; re-GET shows `is_banned` toggled for a real user.
7. `POST /admin/users/not-a-uuid/ban` → 400 `{"error":{"code":"bad_request"}}`.
8. `GET /admin/reports` → 200 `{data:{reports:[],total,limit,offset}}`; `?status=open` filters.
9. `POST /admin/reports/<id>/resolve` `{"status":"reviewed"}` → 204; `{"status":"bogus"}` → 422 `validation_error`; missing/invalid body → 400.
10. `POST /admin/reports/<randomUUID>/resolve` `{"status":"reviewed"}` → **204** (idempotent, per Risk #1 — NOT 404 in 4.6 scope).
11. No new files other than `internal/admin/handler.go`; `dto.go`/`service.go`/`repository.go` byte-identical; no new migration.

## Test plan

- **Compile/static**: `go build ./...` then `go vet ./...` — both exit 0 (gate before any runtime check).
- **goimports**: run `goimports -w cmd/api/main.go internal/admin/handler.go` (or `gofmt -l` returns empty); confirms `admin` lands as first internal import.
- **Manual curl** (or existing httptest harness): execute acceptance items 3–10 against a local server with one admin JWT and one normal-user JWT.
- **Regression**: hit one existing `/admin/upgrade-requests/*` route with admin JWT to confirm the shared `admin` group still works (sibling-route sanity).
- Optional: `make swagger` regen — non-load-bearing for acceptance; run only if keeping swagger.json current.

## Risks / discrepancies

1. **Design prose self-contradiction (resolved in spec).** Design lines
   264–270 say "add after `auth`, before `booking`" and show that
   ordering; lines 272–275 self-correct to "`admin` sorts first among
   internal imports." The self-correction is correct (`admin` < `auth`
   alphabetically) and is what goimports enforces. Spec follows the
   corrected ordering (Edit 1). No action needed beyond running
   goimports; flagging so forge doesn't follow the stale earlier prose.
2. **Unknown-id mutations return 204, not 404** (design Risk #1,
   confirmed against repository.go: `BanUser`/`UnbanUser`/`ResolveReport`
   use GORM `.Update(...)` with no `RowsAffected` check). The
   acceptance "missing report → 404" line resolves to **idempotent 204**
   in 4.6. `writeAdminError` is wired defensively (zero-cost, documents
   intent) but `admin.ErrNotFound` is never returned by the current
   service/repo. Making it strict-404 requires adding
   `RowsAffected == 0 → ErrNotFound` to three existing, working repo
   methods — **out of scope; do not change in 4.6.** Surface to user;
   needs explicit opt-in.
3. **`dto.go` report-status vocabulary is internally inconsistent**
   (verified: `ListReportsRequest` validate tag
   `oneof=open reviewed dismissed`; `ResolveReportRequest`
   `oneof=reviewed dismissed`; repo default `'open'`). Spec sidesteps
   this by not binding `ListReportsRequest` (raw `status` passthrough)
   and validating only the resolve body. No `dto.go` change in 4.6 —
   flag as a separate cleanup for the user to decide.
4. **`q` is an unbounded `email ILIKE %q%`** (verified in
   repository.go:49). Acceptable for a role-gated admin-only endpoint at
   expected volumes; no index work in scope. Note for future scale.
5. **Response shape differs from chat's `httpx.Paginated`.** Admin lists
   return the domain `PaginatedUsers`/`PaginatedReports` envelope
   (`{Total,Limit,Offset}`) inside `httpx.OK`'s `{data}`, not
   `httpx.Paginated`'s `{data,meta:{has_more,total}}`. Intentional (DTOs
   purpose-built); accepted tradeoff vs cross-domain uniformity.

No open questions block implementation. Risks #2 and #3 require a
user decision but do not block shipping 4.6 as the idempotent-204
behavior.

## Handoff to Forge

- Create `internal/admin/handler.go` exactly as in FILE 1 (package
  `admin`, no `domain` import, no role check, swagger comments optional).
- Apply the 7 edits in FILE 2 in order; run
  `goimports -w cmd/api/main.go` so the `admin` import sorts first.
- Gate: `go build ./...` and `go vet ./...` must both exit 0 before
  handing to Trace.
- Do NOT touch `dto.go`/`service.go`/`repository.go`, do NOT add a
  `ServiceI`, do NOT add a migration.
- Carry Risks #2 and #3 forward to the user with the PR (idempotent-204
  acceptance line; `dto.go` status-vocabulary cleanup) — both
  out-of-scope for 4.6, both need explicit opt-in.
