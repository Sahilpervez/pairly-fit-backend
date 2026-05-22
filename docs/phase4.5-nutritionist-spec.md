# Phase 4.5 — Nutritionist Domain: File-by-File Implementation Spec

Status: spec only — no code changes. Source of truth: `docs/phase4.5-nutritionist-design.md`.
Module: `github.com/pairly/fit-backend`. Working dir: `/home/sahilpervez/Desktop/work/pairly-fit-backend`.

This spec is mechanically executable by forge. Every signature below was verified
against the real code on 2026-05-17. Where the design doc diverges from the actual
code, the working version is specified here and the divergence is flagged in
**Risks / discrepancies** at the end. **Forge: follow this spec, not the design doc,
where they disagree.**

## Goal

Wire the existing `internal/nutritionist` domain (model/repository/service) into the
app, add its HTTP handler, and add `ListNutritionists`. Acceptance: an un-purchased
user gets 403 on diet-plan content; a confirmed purchaser gets 200 + URL.

No DB migrations. No new dependencies. `go build ./...` and `go vet ./...` exit 0.

## Current state (verified)

- `internal/nutritionist/service.go` — `Service` + `ServiceI`, consumer-owned
  `UserRepository` (`FindByID(ctx, id) (UserInfo, error)`) and `BookingAccessChecker`.
  `UserInfo` has `ID, DisplayName, City, PhotoURL` (all value types; `UserInfo` is
  returned by value, not pointer). Bare `fmt.Errorf` strings for not-found /
  unauthorized / access-denied. `GetProfile` returns `(nil, nil)` for missing row.
  `errors` is NOT yet imported.
- `internal/nutritionist/repository.go` — `Repository` + `PGRepository`. No
  `ListNutritionists`. Missing-row reads return `(nil, nil)`.
- `internal/nutritionist/model.go` — `NutritionistProfileWithUser` embeds
  `NutritionistProfile` + `DisplayName/City/PhotoURL string`. `NutritionistProfile`
  has `IsActive bool` (`column:is_active`), `Specialties *string`, `Bio *string`,
  `PlanPriceCents *int`. `NutritionistListResponse` exists with exactly:
  `ID, UserID uuid.UUID; DisplayName, City string; PhotoURL string;
  Specialties []string; PlanPriceCents *int; Bio string`.
- No `internal/nutritionist/handler.go`.
- `cmd/api/main.go` — `nutritionistRepo` at L109, `bookingRepo` at L114,
  `coachUserAdapter` at L379-396, `wireRoutes` signature L193-209 / body L210-233.
  `nutritionist.NewService` is NOT called.
- `internal/user/repository.go` — `(*user.PGRepository).GetProfile(ctx, id)
  (*user.Profile, error)` returns `user.ErrNotFound` on missing row;
  `(*user.PGRepository).GetPhotos(ctx, id) ([]user.Photo, error)` EXISTS.
- `internal/user/model.go` — `user.Profile.DisplayName *string`,
  `user.Profile.City *string` (no avatar/photo field on Profile). `user.Photo`
  has `URL string`, `IsPrimary bool`, `Position int16`; `GetPhotos` orders by
  `position ASC`.
- `internal/booking/repository.go:121` — `(*booking.PGRepository).
  HasConfirmedDietPlanAccess(ctx, clientID, nutritionistID uuid.UUID) (bool, error)`
  — byte-identical to `nutritionist.BookingAccessChecker`. Pass `bookingRepo`
  directly, no adapter (verified).
- `internal/coach/handler.go` — role gate is in-handler:
  `role, _ := c.Get("userRole"); if role != string(domain.RoleCoach) {
  httpx.Forbidden(c, "must be a coach"); return }`. `coachUserAdapter` does NOT
  set any photo (coach.UserInfo has no PhotoURL).
- `internal/chat/handler.go` — `getUserID` reads `c.Get("userID")`, parses, returns
  `httpx.ErrUnauthorized` on failure. `writeChatError` uses `errors.Is` →
  `httpx.WriteError(c, httpx.ErrX)`.
- `httpx` surface (verified): `WriteError(c, err)`, `OK(c, data)`,
  `Created(c, data)`, `NoContent(c)`, `BadRequest(c, msg string, details any)`,
  `Forbidden(c, msg string)`, `ValidationError(c, details any)`,
  `Unauthorized(c, msg string)`. Sentinels: `ErrNotFound`, `ErrForbidden`,
  `ErrUnauthorized`, `ErrBadRequest`, `ErrValidation`. `WriteError` default branch
  → 500. NOTE: there is NO `httpx.ErrValidation`-by-`ValidationError`-helper
  coupling — `ValidationError(c, details)` writes 422 directly (matches chat/coach).
