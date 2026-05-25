# Auth: Email OTP + Firebase Phone — Implementation Spec

Author: Quill. Date: 2026-05-23. Status: ready for @forge.
Source design: `docs/auth-firebase-otp-design.md` (approved). The 8 open questions
in §7 of the design are RESOLVED below and must not be reopened.

## Goal

Add two auth flows to the Go backend, reusing the existing token machinery
(`Service.issueTokens`) and the public rate-limited route group:

- **Email OTP** — backend-generated 6-digit code (request + verify endpoints).
- **Firebase phone** — verify a client-obtained Firebase ID token, find-or-create
  a phone-keyed user.

No existing flow (`signup`/`login`/`refresh`/`oauth`/`face-scan`) changes behavior.
The only breaking code change is the `auth.NewService` signature, wired in exactly
one place (`cmd/api/main.go`).

## Resolved decisions (baked in)

1. Migration `000012`: make `users.email` NULLABLE, drop the inline unique
   constraint (`users_email_key`), add a partial unique index on email
   `WHERE email IS NOT NULL AND deleted_at IS NULL`. Add `phone`/`phone_verified`/
   `phone_verified_at` + partial unique index on phone. Create `email_otps`.
2. Unverified-email users are NOT access-restricted. Signup keeps issuing tokens.
3. No per-user OTP cooldown in v1 (rely on existing `AuthRateLimit`). Future note only.
4. Use plain `client.VerifyIDToken` (no revocation check).
5. No account linking. Phone login find-or-creates a phone-keyed account.
6. No OTP cleanup job. Re-request consumes prior codes.
7. `StubFirebaseVerifier` accepts dev JSON `{"uid":"...","phone_number":"+1..."}`,
   gated on `APP_ENV=="development"` exactly like `StubVerifier` in `facescan.go`.
8. `SMTPEmailer.SendOTP` applies a 10s context timeout.

## Current state (verified against code)

- `Service` struct (`service.go:24`) has 4 fields; `NewService` (`service.go:32`)
  takes `(repo, jwt, cfg, faceVerif)`. `issueTokens` (`service.go:256`) is the
  reuse target. `sha256Hash` helper exists at `service.go:286`.
- `AuthRepository` (`repository.go:16`) + `PGRepository` impl. Repo idioms:
  `r.db.WithContext(ctx)`, map `gorm.ErrRecordNotFound`→`ErrNotFound`, `gorm.Expr("NOW()")`
  for timestamps, `fmt.Errorf("...: %w")` wrapping.
- `User` model (`dto.go:74`): **`Email string`** (non-pointer), tag
  `gorm:"uniqueIndex;not null"`. `IsEmailVerified bool` already exists.
- `StubVerifier.Verify` (`facescan.go:32`) gates on `os.Getenv("APP_ENV") != "development"`
  and JSON-unmarshals the proof. Mirror this exactly.
- `push.New(credentialsPath)` (`push.go:84`) returns `(Pusher, error)`, stub when empty.
  `NewFirebasePusher` does its own `firebase.NewApp(... option.WithCredentialsFile)`.
- `firebase.google.com/go/v4 v4.19.0` is in `go.mod` (marked `// indirect`). The
  `firebase.google.com/go/v4/auth` subpackage ships in that same module — **no new
  dependency**. `go mod tidy` will flip the require line from `// indirect` to direct.
- Migrations are plain SQL via golang-migrate (NOT GORM AutoMigrate). GORM struct
  tags are therefore cosmetic at runtime — schema is owned by the `.sql` files.
- Latest migration is `000011`. New pair is `000012`.
- Handlers follow: `ShouldBindJSON` → `validator.Validate` → service → `writeAuthError`
  on error → `httpx.OK`/`httpx.Created`. Public routes mount in `RegisterPublic`
  (`handler.go:40`) on the `authPublic` group (`main.go:221`).
- No Go unit tests exist in the module today (only a skill-asset example). Tests in
  this spec establish the convention: table-driven, `testify`.

### CRITICAL ripple — `users.email` becoming nullable

Per my standing rule to re-verify Atlas claims against real code, the design's
"make email nullable" is not free. `users.email` is read/written as a non-pointer
`string` in four places:

- `dto.go:76` model field `Email string` + `dto.go:94` `ToResponse` reads `u.Email`.
- `service.go:50` (signup) and `service.go:192` (oauth) assign `Email: <string>`.
- `internal/admin/repository.go:22` row field `Email string`, `:160` admin `User`
  model, `admin/dto.go:34` response field.

