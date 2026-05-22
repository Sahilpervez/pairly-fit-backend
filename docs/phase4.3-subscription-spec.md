# Phase 4.3 — `internal/subscription` Implementation Spec

**Author:** quill, 2026-05-16
**Status:** Ready for @forge.
**Authoritative design:** `docs/phase4.3-subscription-design.md` (locked — do not redesign).
**Companion:** `docs/phase4-plan.md` §4.3, `memory/phase4_resume.md`.
**Prereq state (verified on disk 2026-05-16):** Phase 3 (9 domains) + 4.1 (notification) + 4.2 (chat) + 4.2b (discovery #3/#4) done & docker-verified. `internal/subscription/` is an empty dir. `go build ./...` / `go vet ./...` exit 0.

---

## Goal

Build `internal/subscription` from scratch as the 12th wired domain, mirroring the chat 5-file pattern exactly:

1. Tier management (`free`/`plus`/`gold`) over the existing `subscriptions` table — live DB lookup is the entitlement source of truth (JWT `tier` claim is advisory only).
2. Daily-quota ownership over the existing `daily_quotas` table — subscription owns read+write; discovery delegates via a `main.go` decorator.
3. Checkout stub (mock session, no DB write).
4. Webhook stub (public route, mock-signature validated, convergent idempotent upsert in a txn).
5. Make `discoveryUserAdapter.IsPremium` truthful (best-effort) and substitute a `discoveryQuotaAdapter` at the single `discovery.NewService` call site — **zero discovery source change, no `discovery.NewService` signature change.**

Non-goals (Phase 5+): real payment provider, refund/proration, subscription history/audit, processed-event ledger, 402 helper.

---

## Current state (verified against code, with anchor lines @forge will edit)

- **Chat 5-file pattern (mirror exactly):**
  - `internal/chat/handler.go:28-35` — `getUserID(c)` idiom (verbatim copy target).
  - `internal/chat/handler.go:37-49` — `writeChatError` sentinel→httpx translator pattern.
  - `internal/chat/handler.go:20-26` — `Register(authed *gin.RouterGroup)` style.
  - `internal/chat/handler.go:52-60` — swagger annotation house style (`@Summary`/`@Tags`/`@Security BearerAuth`/`@Router`, tab-indented block).
  - `internal/chat/repository.go:34-40` — `PGRepository struct{ db *gorm.DB }`, `NewPGRepository`, `var _ Iface = (*PGRepository)(nil)` compile check.
  - `internal/chat/repository.go:80-90` — `gorm.ErrRecordNotFound`→sentinel translation.
  - `internal/chat/repository.go:162-177` — **`MarkRead` raw-SQL `ON CONFLICT … DO …` idempotent upsert via `r.db.WithContext(ctx).Exec(sql, …)`** — this is the idiom the quota upsert mirrors (NOT `clause.OnConflict`; the codebase's idempotent-write precedent is raw `Exec`).
  - `internal/chat/repository.go:132-144` — `r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error { … })` txn precedent (webhook read-modify-write uses this).
  - `internal/chat/service.go:33-36` — `NewService(repo, …deps, log *slog.Logger) *Service` constructor shape.
  - `internal/chat/model.go:38-64` — `TableName()` + `ToResponse()` mapper precedent.
- **Auth public/authed split (mirror for the webhook):** `internal/auth/handler.go:24-43` — `RegisterPublic(rg)` (no JWT) vs `RegisterAuthed(rg)`.
- **Discovery seam (must satisfy byte-for-byte, do NOT edit):**
  - `internal/discovery/repository.go:12-23` — `DiscoveryRepository` interface. The decorator's two overrides must match these signatures exactly:
    - `GetDailyQuota(ctx context.Context, userID uuid.UUID, day time.Time) (*DailyQuota, error)` (`repository.go:16`)
    - `IncrementSwipes(ctx context.Context, userID uuid.UUID, day time.Time, isSuperlike bool) error` (`repository.go:17`)
  - `internal/discovery/repository.go:79-111` — old `swipes`-derived `GetDailyQuota` + no-op `IncrementSwipes`. After 4.3 these are **no-longer-reached but retained** (decorator overrides them). @forge: do NOT delete or modify; add ONE one-line code comment in `main.go` near the decorator noting they are intentionally bypassed.
  - `internal/discovery/service.go:151-182` — `Swipe` calls `s.repo.GetDailyQuota` then `s.repo.IncrementSwipes`; branches on `quota.IsPremium` / `quota.Swipes` / `quota.Superlikes` vs `s.cfg.FreeSwipesPerDay` / `FreeSuperlikesPerDay`. **DO NOT EDIT** — these calls land on the decorator at runtime.
  - `internal/discovery/service.go:234-241` — `ActivateBoost` gates on `viewer.IsPremium` (today always false). Truthful once `discoveryUserAdapter.IsPremium` is enriched. **DO NOT EDIT discovery.**
  - `DailyQuota` struct shape the adapter must return — discovery reads `.Swipes int`, `.Superlikes int`, `.IsPremium bool` (per `service.go:159-167`). @forge: confirm the `discovery.DailyQuota` field names/types by grep before constructing it in the adapter (design states `Swipes`/`Superlikes`/`IsPremium`; the type lives in `internal/discovery/` — grep `type DailyQuota struct`).
  - `internal/discovery/service.go:20` — `ErrProfileNotFound` (already translated by `discoveryUserAdapter`, keep).
- **main.go anchors (verified):**
  - L37 — `"github.com/pairly/fit-backend/internal/chat"` import (subscription import goes in alpha order; see File 6 edit 1).
  - L101 — `discoveryRepo := discovery.NewPGRepository(database)`.
  - L110 — `chatRepo := chat.NewPGRepository(database)` (last repo line; subscription repo goes after).
  - L113 — `discoveryUsers := &discoveryUserAdapter{inner: userRepo}` (adapter gains `sub` field; constructed after subSvc — see edits).
  - **L128 — `discoverySvc := discovery.NewService(discoveryRepo, discoveryUsers, matchNotifier, cfg)`** — the single substitution site.
  - L130 — `chatSvc := chat.NewService(chatRepo, notifSvc, blob, slogger)`.
  - L131 — `upgradeSvc := …` (last service line; subSvc goes in the Services block).
  - L144 — `chatH := chat.NewHandler(chatSvc)` (subscription handler after).
  - L154 — `wireRoutes(rg, jwt, authH, …, chatH)` call (gains `subscriptionH`).
  - L181-195 — `wireRoutes` signature (gains `subscriptionH *subscription.Handler`).
  - L197-198 — `authPublic := rg.Group("", middleware.AuthRateLimit())` then `authH.RegisterPublic(authPublic)` — webhook mounts here.
  - L201-213 — `authed := rg.Group("", middleware.RequireAuth(jwt))` … `chatH.Register(authed)` — `subscriptionH.Register(authed)` mounts here.
  - L243-269 — `discoveryUserAdapter` definition + `FindUserByID` (enrichment point: set `up.IsPremium`).
- **Config:** `internal/config/config.go:56-59` — `cfg.FaceScan.HMACSecret` (`FACE_SCAN_HMAC_SECRET`, **optional — no required-check at L128-129**, unlike `cfg.QR.HMACSecret` which is required at L124-126). Chosen webhook secret source (see Judgment Calls).
- **httpx:** `internal/platform/httpx/errors.go:11-19` — sentinels; **no `ErrPaymentRequired`/402** (confirmed). `ErrBadRequest`→400 at `errors.go:43-44`. `response.go` — `OK`/`Created`/`NoContent`/`Paginated` only.
- **Tables (no migration — confirmed exact):**
  - `migrations/000009…up.sql:23-37` — `subscriptions(id uuid PK default gen_random_uuid(), user_id uuid NOT NULL FK→users ON DELETE CASCADE, tier text NOT NULL DEFAULT 'free' CHECK in (free,plus,gold), status text NOT NULL DEFAULT 'active' CHECK in (active,cancelled,expired), started_at timestamptz NOT NULL DEFAULT now(), current_period_end timestamptz NULL, provider text NULL, provider_ref text NULL, created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now())`. Indexes `idx_subscriptions_user(user_id)`, `idx_subscriptions_status(status)`. **NO `UNIQUE(user_id)`** — confirmed.
  - `migrations/000005…up.sql:37-43` — `daily_quotas(user_id uuid FK→users ON DELETE CASCADE, day DATE NOT NULL, swipes_used int NOT NULL DEFAULT 0, superlikes_used int NOT NULL DEFAULT 0, PRIMARY KEY (user_id, day))`. Confirmed.
- **domain types:** `internal/domain/types.go:101-115` — `SubscriptionTier` (`TierFree`/`TierPlus`/`TierGold`), `SubscriptionStatus` (`SubActive`/`SubCancelled`/`SubExpired`). Use these constants; do not redeclare.

---

## Proposed approach

Five new files under `internal/subscription/` (package `subscription`), plus additive edits to `cmd/api/main.go`. No new migration, no new third-party dependency (`crypto/subtle` is stdlib). discovery package source unchanged. The seam is two adapters in `main.go`:

- **Quota seam:** `discoveryQuotaAdapter` embeds `*discovery.PGRepository` (promotes the 8 untouched methods), overrides only `GetDailyQuota`/`IncrementSwipes` to delegate to `*subscription.Service`. Substituted once at `main.go:128`.
- **Premium seam:** `discoveryUserAdapter` gains a `*subscription.Service` and sets `up.IsPremium` (best-effort: lookup error → `false`, never break feed/boost).

`wireRoutes` gains one param and two mounts (`RegisterPublic` on `authPublic`, `Register` on `authed`).

---

## Files to change

### CREATE — File 1: `internal/subscription/model.go`

**Path:** `/home/sahilpervez/Desktop/work/pairly-fit-backend/internal/subscription/model.go`
**Package:** `subscription`

**Responsibilities:** GORM structs for the two owned tables, the value type the decorator consumes, response mappers, domain sentinels.

**Contracts:**

```go
package subscription

import (
	"time"

	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/domain"
)

// Subscription maps to the subscriptions table (migration 000009).
type Subscription struct {
	ID               uuid.UUID  `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
	UserID           uuid.UUID  `gorm:"column:user_id;not null"`
	Tier             string     `gorm:"not null;default:'free'"`
	Status           string     `gorm:"not null;default:'active'"`
	StartedAt        time.Time  `gorm:"column:started_at;not null;default:now()"`
	CurrentPeriodEnd *time.Time `gorm:"column:current_period_end"`
	Provider         *string    `gorm:"column:provider"`
	ProviderRef      *string    `gorm:"column:provider_ref"`
	CreatedAt        time.Time  `gorm:"column:created_at;not null;default:now()"`
	UpdatedAt        time.Time  `gorm:"column:updated_at;not null;default:now()"`
}

func (Subscription) TableName() string { return "subscriptions" }

// DailyQuota maps to the daily_quotas table (migration 000005), PK (user_id, day).
type DailyQuota struct {
	UserID         uuid.UUID `gorm:"column:user_id;not null"`
	Day            time.Time `gorm:"column:day;type:date;not null"`
	SwipesUsed     int       `gorm:"column:swipes_used;not null;default:0"`
	SuperlikesUsed int       `gorm:"column:superlikes_used;not null;default:0"`
}

func (DailyQuota) TableName() string { return "daily_quotas" }

// QuotaSnapshot is the value type the discoveryQuotaAdapter consumes.
// IsPremium is resolved from the live effectiveTier at read time.
type QuotaSnapshot struct {
	SwipesUsed     int
	SuperlikesUsed int
	IsPremium      bool
}

// Domain sentinels.
var (
	ErrNotFound         = errors.New("subscription not found")
	ErrInvalidSignature = errors.New("invalid webhook signature")
)
```

- `ToResponse()` on `*Subscription` → `SubscriptionResponse` (defined in dto.go); maps `Tier`/`Status`/`StartedAt`/`CurrentPeriodEnd`. The synthesized-free response is built in service.go (no row), not via this mapper.
- Add `"errors"` to the import block (sentinels). `domain` import is used only if model.go references `domain.TierFree` etc.; if the synthesized-free default lives in service.go instead (recommended), drop the `domain` import here to keep model.go import-clean. @forge: include `domain` only if actually referenced — `go vet` will flag an unused import.

**Acceptance:** `Subscription.TableName()=="subscriptions"`, `DailyQuota.TableName()=="daily_quotas"`; struct columns map 1:1 to migrations 000009/000005 (no extra/missing columns); compiles with no unused imports.

---

### CREATE — File 2: `internal/subscription/dto.go`

**Path:** `/home/sahilpervez/Desktop/work/pairly-fit-backend/internal/subscription/dto.go`
**Package:** `subscription`

**Responsibilities:** request/response DTOs, JSON tags + `binding`/`validator` tags mirroring chat dto.go.

**Contracts:**

```go
// SubscriptionResponse — GET /subscriptions/me.
type SubscriptionResponse struct {
	Tier             string     `json:"tier"`
	Status           string     `json:"status"`
	StartedAt        *time.Time `json:"started_at,omitempty"`
	CurrentPeriodEnd *time.Time `json:"current_period_end,omitempty"`
}

// QuotaTodayResponse — GET /subscriptions/quota/today.
// Limit -1 means "unlimited" (premium). IsPremium mirrors effectiveTier != free.
type QuotaTodayResponse struct {
	Day             string `json:"day"`               // UTC date "YYYY-MM-DD"
	SwipesUsed      int    `json:"swipes_used"`
	SuperlikesUsed  int    `json:"superlikes_used"`
	SwipesLimit     int    `json:"swipes_limit"`      // cfg.FreeSwipesPerDay, or -1 if premium
	SuperlikesLimit int    `json:"superlikes_limit"`  // cfg.FreeSuperlikesPerDay, or -1 if premium
	IsPremium       bool   `json:"is_premium"`
}

// CheckoutRequest — POST /subscriptions/checkout. Rejects "free".
type CheckoutRequest struct {
	Tier string `json:"tier" binding:"required,oneof=plus gold"`
}

// CheckoutResponse — 201 mock session, no DB write.
type CheckoutResponse struct {
	Provider    string `json:"provider"`
	SessionID   string `json:"session_id"`
	CheckoutURL string `json:"checkout_url"`
	Tier        string `json:"tier"`
}

// WebhookRequest — POST /subscriptions/webhook (public).
type WebhookRequest struct {
	Signature   string `json:"signature" binding:"required"`
	UserID      string `json:"user_id" binding:"required,uuid"`
	Tier        string `json:"tier" binding:"required,oneof=free plus gold"`
	Status      string `json:"status" binding:"required,oneof=active cancelled expired"`
	ProviderRef string `json:"provider_ref"`
}

// WebhookResponse — 200 on every successful apply (incl. replays).
type WebhookResponse struct {
	Tier   string `json:"tier"`
	Status string `json:"status"`
}
```

- Validation flow mirrors chat: `c.ShouldBindJSON` → on bind error `httpx.BadRequest`; then `validator.Validate(req)` → `httpx.ValidationError` (422) — but **for the webhook**, a `binding`/validator failure stays a 400/422 path; the *signature* check is separate and yields 400 via `ErrInvalidSignature` (see handler). Use the same `validator` package chat uses (`internal/platform/validator`).
- `UserID` is a string in the DTO (validated `uuid`) and parsed in the service to `uuid.UUID` (mirrors how handlers parse path UUIDs).

**Acceptance:** `CheckoutRequest{Tier:"free"}` fails binding (`oneof=plus gold`) → 422; `WebhookRequest` missing `signature` → 400 bind error; all JSON tags snake_case; no validation tag on a nilable pointer (avoids pre-existing bug #5 class).

---

### CREATE — File 3: `internal/subscription/repository.go`

**Path:** `/home/sahilpervez/Desktop/work/pairly-fit-backend/internal/subscription/repository.go`
**Package:** `subscription`

**Responsibilities:** `Repository` interface (consumer-defined here) + `PGRepository` GORM impl with compile check. Owns all `subscriptions` + `daily_quotas` SQL.

**Contracts:**

```go
type Repository interface {
	// GetNewestByUser returns the newest subscriptions row (started_at DESC LIMIT 1)
	// for userID, or ErrNotFound when the user has no row.
	GetNewestByUser(ctx context.Context, userID uuid.UUID) (*Subscription, error)

	// UpsertFromWebhook performs the read-modify-write inside a single transaction:
	// look up newest row; none → INSERT; exists → UPDATE tier/status/provider/
	// provider_ref/current_period_end/updated_at. Returns the resulting row.
	UpsertFromWebhook(ctx context.Context, userID uuid.UUID, tier, status, providerRef string, periodEnd *time.Time) (*Subscription, error)

	// GetQuota returns the daily_quotas row for (userID, day) or a zero-value
	// snapshot (NOT an error) when no row exists. day is a UTC calendar date.
	GetQuota(ctx context.Context, userID uuid.UUID, day time.Time) (*DailyQuota, error)

	// IncrementQuota performs the single idempotent ON CONFLICT upsert.
	IncrementQuota(ctx context.Context, userID uuid.UUID, day time.Time, isSuperlike bool) error
}

type PGRepository struct{ db *gorm.DB }

func NewPGRepository(db *gorm.DB) *PGRepository { return &PGRepository{db: db} }

var _ Repository = (*PGRepository)(nil)
```

**Method behavior:**

- `GetNewestByUser`: `r.db.WithContext(ctx).Where("user_id = ?", userID).Order("started_at DESC").First(&sub)`. `errors.Is(err, gorm.ErrRecordNotFound)` → `nil, ErrNotFound`; other error → `nil, fmt.Errorf("getting newest subscription: %w", err)`.
- `GetQuota`: query `daily_quotas` by `WHERE user_id = ? AND day = ?` with `day` truncated to the UTC calendar date (see UTC helper below). `gorm.ErrRecordNotFound` → return `&DailyQuota{UserID:userID, Day:<utcDay>, SwipesUsed:0, SuperlikesUsed:0}, nil` (zero-value, NOT an error — implicit fresh day). Other error → wrapped error.
- `IncrementQuota`: **raw-SQL upsert mirroring chat `repository.go:162-177` (`r.db.WithContext(ctx).Exec(sql, args...)`, NOT `clause.OnConflict`):**

  ```sql
  INSERT INTO daily_quotas (user_id, day, swipes_used, superlikes_used)
  VALUES (?, ?, 1, ?)
  ON CONFLICT (user_id, day) DO UPDATE
    SET swipes_used = daily_quotas.swipes_used + 1,
        superlikes_used = daily_quotas.superlikes_used + EXCLUDED.superlikes_used
  ```

  Args: `userID`, `utcDay` (a `time.Time` at UTC midnight, or pass the `time.Time` and let pgx bind to `DATE` — design says `day` is a `DATE`; bind the UTC-midnight `time.Time`), `superFlag` where `superFlag = 1` if `isSuperlike` else `0`. `swipes_used` increments by 1 on every call (every swipe action counts); `superlikes_used` increments by `superFlag`. Wrap error `fmt.Errorf("incrementing quota: %w", err)`.

  > Note for @forge: `EXCLUDED.superlikes_used` equals the inserted `?` (the `superFlag`); using `EXCLUDED` keeps the conflicting `?` count to one bind reuse. Either `EXCLUDED.superlikes_used` or a second `?` bound to `superFlag` is acceptable — match whichever reads cleanest against the chat precedent (chat uses positional `?`; prefer positional `?` for consistency: `superlikes_used = daily_quotas.superlikes_used + ?` with `superFlag` bound twice).

- `UpsertFromWebhook`: `r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error { … })` (mirror `chat repository.go:132-144`):
  1. `tx.Where("user_id = ?", userID).Order("started_at DESC").First(&existing)`.
  2. `errors.Is(err, gorm.ErrRecordNotFound)` → build a new `Subscription{ID: uuid.New(), UserID, Tier:tier, Status:status, StartedAt: time.Now(), CurrentPeriodEnd: periodEnd, Provider: ptr("mock"), ProviderRef: ptrOrNil(providerRef), CreatedAt: now, UpdatedAt: now}` → `tx.Create(&sub)`.
  3. else (row exists) → set `existing.Tier=tier; existing.Status=status; existing.Provider=ptr("mock"); existing.ProviderRef=ptrOrNil(providerRef); existing.CurrentPeriodEnd=periodEnd; existing.UpdatedAt=time.Now()` → `tx.Save(&existing)` (or `tx.Model(&existing).Updates(map[string]any{…})` — prefer explicit `Updates` map so a nil `periodEnd` reliably writes NULL; GORM `Save` of a struct with a nil pointer also writes NULL, either is acceptable — pick the one matching the codebase's update precedent: chat uses `tx.Model(...).Update(col, val)`; use `tx.Model(&existing).Updates(...)` here).
  4. Other DB error → return wrapped error (rolls back txn). FK violation on INSERT (unknown user) bubbles as a generic error → 500 at handler (acceptable per design §Stub contracts; explicit 404 NOT required).
  5. Return the resulting `*Subscription`.
  - Idempotency: replaying the same webhook body updates the same newest row to the same `(tier,status,provider_ref,period_end)` — convergent, no counter, no append, no 409. No processed-event ledger (design-accepted for a stub).

**Helpers (unexported, repository.go or service.go):**
- `utcDay(t time.Time) time.Time` → `time.Date(t.Year(), t.Month(), t.Day(), 0,0,0,0, time.UTC)` — matches discovery's existing UTC window logic at `internal/discovery/repository.go:80`. Used by both `GetQuota` and `IncrementQuota` so check and increment agree on the day key.
- `ptr(s string) *string` / `ptrOrNil(s string) *string` (`""`→nil).

**Acceptance:** `var _ Repository = (*PGRepository)(nil)` compiles; `GetQuota` returns zeros (no error) when no row; `IncrementQuota` is idempotent in shape (re-running adds exactly +1 swipe / +superFlag per call — it is a counter, not a set; "idempotent" here means safe-to-retry-on-conflict via ON CONFLICT, the design's stated semantics); `UpsertFromWebhook` inserts when no row, updates the newest row otherwise, atomic; `gorm.ErrRecordNotFound`→`ErrNotFound` only on `GetNewestByUser`.

---

### CREATE — File 4: `internal/subscription/service.go`

**Path:** `/home/sahilpervez/Desktop/work/pairly-fit-backend/internal/subscription/service.go`
**Package:** `subscription`

**Responsibilities:** business logic — tier resolution, quota snapshot/increment/check, checkout/webhook orchestration, signature validation. No shared interface (`var _` not required — design §File layout).

**Contracts:**

```go
type Service struct {
	repo Repository
	cfg  *config.Config
	log  *slog.Logger
}

