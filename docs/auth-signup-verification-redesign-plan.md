# Auth Signup & Verification Redesign — Implementation Plan

**Date:** 2026-06-16
**Status:** Ready for implementation
**Source of truth:** `docs/auth-signup-verification-redesign-design.md`
**Plan author:** Quill

---

## Overview

Seven ordered steps, each self-contained and testable before the next starts.
Steps 1–2 (migrations + config) must land first because all later code depends on the new columns and the `OTP_RESEND_COOLDOWN` field. Steps 3–6 (DTOs, repository, service, handler) can be code-reviewed in parallel but must merge in that order. Step 7 (tests) can be authored during step 3 and run after step 6.

---

## Step 1 — Migrations

### 1a. `migrations/000017_email_otp_verify_token.up.sql`

```sql
ALTER TABLE email_otps
  ADD COLUMN verify_token_hash TEXT NOT NULL DEFAULT '';
```

### `migrations/000017_email_otp_verify_token.down.sql`

```sql
ALTER TABLE email_otps DROP COLUMN IF EXISTS verify_token_hash;
```

### 1b. `migrations/000018_users_phone_breakdown.up.sql`

```sql
ALTER TABLE users
  ADD COLUMN phone_country_code TEXT,
  ADD COLUMN phone_national     TEXT;
-- NOTE: existing `phone` column already holds full E.164. No backfill needed
-- for existing rows; new phone signups will write all three columns.
```

### `migrations/000018_users_phone_breakdown.down.sql`

```sql
ALTER TABLE users
  DROP COLUMN IF EXISTS phone_country_code,
  DROP COLUMN IF EXISTS phone_national;
```

**Files touched:** `migrations/000017_*`, `migrations/000018_*` (4 new files)

**Acceptance criteria:**
- `make migrate-up` runs both migrations without error on a clean dev DB.
- `make migrate-down` rolls back both cleanly.
- `\d email_otps` shows `verify_token_hash TEXT NOT NULL DEFAULT ''`.
- `\d users` shows `phone_country_code TEXT` and `phone_national TEXT`, both nullable.

**Sequencing note:** These migrations must be applied before any code that references the new columns is deployed. In development, `docker compose up` with auto-migrate will pick them up automatically.

---

## Step 2 — Config

**File touched:** `internal/config/config.go`

### Changes

**In the `OTP` struct** — add `ResendCooldown time.Duration`.

```go
OTP struct {
    Length          int
    TTL             time.Duration
    MaxAttempts     int
    ResendCooldown  time.Duration  // NEW
}
```

**In `Load()`** — change the `OTP_TTL` default from `"10m"` to `"3m"`, and add `ResendCooldown` parsing immediately after `MaxAttempts`:

```go
// existing line — change default only:
otpTTL, err := time.ParseDuration(getEnv("OTP_TTL", "3m"))

// add after cfg.OTP.MaxAttempts = ...:
resendCooldown, err := time.ParseDuration(getEnv("OTP_RESEND_COOLDOWN", "30s"))
if err != nil {
    return nil, fmt.Errorf("invalid OTP_RESEND_COOLDOWN: %w", err)
}
cfg.OTP.ResendCooldown = resendCooldown
```

**Acceptance criteria:**
- `cfg.OTP.TTL` defaults to 3 minutes when `OTP_TTL` is unset.
- `cfg.OTP.ResendCooldown` defaults to 30 seconds when `OTP_RESEND_COOLDOWN` is unset.
- Both are overridable via environment variables in `.env`.
- `go build ./...` compiles cleanly.

---

## Step 3 — DTOs

**File touched:** `internal/auth/dto.go`

### 3a. Add `verify_token_hash` to `EmailOTP`