Decision for v1 (minimal, correct): **change the auth `User.Email` to `*string`.**
Empty-string email would defeat the partial unique index (`'' IS NOT NULL` is true),
so phone-only users must store SQL `NULL`, which requires a pointer. The forge changes
this triggers are enumerated in the `dto.go` and `service.go` sections below. The
`admin` package's `Email string` read sites are LEFT AS-IS: GORM scans SQL NULL into
a Go `string` as `""` without error, so admin listings show phone-only users with an
empty email — acceptable for v1 (admin UI is internal). Do NOT change the admin package.

---

## Files (dependency order)

### 1. `migrations/000012_add_phone_and_email_otp.up.sql` (NEW)

```sql
-- users: relax email to nullable, swap unique constraint for a partial unique index
ALTER TABLE users ALTER COLUMN email DROP NOT NULL;
ALTER TABLE users DROP CONSTRAINT IF EXISTS users_email_key;
CREATE UNIQUE INDEX idx_users_email_unique
    ON users(email)
    WHERE email IS NOT NULL AND deleted_at IS NULL;

-- users: phone columns + partial unique index (E.164, present + not soft-deleted)
ALTER TABLE users ADD COLUMN phone TEXT;
ALTER TABLE users ADD COLUMN phone_verified BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE users ADD COLUMN phone_verified_at TIMESTAMPTZ;
CREATE UNIQUE INDEX idx_users_phone_unique
    ON users(phone)
    WHERE phone IS NOT NULL AND deleted_at IS NULL;

-- email_otps
CREATE TABLE email_otps (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id     UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    code_hash   TEXT NOT NULL,
    expires_at  TIMESTAMPTZ NOT NULL,
    consumed_at TIMESTAMPTZ,
    attempts    INTEGER NOT NULL DEFAULT 0,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_email_otps_user_id ON email_otps(user_id);
CREATE INDEX idx_email_otps_active
    ON email_otps(user_id, created_at DESC)
    WHERE consumed_at IS NULL;
```

Notes for forge:
- The auto-generated constraint name from `email TEXT UNIQUE NOT NULL` (migration
  `000001`) is `users_email_key`. `DROP CONSTRAINT IF EXISTS` is defensive in case a
  prior environment named it differently — verify in target DB if the down/up cycles.
- The non-unique `idx_users_email` index from `000001` is left intact (it does not
  enforce uniqueness; the new partial unique index does).

### `migrations/000012_add_phone_and_email_otp.down.sql` (NEW)

```sql
DROP TABLE IF EXISTS email_otps;

DROP INDEX IF EXISTS idx_users_phone_unique;
ALTER TABLE users DROP COLUMN IF EXISTS phone_verified_at;
ALTER TABLE users DROP COLUMN IF EXISTS phone_verified;
ALTER TABLE users DROP COLUMN IF EXISTS phone;

DROP INDEX IF EXISTS idx_users_email_unique;
-- Restore the original constraint. Will FAIL if any NULL or duplicate emails exist
-- (i.e. phone-only users were created) — see rollback caveat in design §8.5.
ALTER TABLE users ALTER COLUMN email SET NOT NULL;
ALTER TABLE users ADD CONSTRAINT users_email_key UNIQUE (email);
```

Acceptance: `migrate up` then `migrate down` round-trips cleanly on a DB with only
email/oauth users. Down is documented to fail if phone-only (NULL-email) rows exist.

Edge cases: applying on a large table — partial unique index build takes a brief
lock; current volume is low (greenfield), so a plain (non-`CONCURRENTLY`) index inside
the migration transaction is fine and keeps the migration atomic.

### 2. `internal/email/email.go` (NEW package, mirrors `internal/push`)

```go
package email

type Emailer interface {
    SendOTP(ctx context.Context, to, code string) error
}

type StubEmailer struct{}
func (e *StubEmailer) SendOTP(ctx context.Context, to, code string) error // slog.Info, return nil

type SMTPEmailer struct {
    host, port, user, pass, from string
}
func NewSMTPEmailer(host, port, user, pass, from string) (*SMTPEmailer, error)
func (e *SMTPEmailer) SendOTP(ctx context.Context, to, code string) error

// New returns StubEmailer when host=="" else SMTPEmailer. Mirrors push.New.
func New(host, port, user, pass, from string) (Emailer, error)

var _ Emailer = (*StubEmailer)(nil)
var _ Emailer = (*SMTPEmailer)(nil)
```