- `domain.RoleNutritionist Role = "nutritionist"` (verified).

---

## File 1 — `internal/nutritionist/service.go` (EDIT)

### 1.1 Add `errors` import

In the import block (currently `context`, `encoding/json`, `fmt`, `log/slog`,
`github.com/google/uuid`), add `"errors"` (alphabetical: after `encoding/json`,
before `fmt`).

### 1.2 Add sentinel var block

Insert immediately AFTER the import block and BEFORE `// UserInfo holds...`
(top-of-file placement, mirroring chat):

```go
// Sentinel errors mapped to HTTP status at the handler edge via errors.Is.
var (
	ErrNutritionistNotFound = errors.New("nutritionist not found")
	ErrDietPlanNotFound     = errors.New("diet plan not found")
	ErrNotOwner             = errors.New("not the owning nutritionist")
	ErrAccessDenied         = errors.New("diet plan not purchased")
)
```

### 1.3 The 7 line-level swaps (exact old → new)

Apply each as a precise replacement. The line numbers are the current
`service.go`; match on the quoted text.

| # | Func | Old (verbatim) | New (verbatim) |
|---|---|---|---|
| 1 | `GetProfile` L54-56 | `	if profile == nil {`<br>`		return nil, nil`<br>`	}` | `	if profile == nil {`<br>`		return nil, ErrNutritionistNotFound`<br>`	}` |
| 2 | `UpdateDietPlan` L188-190 | `	if plan == nil {`<br>`		return nil, fmt.Errorf("diet plan not found")`<br>`	}` | `	if plan == nil {`<br>`		return nil, ErrDietPlanNotFound`<br>`	}` |
| 3 | `UpdateDietPlan` L191-193 | `	if plan.NutritionistID != nutritionistID {`<br>`		return nil, fmt.Errorf("unauthorized")`<br>`	}` | `	if plan.NutritionistID != nutritionistID {`<br>`		return nil, ErrNotOwner`<br>`	}` |
| 4 | `DeleteDietPlan` L242-244 | `	if plan == nil {`<br>`		return fmt.Errorf("diet plan not found")`<br>`	}` | `	if plan == nil {`<br>`		return ErrDietPlanNotFound`<br>`	}` |
| 5 | `DeleteDietPlan` L245-247 | `	if plan.NutritionistID != nutritionistID {`<br>`		return fmt.Errorf("unauthorized")`<br>`	}` | `	if plan.NutritionistID != nutritionistID {`<br>`		return ErrNotOwner`<br>`	}` |
| 6 | `GetDietPlanContent` L262-264 | `	if plan == nil {`<br>`		return nil, fmt.Errorf("diet plan not found")`<br>`	}` | `	if plan == nil {`<br>`		return nil, ErrDietPlanNotFound`<br>`	}` |
| 7 | `GetDietPlanContent` L271-273 | `	if !hasAccess {`<br>`		return nil, fmt.Errorf("access denied")`<br>`	}` | `	if !hasAccess {`<br>`		return nil, ErrAccessDenied`<br>`	}` |

Swaps 2/4/6 share the literal `fmt.Errorf("diet plan not found")` and 3/5 share
`fmt.Errorf("unauthorized")` — forge MUST replace these with enough surrounding
context (the enclosing `if` + the func) to keep each replacement unique. Do NOT
`replace_all` blindly: swap 2 and swap 6 both return `nil, ErrDietPlanNotFound`
but live in different funcs; swap 4 returns bare `ErrDietPlanNotFound` (single
return). They are not interchangeable.

`fmt` STAYS imported and used (`GetProfile` L52/L60, `UpdateProfile`,
`CreateDietPlan`, the new `ListNutritionists`, etc. still use `fmt.Errorf`). Do
not remove the `fmt` import.

Do NOT change `s.repo.GetProfile` error path (L52) or `s.userRepo.FindByID` path
(L60) — those keep `fmt.Errorf("...: %w", err)` (infra → 500).

### 1.4 Add `ListNutritionists` to `Service`

Append after `GetDietPlanContent` (before `func strPtr`). `s.userRepo.FindByID`
returns `(UserInfo, error)` by value (verified — not a pointer):