```go
type EmailOTP struct {
    ID              uuid.UUID  `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
    UserID          uuid.UUID  `gorm:"column:user_id;not null"`
    CodeHash        string     `gorm:"column:code_hash;not null"`
    VerifyTokenHash string     `gorm:"column:verify_token_hash;not null;default:''"`  // NEW
    ExpiresAt       time.Time  `gorm:"column:expires_at;not null"`
    ConsumedAt      *time.Time `gorm:"column:consumed_at"`
    Attempts        int        `gorm:"column:attempts;not null;default:0"`
    CreatedAt       time.Time  `gorm:"column:created_at;not null;default:now()"`
}
```

### 3b. Add `phone_country_code` / `phone_national` to `User`

```go
type User struct {
    // ... existing fields unchanged ...
    PhoneCountryCode *string    `gorm:"column:phone_country_code"`  // NEW
    PhoneNational    *string    `gorm:"column:phone_national"`       // NEW
}
```

### 3c. Rewrite `UserResponse`

Replace the existing struct. All pointer fields serialize as `null` in JSON when nil (use `omitempty`-free pointers so the fields are always present but null-valued for the app to read):

```go
type UserResponse struct {
    ID                  uuid.UUID `json:"id"`
    Role                string    `json:"role"`
    VerifiedGender      string    `json:"verified_gender"`
    IsPremium           bool      `json:"is_premium"`
    CreatedAt           time.Time `json:"created_at"`
    OnboardingCompleted bool      `json:"onboarding_completed"`   // NEW — read from profiles JOIN
    Email               *string   `json:"email"`                  // changed to pointer (null for phone-only)
    Phone               *string   `json:"phone"`                  // changed to pointer (null for email-only)
    CountryCode         *string   `json:"country_code"`           // NEW
    PhoneNumber         *string   `json:"phone_number"`           // NEW
}
```

Update `User.ToResponse()` to accept a boolean `onboardingDone` parameter (or use a separate helper) — see §Step 5 for the repository join that supplies it:

```go
func (u *User) ToResponse(onboardingDone bool) *UserResponse {
    return &UserResponse{
        ID:                  u.ID,
        Role:                u.Role,
        VerifiedGender:      u.VerifiedGender,
        IsPremium:           u.Role == string(domain.RoleAdmin) || ...,
        CreatedAt:           u.CreatedAt,
        OnboardingCompleted: onboardingDone,
        Email:               u.Email,
        Phone:               u.Phone,
        CountryCode:         u.PhoneCountryCode,
        PhoneNumber:         u.PhoneNational,
    }
}
```

### 3d. Update `AuthResponse`

```go
type AuthResponse struct {
    AuthMode               string        `json:"auth_mode"`                 // NEW: "signup" | "signin"
    AccessToken            string        `json:"access_token"`
    RefreshToken           string        `json:"refresh_token"`
    ExpiresIn              int64         `json:"expires_in"`
    SupabaseToken          string        `json:"supabase_token"`
    SupabaseTokenExpiresIn int64         `json:"supabase_token_expires_in"`
    User                   *UserResponse `json:"user"`
}
```

### 3e. New `SignUpResponse`

```go
// SignUpResponse is returned by POST /auth/signup (no app tokens yet).
type SignUpResponse struct {
    VerificationToken string `json:"verification_token"`
    ExpiresIn         int    `json:"expires_in"`  // seconds (same as OTP TTL)
    Email             string `json:"email"`
}
```

### 3f. New `VerifyEmailRequest`

```go
type VerifyEmailRequest struct {
    VerificationToken string `json:"verification_token" validate:"required"`
    Code              string `json:"code" validate:"required"`
}
```

### 3g. New `ResendOTPRequest`

```go
type ResendOTPRequest struct {
    VerificationToken string `json:"verification_token" validate:"required"`
}
```

### 3h. Update `PhoneFirebaseRequest`

```go
type PhoneFirebaseRequest struct {
    IDToken     string `json:"id_token"     validate:"required"`
    CountryCode string `json:"country_code" validate:"required"`  // NEW e.g. "+1"
    PhoneNumber string `json:"phone_number" validate:"required"`  // NEW e.g. "4155552671"
}
```

### 3i. Remove `RequestEmailOTPRequest` and `VerifyEmailOTPRequest`

These structs are replaced by `VerifyEmailRequest` and `ResendOTPRequest`. Delete them to prevent stale references.

### 3j. New `UnverifiedLoginData` (for the 403 response body)

The `httpx` package's `errorEnvelope` only carries an `error` key. The spec requires:
```json
{ "error": {...}, "data": { "verification_token": "...", "expires_in": 180 } }
```
Add a combined envelope type in `internal/auth/dto.go` (package-local, not in httpx):

```go
// unverifiedEnvelope is the combined error+data shape for the 403 unverified-login response.
// httpx only provides pure error or pure data envelopes; this bridges the gap.
type unverifiedEnvelope struct {
    Error httpx.AppError       `json:"error"`
    Data  *UnverifiedLoginData `json:"data"`
}

// UnverifiedLoginData is the data payload in a 403 unverified-login response.
type UnverifiedLoginData struct {
    VerificationToken string `json:"verification_token"`
    ExpiresIn         int    `json:"expires_in"`
}
```

**Acceptance criteria:**
- `go build ./internal/auth/...` compiles with all new struct fields.
- `User.ToResponse(false)` returns a `UserResponse` with all new fields zero-valued / nil.
- `AuthResponse` JSON includes `"auth_mode"`.
- The handler layer compiles without importing `httpx.AppError` directly (it already imports it via `writeAuthError`).

---

## Step 4 — Repository

**File touched:** `internal/auth/repository.go`

### 4a. Extend `AuthRepository` interface

Add two methods:

```go
// FindActiveEmailOTPByToken returns the active (unconsumed, non-expired) OTP
// whose verify_token_hash matches the given hash.
FindActiveEmailOTPByToken(ctx context.Context, tokenHash string) (*EmailOTP, error)