func NewService(repo Repository, cfg *config.Config, log *slog.Logger) *Service {
	return &Service{repo: repo, cfg: cfg, log: log}
}
```

(Constructor shape mirrors chat `NewService(repo, …, log)`; `cfg` needed for `FreeSwipesPerDay`/`FreeSuperlikesPerDay` and the webhook secret.)

**Methods:**

- `effectiveTier(ctx, userID uuid.UUID) domain.SubscriptionTier` (unexported) — design §Tier flow rules, exactly:
  1. `repo.GetNewestByUser` → on `ErrNotFound` return `domain.TierFree` (not an error).
  2. Other repo error → return `domain.TierFree` **and** propagate? — Design distinguishes: the *quota path* must propagate errors, the *premium enrichment path* is best-effort. To keep `effectiveTier` reusable, signature is `effectiveTier(ctx, userID) (domain.SubscriptionTier, error)`. Callers decide: `IsPremium` swallows the error (→ `false`); `QuotaSnapshot` propagates it.
  3. `status != "active"` (cancelled/expired) → `TierFree`.
  4. `status == "active"` AND `CurrentPeriodEnd != nil` AND `*CurrentPeriodEnd < time.Now()` → `TierFree` (lazy expiry; **do not** write the row back — no migration, no cron).
  5. else → `domain.SubscriptionTier(row.Tier)`.
- `IsPremium(ctx, userID uuid.UUID) bool` — `t, err := s.effectiveTier(ctx, userID); if err != nil { s.log.Warn("subscription tier lookup failed (best-effort)", "user_id", userID, "error", err); return false }; return t != domain.TierFree`. (Best-effort: error → not premium, never break feed/boost — design §Edge cases "Subscription lookup fails during feed/boost".)
- `GetMine(ctx, userID uuid.UUID) (SubscriptionResponse, error)` — `repo.GetNewestByUser`; on `ErrNotFound` return synthesized free `SubscriptionResponse{Tier:"free", Status:"active", StartedAt:nil, CurrentPeriodEnd:nil}` (never 404). On other error → propagate. On row → return `row.ToResponse()` but apply lazy-expiry: if `effectiveTier` would downgrade (expired/cancelled/period-elapsed), `/me` reports the **effective** tier/status — i.e. compute via the same logic so `/me` and entitlement never disagree. Recommended: `GetMine` calls `effectiveTier` and the raw row; if effective == free but row says otherwise (lazy expiry), return `Tier:"free"` with the row's `Status` (truthful: status text may still say "active" but entitlement is free — design says status is NOT auto-flipped). **@forge decision point, document inline:** report `Tier = string(effectiveTier)`, `Status = row.Status` (status text unmodified, tier reflects entitlement). This satisfies acceptance criterion 4 ("with row → exact tier/status") for the common active case and is truthful for the lazy-expiry edge.
- `Checkout(ctx, userID uuid.UUID, req CheckoutRequest) (CheckoutResponse, error)` — pure stub, **no DB write**: `sess := "mock_sess_" + uuid.New().String()`; return `CheckoutResponse{Provider:"mock", SessionID:sess, CheckoutURL:"https://pay.pairly.fit/mock/checkout/"+sess, Tier:req.Tier}`. (Tier does not change until the webhook arrives — documented Stripe-like semantics.)
- `HandleWebhook(ctx, req WebhookRequest) (WebhookResponse, error)`:
  1. **Signature check first:** `if !validSignature(req.Signature) { return WebhookResponse{}, ErrInvalidSignature }` where `validSignature` uses `crypto/subtle.ConstantTimeCompare([]byte(req.Signature), []byte(s.webhookSecret())) == 1`. (Constant-time even on a stub — design mandate. Compare against the configured secret string directly; this is a shared-secret check, NOT an HMAC over the body — design §Stub contracts: "compare the body `signature` to a fixed configured string".)
  2. Parse `userID, err := uuid.Parse(req.UserID)`; parse failure → `ErrInvalidSignature`? No — a malformed uuid is a bad request, but binding already enforced `uuid`. If it still fails, return a wrapped error → 400 path via the handler's bad-request fallback; simplest: rely on the `binding:"uuid"` tag (handler returns 400 on bind) so the service can assume a valid uuid. Still call `uuid.Parse` defensively and on error return `fmt.Errorf("invalid user_id: %w", err)` (→ 500 default; acceptable, binding already guards this).
  3. Compute `periodEnd`: design's `WebhookRequest` has no period field. For `status=="active"` set `periodEnd = nil` (open-ended; lazy-expiry only triggers when a future reconcile sets it). For `status` cancelled/expired set `periodEnd = nil` too (entitlement already drops via status branch). Net: pass `nil` for `periodEnd`. (No new request field — design's `WebhookRequest` schema is authoritative; do not add `current_period_end`.)
  4. `sub, err := s.repo.UpsertFromWebhook(ctx, userID, req.Tier, req.Status, req.ProviderRef, nil)`; error → propagate (→ 500 default, e.g. FK on unknown user).
  5. Return `WebhookResponse{Tier:sub.Tier, Status:sub.Status}`. Replays converge → same response, 200 every time.
- `webhookSecret() string` (unexported) — returns the chosen config field (see Judgment Calls): `s.cfg.FaceScan.HMACSecret`. If empty (dev env may not set `FACE_SCAN_HMAC_SECRET`), the service still compares constant-time; an empty configured secret means the webhook accepts an empty `signature` only. @forge: do NOT add a config validation/required-check (out of scope, mirrors `FaceScan.HMACSecret`'s existing optional treatment). Add a one-line comment citing the design decision.
- `QuotaSnapshot(ctx, userID uuid.UUID, day time.Time) (QuotaSnapshot, error)` — consumed by the decorator:
  1. `dq, err := s.repo.GetQuota(ctx, userID, day)` (repo applies UTC-day key); error → **propagate** (the swipe path must not silently bypass quota on a DB error — design §Edge cases).
  2. `t, err := s.effectiveTier(ctx, userID)`; on error → **propagate** (same reason — a DB hiccup must not grant accidental premium nor accidental block; propagate so discovery's `Swipe` returns the error → 500, which is safe-fail, not a silent bypass).
  3. Return `QuotaSnapshot{SwipesUsed:dq.SwipesUsed, SuperlikesUsed:dq.SuperlikesUsed, IsPremium: t != domain.TierFree}`.
- `IncrementQuota(ctx, userID uuid.UUID, day time.Time, isSuperlike bool) error` — `return s.repo.IncrementQuota(ctx, userID, day, isSuperlike)` (repo applies UTC-day key).
- `CheckQuota(ctx, userID uuid.UUID, kind string) (used, limit int, err error)` — the plan's named method, used by `/quota/today`:
  - `snap, err := s.QuotaSnapshot(ctx, userID, time.Now())`; err → propagate.
  - `kind == "swipe"` → `used = snap.SwipesUsed`, `limit = s.cfg.FreeSwipesPerDay`.
  - `kind == "superlike"` → `used = snap.SuperlikesUsed`, `limit = s.cfg.FreeSuperlikesPerDay`.
  - if `snap.IsPremium` → `limit = -1` (unlimited sentinel).
  - unknown `kind` → `0, 0, fmt.Errorf("unknown quota kind: %s", kind)` (handler maps to 400 via a sentinel or bad-request; `/quota/today` only ever passes valid kinds so this is defensive).
- `QuotaToday(ctx, userID uuid.UUID) (QuotaTodayResponse, error)` — convenience for the handler: one `QuotaSnapshot` call, build `QuotaTodayResponse` with `Day = utcDay(time.Now()).Format("2006-01-02")`, both `…Used` from the snapshot, `SwipesLimit`/`SuperlikesLimit` = cfg values or `-1` when premium, `IsPremium` from snapshot. (Avoids calling `CheckQuota` twice; single DB round trip.)

**Imports:** `context`, `crypto/subtle`, `errors`, `fmt`, `log/slog`, `time`, `github.com/google/uuid`, `github.com/pairly/fit-backend/internal/config`, `github.com/pairly/fit-backend/internal/domain`.

**Acceptance:** `effectiveTier` returns `TierFree` for: no row, status≠active, active+expired-period; returns the row tier otherwise. `IsPremium` never returns an error and is `false` on lookup failure. `QuotaSnapshot` propagates DB errors (no silent bypass). `Checkout` writes nothing. `HandleWebhook` rejects bad signature with `ErrInvalidSignature` before any DB call; valid → converges, returns the effective tier/status; replays return the same 200 body. No JWT/`auth` import; no `discovery` import.

---

### CREATE — File 5: `internal/subscription/handler.go`

**Path:** `/home/sahilpervez/Desktop/work/pairly-fit-backend/internal/subscription/handler.go`
**Package:** `subscription`

**Responsibilities:** Gin handlers, public/authed split mirroring `auth.Handler`, `getUserID(c)` copied verbatim from chat, `writeSubError` sentinel→httpx translator, swagger annotations in the chat house style.

**Contracts:**

```go
type Handler struct{ svc *Service }

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