```go
// ListNutritionists returns all active nutritionists, enriched best-effort with
// user display info. A failed per-row user lookup degrades that row to a
// name-less card rather than failing the whole catalog.
func (s *Service) ListNutritionists(ctx context.Context) ([]NutritionistListResponse, error) {
	rows, err := s.repo.ListNutritionists(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing nutritionists: %w", err)
	}

	result := make([]NutritionistListResponse, 0, len(rows))
	for _, row := range rows {
		var specialties []string
		if row.Specialties != nil {
			_ = json.Unmarshal([]byte(*row.Specialties), &specialties)
		}
		bio := ""
		if row.Bio != nil {
			bio = *row.Bio
		}

		resp := NutritionistListResponse{
			ID:             row.UserID,
			UserID:         row.UserID,
			Specialties:    specialties,
			PlanPriceCents: row.PlanPriceCents,
			Bio:            bio,
		}
		if u, uerr := s.userRepo.FindByID(ctx, row.UserID); uerr == nil {
			resp.DisplayName = u.DisplayName
			resp.City = u.City
			resp.PhotoURL = u.PhotoURL
		} else {
			s.log.Warn("nutritionist list: user lookup failed", "user_id", row.UserID, "error", uerr)
		}
		result = append(result, resp)
	}
	return result, nil
}
```

`row.Specialties` / `row.Bio` / `row.PlanPriceCents` are promoted from the
embedded `NutritionistProfile` (verified field names/types). `s.log` is the
`*slog.Logger` field already on `Service`.

### 1.5 Add `ListNutritionists` to `ServiceI`

Append inside the `ServiceI` interface (after `GetDietPlanContent` line):

```go
	ListNutritionists(ctx context.Context) ([]NutritionistListResponse, error)
```

The existing `var _ ServiceI = (*Service)(nil)` must still compile.

### Acceptance checks — File 1

- `errors` imported; `fmt` still imported and still used.
- `ErrNutritionistNotFound`, `ErrDietPlanNotFound`, `ErrNotOwner`,
  `ErrAccessDenied` declared exactly once.
- `grep -n 'fmt.Errorf("diet plan not found"\|fmt.Errorf("unauthorized"\|fmt.Errorf("access denied")' internal/nutritionist/service.go` → no matches.
- `GetProfile` returns `nil, ErrNutritionistNotFound` (not `nil, nil`) on absent.
- `ServiceI` lists `ListNutritionists`; `var _ ServiceI = (*Service)(nil)` compiles.

---

## File 2 — `internal/nutritionist/repository.go` (EDIT)

### 2.1 Add to `Repository` interface

Append as the last method, after `DeleteDietPlan(ctx context.Context, planID uuid.UUID) error`:

```go
	ListNutritionists(ctx context.Context) ([]NutritionistProfileWithUser, error)
```

### 2.2 Add `PGRepository.ListNutritionists`

Append at end of file, after `DeleteDietPlan`. Mirrors `coach.PGRepository.
ListCoaches` (verified at `internal/coach/repository.go:90` — no users JOIN; it
fills `result[i] = CoachProfileWithUser{CoachProfile: p}` and leaves user fields
zero):

```go
// ListNutritionists retrieves all active nutritionists.
func (r *PGRepository) ListNutritionists(ctx context.Context) ([]NutritionistProfileWithUser, error) {
	var profiles []NutritionistProfile
	if err := r.db.WithContext(ctx).
		Where("is_active = ?", true).
		Order("created_at DESC").
		Find(&profiles).Error; err != nil {
		return nil, fmt.Errorf("listing nutritionists: %w", err)
	}

	result := make([]NutritionistProfileWithUser, len(profiles))
	for i, p := range profiles {
		result[i] = NutritionistProfileWithUser{NutritionistProfile: p}
	}
	return result, nil
}
```

No filters in v1. `is_active` and `created_at` columns are verified on
`NutritionistProfile`. `fmt` and `gorm` already imported.

### Acceptance checks — File 2

- `Repository` interface includes `ListNutritionists`.
- `PGRepository` has the method; `var _ Repository = (*PGRepository)(nil)`
  (already present at L32) still compiles.

---

## File 3 — `internal/nutritionist/handler.go` (NEW FILE)

New file. Mirrors `chat/handler.go` (struct/getUserID/writeXError) and
`coach/handler.go` (in-handler role gate). Constructor takes `*Service`
(concrete) — chat precedent.

### 3.1 Package + imports

```go
package nutritionist

import (
	"errors"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/domain"
	"github.com/pairly/fit-backend/internal/platform/httpx"
	"github.com/pairly/fit-backend/internal/platform/validator"
)
```

`validator.Validate` is used by both bound-body handlers (matches chat/coach
usage `if err := validator.Validate(req); err != nil { ... }`).

### 3.2 Handler, constructor, getUserID, writeNutritionistError