// UpdateUserPhoneFields writes phone, phone_country_code, and phone_national atomically.
UpdateUserPhoneFields(ctx context.Context, userID uuid.UUID, e164, countryCode, national string) error
```

### 4b. Implement `FindActiveEmailOTPByToken` on `PGRepository`

```go
func (r *PGRepository) FindActiveEmailOTPByToken(ctx context.Context, tokenHash string) (*EmailOTP, error) {
    var otp EmailOTP
    if err := r.db.WithContext(ctx).
        Where("verify_token_hash = ? AND consumed_at IS NULL", tokenHash).
        Order("created_at DESC").
        First(&otp).Error; err != nil {
        if errors.Is(err, gorm.ErrRecordNotFound) {
            return nil, ErrNotFound
        }
        return nil, fmt.Errorf("finding otp by token: %w", err)
    }
    return &otp, nil
}
```

### 4c. Implement `UpdateUserPhoneFields` on `PGRepository`

```go
func (r *PGRepository) UpdateUserPhoneFields(ctx context.Context, userID uuid.UUID, e164, countryCode, national string) error {
    if err := r.db.WithContext(ctx).
        Model(&User{}).
        Where("id = ?", userID).
        Updates(map[string]any{
            "phone":              e164,
            "phone_country_code": countryCode,
            "phone_national":     national,
            "phone_verified":     true,
            "phone_verified_at":  gorm.Expr("NOW()"),
        }).Error; err != nil {
        return fmt.Errorf("updating phone fields: %w", err)
    }
    return nil
}
```

### 4d. `onboarding_completed` cross-domain join

`onboarding_completed` lives in the `profiles` table (`internal/user/model.go`), which the `auth` package cannot import without a cycle. The minimum viable approach: add a raw query helper to `AuthRepository` that does a single `LEFT JOIN profiles` to get the flag alongside the user.

Add to the interface:

```go
// FindUserWithOnboarding returns the user and whether their profile has onboarding_completed = true.
// Returns (user, false, nil) when no profile row exists yet.
FindUserWithOnboarding(ctx context.Context, userID uuid.UUID) (*User, bool, error)
```

Implement on `PGRepository` using a raw GORM scan:

```go
func (r *PGRepository) FindUserWithOnboarding(ctx context.Context, userID uuid.UUID) (*User, bool, error) {
    type result struct {
        User
        OnboardingCompleted bool `gorm:"column:onboarding_completed"`
    }
    var row result
    if err := r.db.WithContext(ctx).
        Raw(`SELECT u.*, COALESCE(p.onboarding_completed, false) AS onboarding_completed
             FROM users u
             LEFT JOIN profiles p ON p.user_id = u.id
             WHERE u.id = ? AND u.deleted_at IS NULL
             LIMIT 1`, userID).
        Scan(&row).Error; err != nil {
        if errors.Is(err, gorm.ErrRecordNotFound) {
            return nil, false, ErrNotFound
        }
        return nil, false, fmt.Errorf("finding user with onboarding: %w", err)
    }
    if row.User.ID == uuid.Nil {
        return nil, false, ErrNotFound
    }
    return &row.User, row.OnboardingCompleted, nil
}
```

**Note:** All token-issuing paths in `issueTokens` will call `FindUserWithOnboarding` to pass `onboardingDone` to `ToResponse`. This replaces the existing `FindUserByID` calls inside `issueTokens` where the user is already in-memory (signup, phone, OAuth) — for those the caller can pass `false` initially, but per spec we need the actual value. Simplest approach: always call `FindUserWithOnboarding` inside `issueTokens` since the user ID is always available.

**Acceptance criteria:**
- `var _ AuthRepository = (*PGRepository)(nil)` compile check still passes.
- `FindActiveEmailOTPByToken("nonexistent")` returns `ErrNotFound`.
- `FindUserWithOnboarding` returns `false` for a user with no profile row.

---

## Step 5 — Service / Business Logic

**Files touched:** `internal/auth/service.go`, `internal/auth/email_otp.go`

### 5a. `issueTokens` signature change — add `authMode`

Change:
```go
func (s *Service) issueTokens(ctx context.Context, user *User) (*AuthResponse, error)
```
To:
```go
func (s *Service) issueTokens(ctx context.Context, user *User, authMode string) (*AuthResponse, error)
```

Inside `issueTokens`:
- Replace the `FindUserByID` (or remove it if user is already loaded). Always call `FindUserWithOnboarding(ctx, user.ID)` to get `onboardingDone bool`. If it returns `ErrNotFound` (race/delete), soft-fail `onboardingDone = false`.
- Set `resp.AuthMode = authMode`.
- Change `resp.User = user.ToResponse()` → `resp.User = user.ToResponse(onboardingDone)`.

Update all five callers: `SignUp` (now calls `issueTokens` differently — see below), `Login`, `RefreshToken`, `VerifyFaceScan`, and `OAuthLogin`.

### 5b. Rewrite `SignUp` in `service.go`

New signature: `func (s *Service) SignUp(ctx context.Context, req SignUpRequest) (*SignUpResponse, error)`

Logic (per spec §7 / §8):

1. Normalize email.
2. Try `FindUserByEmail`. If found and `IsEmailVerified == true` → return `ErrConflict`.
3. If found and `IsEmailVerified == false` → use existing user (resend path). Skip create.
4. If `ErrNotFound` → create user: `is_email_verified=false`, bcrypt hash, no tokens.
5. Call `issueOTPAndToken(ctx, user)` (new helper below) → `(verifyToken string, expiresIn int, err error)`.
6. Return `&SignUpResponse{VerificationToken: verifyToken, ExpiresIn: expiresIn, Email: *user.Email}`.

### 5c. New helper `issueOTPAndToken` in `email_otp.go`

This helper is called by `SignUp`, `Login` (unverified gate), and `ResendOTP`:

```go
// issueOTPAndToken consumes all existing active OTPs for the user,
// generates a new code + verify_token, stores the OTP row,
// fires sendOTPEmail in a goroutine (soft-fail), and returns the raw verify_token.
func (s *Service) issueOTPAndToken(ctx context.Context, user *User) (verifyToken string, expiresIn int, err error)
```

Steps inside:
1. `s.repo.ConsumeAllUserEmailOTPs(ctx, user.ID)`.
2. Generate `code` via existing `generateOTPCode(s.cfg.OTP.Length)`.
3. Generate `verifyToken`: 32 random bytes from `crypto/rand`, encode as `base64.RawURLEncoding`.
4. Compute `verifyTokenHash = sha256Hash(verifyToken)`.
5. Create `EmailOTP` with `VerifyTokenHash: verifyTokenHash`, `CodeHash: sha256Hash(code)`, `ExpiresAt: now + s.cfg.OTP.TTL`.
6. `s.repo.CreateEmailOTP(ctx, otp)`.
7. `go func() { _ = s.emailer.SendOTP(context.Background(), *user.Email, code) }()` — fire and forget; use `context.Background()` so the goroutine outlives the request context.
8. Return `verifyToken`, `int(s.cfg.OTP.TTL.Seconds())`, nil.

**Note on goroutine context:** Use `context.Background()` for the goroutine (not the request context), consistent with the existing soft-fail pattern in `issueTokens` for outbox.

### 5d. New `VerifyEmail` method in `email_otp.go`

```go
func (s *Service) VerifyEmail(ctx context.Context, req VerifyEmailRequest) (*AuthResponse, error)
```

Logic:
1. Compute `tokenHash = sha256Hash(req.VerificationToken)`.
2. `otp, err = s.repo.FindActiveEmailOTPByToken(ctx, tokenHash)`. `ErrNotFound` → `ErrBadRequest`.
3. Check `otp.ExpiresAt.Before(time.Now())` → `ErrBadRequest`.
4. Check `otp.Attempts >= s.cfg.OTP.MaxAttempts` → `ErrBadRequest`.
5. Constant-time compare `sha256Hash(req.Code)` vs `otp.CodeHash`. Mismatch → increment attempts, `ErrBadRequest`.
6. `s.repo.ConsumeEmailOTP(ctx, otp.ID)`.
7. `s.repo.MarkEmailVerified(ctx, otp.UserID)`.
8. `user, _, _ = s.repo.FindUserWithOnboarding(ctx, otp.UserID)` — need the full user for `issueTokens`.
9. `user.IsEmailVerified = true`.
10. Return `s.issueTokens(ctx, user, "signup")`.

### 5e. New `ResendOTP` method in `email_otp.go`

```go
func (s *Service) ResendOTP(ctx context.Context, req ResendOTPRequest) (*SignUpResponse, error)
```

Logic:
1. Compute `tokenHash = sha256Hash(req.VerificationToken)`.
2. `otp, err = s.repo.FindActiveEmailOTPByToken(ctx, tokenHash)`. `ErrNotFound` → `ErrBadRequest` (stale token).
3. Enforce cooldown: if `time.Since(otp.CreatedAt) < s.cfg.OTP.ResendCooldown` → return a sentinel `ErrTooManyRequests` (add this to `service.go`'s var block).
4. Load user: `s.repo.FindUserByID(ctx, otp.UserID)`.
5. Call `s.issueOTPAndToken(ctx, user)` → `(newToken, expiresIn, err)`.
6. Return `&SignUpResponse{VerificationToken: newToken, ExpiresIn: expiresIn, Email: *user.Email}`.

Add `ErrTooManyRequests = errors.New("too many requests")` to the sentinel block in `service.go`.

### 5f. Rewrite `Login` gate in `service.go`

After a successful bcrypt compare and before `issueTokens`:
```go
if !user.IsEmailVerified {
    verifyToken, expiresIn, err := s.issueOTPAndToken(ctx, user)
    if err != nil {
        return nil, fmt.Errorf("issuing otp for unverified login: %w", err)
    }
    return nil, &UnverifiedLoginError{
        VerificationToken: verifyToken,
        ExpiresIn:         expiresIn,
    }
}
```

Add a new error type in `service.go`:
```go
// UnverifiedLoginError is returned when a login attempt is made by a user
// whose email is not yet verified. It carries the verification token so the
// handler can surface it in the 403 response body.
type UnverifiedLoginError struct {
    VerificationToken string
    ExpiresIn         int
}

