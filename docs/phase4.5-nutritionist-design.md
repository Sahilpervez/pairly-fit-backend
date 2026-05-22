# Phase 4.5 — Nutritionist Domain: System Design

Status: design only (no code changes). Next step: quill turns this into a file-by-file spec.

Module: `github.com/pairly/fit-backend`

## Goal

Wire the existing `internal/nutritionist` domain (model/repository/service) into the app
and add its HTTP handler. The plan (`docs/phase4-plan.md` §4.5) lists 8 endpoints.
Acceptance: an un-purchased user gets **403** on diet-plan content; a purchaser gets
**200 + URL**.

## Current architecture

- `internal/nutritionist/model.go` — GORM models (`NutritionistProfile`, `DietPlan`),
  join struct `NutritionistProfileWithUser`, and all DTOs (no separate `dto.go`).
- `internal/nutritionist/repository.go` — `Repository` interface + `PGRepository`
  (GORM). Missing-row reads return `(nil, nil)`.
- `internal/nutritionist/service.go` — `Service` with consumer-owned interfaces
  `UserRepository` and `BookingAccessChecker`. Uses **bare `fmt.Errorf` strings** for
  not-found / unauthorized / access-denied, and returns `(nil, nil)` for missing rows.
- No `handler.go`. `nutritionist.NewService` is **not** called in `cmd/api/main.go`
  (only `nutritionist.NewPGRepository` is, indirectly via `upgradeNutAdapter`).

Canonical patterns to mirror (verified):

- Sentinel + `errors.Is` at the handler edge: `internal/chat` (`writeChatError`,
  `chat.ErrInvalidContentType`, `chat.ErrForbidden`, `chat.ErrConversationNotFound`).
- `ListCoaches` repo precedent: `internal/coach/repository.go:90`.
- main.go adapter precedent: `coachUserAdapter` (`cmd/api/main.go:381`).
- Role gating precedent: `coach.Handler.updateProfile` uses an **in-handler**
  `c.Get("userRole")` check vs `domain.RoleCoach` — NOT middleware `RequireRole`.
- `booking.PGRepository.HasConfirmedDietPlanAccess` is byte-identical to
  `nutritionist.BookingAccessChecker` → satisfies it structurally, **no adapter**.

---

## (a) Sentinel-error set + exact `service.go` changes

### New sentinels (add to `internal/nutritionist`)