```go
// Handler exposes nutritionist endpoints via Gin.
type Handler struct{ svc *Service }

// NewHandler creates a new nutritionist Handler.
func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

func (h *Handler) getUserID(c *gin.Context) (uuid.UUID, error) {
	userIDStr, _ := c.Get("userID")
	userID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		return uuid.Nil, httpx.ErrUnauthorized
	}
	return userID, nil
}

// writeNutritionistError maps nutritionist domain sentinels to httpx errors.
func writeNutritionistError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, ErrNutritionistNotFound), errors.Is(err, ErrDietPlanNotFound):
		httpx.WriteError(c, httpx.ErrNotFound)
	case errors.Is(err, ErrNotOwner), errors.Is(err, ErrAccessDenied):
		httpx.WriteError(c, httpx.ErrForbidden)
	default:
		httpx.WriteError(c, err) // unknown / infra → 500
	}
}
```

`getUserID` is copied verbatim from `chat/handler.go:28` (the `userIDStr.(string)`
type-assert on a possibly-nil `any` will panic if `userID` is unset; this matches
chat exactly and is acceptable because every route is mounted under the
`RequireAuth` middleware that always sets `userID` — do not "harden" beyond the
precedent).

### 3.3 Register

```go
// Register mounts nutritionist and diet-plan routes under the authed group.
func (h *Handler) Register(authed *gin.RouterGroup) {
	n := authed.Group("/nutritionists")
	{
		n.GET("", h.list)
		n.GET("/:id", h.get)
		n.PATCH("/me", h.updateProfile)
	}
	d := authed.Group("/diet-plans")
	{
		d.GET("", h.listMyPlans)
		d.POST("", h.createPlan)
		d.PATCH("/:id", h.updatePlan)
		d.DELETE("/:id", h.deletePlan)
		d.GET("/:id/content", h.getPlanContent)
	}
}
```

### 3.4 Route table (forge: implement each handler per this contract)

| Method | Path | Handler | Role gate | Success | Error mapping |
|---|---|---|---|---|---|
| GET | `/nutritionists` | `list` | none | 200 `httpx.OK` (list, may be empty) | infra → `httpx.WriteError` (500) |
| GET | `/nutritionists/:id` | `get` | none | 200 `httpx.OK` | bad UUID → `httpx.BadRequest` 400; `ErrNutritionistNotFound` → 404; infra → 500 |
| PATCH | `/nutritionists/me` | `updateProfile` | `RoleNutritionist` | 204 `httpx.NoContent` | not nutritionist → 403; bad body → 400; validation → 422; infra → 500 |
| GET | `/diet-plans` | `listMyPlans` | `RoleNutritionist` | 200 `httpx.OK` (incl. unpublished) | not nutritionist → 403; infra → 500 |
| POST | `/diet-plans` | `createPlan` | `RoleNutritionist` | 201 `httpx.Created` | not nutritionist → 403; bad body → 400; validation → 422; infra → 500 |
| PATCH | `/diet-plans/:id` | `updatePlan` | `RoleNutritionist` | 200 `httpx.OK` | not nutritionist → 403; bad UUID → 400; `ErrDietPlanNotFound` → 404; `ErrNotOwner` → 403; validation → 422 |
| DELETE | `/diet-plans/:id` | `deletePlan` | `RoleNutritionist` | 204 `httpx.NoContent` | not nutritionist → 403; bad UUID → 400; `ErrDietPlanNotFound` → 404; `ErrNotOwner` → 403 |
| GET | `/diet-plans/:id/content` | `getPlanContent` | none | 200 `httpx.OK` + URL | bad UUID → 400; `ErrDietPlanNotFound` → 404; `ErrAccessDenied` → 403 |

### 3.5 Handler bodies (exact shapes forge writes)

Service method signatures, all verified in `service.go`:

- `GetProfile(ctx, nutritionistID uuid.UUID) (*NutritionistDetailResponse, error)`
- `UpdateProfile(ctx, nutritionistID uuid.UUID, req UpdateProfileRequest) error`
- `ListDietPlans(ctx, nutritionistID uuid.UUID, includeUnpublished bool) ([]DietPlanResponse, error)`
- `CreateDietPlan(ctx, nutritionistID uuid.UUID, req CreateDietPlanRequest) (*DietPlanResponse, error)`
- `UpdateDietPlan(ctx, nutritionistID, planID uuid.UUID, req UpdateDietPlanRequest) (*DietPlanResponse, error)`
- `DeleteDietPlan(ctx, nutritionistID, planID uuid.UUID) error`
- `GetDietPlanContent(ctx, userID, planID uuid.UUID) (*DietPlanResponse, error)`
- `ListNutritionists(ctx) ([]NutritionistListResponse, error)` (added in File 1)