// RegisterPublic mounts the webhook on the public (no-JWT) group.
func (h *Handler) RegisterPublic(public *gin.RouterGroup) {
	public.POST("/subscriptions/webhook", h.webhook)
}

// Register mounts the authed subscription routes.
func (h *Handler) Register(authed *gin.RouterGroup) {
	authed.GET("/subscriptions/me", h.getMine)
	authed.POST("/subscriptions/checkout", h.checkout)
	authed.GET("/subscriptions/quota/today", h.quotaToday)
}

func (h *Handler) getUserID(c *gin.Context) (uuid.UUID, error) {
	userIDStr, _ := c.Get("userID")
	userID, err := uuid.Parse(userIDStr.(string))
	if err != nil {
		return uuid.Nil, httpx.ErrUnauthorized
	}
	return userID, nil
}

func writeSubError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, ErrInvalidSignature):
		httpx.WriteError(c, httpx.ErrBadRequest) // 400 — unauthenticated webhook, 401 would mislead
	case errors.Is(err, ErrNotFound):
		httpx.WriteError(c, httpx.ErrNotFound)
	default:
		httpx.WriteError(c, err) // default → 500 (incl. FK-on-unknown-user)
	}
}
```

**Handlers (all mirror chat handler structure: getUserID → parse → bind → validate → svc → write):**

- `getMine` (GET `/subscriptions/me`, authed): `getUserID` → `svc.GetMine` → `httpx.OK(c, resp)`. Bad/missing JWT → 401 (handled by `RequireAuth` before reaching here; `getUserID` failure → `httpx.WriteError(c, httpx.ErrUnauthorized)`). Never 404 (no row → synthesized free).
- `checkout` (POST `/subscriptions/checkout`, authed): `getUserID` → `c.ShouldBindJSON(&CheckoutRequest)` (bind error → `httpx.BadRequest`) → `validator.Validate(req)` (error → `httpx.ValidationError`, 422 — this is where `tier:"free"`/missing fails `oneof=plus gold`) → `svc.Checkout` → `httpx.Created(c, resp)` (201).
- `quotaToday` (GET `/subscriptions/quota/today`, authed): `getUserID` → `svc.QuotaToday` → `httpx.OK(c, resp)`. Reflects real-swipe increments (decorator writes the same `daily_quotas` row).
- `webhook` (POST `/subscriptions/webhook`, **public, NO RequireAuth**): `c.ShouldBindJSON(&WebhookRequest)` (bind/validator-tag failure → `httpx.BadRequest`, 400) → `svc.HandleWebhook(ctx, req)`; on error → `writeSubError` (`ErrInvalidSignature` → 400 `bad_request`; FK/other → 500) → success `httpx.OK(c, resp)` (200 on every successful apply incl. replay; **not** 201, **never** 409). No `getUserID` call — there is no authenticated principal.
  - @forge: webhook bind validation uses `c.ShouldBindJSON` only (the `binding:` tags) consistent with chat; if you also run `validator.Validate`, keep failures on the 400/422 path — but the signature check inside the service is the security gate and must run regardless and yield 400 via `ErrInvalidSignature`.

**Swagger annotations:** one block per handler in the exact chat style (`internal/chat/handler.go:52-60`): `@Summary`, `@Description`, `@Tags subscription`, `@Accept/@Produce json`, `@Security BearerAuth` (omit `@Security` on `webhook` — it is public), `@Param`/`@Success`/`@Failure`, `@Router /subscriptions/... [get|post]`. Webhook documents `@Success 200`, `@Failure 400`. checkout documents `@Success 201`, `@Failure 422`.

**Imports:** `errors`, `github.com/gin-gonic/gin`, `github.com/google/uuid`, `github.com/pairly/fit-backend/internal/platform/httpx`, `github.com/pairly/fit-backend/internal/platform/validator`.

**Acceptance:** webhook reachable with **no `Authorization` header** (returns non-401: 400 on bad sig, 200 on valid); bad signature → 400 `bad_request` (not 401); valid → 200, tier flips; replay → 200 idempotent; `checkout {tier:"free"}` → 422; `/me` no row → free (no 404); all four routes registered (3 authed + 1 public); swagger blocks present and webhook has no `@Security`.

---

### MODIFY — File 6: `cmd/api/main.go`

**Path:** `/home/sahilpervez/Desktop/work/pairly-fit-backend/cmd/api/main.go`
All edits additive; discovery source untouched; `discovery.NewService` arity unchanged.

**Edit 6.1 — import (alpha order in the internal block, after `subscription` would sort after `server`/`storage`/`supabase`? No — `subscription` sorts before `supabase` and after `storage`).**
The internal import block (L36-56) is alpha-sorted. Insert `"github.com/pairly/fit-backend/internal/subscription"` between `"github.com/pairly/fit-backend/internal/storage"` (L53) and `"github.com/pairly/fit-backend/internal/supabase"` (L54).
> @forge: verify ordering with the existing block — `storage` < `subscription` < `supabase` < `upgrade` < `user`. Place accordingly so `gofmt`/`go vet` stay clean.

**Edit 6.2 — subscription repository (Repositories block, after L110).**
After `chatRepo := chat.NewPGRepository(database)` (L110) add:
```go
subscriptionRepo := subscription.NewPGRepository(database)
```

**Edit 6.3 — subscription service (Services block).**
The `discoveryUserAdapter` is constructed at L113 *before* services. The decorator and the enriched user adapter both need `*subscription.Service`, which needs `subscriptionRepo` + `cfg` + `slogger`. Reorder minimally:
1. Construct `subscriptionSvc` early in the Services block, **before** L128's `discovery.NewService`:
   ```go
   subscriptionSvc := subscription.NewService(subscriptionRepo, cfg, slogger)
   ```
   Place it just above the `discoverySvc := discovery.NewService(...)` line (currently L128) so it is in scope for both the decorator and the user-adapter enrichment.
2. The existing `discoveryUsers := &discoveryUserAdapter{inner: userRepo}` at L113 must gain `sub: subscriptionSvc`. Since `subscriptionSvc` is constructed in the Services block (after L113), **move the `discoveryUsers` construction down** to just after `subscriptionSvc` (and before `discovery.NewService`), or add the `sub` field via the struct literal at its new position. Net: `discoveryUsers := &discoveryUserAdapter{inner: userRepo, sub: subscriptionSvc}` placed after `subscriptionSvc`. (Other adapters at L114-118 are unaffected; only `discoveryUsers` moves.)

**Edit 6.4 — `discoveryUserAdapter` gains the subscription dep + truthful `IsPremium` (definition at L243-269).**
Change the struct definition:
```go
// discoveryUserAdapter satisfies discovery.UserRepository by projecting a
// user.Profile into the minimal discovery.UserProfile shape. It also enriches
// IsPremium from the live subscription tier (best-effort: a subscription
// lookup failure must not break the feed — IsPremium stays false).
type discoveryUserAdapter struct {
	inner *user.PGRepository
	sub   *subscription.Service
}
```
In `FindUserByID`, after the `up` struct is built and before `return up, nil` (currently L268), add:
```go
up.IsPremium = a.sub.IsPremium(ctx, id) // best-effort; IsPremium swallows lookup errors → false
```
(`subscription.Service.IsPremium` already swallows errors internally — no extra error handling here. This makes `discovery.ActivateBoost`'s `if !viewer.IsPremium` and the `Swipe` premium-skip truthful with **zero discovery code change**.)

**Edit 6.5 — `discoveryQuotaAdapter` decorator (new type, place with the other adapter definitions near L240, e.g. directly after `discoveryUserAdapter`).**
```go
// discoveryQuotaAdapter decorates *discovery.PGRepository: it promotes the 8
// non-quota methods unchanged and overrides only GetDailyQuota / IncrementSwipes
// to delegate to *subscription.Service, which now OWNS daily_quotas.
//
// discovery.PGRepository's swipes-derived GetDailyQuota / no-op IncrementSwipes
// (internal/discovery/repository.go:79-111) are intentionally bypassed here and
// are no-longer-reached but retained for compile-time interface satisfaction
// (minimal-blast-radius mandate — do not delete them).
type discoveryQuotaAdapter struct {
	*discovery.PGRepository
	sub *subscription.Service
}