Add to a new var block (place at top of `service.go`, after imports, mirroring
`chat.ErrInvalidContentType`'s placement in `chat/service.go`):

```go
// Sentinel errors mapped to HTTP status at the handler edge via errors.Is.
var (
	ErrNutritionistNotFound = errors.New("nutritionist not found")
	ErrDietPlanNotFound     = errors.New("diet plan not found")
	ErrNotOwner             = errors.New("not the owning nutritionist")
	ErrAccessDenied         = errors.New("diet plan not purchased")
)
```

- Error strings are lowercase, no punctuation (repo/Go convention).
- `errors` must be added to the `service.go` import block.
- `ErrNotOwner` replaces the current bare `"unauthorized"` — name reflects the real
  meaning (ownership), and maps to **403** (the caller is authenticated; they just
  don't own the plan), consistent with `chat.ErrForbidden` semantics.

### Exact line-level changes in `service.go`

Keep the `fmt.Errorf("...: %w", ErrX)` wrapping style (matches chat/booking). Wrap so
the sentinel is the cause and the static prefix stays low-cardinality.

| Location | Current | Change to |
|---|---|---|
| `GetProfile` L54-56 | `if profile == nil { return nil, nil }` | `if profile == nil { return nil, ErrNutritionistNotFound }` |
| `UpdateDietPlan` L188-190 | `if plan == nil { return nil, fmt.Errorf("diet plan not found") }` | `if plan == nil { return nil, ErrDietPlanNotFound }` |
| `UpdateDietPlan` L191-193 | `if plan.NutritionistID != nutritionistID { return nil, fmt.Errorf("unauthorized") }` | `if plan.NutritionistID != nutritionistID { return nil, ErrNotOwner }` |
| `DeleteDietPlan` L242-244 | `if plan == nil { return fmt.Errorf("diet plan not found") }` | `if plan == nil { return ErrDietPlanNotFound }` |
| `DeleteDietPlan` L245-247 | `if plan.NutritionistID != nutritionistID { return fmt.Errorf("unauthorized") }` | `if plan.NutritionistID != nutritionistID { return ErrNotOwner }` |
| `GetDietPlanContent` L262-264 | `if plan == nil { return nil, fmt.Errorf("diet plan not found") }` | `if plan == nil { return nil, ErrDietPlanNotFound }` |
| `GetDietPlanContent` L271-273 | `if !hasAccess { return nil, fmt.Errorf("access denied") }` | `if !hasAccess { return nil, ErrAccessDenied }` |

Return the sentinel **bare** (not wrapped) at these leaf checks — there is no inner
error to wrap and `errors.Is` works on the bare value; this matches `chat.authorize`
returning `ErrForbidden` / `ErrConversationNotFound` directly.

`GetProfile`'s `s.repo.GetProfile` real-error path (L52) and the
`s.userRepo.FindByID` path (L60) keep their existing `fmt.Errorf("...: %w", err)`
wraps — those are infra errors, not domain sentinels, and fall through to 500.

No other service methods change. `CreateDietPlan` / `ListDietPlans` / `UpdateProfile`
have no not-found/ownership branches.

### Decision: do NOT add sentinels for repo `(nil,nil)`

`PGRepository.GetProfile` / `GetDietPlan` still return `(nil, nil)` on missing rows.
We intentionally do **not** change the repository — the service already null-checks
and is the correct layer to translate "absent row" → domain sentinel. Minimal blast
radius; repo stays a dumb data accessor.

---

## (b) `ListNutritionists` — repo + service signatures and query shape

Mirrors `coach.PGRepository.ListCoaches` exactly (boring, same shape).

### Repository

Add to the `Repository` interface in `repository.go` (after `DeleteDietPlan`):

```go
ListNutritionists(ctx context.Context) ([]NutritionistProfileWithUser, error)
```

Add `PGRepository` method. The coach precedent does NOT join users (it leaves
`CoachProfileWithUser` user fields zero and lets the service/adapter fill them).
We follow the same precedent for symmetry and minimal risk: query
`nutritionist_profiles` where `is_active = true`, return rows with the embedded
`NutritionistProfile` populated and `DisplayName/City/PhotoURL` left zero (the
service enriches per-row via `userRepo.FindByID`, same as `GetProfile` already does
for the detail endpoint):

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

No filters in v1 (the plan's `GET /nutritionists` lists all; coach filters are a
later concern and the join needed for name/city filtering is out of scope). `[]T`
preallocated with `make([]T, len(profiles))` — slices never nil. `is_active` column
exists on the model (`model.go:16`).

### Service

Add to `Service` and `ServiceI`:

```go
ListNutritionists(ctx context.Context) ([]NutritionistListResponse, error)
```

Implementation enriches each row from `userRepo.FindByID` (same projection logic
already in `GetProfile`), best-effort on the user lookup so one missing user row
does not fail the whole list:

```go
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

Rationale for best-effort user enrichment: a dangling/absent user row should degrade
to a name-less card, not a 500 for the whole catalog. `GetProfile` (single) keeps its
strict `FindByID` error propagation because a detail view with no user is useless.

---

## (c) `handler.go` route table + status-code mapping

New file `internal/nutritionist/handler.go`. Mirrors `chat/handler.go` structure:
`type Handler struct{ svc *Service }`, `NewHandler(svc *Service) *Handler`,
`Register(authed *gin.RouterGroup)`, `getUserID(c)` helper, and
`writeNutritionistError(c, err)` mapping sentinels via `errors.Is`.

Constructor takes `*Service` (concrete) — chat's precedent. `ServiceI` already exists
for test mocking; the handler does not need to depend on it (chat doesn't).

### `writeNutritionistError`

```go
func writeNutritionistError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, ErrNutritionistNotFound), errors.Is(err, ErrDietPlanNotFound):
		httpx.WriteError(c, httpx.ErrNotFound)
	case errors.Is(err, ErrNotOwner), errors.Is(err, ErrAccessDenied):
		httpx.WriteError(c, httpx.ErrForbidden)
	default:
		httpx.WriteError(c, err) // unknown → 500 via httpx default branch
	}
}
```

### Route table (all under the `authed` group)

| Method | Path | Handler | Role gate | Success | Error mapping |
|---|---|---|---|---|---|
| GET | `/nutritionists` | `list` | none (any authed user) | 200 `OK` (list, may be empty) | infra → 500 |
| GET | `/nutritionists/:id` | `get` | none | 200 `OK` | bad UUID → 400; `ErrNutritionistNotFound` → 404; infra → 500 |
| PATCH | `/nutritionists/me` | `updateProfile` | `RoleNutritionist` (in-handler) | 204 `NoContent` | not nutritionist → 403; bad body → 400; validation → 422; infra → 500 |
| GET | `/diet-plans` | `listMyPlans` | `RoleNutritionist` (in-handler) | 200 `OK` (incl. unpublished) | not nutritionist → 403; infra → 500 |
| POST | `/diet-plans` | `createPlan` | `RoleNutritionist` (in-handler) | 201 `Created` | not nutritionist → 403; bad body → 400; validation → 422; infra → 500 |
| PATCH | `/diet-plans/:id` | `updatePlan` | `RoleNutritionist` (in-handler) | 200 `OK` | not nutritionist → 403; bad UUID → 400; `ErrDietPlanNotFound` → 404; `ErrNotOwner` → 403; validation → 422 |
| DELETE | `/diet-plans/:id` | `deletePlan` | `RoleNutritionist` (in-handler) | 204 `NoContent` | not nutritionist → 403; bad UUID → 400; `ErrDietPlanNotFound` → 404; `ErrNotOwner` → 403 |
| GET | `/diet-plans/:id/content` | `getPlanContent` | none (any authed user — buyer side) | 200 `OK` + URL | bad UUID → 400; `ErrDietPlanNotFound` → 404; `ErrAccessDenied` → 403 |

`Register`:

```go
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