The role-gate block (verbatim, used by the 5 gated handlers, placed FIRST,
before getUserID/body-parse — matches `coach.updateProfile` ordering):

```go
	role, _ := c.Get("userRole")
	if role != string(domain.RoleNutritionist) {
		httpx.Forbidden(c, "must be a nutritionist")
		return
	}
```

Body shapes:

```go
func (h *Handler) list(c *gin.Context) {
	data, err := h.svc.ListNutritionists(c.Request.Context())
	if err != nil {
		writeNutritionistError(c, err)
		return
	}
	httpx.OK(c, data)
}

func (h *Handler) get(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.BadRequest(c, "invalid nutritionist id", nil)
		return
	}
	data, err := h.svc.GetProfile(c.Request.Context(), id)
	if err != nil {
		writeNutritionistError(c, err)
		return
	}
	httpx.OK(c, data)
}

func (h *Handler) updateProfile(c *gin.Context) {
	role, _ := c.Get("userRole")
	if role != string(domain.RoleNutritionist) {
		httpx.Forbidden(c, "must be a nutritionist")
		return
	}
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	var req UpdateProfileRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}
	if err := h.svc.UpdateProfile(c.Request.Context(), userID, req); err != nil {
		writeNutritionistError(c, err)
		return
	}
	httpx.NoContent(c)
}

func (h *Handler) listMyPlans(c *gin.Context) {
	role, _ := c.Get("userRole")
	if role != string(domain.RoleNutritionist) {
		httpx.Forbidden(c, "must be a nutritionist")
		return
	}
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	data, err := h.svc.ListDietPlans(c.Request.Context(), userID, true)
	if err != nil {
		writeNutritionistError(c, err)
		return
	}
	httpx.OK(c, data)
}

func (h *Handler) createPlan(c *gin.Context) {
	role, _ := c.Get("userRole")
	if role != string(domain.RoleNutritionist) {
		httpx.Forbidden(c, "must be a nutritionist")
		return
	}
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	var req CreateDietPlanRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}
	data, err := h.svc.CreateDietPlan(c.Request.Context(), userID, req)
	if err != nil {
		writeNutritionistError(c, err)
		return
	}
	httpx.Created(c, data)
}

func (h *Handler) updatePlan(c *gin.Context) {
	role, _ := c.Get("userRole")
	if role != string(domain.RoleNutritionist) {
		httpx.Forbidden(c, "must be a nutritionist")
		return
	}
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	planID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.BadRequest(c, "invalid diet plan id", nil)
		return
	}
	var req UpdateDietPlanRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		httpx.BadRequest(c, "invalid request body", nil)
		return
	}
	if err := validator.Validate(req); err != nil {
		httpx.ValidationError(c, err.Error())
		return
	}
	data, err := h.svc.UpdateDietPlan(c.Request.Context(), userID, planID, req)
	if err != nil {
		writeNutritionistError(c, err)
		return
	}
	httpx.OK(c, data)
}

func (h *Handler) deletePlan(c *gin.Context) {
	role, _ := c.Get("userRole")
	if role != string(domain.RoleNutritionist) {
		httpx.Forbidden(c, "must be a nutritionist")
		return
	}
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	planID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.BadRequest(c, "invalid diet plan id", nil)
		return
	}
	if err := h.svc.DeleteDietPlan(c.Request.Context(), userID, planID); err != nil {
		writeNutritionistError(c, err)
		return
	}
	httpx.NoContent(c)
}

func (h *Handler) getPlanContent(c *gin.Context) {
	userID, err := h.getUserID(c)
	if err != nil {
		httpx.WriteError(c, err)
		return
	}
	planID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		httpx.BadRequest(c, "invalid diet plan id", nil)
		return
	}
	data, err := h.svc.GetDietPlanContent(c.Request.Context(), userID, planID)
	if err != nil {
		writeNutritionistError(c, err)
		return
	}
	httpx.OK(c, data)
}
```

Notes:
- `listMyPlans` passes `true` for `includeUnpublished` (the nutritionist sees
  their own unpublished plans). `ListDietPlans(ctx, id, includeUnpublished)`
  internally calls the repo with `publishedOnly = !includeUnpublished` (verified).
- `get` routes `ErrNutritionistNotFound` through `writeNutritionistError` → 404.
  Because File 1 makes the service return the sentinel (not `(nil,nil)`), the
  handler does NOT need coach's `if profile == nil { NotFound }` guard.
- `validator.Validate(req)` returns an `error`; on failure pass `err.Error()` to
  `httpx.ValidationError` (string `details`) — matches chat/coach exactly.