`StubEmailer.SendOTP`: `slog.Default().Info("email otp (stub)", "to", to, "code", code); return nil`.
(Logging the code is intentional — it is the dev delivery channel, same as `StubPusher`.)

`SMTPEmailer.SendOTP` implementation notes:
- Apply a 10s timeout: `ctx, cancel := context.WithTimeout(ctx, 10*time.Second); defer cancel()`.
  `net/smtp.SendMail` is not ctx-aware; run it in a goroutine and select on
  `ctx.Done()` vs a result channel so the timeout is real:
  ```go
  done := make(chan error, 1)
  go func() { done <- smtp.SendMail(addr, auth, e.from, []string{to}, msg) }()
  select {
  case err := <-done:
      return err
  case <-ctx.Done():
      return ctx.Err()
  }
  ```
- `addr = net.JoinHostPort(e.host, e.port)`; `auth = smtp.PlainAuth("", e.user, e.pass, e.host)`.
  If `e.user == ""`, pass `nil` auth (some relays accept unauthenticated localhost).
- `msg` is RFC-5322 bytes: `From`, `To`, `Subject: Your verification code`,
  blank line, then a short body containing the code. CRLF line endings.
- `NewSMTPEmailer` validates `host != ""` and `from != ""`; else return an error.

Acceptance: package builds; `New("",...)` returns `*StubEmailer`; `New("smtp.x",...)`
returns `*SMTPEmailer`; both satisfy `Emailer` (compile-time asserts present).

Edge cases: empty `to`; SMTP dial failure (propagate error); timeout returns
`ctx.Err()` (caller treats as 500-class).

### 3. `internal/auth/firebase.go` (NEW, sibling of `oauth.go`)

```go
package auth

import (
    "context"
    "encoding/json"
    "errors"
    "os"

    firebase "firebase.google.com/go/v4"
    fbauth "firebase.google.com/go/v4/auth"
    "google.golang.org/api/option"
)

type FirebaseClaims struct {
    UID   string
    Phone string // E.164, from "phone_number" claim
}

type FirebaseVerifier interface {
    Verify(ctx context.Context, idToken string) (*FirebaseClaims, error)
}

type FirebaseAuthVerifier struct{ client *fbauth.Client }

func NewFirebaseAuthVerifier(credentialsPath string) (*FirebaseAuthVerifier, error) {
    app, err := firebase.NewApp(context.Background(), nil, option.WithCredentialsFile(credentialsPath))
    if err != nil { return nil, err }
    client, err := app.Auth(context.Background())
    if err != nil { return nil, err }
    return &FirebaseAuthVerifier{client: client}, nil
}

func (v *FirebaseAuthVerifier) Verify(ctx context.Context, idToken string) (*FirebaseClaims, error) {
    tok, err := v.client.VerifyIDToken(ctx, idToken) // plain verify, no revocation check
    if err != nil { return nil, err }
    phone, _ := tok.Claims["phone_number"].(string)
    return &FirebaseClaims{UID: tok.UID, Phone: phone}, nil
}

type StubFirebaseVerifier struct{}

func (v *StubFirebaseVerifier) Verify(ctx context.Context, idToken string) (*FirebaseClaims, error) {
    if os.Getenv("APP_ENV") != "development" {
        return nil, errors.New("firebase stub is only available in development")
    }
    var p struct {
        UID   string `json:"uid"`
        Phone string `json:"phone_number"`
    }
    if err := json.Unmarshal([]byte(idToken), &p); err != nil {
        return nil, errors.New("invalid stub proof JSON")
    }
    return &FirebaseClaims{UID: p.UID, Phone: p.Phone}, nil
}

var _ FirebaseVerifier = (*FirebaseAuthVerifier)(nil)
var _ FirebaseVerifier = (*StubFirebaseVerifier)(nil)

func NewFirebaseVerifier(credentialsPath string) (FirebaseVerifier, error) {
    if credentialsPath == "" {
        return &StubFirebaseVerifier{}, nil
    }
    return NewFirebaseAuthVerifier(credentialsPath)
}
```

Verified: `tok.UID` and `tok.Claims map[string]interface{}` are real fields on
`*fbauth.Token` in `firebase.google.com/go/v4/auth` v4.19.0. The `phone_number`
claim is NOT a typed field — read it from the `Claims` map. The empty-phone REJECT
lives in the SERVICE (`PhoneFirebaseLogin`), not here, so the stub can faithfully
return an empty phone for the negative test.