Two route groups (`/nutritionists`, `/diet-plans`) under one `Register(authed)` —
matches the plan's path layout. Handler bodies follow the chat handler shape exactly:
`getUserID` → parse param → `ShouldBindJSON` (`httpx.BadRequest` on bind fail) →
`validator.Validate` (`httpx.ValidationError` on fail) → call svc →
`writeNutritionistError` on error → `httpx.OK/Created/NoContent`.

`getUserID` is copied verbatim from `chat/handler.go:28` (returns
`httpx.ErrUnauthorized` on parse failure).

Role-gated handlers do the role check FIRST (before body parse), matching
`coach.updateProfile` ordering:

```go
role, _ := c.Get("userRole")
if role != string(domain.RoleNutritionist) {
	httpx.Forbidden(c, "must be a nutritionist")
	return
}
```

Imports: `errors`, `github.com/gin-gonic/gin`, `github.com/google/uuid`,
`github.com/pairly/fit-backend/internal/domain`,
`github.com/pairly/fit-backend/internal/platform/httpx`,
`github.com/pairly/fit-backend/internal/platform/validator`.

`get` maps `ErrNutritionistNotFound` through `writeNutritionistError` (404). Note the
service now returns the sentinel instead of `(nil,nil)`, so the handler does NOT need
coach's `if profile == nil { NotFound }` pattern — cleaner.

---

## (d) Exact `cmd/api/main.go` wiring diff

`nutritionistRepo` already exists (`main.go:109`). `bookingRepo` already exists
(`main.go:114`) and satisfies `nutritionist.BookingAccessChecker` structurally — pass
it directly, **no adapter**.

### 1. New adapter struct (append near `coachUserAdapter`, ~main.go:397)

`nutritionist.UserInfo` needs `PhotoURL`, which `user.Profile` does NOT have — photos
live in the `user_photos` table via `userRepo.GetPhotos`. The `coachUserAdapter` does
not populate any photo (coach.UserInfo has no PhotoURL field). The adapter resolves
the primary photo best-effort:

```go
// nutritionistUserAdapter satisfies nutritionist.UserRepository by projecting a
// user.Profile (+ primary photo) into nutritionist.UserInfo. Photo lookup is
// best-effort: nutritionist.UserInfo.PhotoURL stays "" if the user has no photos
// or the lookup fails — a missing avatar must not break the nutritionist list.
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
			info.PhotoURL = photos[0].URL // fallback: first by position
		}
	}
	return info, nil
}
```