### Acceptance checks — File 3

- File exists; declares `Handler`, `NewHandler`, `Register`, `getUserID`,
  `writeNutritionistError`, and the 8 route handlers.
- Compiles (`go build ./...`).
- `go vet ./...` clean (no unused imports — every listed import is used:
  `errors` in writeNutritionistError, `domain` in role gates, `validator` in
  updateProfile/createPlan/updatePlan).

---

## File 4 — `cmd/api/main.go` (EDIT — 5 changes)

### 4.1 New adapter struct `nutritionistUserAdapter`

Append at the very end of the file, after `coachUserAdapter` (which ends at
L396). **This resolves the design's PhotoURL gap.** Verified:
`user.Profile` has NO photo field; `user.Photo` (table `user_photos`) has
`URL string` + `IsPrimary bool`; `(*user.PGRepository).GetPhotos(ctx, id)
([]user.Photo, error)` EXISTS and orders by `position ASC`. `nutritionist.
UserInfo` has `PhotoURL string`. So the working projection is GetProfile +
best-effort GetPhotos:

```go
// nutritionistUserAdapter satisfies nutritionist.UserRepository by projecting a
// user.Profile (+ primary photo) into nutritionist.UserInfo. Photo lookup is
// best-effort: PhotoURL stays "" if the user has no photos or the lookup fails —
// a missing avatar must not break the nutritionist list.
type nutritionistUserAdapter struct{ inner *user.PGRepository }

func (a *nutritionistUserAdapter) FindByID(ctx context.Context, id uuid.UUID) (nutritionist.UserInfo, error) {
	p, err := a.inner.GetProfile(ctx, id)
	if err != nil {
		return nutritionist.UserInfo{}, err
	}
	info := nutritionist.UserInfo{ID: id}
	if p.DisplayName != nil {
		info.DisplayName = *p.DisplayName
	}
	if p.City != nil {
		info.City = *p.City
	}
	if photos, perr := a.inner.GetPhotos(ctx, id); perr == nil {
		for _, ph := range photos {
			if ph.IsPrimary {
				info.PhotoURL = ph.URL
				break
			}
		}
		if info.PhotoURL == "" && len(photos) > 0 {
			info.PhotoURL = photos[0].URL // photos are ordered position ASC
		}
	}
	return info, nil
}
```

`context`, `uuid`, `user`, `nutritionist` are all already imported in main.go
(verified L21/L33/L58/L48). No new imports.

Contract note: `GetProfile` returns `user.ErrNotFound` on a missing user row.
The adapter propagates it. In `ListNutritionists` (File 1) the service swallows
it (best-effort → name-less card). In `GetProfile` (detail) the service wraps it
→ 500. This matches the pre-existing `GetProfile` contract; not changed here.

### 4.2 Construct adapter

In the "Cross-domain adapters" block, immediately after L121
`coachUsers := &coachUserAdapter{inner: userRepo}`, add:

```go
	nutritionistUsers := &nutritionistUserAdapter{inner: userRepo}
```

### 4.3 Construct service

In the "Services" block, immediately after L140
`bookingSvc := booking.NewService(bookingRepo, notifSvc, slogger)`, add:

```go
	nutritionistSvc := nutritionist.NewService(nutritionistRepo, nutritionistUsers, bookingRepo, slogger)
```

Signature verified: `nutritionist.NewService(repo Repository, userRepo
UserRepository, bookingRepo BookingAccessChecker, log *slog.Logger) *Service`.
- `nutritionistRepo` (`*nutritionist.PGRepository`, L109) satisfies `Repository`.
- `nutritionistUsers` satisfies `nutritionist.UserRepository` via 4.1.
- `bookingRepo` (`*booking.PGRepository`, L114) satisfies
  `nutritionist.BookingAccessChecker` structurally — `HasConfirmedDietPlanAccess`
  is byte-identical (verified `booking/repository.go:121`). Pass directly, NO
  adapter.
- `slogger` is `*slog.Logger`.

### 4.4 Construct handler

In the "Handlers" block, immediately after L156
`bookingH := booking.NewHandler(bookingSvc)`, add:

```go
	nutritionistH := nutritionist.NewHandler(nutritionistSvc)
```

`nutritionist.NewHandler` takes `*nutritionist.Service` (per File 3).
`nutritionistSvc` is `*nutritionist.Service` — direct pass, no cast.

### 4.5 wireRoutes — 3 sub-edits

**(a) Call site, L166.** Append `, nutritionistH` as the final arg:

Old:
```go
		wireRoutes(rg, jwt, authH, userH, discoveryH, matchH, eventH, qrH, upgradeH, coachH, moderationH, notificationH, chatH, subscriptionH, bookingH)
```
New:
```go
		wireRoutes(rg, jwt, authH, userH, discoveryH, matchH, eventH, qrH, upgradeH, coachH, moderationH, notificationH, chatH, subscriptionH, bookingH, nutritionistH)
```

**(b) Signature, after L208 `bookingH *booking.Handler,`.** Add a new param
line as the last param before the closing `)`:

Old:
```go
	subscriptionH *subscription.Handler,
	bookingH *booking.Handler,
) {
```
New:
```go
	subscriptionH *subscription.Handler,
	bookingH *booking.Handler,
	nutritionistH *nutritionist.Handler,
) {
```

**(c) Registration, after L230 `bookingH.Register(authed)`.** Add:

```go
	nutritionistH.Register(authed)
```

Place it after `bookingH.Register(authed)` and before
`upgradeH.RegisterUser(authed)`. Both nutritionist route groups
(`/nutritionists`, `/diet-plans`) mount under the single `authed` group; the
buyer-side endpoints rely on no group-level role middleware (in-handler gate only
— see design (e)).

`nutritionist` is already imported in main.go (L48). No new imports for any of
the 5 edits.

### Acceptance checks — File 4

- `nutritionist.NewService(...)` called exactly once.
- `nutritionist.NewHandler(...)` called exactly once.
- `nutritionistH.Register(authed)` present in `wireRoutes` body.
- `wireRoutes` signature arity matches the call site (16 handler args after
  `rg, jwt`).
- `nutritionistUserAdapter` declared; `var _ nutritionist.UserRepository =
  (*nutritionistUserAdapter)(nil)` would compile (forge need not add the
  assertion — coach's adapter doesn't have one either; consistency).

---

## Global acceptance criteria (verifier-runnable)

Build/vet gates:
- [ ] `go build ./...` exits 0
- [ ] `go vet ./...` exits 0

Static:
- [ ] `service.go` declares the 4 sentinels; `errors` imported; `fmt` still used
- [ ] no bare `fmt.Errorf("diet plan not found"|"unauthorized"|"access denied")`
  remaining in `service.go`
- [ ] `GetProfile` returns `ErrNutritionistNotFound` (not `nil, nil`) on absent
- [ ] `Repository` + `PGRepository` both have `ListNutritionists`;
  `var _ Repository = (*PGRepository)(nil)` compiles
- [ ] `ServiceI` has `ListNutritionists`; `var _ ServiceI = (*Service)(nil)`
  compiles
- [ ] `internal/nutritionist/handler.go` exists with `Handler`, `NewHandler`,
  `Register`, `getUserID`, `writeNutritionistError`
- [ ] `nutritionist.NewService` called once in main.go;
  `nutritionistH.Register(authed)` in `wireRoutes`

Behavioral (live server, seeded data — the §4.5 acceptance):
- [ ] `GET /api/v1/nutritionists` as any authed user → 200, JSON `data` array
  (possibly empty `[]`, never `null` — `make([]T, 0, n)` in service)
- [ ] `GET /api/v1/nutritionists/{unknown-uuid}` → 404
- [ ] `GET /api/v1/nutritionists/{garbage}` → 400
- [ ] `PATCH /api/v1/nutritionists/me` as `user`-role token → 403
- [ ] `PATCH /api/v1/nutritionists/me` as `nutritionist`-role token, valid body → 204
- [ ] `POST /api/v1/diet-plans` as nutritionist → 201; as plain user → 403
- [ ] `PATCH`/`DELETE /api/v1/diet-plans/{id}` owned by another nutritionist →
  403 (`ErrNotOwner`); non-existent id → 404
- [ ] `GET /api/v1/diet-plans/{id}/content` as user with NO confirmed booking →
  403 (`ErrAccessDenied`)
- [ ] after a confirmed booking for that nutritionist, same call → 200 with
  `content_url` populated

## Test plan

1. `go build ./...` and `go vet ./...` — both exit 0 (primary gate; the spec is
   structured so a clean build implies the wiring is correct).
2. Compile-time interface assertions already in the files
   (`var _ Repository = (*PGRepository)(nil)`,
   `var _ ServiceI = (*Service)(nil)`) catch File 1/2 signature drift.
3. Existing nutritionist unit tests (if any under `internal/nutritionist/*_test.go`)
   — run `go test ./internal/nutritionist/...`; the `ServiceI` interface is the
   mock seam, so adding `ListNutritionists` to it may require updating any
   hand-written mock. Forge/trace: check for a mock that implements `ServiceI`
   and add the new method if present.