Acceptance: builds; `NewFirebaseVerifier("")` → stub; stub errors when
`APP_ENV != development`; stub parses the dev JSON when it is `development`.

Edge cases: malformed token (Verify returns SDK error); non-phone provider token
(empty `phone_number` → service rejects); creds file missing/invalid
(`NewFirebaseAuthVerifier` returns error at startup, fatal in main like `push.New`).

### 4. `internal/auth/dto.go` (EDIT)

Model + DTO changes:

- Change `Email string` → **`Email *string`** with tag
  `gorm:"column:email"` (drop `uniqueIndex;not null` — uniqueness is owned by the
  partial index in SQL; tag is cosmetic but should reflect reality).
- Add to `User`:
  ```go
  Phone           *string    `gorm:"column:phone"`
  PhoneVerified   bool       `gorm:"column:phone_verified;not null;default:false"`
  PhoneVerifiedAt *time.Time `gorm:"column:phone_verified_at"`
  ```
- Update `ToResponse` (currently `Email: u.Email`): `UserResponse.Email` stays a
  `string`; deref safely:
  ```go
  email := ""
  if u.Email != nil { email = *u.Email }
  // ... Email: email,
  ```
  (Leave `UserResponse` shape unchanged for v1 — do not expose phone.)
- Add `EmailOTP` model exactly as design §4.6 (id/user_id/code_hash/expires_at/
  consumed_at/attempts/created_at with the GORM column tags). Add
  `func (EmailOTP) TableName() string { return "email_otps" }` to be explicit
  (GORM would pluralize to `email_otps` anyway, but match repo's explicit style).
- Add request DTOs:
  ```go
  type RequestEmailOTPRequest struct {
      Email string `json:"email" validate:"required,email"`
  }
  type VerifyEmailOTPRequest struct {
      Email string `json:"email" validate:"required,email"`
      Code  string `json:"code"  validate:"required"`
  }
  type PhoneFirebaseRequest struct {
      IDToken string `json:"id_token" validate:"required"`
  }
  ```

Acceptance: package compiles after the `*string` change cascades to `service.go`
(below). `EmailOTP` maps to the new table.

Edge cases: nil `Email` deref guarded in `ToResponse`.

### 5. `internal/auth/repository.go` (EDIT)

Add to the `AuthRepository` interface AND `*PGRepository` impl (design §4.4):

```go
FindUserByPhone(ctx context.Context, phone string) (*User, error)        // ErrNotFound when absent
MarkEmailVerified(ctx context.Context, userID uuid.UUID) error
SetPhoneVerified(ctx context.Context, userID uuid.UUID, phone string) error

CreateEmailOTP(ctx context.Context, otp *EmailOTP) error
FindActiveEmailOTP(ctx context.Context, userID uuid.UUID) (*EmailOTP, error) // latest unconsumed
IncrementEmailOTPAttempts(ctx context.Context, id uuid.UUID) error
ConsumeEmailOTP(ctx context.Context, id uuid.UUID) error
ConsumeAllUserEmailOTPs(ctx context.Context, userID uuid.UUID) error
```

Impl idioms (match existing methods):

- `FindUserByPhone`: `Where("phone = ? AND deleted_at IS NULL", phone).First(&user)`;
  map `gorm.ErrRecordNotFound`→`ErrNotFound`.
- `MarkEmailVerified`: `Model(&User{}).Where("id = ?", userID).Updates(map[string]any{"is_email_verified": true})`.
- `SetPhoneVerified`: `Updates(map[string]any{"phone": phone, "phone_verified": true, "phone_verified_at": gorm.Expr("NOW()")})`.
- `CreateEmailOTP`: `Create(otp)`.
- `FindActiveEmailOTP`: `Where("user_id = ? AND consumed_at IS NULL", userID).Order("created_at DESC").First(&otp)`;
  map not-found→`ErrNotFound`. (Expiry/attempt checks are the service's job, not the query's.)
- `IncrementEmailOTPAttempts`: `Model(&EmailOTP{}).Where("id = ?", id).UpdateColumn("attempts", gorm.Expr("attempts + 1"))`.
- `ConsumeEmailOTP`: `Where("id = ?", id).Updates(map[string]any{"consumed_at": gorm.Expr("NOW()")})`.
- `ConsumeAllUserEmailOTPs`: `Where("user_id = ? AND consumed_at IS NULL", userID).Updates(map[string]any{"consumed_at": gorm.Expr("NOW()")})`.

The `var _ AuthRepository = (*PGRepository)(nil)` assert (`repository.go:42`) will
catch any missing method at compile time.

Acceptance: interface + impl in sync; compile-time assert passes.

Edge cases: `FindActiveEmailOTP` returns the newest unconsumed row even if expired —
the service interprets expiry. `IncrementEmailOTPAttempts` uses a SQL expression
(no read-modify-write race).

### 6. `internal/auth/email_otp.go` (NEW)

Holds OTP helpers + the two email-OTP service methods + the phone-login method
(keeps `service.go` lean; methods are still on `*Service`).

Helpers:

```go
// generateOTPCode returns an n-digit numeric code using crypto/rand.
func generateOTPCode(n int) (string, error) {
    const digits = "0123456789"
    b := make([]byte, n)
    for i := range b {
        idx, err := rand.Int(rand.Reader, big.NewInt(int64(len(digits)))) // crypto/rand
        if err != nil { return "", err }
        b[i] = digits[idx.Int64()]
    }
    return string(b), nil
}
```

Service methods (signatures per design §4.5):

```go
func (s *Service) RequestEmailOTP(ctx context.Context, email string) error
func (s *Service) VerifyEmailOTP(ctx context.Context, email, code string) (*AuthResponse, error)
func (s *Service) PhoneFirebaseLogin(ctx context.Context, idToken string) (*AuthResponse, error)
```

`RequestEmailOTP(email)`:
1. Normalize via `NormalizeEmail(email)` (existing helper in `oauth.go`).
2. `FindUserByEmail`. On `ErrNotFound` → `return nil` (anti-enumeration). If found and
   `user.IsEmailVerified` → `return nil` (no-op success).
3. `ConsumeAllUserEmailOTPs(user.ID)`.
4. `code, err := generateOTPCode(s.cfg.OTP.Length)`.
5. `CreateEmailOTP(&EmailOTP{ID: uuid.New(), UserID: user.ID, CodeHash: sha256Hash(code),
   ExpiresAt: time.Now().Add(s.cfg.OTP.TTL), Attempts: 0})`.
6. `s.emailer.SendOTP(ctx, *user.Email or email, code)` — return its error wrapped
   (500-class). Use the stored email if non-nil, else the request email.

`VerifyEmailOTP(email, code)`:
1. Normalize email; `FindUserByEmail` → `ErrNotFound` maps to `ErrBadRequest` (generic).
2. `FindActiveEmailOTP(user.ID)` → `ErrNotFound` maps to `ErrBadRequest`.
3. If `otp.ExpiresAt.Before(time.Now())` → `ErrBadRequest`.
4. If `otp.Attempts >= s.cfg.OTP.MaxAttempts` → `ErrBadRequest`.
5. Constant-time compare:
   `subtle.ConstantTimeCompare([]byte(sha256Hash(code)), []byte(otp.CodeHash)) != 1`
   → `IncrementEmailOTPAttempts(otp.ID)`, return `ErrBadRequest`.
6. On match: `ConsumeEmailOTP(otp.ID)`, `MarkEmailVerified(user.ID)`, set
   `user.IsEmailVerified = true` in-memory, `return s.issueTokens(ctx, user)`.

`PhoneFirebaseLogin(idToken)`:
1. `claims, err := s.fbVerif.Verify(ctx, idToken)` → on err `return nil, ErrUnauthorized`.
2. If `claims.Phone == ""` → `return nil, ErrBadRequest`.
3. `FindUserByPhone(claims.Phone)`:
   - found → `return s.issueTokens(ctx, user)`.
   - `ErrNotFound` → create:
     ```go
     user = &User{
         ID:             uuid.New(),
         Email:          nil, // phone-only: NULL email (relies on 000012)
         Phone:          &claims.Phone,
         PhoneVerified:  true,
         Role:           string(domain.RoleUser),
         VerifiedGender: string(domain.GenderUnverified),
     }
     CreateUser(ctx, user)
     ```
     Note: `PhoneVerifiedAt` is set by DB default? No — column has no default;
     set it: add `now := time.Now(); user.PhoneVerifiedAt = &now` before create,
     OR call `SetPhoneVerified` after create. Prefer setting in-struct on create
     (one INSERT). Then `return s.issueTokens(ctx, user)`.
   - other error → wrap and return.

Imports for this file: `crypto/rand`, `crypto/subtle`, `math/big`, `errors`, `fmt`,
`time`, `github.com/google/uuid`, `github.com/pairly/fit-backend/internal/domain`.

Acceptance: all three methods compile against the new repo/email/firebase APIs and
reuse `issueTokens` (no duplicated token logic).

Edge cases: re-request invalidates prior code (single live code); exactly
`MaxAttempts` wrong guesses kills the code; expired-but-unconsumed code rejected;
empty phone rejected; phone collision impossible (partial unique index + find-first).

### 7. `internal/auth/service.go` (EDIT)

- Add fields to `Service`:
  ```go
  emailer email.Emailer    // NEW
  fbVerif FirebaseVerifier // NEW
  ```
- Extend `NewService`:
  ```go
  func NewService(repo AuthRepository, jwt *JWTService, cfg *config.Config,
      faceVerif Verifier, emailer email.Emailer, fbVerif FirebaseVerifier) *Service {
      return &Service{repo: repo, jwt: jwt, cfg: cfg, faceVerif: faceVerif,
          emailer: emailer, fbVerif: fbVerif}
  }
  ```
- Add import `"github.com/pairly/fit-backend/internal/email"`.
- **Email pointer cascade** (from the §dto.go change): `service.go:50` and `:192`
  currently assign `Email: req.Email` / `Email: claims.Email` (string) — change to
  `Email: &req.Email` / `Email: &claims.Email`. Capture into a local first to take
  its address safely:
  ```go
  emailVal := req.Email
  user := &User{ ..., Email: &emailVal, ... }
  ```
  (Same pattern for the oauth path at `:192`.)

Acceptance: `service.go` compiles; existing signup/login/oauth tests (added below)
still pass; `issueTokens` untouched.

Edge cases: signup with a valid email still stores a non-nil pointer; oauth user
likewise. No path stores `&""`.

### 8. `internal/auth/handler.go` (EDIT)

Add to `RegisterPublic` (`handler.go:40`), inside the `/auth` group:

```go
auth.POST("/email/otp/request", h.requestEmailOTP)
auth.POST("/email/otp/verify", h.verifyEmailOTP)
auth.POST("/phone/firebase", h.phoneFirebase)
```

Handlers (mirror existing shape; add Swagger comment blocks like the others):

```go
func (h *Handler) requestEmailOTP(c *gin.Context) {
    var req RequestEmailOTPRequest
    if err := c.ShouldBindJSON(&req); err != nil { httpx.BadRequest(c, "invalid request body", nil); return }
    if err := validator.Validate(req); err != nil { httpx.ValidationError(c, err.Error()); return }
    if err := h.svc.RequestEmailOTP(c.Request.Context(), req.Email); err != nil {
        writeAuthError(c, err); return
    }
    httpx.OK(c, gin.H{}) // always 200 {} — anti-enumeration
}

func (h *Handler) verifyEmailOTP(c *gin.Context) {
    var req VerifyEmailOTPRequest
    // bind + validate as above
    resp, err := h.svc.VerifyEmailOTP(c.Request.Context(), req.Email, req.Code)
    if err != nil { writeAuthError(c, err); return }
    httpx.OK(c, resp)
}

func (h *Handler) phoneFirebase(c *gin.Context) {
    var req PhoneFirebaseRequest
    // bind + validate
    resp, err := h.svc.PhoneFirebaseLogin(c.Request.Context(), req.IDToken)
    if err != nil { writeAuthError(c, err); return }
    httpx.OK(c, resp)
}
```

`writeAuthError` review: the new flows only return `ErrUnauthorized` / `ErrBadRequest`,
both already handled (`handler.go:27-32`). For `RequestEmailOTP`, an emailer/send
failure returns a wrapped non-sentinel error → falls to the `default` branch →
`httpx.WriteError` → 500. That is correct (the code is stored; client retries).
**No change to `writeAuthError` required.** Confirm `httpx.ErrBadRequest` maps to a
status the mobile team accepts (400/422) — it does today for face-scan/login.

Acceptance: three routes mount under `authPublic`; handlers compile; manual curl in
dev (stub emailer logs code; stub firebase accepts JSON) returns expected codes.

Edge cases: `requestEmailOTP` returns 200 even for unknown email; validation errors
return 422 before the service is called.

### 9. `internal/config/config.go` (EDIT)

Add struct fields (design §5) to `Config`:

```go
SMTP struct {
    Host, Port, User, Pass, From string
}
OTP struct {
    Length      int
    TTL         time.Duration
    MaxAttempts int
}
Firebase struct {
    CredentialsPath string
}
```

In `Load()` (after the FCM block at `config.go:121`):

```go
cfg.SMTP.Host = getEnv("SMTP_HOST", "")
cfg.SMTP.Port = getEnv("SMTP_PORT", "587")
cfg.SMTP.User = getEnv("SMTP_USER", "")
cfg.SMTP.Pass = getEnv("SMTP_PASS", "")
cfg.SMTP.From = getEnv("SMTP_FROM", "no-reply@pairly.fit")

cfg.OTP.Length = getIntEnv("OTP_LENGTH", 6)
otpTTL, err := time.ParseDuration(getEnv("OTP_TTL", "10m"))
if err != nil { return nil, fmt.Errorf("invalid OTP_TTL: %w", err) }
cfg.OTP.TTL = otpTTL
cfg.OTP.MaxAttempts = getIntEnv("OTP_MAX_ATTEMPTS", 5)

// FCM block must already be loaded above this line so the fallback works.
cfg.Firebase.CredentialsPath = getEnv("FIREBASE_CREDENTIALS_PATH", cfg.FCM.CredentialsPath)
```

None are required (empty SMTP host → stub emailer; empty Firebase path → stub verifier).

Acceptance: `config.Load()` succeeds with zero new env set; `OTP_TTL` parse error is
fatal at startup (matches JWT TTL handling).

Edge cases: invalid `OTP_TTL` → startup error; `OTP_LENGTH`/`OTP_MAX_ATTEMPTS`
non-numeric → silently fall back to defaults (matches `getIntEnv` behavior).

### 10. `.env.example` (EDIT)

Append:

```
SMTP_HOST=
SMTP_PORT=587
SMTP_USER=
SMTP_PASS=
SMTP_FROM=no-reply@pairly.fit
OTP_LENGTH=6
OTP_TTL=10m
OTP_MAX_ATTEMPTS=5
FIREBASE_CREDENTIALS_PATH=
```

Acceptance: keys present; comment that empty SMTP_HOST / FIREBASE_CREDENTIALS_PATH
select stubs and that the latter falls back to FCM_CREDENTIALS_PATH.

### 11. `cmd/api/main.go` (EDIT)

- Add imports: `"github.com/pairly/fit-backend/internal/email"` (the `auth` package
  is already imported).
- Near `push.New` (`main.go:90`), add:
  ```go
  emailer, err := email.New(cfg.SMTP.Host, cfg.SMTP.Port, cfg.SMTP.User, cfg.SMTP.Pass, cfg.SMTP.From)
  if err != nil { slogger.Error("init email", "error", err); os.Exit(1) }

  fbVerif, err := auth.NewFirebaseVerifier(cfg.Firebase.CredentialsPath)
  if err != nil { slogger.Error("init firebase verifier", "error", err); os.Exit(1) }
  ```
- Change the `authSvc` construction (`main.go:132`) to:
  ```go
  authSvc := auth.NewService(authRepo, jwt, cfg, faceVerif, emailer, fbVerif)
  ```

Acceptance: `go build ./...` succeeds; dev boot (no SMTP/Firebase env) selects both
stubs and logs OTP codes.

Edge cases: a misconfigured Firebase creds path fails fast at startup (intended).

---

## Test strategy

No Go tests exist yet; this introduces the convention: table-driven, `testify`
(`require`/`assert`), files alongside source as `*_test.go`. Use an in-memory fake
repo (a struct implementing `AuthRepository`) for service tests — do NOT spin up a DB
for unit tests. (If integration DB tests are wanted later they are out of scope here.)

### `internal/auth/email_otp_test.go`
- `generateOTPCode`: length == `n`; all chars in `0-9`; two calls differ (probabilistic);
  table over n ∈ {4,6,8}.
- `RequestEmailOTP` (fake repo + fake emailer):
  - unknown email → returns nil, emailer NOT called, no OTP created (anti-enumeration).
  - already verified → returns nil, emailer NOT called.
  - happy path → `ConsumeAllUserEmailOTPs` then `CreateEmailOTP` (stored hash ==
    `sha256Hash(sentCode)`), emailer called once.
  - emailer error → propagated (non-nil).
- `VerifyEmailOTP`:
  - unknown email → `ErrBadRequest`.
  - no active OTP → `ErrBadRequest`.
  - expired OTP → `ErrBadRequest`.
  - attempts >= max → `ErrBadRequest`.
  - wrong code → `ErrBadRequest` AND `IncrementEmailOTPAttempts` called.
  - correct code → `ConsumeEmailOTP` + `MarkEmailVerified` called, returns
    `*AuthResponse` with non-empty tokens.
  - constant-time: assert the compare path uses `subtle.ConstantTimeCompare` (covered
    structurally by correct/incorrect cases; no timing assertion needed).
- `PhoneFirebaseLogin` (fake `FirebaseVerifier`):
  - verifier error → `ErrUnauthorized`.
  - empty phone → `ErrBadRequest`.
  - existing phone → `issueTokens` path, no `CreateUser`.
  - new phone → `CreateUser` with `Phone` set, `PhoneVerified==true`, `Email==nil`,
    then tokens.

### `internal/auth/firebase_test.go`
- `StubFirebaseVerifier.Verify` with `APP_ENV` unset → error.
- with `APP_ENV=development` + valid JSON → claims populated.
- with `development` + malformed JSON → error.
- `NewFirebaseVerifier("")` returns `*StubFirebaseVerifier`.
- Use `t.Setenv("APP_ENV", ...)` for isolation.

### `internal/email/email_test.go`
- `New("", ...)` → `*StubEmailer`; `New("smtp.x", ...)` → `*SMTPEmailer`.
- `StubEmailer.SendOTP` returns nil.
- `NewSMTPEmailer("", ...)` → error (host required).
- (Skip a live SMTP send; the timeout/goroutine path is exercised by a fake server
  only if cheap — otherwise leave SMTP send untested in unit scope.)

### Handler tests `internal/auth/handler_otp_test.go` (table-driven, `httptest`)
Construct a `Service` with fake repo + stub emailer + stub firebase, build a Gin
engine, register `RegisterPublic`, and POST JSON:
- `requestEmailOTP`: bad body → 422/400; unknown email → 200 `{}`; valid → 200 `{}`.
- `verifyEmailOTP`: missing code → 422; wrong code → 400/422 (ErrBadRequest mapping);
  correct → 200 with `access_token`/`refresh_token` present.
- `phoneFirebase`: missing `id_token` → 422; verifier-fail → 401; empty phone → 400;
  success → 200 with tokens.

### Build / vet expectations
- `go build ./...` and `go vet ./...` clean.
- `go mod tidy` will move `firebase.google.com/go/v4` from `// indirect` to a direct
  require (now imported by `internal/auth`) — expected, commit the go.mod/go.sum delta.
- `gofmt`/`goimports` clean.
- Migration round-trip (`up`/`down`) verified against a scratch Postgres with only
  email/oauth users.

---

## Risks / open questions

- **Email-pointer cascade** is the only non-additive code change. Forge must update
  the two `User{Email: ...}` literals in `service.go` and the `ToResponse` deref, or
  the package will not compile. The `admin` package is intentionally untouched (NULL
  email scans as `""`).
- **Down-migration is lossy** if phone-only users exist (NULL/duplicate email blocks
  re-adding `NOT NULL`/unique). Documented in the down file; coordinate before
  enabling phone signup in prod.
- **`net/smtp` timeout** uses a goroutine because `SendMail` ignores context; the
  goroutine may outlive the timeout (leaked until SMTP dial resolves). Acceptable for
  a low-volume OTP path; note for @trace.
- **No per-user OTP cooldown** in v1 — relies on `AuthRateLimit` (per-client). An
  attacker rotating IPs could email-bomb a known address. Future: add a 60s cooldown
  keyed off the latest OTP `created_at`.

## Handoff to Forge

Implement in the listed order (1→11). Hard invariants: `crypto/rand` for codes;
`crypto/subtle.ConstantTimeCompare` on hashes; reuse `sha256Hash` and `issueTokens`;
all repo methods map `gorm.ErrRecordNotFound`→`ErrNotFound`; stub-by-default in both
`New` constructors; no new third-party dependency. After implementing, run
`go build ./... && go vet ./... && go mod tidy`, then hand to @trace for the test
suite execution and the SMTP-timeout / down-migration hardening review.
```