`GetProfile` returns `user.ErrNotFound` on missing row; the service's
`ListNutritionists` swallows that (best-effort), `GetProfile` propagates it → 500.
That 500-on-detail behavior matches the current `GetProfile` contract (it already
hard-fails on `FindByID` error) — acceptable, out of scope to change here.

### 2. Construct adapter (in the "Cross-domain adapters" block, after `coachUsers` ~main.go:121)

```go
nutritionistUsers := &nutritionistUserAdapter{inner: userRepo}
```

### 3. Construct service (in the "Services" block, after `bookingSvc` ~main.go:140)

`bookingSvc` is constructed at L140; `bookingRepo` (L114) is the value passed (it owns
`HasConfirmedDietPlanAccess`). Place the nutritionist service after `bookingSvc`:

```go
nutritionistSvc := nutritionist.NewService(nutritionistRepo, nutritionistUsers, bookingRepo, slogger)
```

`nutritionistRepo` is `*nutritionist.PGRepository` (satisfies `Repository`).
`nutritionistUsers` satisfies `nutritionist.UserRepository`. `bookingRepo` is
`*booking.PGRepository`, satisfies `nutritionist.BookingAccessChecker` structurally.
`slogger` is `*slog.Logger`. Signature matches `NewService(repo, userRepo,
bookingRepo, log)` exactly — the plan doc's `book.AccessChecker()` sketch is stale;
ignore it.

### 4. Construct handler (in the "Handlers" block, after `bookingH` ~main.go:156)

```go
nutritionistH := nutritionist.NewHandler(nutritionistSvc)
```

### 5. `wireRoutes` — add param + call site + registration (3 edits)

- Add to the call at `main.go:166`:
  `wireRoutes(rg, jwt, authH, userH, discoveryH, matchH, eventH, qrH, upgradeH, coachH, moderationH, notificationH, chatH, subscriptionH, bookingH, nutritionistH)`
- Add to the `wireRoutes` signature param list (after `bookingH *booking.Handler`,
  ~main.go:208): `nutritionistH *nutritionist.Handler,`
- Add registration in the authed block (after `bookingH.Register(authed)`,
  ~main.go:230): `nutritionistH.Register(authed)`

`nutritionist` is already imported (`main.go:48`). No new imports in main.go (the
adapter uses `user`, `uuid`, `nutritionist`, `context` — all already imported).

---

## (e) Role-gating decision + rationale

**Decision: in-handler `c.Get("userRole")` check, NOT middleware `RequireRole`.**

Rationale:

1. **Consistency with the closest precedent.** `coach.Handler` is the structural
   twin of nutritionist (profile + provider catalog). It gates `PATCH /coaches/me`
   and `PUT /coaches/me/availability` with an in-handler
   `role != string(domain.RoleCoach)` check (`coach/handler.go:78-82, 110-114`), not
   middleware. `upgrade.Handler` uses middleware `RequireRole(RoleAdmin)` only
   because it has a *separate admin route group* mounted under a pre-guarded
   `admin` group — nutritionist has no such split.
2. **Mixed gating within one `Register`.** `/nutritionists` (GET list/detail) and
   `/diet-plans/:id/content` are **buyer-facing** — any authed user must reach them
   (that is the whole 403-vs-200 acceptance test, exercised by a non-nutritionist
   purchaser). The mutating routes are nutritionist-only. A single
   `RequireRole(RoleNutritionist)` middleware on the group would wrongly lock buyers
   out of the content endpoint. Per-route middleware groups would fragment
   `Register` into 3 sub-groups; the in-handler check keeps one flat `Register` and
   matches coach.
3. **Blast radius.** In-handler check is local, testable, and identical to code the
   team already ships. No new middleware wiring.

Gated (in-handler `RoleNutritionist`): `PATCH /nutritionists/me`,
`GET /diet-plans`, `POST /diet-plans`, `PATCH /diet-plans/:id`,
`DELETE /diet-plans/:id`.
Ungated (any authed user): `GET /nutritionists`, `GET /nutritionists/:id`,
`GET /diet-plans/:id/content`.

Note: ownership is still enforced in the service (`ErrNotOwner`) on
update/delete — the role check is coarse ("are you a nutritionist at all"), the
service check is fine ("do you own *this* plan"). Defense in depth, both layers kept.

---