func (e *UnverifiedLoginError) Error() string { return "email_not_verified" }
```

After the unverified check, update `last_seen_at` and call `issueTokens(ctx, user, "signin")`.

### 5g. Rewrite `PhoneFirebaseLogin` in `email_otp.go`

New signature: `func (s *Service) PhoneFirebaseLogin(ctx context.Context, req PhoneFirebaseRequest) (*AuthResponse, error)`

Logic:
1. Verify `req.IDToken` via Firebase → `claims.Phone` (E.164).
2. Normalize and assert `strings.TrimSpace(req.CountryCode) + strings.TrimSpace(req.PhoneNumber) == claims.Phone`. Mismatch → `ErrBadRequest`.
3. `s.repo.FindUserByPhone(ctx, claims.Phone)`:
   - Found → `authMode = "signin"`. No column updates needed (phone breakdown may be missing for legacy rows — update it now with `UpdateUserPhoneFields`).
   - `ErrNotFound` → create user with `Phone`, `PhoneCountryCode`, `PhoneNational`, `PhoneVerified=true`. `authMode = "signup"`.
4. Return `s.issueTokens(ctx, user, authMode)`.

### 5h. Add `auth_mode` to `OAuthLogin` in `service.go`

Track whether the user was just created:
```go
isNew := false
user, err := s.repo.FindUserByOAuth(ctx, provider, claims.Subject)
if errors.Is(err, ErrNotFound) {
    isNew = true
    // ... create user ...
}
authMode := "signin"
if isNew {
    authMode = "signup"
}
return s.issueTokens(ctx, user, authMode)
```

### 5i. Update `RefreshToken` call in `service.go`

`RefreshToken` does not carry `auth_mode` (it's a token refresh, not a sign-in event). Pass `"signin"` as a safe default — the app ignores `auth_mode` on refresh responses. This satisfies the `issueTokens` new signature.

### 5j. Remove `RequestEmailOTP` from `email_otp.go`

Delete the method entirely. Its route is being removed.

**Acceptance criteria:**
- `SignUp` for a new email returns `*SignUpResponse` (no tokens), status 201.
- `SignUp` for an existing unverified email returns 201 (resend path, new token).
- `SignUp` for an existing verified email returns `ErrConflict` → handler sends 409.
- `VerifyEmail` with a valid token + correct code returns `*AuthResponse` with `auth_mode: "signup"`.
- `VerifyEmail` with expired OTP returns `ErrBadRequest`.
- `VerifyEmail` with wrong code 5× locks the OTP (max attempts).
- `ResendOTP` within 30s returns `ErrTooManyRequests`.
- `Login` for a verified user returns `*AuthResponse` with `auth_mode: "signin"`.
- `Login` for an unverified user returns `*UnverifiedLoginError`.
- `PhoneFirebaseLogin` with mismatched E.164 returns `ErrBadRequest`.
- All token responses include `onboarding_completed` from the profiles join.

---

## Step 6 — Routes, Handlers, and Swagger

**File touched:** `internal/auth/handler.go`

### 6a. Update `RegisterPublic`

```go
func (h *Handler) RegisterPublic(rg *gin.RouterGroup) {
    auth := rg.Group("/auth")
    {
        auth.POST("/signup",            h.signUp)
        auth.POST("/login",             h.login)
        auth.POST("/refresh",           h.refresh)
        auth.POST("/oauth/google",      h.oauthGoogle)
        auth.POST("/oauth/apple",       h.oauthApple)
        auth.POST("/email/verify",      h.verifyEmail)       // NEW
        auth.POST("/email/otp/resend",  h.resendOTP)         // NEW
        auth.POST("/phone/firebase",    h.phoneFirebase)
        // REMOVED: /email/otp/request  and  /email/otp/verify
    }
}
```

### 6b. Update `writeAuthError` for new sentinels

```go
func writeAuthError(c *gin.Context, err error) {
    var unverifiedErr *UnverifiedLoginError
    switch {
    case errors.As(err, &unverifiedErr):
        c.JSON(http.StatusForbidden, unverifiedEnvelope{
            Error: httpx.AppError{Code: "email_not_verified", Message: "please verify your email to continue"},
            Data:  &UnverifiedLoginData{VerificationToken: unverifiedErr.VerificationToken, ExpiresIn: unverifiedErr.ExpiresIn},
        })
    case errors.Is(err, ErrTooManyRequests):
        c.JSON(http.StatusTooManyRequests, /* httpx.AppError{Code:"too_many_requests",...} */)
    case errors.Is(err, ErrUnauthorized), errors.Is(err, ErrNotFound):
        httpx.WriteError(c, httpx.ErrUnauthorized)
    case errors.Is(err, ErrConflict):
        httpx.WriteError(c, httpx.ErrConflict)
    case errors.Is(err, ErrBadRequest):
        httpx.WriteError(c, httpx.ErrBadRequest)
    default:
        httpx.WriteError(c, err)
    }
}
```

Add `"net/http"` to imports if not already present.

### 6c. Rewrite `signUp` handler

```go
// @Summary Register a new user
// @Description Creates an unverified account, fires OTP email asynchronously, and returns a verification token (no app tokens).
// @Tags auth
// @Accept json
// @Produce json
// @Param request body SignUpRequest true "Sign up payload"
// @Success 201 {object} SignUpResponse
// @Failure 409 {object} httpx.AppError
// @Failure 422 {object} httpx.AppError
// @Router /auth/signup [post]
func (h *Handler) signUp(c *gin.Context) {
    var req SignUpRequest
    if err := c.ShouldBindJSON(&req); err != nil {
        httpx.BadRequest(c, "invalid request body", nil)
        return
    }
    if err := validator.Validate(req); err != nil {
        httpx.ValidationError(c, err.Error())
        return
    }
    resp, err := h.svc.SignUp(c.Request.Context(), req)
    if err != nil {
        writeAuthError(c, err)
        return
    }
    httpx.Created(c, resp)
}
```

### 6d. Update `login` handler

The handler body is unchanged except that `writeAuthError` now handles `*UnverifiedLoginError` correctly (the 403 with combined envelope). No new code needed in the handler itself — `writeAuthError` handles it.

Update Swagger annotation to document the 403:

```go
// @Failure 403 {object} unverifiedEnvelope
```

### 6e. New `verifyEmail` handler

```go
// @Summary Verify email with OTP
// @Description Exchanges a verification token + OTP code for full auth tokens. Marks the account as verified.
// @Tags auth
// @Accept json
// @Produce json
// @Param request body VerifyEmailRequest true "Verification token and OTP code"
// @Success 200 {object} AuthResponse
// @Failure 400 {object} httpx.AppError
// @Failure 422 {object} httpx.AppError
// @Router /auth/email/verify [post]
func (h *Handler) verifyEmail(c *gin.Context) {
    var req VerifyEmailRequest
    if err := c.ShouldBindJSON(&req); err != nil {
        httpx.BadRequest(c, "invalid request body", nil)
        return
    }
    if err := validator.Validate(req); err != nil {
        httpx.ValidationError(c, err.Error())
        return
    }
    resp, err := h.svc.VerifyEmail(c.Request.Context(), req)
    if err != nil {
        writeAuthError(c, err)
        return
    }
    httpx.OK(c, resp)
}
```

### 6f. New `resendOTP` handler

```go
// @Summary Resend OTP
// @Description Rotates the OTP and verification token for an unverified user. Subject to 30-second cooldown.
// @Tags auth
// @Accept json
// @Produce json
// @Param request body ResendOTPRequest true "Current verification token"
// @Success 200 {object} SignUpResponse
// @Failure 400 {object} httpx.AppError
// @Failure 429 {object} httpx.AppError
// @Failure 422 {object} httpx.AppError
// @Router /auth/email/otp/resend [post]
func (h *Handler) resendOTP(c *gin.Context) {
    var req ResendOTPRequest
    if err := c.ShouldBindJSON(&req); err != nil {
        httpx.BadRequest(c, "invalid request body", nil)
        return
    }
    if err := validator.Validate(req); err != nil {
        httpx.ValidationError(c, err.Error())
        return
    }
    resp, err := h.svc.ResendOTP(c.Request.Context(), req)
    if err != nil {
        writeAuthError(c, err)
        return
    }
    httpx.OK(c, resp)
}
```

### 6g. Update `phoneFirebase` handler

Change the service call from `h.svc.PhoneFirebaseLogin(c.Request.Context(), req.IDToken)` to `h.svc.PhoneFirebaseLogin(c.Request.Context(), req)`.

Update Swagger: `@Param request body PhoneFirebaseRequest` already names the right struct; the struct now has two additional fields so Swagger auto-picks them up.

### 6h. Remove `requestEmailOTP` and `verifyEmailOTP` handlers

Delete both handler methods entirely. They are no longer registered.

### 6i. Update `me` handler

`user.ToResponse()` now takes a boolean. The `me` handler calls `s.Me()` which calls `FindUserByID`. Change `s.Me` to call `FindUserWithOnboarding` instead, and propagate `onboardingDone` to `ToResponse`.

**Acceptance criteria:**
- `GET /api/v1/auth/email/otp/request` returns 404 (route removed).
- `POST /api/v1/auth/email/verify` is reachable and returns 400 on bad payload.
- `POST /api/v1/auth/email/otp/resend` is reachable and returns 422 on missing field.
- `POST /api/v1/auth/login` with an unverified user returns 403 with `{"error":{"code":"email_not_verified",...},"data":{"verification_token":"...","expires_in":180}}`.
- `make swagger && make build` completes without error.
- All existing routes (refresh, logout, oauth/google, oauth/apple, face-scan/verify, me, supabase-token) continue to work.

---

## Step 7 — Tests

**File:** `internal/auth/service_test.go` (new or update existing)

Use hand-written fakes (implement `AuthRepository` interface), `testify/assert` and `testify/require` only. No real DB. No mock framework.

### Test cases

**`TestSignUp`**
| # | scenario | setup | assert |
|---|---|---|---|
| 1 | happy-path new email | no existing user | returns `SignUpResponse` with non-empty `verification_token`; `expiresIn == 180`; goroutine sends OTP (check fake emailer received it) |
| 2 | re-signup unverified | user exists, `IsEmailVerified=false` | returns 201 `SignUpResponse` (new token issued); old OTP consumed; new OTP created |
| 3 | re-signup verified | user exists, `IsEmailVerified=true` | returns `ErrConflict` |

**`TestVerifyEmail`**
| # | scenario | assert |
|---|---|---|
| 4 | happy path | `AuthResponse` with `auth_mode="signup"`, `user.is_email_verified` set |
| 5 | wrong verification token | `ErrBadRequest` (no OTP found for that token hash) |
| 6 | expired OTP | `ErrBadRequest` |
| 7 | wrong code, 1×–4× | `ErrBadRequest`; attempts incremented |
| 8 | wrong code 5× | `ErrBadRequest`; locked (attempts == MaxAttempts) |

**`TestResendOTP`**
| # | scenario | assert |
|---|---|---|
| 9 | within cooldown (0s elapsed) | `ErrTooManyRequests` |
| 10 | after cooldown | new `SignUpResponse` with fresh token; old OTP consumed |
| 11 | stale/unknown token | `ErrBadRequest` |

**`TestLogin`**
| # | scenario | assert |
|---|---|---|
| 12 | verified user correct credentials | `AuthResponse` with `auth_mode="signin"` |
| 13 | unverified user correct credentials | `*UnverifiedLoginError` with `verification_token`; OTP goroutine fired |
| 14 | wrong password | `ErrUnauthorized` (generic; no enumeration) |
| 15 | unknown email | `ErrUnauthorized` (generic) |

**`TestPhoneFirebaseLogin`**
| # | scenario | assert |
|---|---|---|
| 16 | new phone → signup | `AuthResponse`, `auth_mode="signup"`, user created with all three phone columns |
| 17 | existing phone → signin | `AuthResponse`, `auth_mode="signin"` |
| 18 | E.164 mismatch | `ErrBadRequest` (firebase says `+14155552671`, client sends `+1` + `9999999999`) |

**`TestOAuthLogin`**
| # | scenario | assert |
|---|---|---|
| 19 | new account created | `AuthResponse`, `auth_mode="signup"` |
| 20 | existing account | `AuthResponse`, `auth_mode="signin"` |

**File:** `internal/auth/email_otp_test.go` (may be split here or kept in `service_test.go`)

All fakes implement `AuthRepository`. `StubEmailer` is already defined in `internal/email/email.go` and is safe to use directly in tests (it logs to slog, no side effects).

**Acceptance criteria:**
- `go test ./internal/auth/... -count=1` passes with zero skips.
- All 20 table rows produce a distinct assertion failure message when the production code is broken.
- No DB connection required.

---

## Files to Change — Summary

| File | Type | Nature of change |
|---|---|---|
| `migrations/000017_email_otp_verify_token.{up,down}.sql` | new | Add `email_otps.verify_token_hash` |
| `migrations/000018_users_phone_breakdown.{up,down}.sql` | new | Add `users.phone_country_code`, `phone_national` |
| `internal/config/config.go` | modify | `OTP_TTL` default 3m; add `ResendCooldown` field + parsing |
| `internal/auth/dto.go` | modify | Add `EmailOTP.VerifyTokenHash`; add `User.PhoneCountryCode/PhoneNational`; rewrite `UserResponse`; add `auth_mode` to `AuthResponse`; new `SignUpResponse`, `VerifyEmailRequest`, `ResendOTPRequest`; update `PhoneFirebaseRequest`; new `unverifiedEnvelope`/`UnverifiedLoginData`; remove old OTP request structs |
| `internal/auth/repository.go` | modify | Add `FindActiveEmailOTPByToken`, `UpdateUserPhoneFields`, `FindUserWithOnboarding` to interface + PGRepository |
| `internal/auth/service.go` | modify | `issueTokens` + `authMode` param; rewrite `SignUp`; rewrite `Login` gate; `OAuthLogin` `auth_mode`; add `ErrTooManyRequests`, `UnverifiedLoginError`; remove `RequestEmailOTP` |
| `internal/auth/email_otp.go` | modify | Add `issueOTPAndToken`; new `VerifyEmail`; new `ResendOTP`; rewrite `PhoneFirebaseLogin`; delete `RequestEmailOTP` and `VerifyEmailOTP` |
| `internal/auth/handler.go` | modify | Add `verifyEmail`, `resendOTP` handlers; update `signUp`, `login`, `phoneFirebase`; remove `requestEmailOTP`, `verifyEmailOTP`; update `RegisterPublic`; update `writeAuthError`; update all Swagger annotations |
| `internal/auth/service_test.go` | new/modify | 20 table-driven unit tests |

---

## Acceptance Criteria (end-to-end)

1. A complete signup→verify flow produces valid app tokens with `auth_mode: "signup"` and `onboarding_completed: false`.
2. Login with an unverified account returns HTTP 403 with the exact JSON shape: `{"error":{"code":"email_not_verified","message":"..."},"data":{"verification_token":"...","expires_in":180}}`.
3. Login with a verified account returns HTTP 200 with `auth_mode: "signin"`.
4. `POST /auth/email/otp/request` returns HTTP 404 (route removed).
5. `POST /auth/email/otp/resend` within 30 seconds returns HTTP 429.
6. Phone signup sets `phone`, `phone_country_code`, and `phone_national` columns and returns `auth_mode: "signup"`.
7. E.164 mismatch on phone returns HTTP 400.
8. Google/Apple OAuth responses include `auth_mode`.
9. `make swagger && make build` completes cleanly.
10. `go test ./internal/auth/... -count=1` passes.

---

## Test Plan

**Unit:** Run after Step 7 is authored, against the production code from Steps 3–6. No DB required.
```
go test ./internal/auth/... -count=1 -v
```

**Smoke (manual, against `docker compose up`):**
1. `POST /auth/signup` → capture `verification_token`; watch `docker compose logs api` for the OTP code.
2. `POST /auth/email/verify` with token + code → receive `AuthResponse`; assert `auth_mode: "signup"`.
3. `POST /auth/email/otp/resend` immediately → assert HTTP 429.
4. Wait 31s → resend again → receive new `verification_token`.
5. `POST /auth/login` with the verified account → assert `auth_mode: "signin"`.
6. Create a second unverified account; `POST /auth/login` → assert HTTP 403 + `verification_token`.
7. `POST /auth/phone/firebase` with valid Firebase token + `country_code`/`phone_number` → assert `auth_mode: "signup"`, phone fields present.
8. Same phone again → assert `auth_mode: "signin"`.
9. Phone with mismatched parts → assert HTTP 400.

---

## Risks / Open Questions

### Resolved by plan

1. **`onboarding_completed` cross-domain access:** The field is in `profiles`, not `users`. Plan: `FindUserWithOnboarding` adds a `LEFT JOIN profiles` raw query inside `auth.repository`. This is a single SQL round-trip, no import cycle. Forge must verify the raw GORM `.Scan(&struct{...})` pattern compiles correctly against the existing GORM version.

2. **Combined `error+data` 403 envelope:** The existing `httpx` package has separate error and data shapes. Plan: a package-local `unverifiedEnvelope` struct in `internal/auth/dto.go` writes the combined JSON directly via `c.JSON(403, ...)` inside `writeAuthError`. This avoids touching `httpx` and keeps the pattern isolated.

3. **`issueTokens` signature break:** Changing `issueTokens` to accept `authMode string` affects all callers. All callers are inside `internal/auth` (package-private method), so this is a clean refactor. `RefreshToken` passes `"signin"`.

4. **`User.ToResponse()` signature break:** Adding `onboardingDone bool` breaks the existing `me` handler call at `user.ToResponse()`. Fix: update `Me()` service method to call `FindUserWithOnboarding` instead of `FindUserByID`, propagating the flag.

5. **Goroutine context for email send:** Use `context.Background()` inside the goroutine, not the request context (which may already be cancelled by the time the goroutine runs). This matches the design §3 decision.

### Open questions

- **Swagger doc rebuild:** `make swagger` must be run by Forge after handler changes. Confirm the Makefile target name and that `docs/` is the generated output path.
- **`ErrTooManyRequests` HTTP mapping:** `httpx` has no `429` helper. `writeAuthError` will emit it via `c.JSON(http.StatusTooManyRequests, ...)` directly with an inline `AppError`. This is consistent with the `unverifiedEnvelope` pattern.
- **Legacy rows for phone:** Existing phone-only users created before migration 000018 will have `phone_country_code = NULL` and `phone_national = NULL`. `UserResponse.CountryCode` / `PhoneNumber` will be null for those rows — acceptable per spec ("null for email-only accounts" pattern extended to legacy phone rows). A future migration can backfill if needed.

---

## Handoff to Forge

Implement in this exact order:

1. Create the 4 migration files (Step 1). Run `make migrate-up` to validate.
2. Edit `internal/config/config.go` (Step 2). Run `go build ./...`.
3. Edit `internal/auth/dto.go` (Step 3). Run `go build ./internal/auth/...`.
4. Edit `internal/auth/repository.go` (Step 4). Run `go build ./internal/auth/...`.
5. Edit `internal/auth/service.go` and `internal/auth/email_otp.go` (Step 5). Run `go build ./internal/auth/...`.
6. Edit `internal/auth/handler.go` (Step 6). Run `make swagger && make build`.
7. Write `internal/auth/service_test.go` (Step 7). Run `go test ./internal/auth/... -count=1`.
8. Run the manual smoke tests against `docker compose up`.

Each step must compile before proceeding to the next.