func (a *discoveryQuotaAdapter) GetDailyQuota(
	ctx context.Context, userID uuid.UUID, day time.Time,
) (*discovery.DailyQuota, error) {
	q, err := a.sub.QuotaSnapshot(ctx, userID, day)
	if err != nil {
		return nil, err // propagate: a swipe must not silently bypass quota
	}
	return &discovery.DailyQuota{
		Swipes:     q.SwipesUsed,
		Superlikes: q.SuperlikesUsed,
		IsPremium:  q.IsPremium,
	}, nil
}

func (a *discoveryQuotaAdapter) IncrementSwipes(
	ctx context.Context, userID uuid.UUID, day time.Time, isSuperlike bool,
) error {
	return a.sub.IncrementQuota(ctx, userID, day, isSuperlike)
}
```
> @forge: before writing, grep `type DailyQuota struct` in `internal/discovery/` and confirm the field names are exactly `Swipes`, `Superlikes`, `IsPremium` (the design and discovery `service.go:159-167` indicate these). If a field name differs, match the actual struct — the adapter must construct discovery's real `DailyQuota`. The two override signatures must byte-for-byte match `internal/discovery/repository.go:16-17`.

**Edit 6.6 — substitute the decorator at the single `discovery.NewService` call site (L128).**
Change L128 from:
```go
discoverySvc := discovery.NewService(discoveryRepo, discoveryUsers, matchNotifier, cfg)
```
to:
```go
discoverySvc := discovery.NewService(
	&discoveryQuotaAdapter{PGRepository: discoveryRepo, sub: subscriptionSvc},
	discoveryUsers, matchNotifier, cfg,
)
```
Arity unchanged (4 args); `discoveryRepo` is now wrapped. `discovery.NewService` source untouched. Ordering requirement: `subscriptionSvc` (Edit 6.3) and `discoveryUsers` (Edit 6.3) must both be constructed above this line.

**Edit 6.7 — subscription handler (Handlers block, after L144).**
After `chatH := chat.NewHandler(chatSvc)` (L144) add:
```go
subscriptionH := subscription.NewHandler(subscriptionSvc)
```

**Edit 6.8 — `wireRoutes` call (L154).**
Append `subscriptionH` to the call:
```go
wireRoutes(rg, jwt, authH, userH, discoveryH, matchH, eventH, qrH, upgradeH, coachH, moderationH, notificationH, chatH, subscriptionH)
```

**Edit 6.9 — `wireRoutes` signature (L181-195).**
Add the parameter (after `chatH *chat.Handler`):
```go
	chatH *chat.Handler,
	subscriptionH *subscription.Handler,
) {
```

**Edit 6.10 — mounts inside `wireRoutes`.**
- Public webhook — after `authH.RegisterPublic(authPublic)` (L198):
  ```go
  subscriptionH.RegisterPublic(authPublic)
  ```
  (Reuses the existing `authPublic` group built at L197 with `middleware.AuthRateLimit()` — no new middleware, no `RequireAuth`.)
- Authed routes — after `chatH.Register(authed)` (L213):
  ```go
  subscriptionH.Register(authed)
  ```

**Acceptance (File 6):** `go build ./...` & `go vet ./...` exit 0; `discovery.NewService` still 4 args; discovery package files unmodified (`git`-less, so @forge must not touch any `internal/discovery/*`); webhook on `authPublic` only (never added to `authed`); `discoveryUserAdapter.IsPremium` set from `subscriptionSvc`; decorator substituted exactly once at L128; import block `gofmt`-clean.

---

## @forge implementation order

Each step ends with `go build ./... && go vet ./...` → **exit 0** before proceeding. The subscription package compiles standalone while unwired (zero risk); `main.go` wiring is last.

1. **File 1 `model.go`** — structs, `TableName()`, sentinels, `ToResponse()`. Build/vet (package compiles alone; an unused-but-exported type is fine, but ensure no unused *imports* — drop `domain` here if unreferenced).
2. **File 2 `dto.go`** — DTOs + tags. Build/vet.
3. **File 3 `repository.go`** — `Repository` iface, `PGRepository`, `var _` check, the 4 methods, UTC helper, ptr helpers. Build/vet (compile check forces the iface/impl to match).
4. **File 4 `service.go`** — `Service`, `NewService`, `effectiveTier`, `IsPremium`, `GetMine`, `Checkout`, `HandleWebhook`, `QuotaSnapshot`, `IncrementQuota`, `CheckQuota`, `QuotaToday`, `webhookSecret`. Build/vet.
5. **File 5 `handler.go`** — `Handler`, `NewHandler`, `RegisterPublic`, `Register`, `getUserID`, `writeSubError`, 4 handlers, swagger. Build/vet. (Package is now complete and compiles; still unwired = zero blast radius.)
6. **File 6 `main.go` edits 6.1→6.10 in order.** Do 6.1-6.3 (import, repo, svc + adapter reorder), then 6.4-6.5 (adapter enrichment + decorator type), then 6.6 (substitution), then 6.7-6.10 (handler, wireRoutes). **Before 6.5**: grep `type DailyQuota struct` in `internal/discovery/` and confirm field names. Build/vet after 6.10 (one final gate; intermediate states may not compile because the decorator/substitution are interdependent — that is expected; the gate is the end-of-File-6 exit 0).
   - Do **not** modify any `internal/discovery/*` file. Do **not** add a config field or env var. Do **not** add an httpx 402 helper. Do **not** fix pre-existing bugs #1/#2/#5/#6.

---

## @trace docker smoke checklist (API-native; psql only as last-resort fixture)

Run against the live container (`docker compose up -d --wait --wait-timeout 150`; recipe in `memory/phase4_resume.md`). Auth envelope: `{"data":{access_token,…}}`. The webhook mock secret = value of `FACE_SCAN_HMAC_SECRET` in `.env` (may be empty — if empty, a valid signature is the empty string `""`; @trace: read `.env` to get the exact value to send as `signature`).

1. **Build/vet gate:** `go build ./...` && `go vet ./...` → exit 0.
2. **Public webhook reachable w/o JWT:** `POST /api/v1/subscriptions/webhook` with **no** `Authorization` header, deliberately wrong `signature` → expect **400** (not 401). Proves public mount.
3. **Webhook bad signature:** valid body, wrong `signature` → 400 `bad_request`.
4. Signup user A; capture access token. `GET /api/v1/subscriptions/me` → free synthesized (`tier:"free"`, `status:"active"`, no 404, `started_at` absent/null).
5. `GET /api/v1/subscriptions/quota/today` → `swipes_used:0`, `superlikes_used:0`, `swipes_limit` = `FREE_SWIPES_PER_DAY` (default 20), `is_premium:false`.
6. **Free quota block:** swipe via `POST /api/v1/discovery/swipe` against fresh distinct targets (use 4.2b match path; **avoid self-swipe** = open bug #6) `FREE_SWIPES_PER_DAY` times; confirm `quota/today.swipes_used` increments each time. The next swipe → **rejected** (non-2xx). Record the exact status (= discovery's existing `ErrQuotaExceeded` mapping → today HTTP 500 `internal_error` via the `default` branch; **do not assert 402** — design decision, unchanged).
7. **Webhook upgrade:** `POST /api/v1/subscriptions/webhook` (correct mock `signature` from `.env`) `{user_id:A, tier:"gold", status:"active"}` → 200 `{data:{tier:"gold",status:"active"}}`. `GET /subscriptions/me` → `tier:"gold"`.
8. **Quota lifted same session:** reuse A's **original** token (do NOT re-login — proves live lookup, not JWT claim). Swipe again (fresh target) → **succeeds** (premium unlimited). `quota/today` → `is_premium:true`, `swipes_limit:-1`.
9. **Webhook replay:** repeat step 7 body verbatim → 200 same `{tier:"gold",status:"active"}`; `/me` still `gold` (idempotent, no 409). Optional psql sanity: `SELECT count(*) FROM subscriptions WHERE user_id='<A>'` → exactly 1 (convergent, no append).
10. **Downgrade mid-day:** webhook `{user_id:A, tier:"free", status:"cancelled"}` → 200; `/me` → `tier:"free"`; next swipe → blocked again (accumulated `daily_quotas` now applies under free ceiling). Confirms lazy/live entitlement + no row mutation of counts.
11. **Checkout stub:** `POST /subscriptions/checkout {tier:"gold"}` → 201 `{data:{provider:"mock",session_id:"mock_sess_…",checkout_url:"https://pay.pairly.fit/mock/checkout/…",tier:"gold"}}`; confirm `/me` tier **unchanged** (checkout ≠ activation). `{tier:"free"}` → 422 `validation_error`. Missing body → 400.
12. **Boost premium gate:** fresh free user B → `POST /api/v1/discovery/boost` → premium-required path (current `ErrPremiumRequired` mapping). Webhook B→gold (correct sig); retry boost → succeeds. Proves `discoveryUserAdapter.IsPremium` is now truthful.
13. **Regression sweep — 9 domains + 4.1 + 4.2 + 4.2b:** `GET /events`, `GET /matches`, `GET /conversations`, `GET /notifications` → 200; `POST /push-tokens` → 201; fresh users D/E swipe→match→`POST /conversations/:id/messages` end-to-end (no psql) → 201 and recipient sees it (4.2b); profile-less user feed `GET /discovery/feed` → 200 `{data:[]}`. No new 500s beyond documented pre-existing #1/#2 (upgrade endpoints) and #6 (self-swipe) and the documented step-6 `ErrQuotaExceeded`→500 mapping.
14. **Hygiene:** no panics; structured slog only; clean `docker compose down` preserving `pg_data`.

---

## Acceptance criteria (rollup — design §Acceptance 1-11)

1. `go build ./...` / `go vet ./...` exit 0 throughout.
2. Exactly 5 files in `internal/subscription/` (chat pattern); no new migration; no new third-party dependency (`crypto/subtle` is stdlib).
3. discovery package source unchanged; `discovery.NewService` arity unchanged; 9 Phase-3 + notification + chat + 4.2b unbroken.
4. `GET /subscriptions/me` (authed): no row → synthesized free; with row → effective tier/status; bad/missing JWT → 401.
5. `GET /subscriptions/quota/today` (authed): used counts + limits; premium → `-1` sentinel; reflects real-swipe increments.
6. `POST /subscriptions/checkout` (authed): valid tier → 201 mock session, no tier change; `free`/missing → 422.
7. `POST /subscriptions/webhook` (public, no JWT): reachable w/o `Authorization`; bad sig → 400; valid → 200 + tier flips; replay → 200 idempotent no-op.
8. Free user blocked after `FreeSwipesPerDay` swipes (non-2xx via discovery's existing `ErrQuotaExceeded` mapping — unchanged).
9. Webhook → gold → quota lifted in the same session (live lookup, not JWT).
10. Boost premium-gated by real tier (`discoveryUserAdapter.IsPremium` truthful).
11. Pre-existing bugs #1/#2/#5/#6 untouched.

---

## Risks / open questions

- **`discovery.DailyQuota` field names:** the design and `discovery/service.go:159-167` indicate `Swipes`/`Superlikes`/`IsPremium`. The struct definition was not in the files read for this spec (it lives somewhere in `internal/discovery/`, likely a `model.go`/`types.go`). **@forge must grep `type DailyQuota struct` in `internal/discovery/` before Edit 6.5** and construct the real struct. This is the one signature the spec could not pin to an exact line; the design asserts the three fields and discovery's `Swipe` reader confirms the access pattern, so risk is low but verify-before-write.
- **main.go construction-order coupling:** `subscriptionSvc` must be in scope before both the `discoveryUserAdapter` literal (now needs `sub:`) and the `discovery.NewService` call (L128). The spec moves `discoveryUsers` construction down into the Services block. @forge must keep all other adapters (L114-118) and the rest of the ordering intact — only `discoveryUsers` relocates and `subscriptionSvc` is inserted above L128. Intermediate compile failures across edits 6.1-6.6 are expected; the build/vet gate is end-of-File-6.
- **Webhook secret empty in dev:** `.env` may not set `FACE_SCAN_HMAC_SECRET`. Then the mock secret is `""` and a valid `signature` is the empty string. This is acceptable for a stub (constant-time compare still runs) and matches the design's "compare to a fixed configured string". @trace must read `.env` to send the exact expected `signature`. Not a defect; documented.
- **`/me` lazy-expiry reporting:** spec decides `/me` reports `Tier=string(effectiveTier)`, `Status=row.Status` (status text unmodified — design says status is not auto-flipped). For the common active case this is exact tier/status (criterion 4). The edge (active row, elapsed period) reports `tier:"free"` with `status:"active"` — truthful for entitlement, slightly surprising for a reader; documented inline in `GetMine`. @trace step 10 exercises the cancelled path (status text *does* change there); the active+elapsed-period edge has no smoke step (no API to set a past `current_period_end` — design says no migration/field; acceptable, covered by `effectiveTier` logic).
- **Quota-exceeded HTTP status:** stays whatever discovery currently maps `ErrQuotaExceeded` to (today: 500 `internal_error` via httpx `default`). Not a 4.3 regression; design decision. Add only a one-line non-binding comment near the decorator referencing the future-cleanup recommendation (do NOT touch httpx or discovery's error contract).

---

## Handoff to @forge

Implement Files 1-5 in order (each gated `go build ./... && go vet ./...` exit 0 — the package compiles standalone, zero risk while unwired), then File 6 edits 6.1-6.10 in order with the single end-of-File-6 build/vet gate. Hard constraints:

- Mirror chat's 5-file idioms verbatim: `getUserID(c)` (`chat/handler.go:28-35`), sentinel→httpx translator (`writeSubError`), raw-SQL `Exec(... ON CONFLICT ...)` upsert (`chat/repository.go:162-177`, NOT `clause.OnConflict`), `db.Transaction` (`chat/repository.go:132-144`), `var _ Repository = (*PGRepository)(nil)`, swagger block style (`chat/handler.go:52-60`).
- `discovery` package source = **0 lines changed**. `discovery.NewService` = **4 args, unchanged**. The two decorator overrides must byte-for-byte match `internal/discovery/repository.go:16-17`.
- Webhook secret = `cfg.FaceScan.HMACSecret`; constant-time compare via `crypto/subtle.ConstantTimeCompare`; no new config field/env; no required-check.
- Webhook on `authPublic` only (never `authed`); bad sig → 400; convergent idempotent upsert in a txn → 200 always.
- No new migration, no new third-party dep, no 402 helper, no unit tests (verification = @trace docker+curl). Do not fix bugs #1/#2/#5/#6. Do not regress the 9 Phase-3 domains / notification / chat / 4.2b.