## (f) Acceptance checklist (verifier-runnable)

Build/vet gates:

- [ ] `go build ./...` exits 0
- [ ] `go vet ./...` exits 0
- [ ] `nutritionist.NewService(...)` is called exactly once in `cmd/api/main.go`
- [ ] `nutritionistH.Register(authed)` present in `wireRoutes`

Static checks:

- [ ] `internal/nutritionist/service.go` declares `ErrNutritionistNotFound`,
  `ErrDietPlanNotFound`, `ErrNotOwner`, `ErrAccessDenied`; `errors` imported
- [ ] No remaining bare `fmt.Errorf("diet plan not found"|"unauthorized"|"access denied")`
  in `service.go`
- [ ] `GetProfile` returns `ErrNutritionistNotFound` (not `nil, nil`) when profile absent
- [ ] `Repository` interface + `PGRepository` both have `ListNutritionists`;
  `var _ Repository = (*PGRepository)(nil)` still compiles
- [ ] `ServiceI` includes `ListNutritionists`; `var _ ServiceI = (*Service)(nil)` compiles
- [ ] `internal/nutritionist/handler.go` exists with `Handler`, `NewHandler`,
  `Register`, `getUserID`, `writeNutritionistError`

Behavioral (the §4.5 acceptance — run against a live server with seeded data):

- [ ] `GET /api/v1/nutritionists` as any authed user → 200, JSON `data` array
- [ ] `GET /api/v1/nutritionists/{unknown-uuid}` → 404
- [ ] `GET /api/v1/nutritionists/{garbage}` → 400
- [ ] `PATCH /api/v1/nutritionists/me` as a `user`-role token → 403
- [ ] `PATCH /api/v1/nutritionists/me` as a `nutritionist`-role token, valid body → 204
- [ ] `POST /api/v1/diet-plans` as nutritionist → 201; as plain user → 403
- [ ] `PATCH/DELETE /api/v1/diet-plans/{id}` owned by another nutritionist → 403
  (`ErrNotOwner`); non-existent id → 404
- [ ] **`GET /api/v1/diet-plans/{id}/content` as a user with NO confirmed booking →
  403** (`ErrAccessDenied`)
- [ ] **After a confirmed booking for that nutritionist, same call → 200 with
  `content_url` populated** (the Phase 4.4-verified false→true flip)

---

## Risks / tradeoffs

- **In-handler role check duplicated 5×.** Accepted: matches coach precedent, keeps
  one flat `Register`. A shared helper could DRY it but adds an abstraction the repo
  doesn't currently have (coach copies it inline too). Boring > clever.
- **Photo lookup adds a second query per nutritionist in the list** (`GetProfile` +
  `GetPhotos` per row, via `FindByID`). For a small nutritionist catalog this is
  acceptable; a future JOIN-based `ListNutritionists` can optimize if the catalog
  grows. Documented, not premature-optimized.
- **`GetProfile` (detail) still 500s if the user row is missing.** Pre-existing
  contract (current code already hard-fails on `FindByID` error); not changed to keep
  blast radius minimal. Only the *list* path is made resilient.
- **Repo still returns `(nil,nil)` on missing rows.** Service translates to
  sentinels; repo untouched. Trade: the `(nil,nil)` smell remains in the repo, but
  changing it would ripple to `upgradeNutAdapter` and is out of scope.
- **No filters on `GET /nutritionists`.** Plan only requires list-all; coach-style
  filters deferred. Low risk, easy to add later.

## Handoff to Quill

Turn this into a file-by-file spec:

1. `internal/nutritionist/service.go` — add `errors` import + sentinel var block;
   apply the 7 line-level swaps in table (a); add `ListNutritionists` method;
   add `ListNutritionists` to `ServiceI`.
2. `internal/nutritionist/repository.go` — add `ListNutritionists` to `Repository`
   interface + `PGRepository` implementation (query shape in (b)).
3. `internal/nutritionist/handler.go` — NEW file; structure per (c), mirroring
   `internal/chat/handler.go` and `internal/coach/handler.go` (role check).
4. `cmd/api/main.go` — the 5 edits in (d): adapter struct, adapter construction,
   service construction, handler construction, `wireRoutes` (param + call + register).

No DB migrations. No new dependencies. `go build ./...` / `go vet ./...` must stay 0.