4. Behavioral checklist above — run by trace against a live server with one
   seeded nutritionist, one diet plan, and a confirmed `diet_plan` booking
   (exercises the false→true access flip — the core Phase 4.5 acceptance).

## Risks / discrepancies

Discrepancies found between `docs/phase4.5-nutritionist-design.md` and the real
code (forge: trust THIS spec):

1. **`httpx.ValidationError` signature.** The design's handler sketch implies a
   chat-style `httpx.ValidationError(c, err.Error())`. Verified: the real
   signature is `ValidationError(c *gin.Context, details any)` and chat/coach
   both call it as `httpx.ValidationError(c, err.Error())`. Consistent — spec
   uses the verified form. No blocker, but the design did not pin the signature.

2. **`getUserID` panic surface.** The design says "copied verbatim from
   chat/handler.go:28". Verified accurate. Flagging that
   `userIDStr.(string)` is an unchecked type-assert on `c.Get("userID")` which
   panics if `userID` is absent. Safe ONLY because every nutritionist route is
   under `RequireAuth` (which always sets `userID`). The spec keeps the
   precedent verbatim and explicitly instructs forge NOT to "harden" it
   (consistency with chat/coach). Flagged so trace knows this is intentional,
   not an oversight.

3. **`UserInfo` is a value, not a pointer.** The design's `ListNutritionists`
   service sketch uses `if u, uerr := s.userRepo.FindByID(...); uerr == nil`.
   Verified: `UserRepository.FindByID` returns `(UserInfo, error)` BY VALUE
   (not `*UserInfo`). The sketch is correct as written; spec confirms it so
   forge does not "fix" it to a nil-pointer check.

4. **Design hedge "no adapter, structural satisfaction" for booking — CONFIRMED
   TRUE this time.** Per prior Atlas-vs-reality caution, I verified
   `booking/repository.go:121` directly:
   `HasConfirmedDietPlanAccess(ctx, clientID, nutritionistID uuid.UUID)
   (bool, error)` is byte-identical to `nutritionist.BookingAccessChecker`.
   The design's claim holds — `bookingRepo` is passed directly, no adapter.
   (Noting explicitly because Atlas "should just work structurally" hedges have
   been wrong before; this one checks out.)

5. **PhotoURL projection gap — RESOLVED.** The design correctly flagged that
   `user.Profile` has no avatar field and said "if `userRepo.GetPhotos` exists
   use it." Verified `(*user.PGRepository).GetPhotos` EXISTS and `user.Photo`
   has `URL` + `IsPrimary`. The concrete working adapter is specified in 4.1
   (primary photo, else first by position, else ""). No alternative needed —
   the design's preferred path is viable.

Non-discrepancy tradeoffs carried from the design (accepted, not blockers):
- In-handler role check duplicated 5× — matches coach precedent; one flat
  `Register`. Boring > clever.
- `GetPhotos` adds a second query per row in the list (N+1 via `FindByID`).
  Acceptable for a small catalog; documented, not optimized.
- `GetProfile` (detail) still 500s if the user row is missing — pre-existing
  contract; only the list path is made resilient.
- Repo still returns `(nil,nil)` on missing rows; the service translates to
  sentinels. Repo untouched (changing it would ripple to `upgradeNutAdapter`).
- No filters on `GET /nutritionists` — plan requires list-all only.

Open question (non-blocking): if a hand-written mock of `nutritionist.ServiceI`
exists in test code, adding `ListNutritionists` to the interface will break its
compile until the mock gains the method. Forge should grep
`internal/nutritionist` for `ServiceI` implementers; trace verifies tests.

## Handoff to Forge

Execute in this order (each step compiles independently except File 3 which
needs File 1's `ListNutritionists` + sentinels, and File 4 which needs Files
1–3):

1. **File 1** `internal/nutritionist/service.go` — add `errors` import (§1.1),
   sentinel block (§1.2), 7 swaps (§1.3, replace with unique context — see the
   warning about shared literals), `Service.ListNutritionists` (§1.4),
   `ServiceI.ListNutritionists` (§1.5).
2. **File 2** `internal/nutritionist/repository.go` — `Repository` +
   `PGRepository` `ListNutritionists` (§2).
3. **File 3** `internal/nutritionist/handler.go` — NEW, full body per §3.
4. **File 4** `cmd/api/main.go` — adapter struct (§4.1), adapter construct
   (§4.2), service construct (§4.3), handler construct (§4.4), wireRoutes 3
   sub-edits (§4.5).
5. `go build ./...` && `go vet ./...` — both must exit 0. Then hand to trace
   for the behavioral checklist.
