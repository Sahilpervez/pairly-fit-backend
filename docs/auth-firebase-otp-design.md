# Auth: Email OTP + Firebase Phone Auth — System Design

Status: design only (no implementation). Author: Atlas. Date: 2026-05-23.

This document designs two new authentication flows for the Pairly Fit Go backend
(Gin + GORM + golang-migrate, layered handler/service/repository per domain under
`internal/`). The architecture (who owns OTP generation, who verifies what) is
already decided; this doc specifies the exact boundaries, signatures, schema, config,
security posture, and rollout so a spec author can hand it straight to implementation.

Both flows reuse the existing token-issuance machinery (`Service.issueTokens`) and the
existing public-route + rate-limit plumbing. Neither flow alters the existing
`signup`/`login`/`oauth` paths.

---

## 1. Overview

### Feature A — Email + password signup with backend-generated email OTP

Backend owns generation, sending, and verification. This is NOT Firebase (Firebase
cannot send custom email OTP codes).

```
Client                                Backend
  | POST /auth/signup (email, pwd)        |
  |-------------------------------------->| create user (bcrypt hash, is_email_verified=false)
  |                                       | issueTokens()  -- existing behavior, unchanged
  |<--------------------------------------| 201 AuthResponse (tokens)
  |                                       |
  | POST /auth/email/otp/request (email)  |
  |-------------------------------------->| generate 6-digit code (crypto/rand)
  |                                       | store sha256(code) + TTL + attempts=0 in email_otps
  |                                       | Emailer.SendOTP(email, code)  -- SMTP or Stub(log)
  |<--------------------------------------| 200 {} (generic, no enumeration)
  |                                       |
  | POST /auth/email/otp/verify           |
  |   (email, code)                       |
  |-------------------------------------->| find latest unconsumed OTP for user
  |                                       | check not expired, attempts < max
  |                                       | compare sha256(code); on miss attempts++
  |                                       | on hit: consume OTP, set is_email_verified=true
  |                                       | issueTokens()
  |<--------------------------------------| 200 AuthResponse (fresh tokens)
```

Notes:
- Signup already issues tokens today; we keep that. The OTP request/verify is a
  separate step the app drives after signup (or any time the email is unverified).
- `email/otp/request` is also the resend path — requesting again invalidates prior
  unconsumed codes for that user (single active code).

### Feature B — Phone auth via Firebase Phone Auth

The mobile client runs Firebase Phone Auth client-side: it sends and verifies the SMS
OTP via the Firebase SDK and obtains a Firebase ID token. The backend never sends SMS.
It only verifies the ID token (mirrors the existing OAuth ID-token verification path).

```
Client (Firebase SDK)                  Backend
  | -- SMS OTP handled entirely client-side by Firebase --
  | obtains Firebase ID token             |
  | POST /auth/phone/firebase (id_token)  |
  |-------------------------------------->| FirebaseVerifier.Verify(ctx, idToken)
  |                                       |   client.VerifyIDToken (checks sig/aud/iss/exp)
  |                                       |   extract phone_number + firebase uid from claims
  |                                       | find-or-create user by phone
  |                                       |   (set phone_verified=true on create/link)
  |                                       | issueTokens()
  |<--------------------------------------| 200 AuthResponse (tokens)
```

---

## 2. Data model changes (migration `000012`)

Migration follows the SQL style in `000001_create_users.up.sql` and
`000003_create_auth_tables.up.sql` (snake_case, `TIMESTAMPTZ`, explicit indexes,
`gen_random_uuid()`, `ON DELETE CASCADE` FKs).

### 2.1 `users` table — new columns

```sql
-- 000012_add_phone_and_email_otp.up.sql
ALTER TABLE users ADD COLUMN phone TEXT;
ALTER TABLE users ADD COLUMN phone_verified BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE users ADD COLUMN phone_verified_at TIMESTAMPTZ;

-- Unique only when present and not soft-deleted. A partial unique index lets the
-- vast majority of existing rows keep NULL phone without colliding on a single NULL.
CREATE UNIQUE INDEX idx_users_phone_unique
    ON users(phone)
    WHERE phone IS NOT NULL AND deleted_at IS NULL;
```

Rationale:
- `phone` is nullable because existing email/oauth users have no phone. A plain
  `UNIQUE` constraint would treat multiple NULLs as distinct in Postgres (which is
  fine), but a **partial unique index** (`WHERE phone IS NOT NULL AND deleted_at IS
  NULL`) is the explicit, intention-revealing choice and also excludes soft-deleted
  rows so a re-signup after account deletion does not collide.
- Store the phone in **E.164** format (the format Firebase returns), so uniqueness and
  lookups are consistent. Normalization happens at the verifier boundary (claims are
  already E.164 from Firebase).

### 2.2 New table `email_otps`

```sql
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
-- Fast path for "latest active code for this user".
CREATE INDEX idx_email_otps_active
    ON email_otps(user_id, created_at DESC)
    WHERE consumed_at IS NULL;
```

Down migration drops `email_otps`, then the partial index, then the three columns.

Rationale for each design choice (the spec author should preserve these):
- **Hash the code, never store plaintext.** Use `sha256(code)` (hex), matching the
  existing `sha256Hash` helper used for refresh tokens in `service.go`. A 6-digit code
  is low-entropy; sha256 is sufficient here because brute-force is bounded by the
  attempt counter + TTL, not by hash strength. (bcrypt is unnecessary and would add
  latency on every verify; sha256 keeps parity with refresh-token handling.)
- **TTL (`expires_at`).** Short-lived codes (default 10 min) limit the window for
  interception/replay.
- **Attempt counter (`attempts`).** Caps online brute-force. After `max_attempts`
  (default 5) the code is dead — even within the TTL — forcing a fresh request.
- **Single-use (`consumed_at`).** Once a code verifies, it is consumed so it cannot be
  replayed. Requesting a new code marks prior unconsumed codes for that user consumed,
  guaranteeing at most one live code per user.

---

## 3. Module / boundary layout

### New package `internal/email` (preferred — mirrors `internal/push`)

The Emailer lives in its **own package**, not inside `auth`. Justification: it mirrors
the existing `internal/push` package exactly (interface + StubX + RealX + `New(...)`
constructor selecting on whether creds are configured), it has zero auth-domain
knowledge (it just sends a message), and it is reusable by future domains
(notifications, password reset). Keeping it out of `auth` avoids a `push`-vs-`auth`
asymmetry and keeps the auth package focused on auth logic.

```
internal/email/email.go        NEW  -- Emailer interface, StubEmailer, SMTPEmailer, New()
```

### New files inside `internal/auth`

```
internal/auth/email_otp.go     NEW  -- OTP generation/hash helpers, OTP service methods
internal/auth/firebase.go      NEW  -- FirebaseVerifier interface + real impl + stub
```

Placement rationale:
- `firebase.go` is a **sibling of `oauth.go`** (`VerifyGoogleToken`/`VerifyAppleToken`)
  — same role: verify an externally-issued ID token, return internal claims. It belongs
  in `auth` because it produces auth-domain claims.
- `email_otp.go` holds the OTP-specific service logic and the small code-gen/compare
  helpers, keeping `service.go` from ballooning. (Alternatively the methods can live in
  `service.go`; either is fine — keeping them in `email_otp.go` localizes the feature.)

### Existing files that change

| File | Change |
| --- | --- |
| `internal/auth/dto.go` | Add `phone`/`phone_verified`/`phone_verified_at` to `User` model + GORM tags; add `EmailOTP` model; add new request DTOs. |
| `internal/auth/repository.go` | Add interface methods + `PGRepository` impls (find-by-phone, OTP create/find/consume/increment, mark-email-verified, set-phone-verified). |
| `internal/auth/service.go` | Extend `NewService` signature to accept `Emailer` + `FirebaseVerifier`; add service methods (see §4). |
| `internal/auth/handler.go` | Add 3 public routes + handlers; extend `writeAuthError` for new sentinels. |
| `internal/config/config.go` | Add SMTP, OTP, Firebase-auth config (see §5). |
| `cmd/api/main.go` | Construct `email.New(...)` + Firebase verifier near the `push.New(...)` line; inject into `auth.NewService(...)`. |
| `.env.example` | Add new keys. |

---

## 4. Interfaces & signatures

### 4.1 Emailer (`internal/email/email.go`) — mirrors `push.Pusher`

```go
package email

// Emailer sends transactional emails.
type Emailer interface {
    SendOTP(ctx context.Context, to, code string) error
}

// StubEmailer logs the code instead of sending (dev default).
type StubEmailer struct{}
func (e *StubEmailer) SendOTP(ctx context.Context, to, code string) error // logs via slog, returns nil

// SMTPEmailer sends via net/smtp (stdlib — no new dependency).
type SMTPEmailer struct { /* host, port, user, pass, from */ }
func NewSMTPEmailer(host, port, user, pass, from string) (*SMTPEmailer, error)
func (e *SMTPEmailer) SendOTP(ctx context.Context, to, code string) error

// New returns a StubEmailer when host is empty, otherwise an SMTPEmailer.
// Mirrors push.New(credentialsPath).
func New(host, port, user, pass, from string) (Emailer, error)

var _ Emailer = (*StubEmailer)(nil)
var _ Emailer = (*SMTPEmailer)(nil)
```

Design notes:
- Interface is 1 method (small interface, per Go proverbs). `SendOTP` is named for the
  one use case we have today; a generic `Send(to, subject, body)` is deferred until a
  second caller exists (avoid premature generalization).
- **No new dependency**: use stdlib `net/smtp` (a little recode > a big dependency).
- The interface is defined in `email` (the producer) here rather than at the consumer,
  *consciously diverging* from "define interfaces where consumed" — because it mirrors
  the established `push.Pusher` convention in this repo, and `auth` will reference the
  concrete `email.Emailer` type the same way it would `push.Pusher`. Consistency with
  the existing repo pattern wins. (If a test needs to mock it, `auth` can declare a
  tiny local interface or accept `email.Emailer` and pass a stub.)

### 4.2 FirebaseVerifier (`internal/auth/firebase.go`) — sibling of OAuth verify funcs

```go
package auth

// FirebaseClaims is the internal view of a verified Firebase ID token.
type FirebaseClaims struct {
    UID   string // Firebase user id (token Subject)
    Phone string // E.164, from "phone_number" claim
}

// FirebaseVerifier verifies a Firebase ID token. Interface (not bare func) so the
// stub can be injected in dev/tests — mirrors the auth.Verifier (face scan) pattern.
type FirebaseVerifier interface {
    Verify(ctx context.Context, idToken string) (*FirebaseClaims, error)
}

// FirebaseAuthVerifier wraps firebase.google.com/go/v4/auth.Client.
type FirebaseAuthVerifier struct { client *fbauth.Client }
func NewFirebaseAuthVerifier(credentialsPath string) (*FirebaseAuthVerifier, error)
func (v *FirebaseAuthVerifier) Verify(ctx context.Context, idToken string) (*FirebaseClaims, error)

// StubFirebaseVerifier accepts a JSON proof in development only (mirrors StubVerifier).
type StubFirebaseVerifier struct{}
func (v *StubFirebaseVerifier) Verify(ctx context.Context, idToken string) (*FirebaseClaims, error)

var _ FirebaseVerifier = (*FirebaseAuthVerifier)(nil)
var _ FirebaseVerifier = (*StubFirebaseVerifier)(nil)

// New selects the implementation: StubFirebaseVerifier when credentialsPath is empty,
// otherwise FirebaseAuthVerifier. Mirrors push.New / email.New.
func NewFirebaseVerifier(credentialsPath string) (FirebaseVerifier, error)
```

Why an interface here but bare functions for OAuth: the OAuth funcs verify against
public JWKS with no SDK/credentials, so they are trivially testable as functions. The
Firebase path needs a credentialed SDK client, so an injectable interface (with a stub)
keeps it runnable in dev without creds and mockable in tests — same reasoning as the
existing face-scan `Verifier`.

`FirebaseAuthVerifier.Verify` uses the Admin SDK, which validates signature, audience
(the Firebase project), issuer, and expiry internally:

```go
tok, err := v.client.VerifyIDToken(ctx, idToken) // returns ErrTokenExpired etc. on failure
phone, _ := tok.Claims["phone_number"].(string)
// reject if phone == "" — this endpoint is phone-auth only
```

### 4.3 Credentials decision: reuse FCM credentials, dedicated config key

The Firebase Admin SDK app for auth and for FCM are the **same Firebase project** and
the same service-account JSON. We therefore **reuse the existing service-account file**
(`FCM_CREDENTIALS_PATH`) by default, but read it through a **dedicated config key**
`FIREBASE_CREDENTIALS_PATH` that *falls back to* `FCM_CREDENTIALS_PATH` when unset.

Justification:
- One service account, one credentials file — no reason to duplicate the JSON.
- A dedicated key (with fallback) future-proofs the (unlikely) case where auth and
  messaging are split across projects, without forcing ops to set two paths today.
- We construct a **separate `firebase.App` / `auth.Client`** in `NewFirebaseAuthVerifier`
  (it does its own `firebase.NewApp(...)` like `push.NewFirebasePusher` does) rather
  than sharing an app instance, to avoid coupling the `push` and `auth` packages. The
  cost is one extra in-process app object at startup — negligible.

### 4.4 New repository methods (`AuthRepository`)

```go
// users
FindUserByPhone(ctx context.Context, phone string) (*User, error)   // ErrNotFound when absent
MarkEmailVerified(ctx context.Context, userID uuid.UUID) error      // sets is_email_verified=true
SetPhoneVerified(ctx context.Context, userID uuid.UUID, phone string) error // sets phone, phone_verified, phone_verified_at

// email_otps
CreateEmailOTP(ctx context.Context, otp *EmailOTP) error
FindActiveEmailOTP(ctx context.Context, userID uuid.UUID) (*EmailOTP, error) // latest unconsumed; ErrNotFound otherwise
IncrementEmailOTPAttempts(ctx context.Context, id uuid.UUID) error
ConsumeEmailOTP(ctx context.Context, id uuid.UUID) error            // sets consumed_at=NOW()
ConsumeAllUserEmailOTPs(ctx context.Context, userID uuid.UUID) error // invalidate prior codes on re-request
```

All follow the existing `PGRepository` style: `r.db.WithContext(ctx)`, map
`gorm.ErrRecordNotFound` to `ErrNotFound`, wrap other errors with `fmt.Errorf("...: %w")`,
use `gorm.Expr("NOW()")` for timestamps (as `SetVerifiedGender` and
`RevokeRefreshToken` already do).

### 4.5 New service methods (`Service`)

```go
// Feature A
func (s *Service) RequestEmailOTP(ctx context.Context, email string) error
func (s *Service) VerifyEmailOTP(ctx context.Context, email, code string) (*AuthResponse, error)

// Feature B
func (s *Service) PhoneFirebaseLogin(ctx context.Context, idToken string) (*AuthResponse, error)
```

`Service` struct + constructor gain two dependencies:

```go
type Service struct {
    repo      AuthRepository
    jwt       *JWTService
    cfg       *config.Config
    faceVerif Verifier
    emailer   email.Emailer       // NEW
    fbVerif   FirebaseVerifier    // NEW
}

func NewService(repo AuthRepository, jwt *JWTService, cfg *config.Config,
    faceVerif Verifier, emailer email.Emailer, fbVerif FirebaseVerifier) *Service
```

Behavior sketches:

`RequestEmailOTP(email)`:
1. `FindUserByEmail`. If `ErrNotFound`, **return nil (success)** — do not reveal whether
   the email exists (anti-enumeration). If already `is_email_verified`, also return nil.
2. `ConsumeAllUserEmailOTPs(userID)` to invalidate any prior code.
3. Generate code with `crypto/rand` (see helper below), `CreateEmailOTP` with
   `code_hash=sha256(code)`, `expires_at=now+cfg.OTP.TTL`, `attempts=0`.
4. `emailer.SendOTP(ctx, email, code)`. Email-send failure is returned as a 500-class
   error (the code is stored; the user can retry). Generation/send is fast; no goroutine.

`VerifyEmailOTP(email, code)`:
1. `FindUserByEmail` → `ErrNotFound` maps to `ErrBadRequest` (generic).
2. `FindActiveEmailOTP(userID)` → none/expired → `ErrBadRequest` ("invalid or expired code").
3. If `attempts >= cfg.OTP.MaxAttempts` → `ErrBadRequest`.
4. Compare `sha256(code)` to `code_hash` (constant-time `subtle.ConstantTimeCompare`).
   On mismatch: `IncrementEmailOTPAttempts`, return `ErrBadRequest`.
5. On match: `ConsumeEmailOTP(id)`, `MarkEmailVerified(userID)`, then
   `issueTokens(ctx, user)` (reuse existing).

`PhoneFirebaseLogin(idToken)`:
1. `claims, err := s.fbVerif.Verify(ctx, idToken)` → on err return `ErrUnauthorized`.
2. Reject empty `claims.Phone` → `ErrBadRequest`.
3. `FindUserByPhone(claims.Phone)`:
   - found → `issueTokens`.
   - `ErrNotFound` → create `User{ID, Phone:&phone, PhoneVerified:true, Role:user,
     VerifiedGender:unverified}` (no email/password). Email column: see open question
     §7. Then `issueTokens`.
4. (Account-linking is out of scope for v1 — see §6/§7.)

Code generation helper (in `email_otp.go`):

```go
// 6-digit numeric code using crypto/rand (NOT math/rand).
func generateOTPCode(n int) (string, error) // n = cfg.OTP.Length
```

### 4.6 New DTOs (`dto.go`)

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

type EmailOTP struct {
    ID         uuid.UUID  `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
    UserID     uuid.UUID  `gorm:"column:user_id;not null"`
    CodeHash   string     `gorm:"column:code_hash;not null"`
    ExpiresAt  time.Time  `gorm:"column:expires_at;not null"`
    ConsumedAt *time.Time `gorm:"column:consumed_at"`
    Attempts   int        `gorm:"column:attempts;not null;default:0"`
    CreatedAt  time.Time  `gorm:"not null;default:now()"`
}
```

`User` model gains: `Phone *string`, `PhoneVerified bool`, `PhoneVerifiedAt *time.Time`
with matching GORM column tags. `UserResponse`/`ToResponse` unchanged unless the spec
author wants to expose phone (recommend leaving `UserResponse` as-is for v1).

### 4.7 New routes (`handler.go`, mounted in `RegisterPublic`)

```
POST /api/v1/auth/email/otp/request    -> requestEmailOTP   (always 200 {} on success)
POST /api/v1/auth/email/otp/verify     -> verifyEmailOTP    (200 AuthResponse)
POST /api/v1/auth/phone/firebase       -> phoneFirebase     (200 AuthResponse)
```

All public, mounted on the existing rate-limited `authPublic` group (the
`middleware.AuthRateLimit()` group at `cmd/api/main.go:221`). Handlers follow the exact
existing shape: `c.ShouldBindJSON` → `validator.Validate` → service call →
`writeAuthError` on error → `httpx.OK`/`httpx.Created`. Extend `writeAuthError` only if
new sentinels are introduced (the proposed flows reuse `ErrUnauthorized`/`ErrBadRequest`,
so no change needed there — but verify `ErrBadRequest` maps to a 400/422 acceptable to
the mobile team).

---

## 5. Config + env additions

Add to `internal/config/config.go` (plain `getEnv`/`getIntEnv` style, no viper):

```go
SMTP struct {
    Host string // SMTP_HOST   (empty => StubEmailer)
    Port string // SMTP_PORT   (default "587")
    User string // SMTP_USER
    Pass string // SMTP_PASS
    From string // SMTP_FROM
}
OTP struct {
    Length      int           // OTP_LENGTH        default 6
    TTL         time.Duration // OTP_TTL           default 10m
    MaxAttempts int           // OTP_MAX_ATTEMPTS  default 5
}
Firebase struct {
    CredentialsPath string // FIREBASE_CREDENTIALS_PATH; fallback to FCM_CREDENTIALS_PATH
}
```

Loading rules:
- `cfg.Firebase.CredentialsPath = getEnv("FIREBASE_CREDENTIALS_PATH", cfg.FCM.CredentialsPath)`
  (so it inherits FCM's path when not separately set).
- None of these are *required* — empty SMTP host and empty Firebase creds both select
  the stub implementations, so the app boots in dev with zero new env. (Matches how
  `FCM_CREDENTIALS_PATH=""` already yields `StubPusher`.)

`.env.example` additions:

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

`cmd/api/main.go` wiring (near the existing `push.New` at line 90, inject at line 132):

```go
emailer, err := email.New(cfg.SMTP.Host, cfg.SMTP.Port, cfg.SMTP.User, cfg.SMTP.Pass, cfg.SMTP.From)
// handle err like push.New
fbVerif, err := auth.NewFirebaseVerifier(cfg.Firebase.CredentialsPath)
// handle err
...
authSvc := auth.NewService(authRepo, jwt, cfg, faceVerif, emailer, fbVerif)
```

---

## 6. Security considerations

| Concern | Mitigation |
| --- | --- |
| **OTP brute-force (online)** | `attempts` counter caps guesses (default 5) per code; code dies on cap. TTL (10m) bounds the window. Endpoints sit behind the existing `AuthRateLimit()` group, capping request volume per client. |
| **OTP storage compromise** | Codes stored as `sha256(code)`, never plaintext. Low entropy is acceptable because attempt-limiting + TTL bound the attack, not hash cost. |
| **Constant-time compare** | Verify uses `crypto/subtle.ConstantTimeCompare` on the hash to avoid timing oracles. |
| **Code randomness** | `crypto/rand`, never `math/rand` — predictable codes would be guessable. |
| **Replay** | Single-use via `consumed_at`; re-request consumes prior codes (one live code per user). |
| **Email enumeration** | `email/otp/request` always returns `200 {}` regardless of whether the email exists or is already verified. Verify returns a generic "invalid or expired code" without distinguishing missing user vs wrong code. |
| **Firebase token: audience/issuer/expiry** | `client.VerifyIDToken` validates signature, `aud` (Firebase project), `iss`, and `exp` against the project's keys. We additionally reject tokens with an empty `phone_number` claim so an ID token minted via a non-phone provider can't be replayed on this endpoint. |
| **Firebase token: revocation** | (Optional, open question §7) `VerifyIDTokenAndCheckRevoked` adds a round-trip; default to plain `VerifyIDToken` for latency, revisit if abuse appears. |
| **Phone uniqueness / hijacking** | Partial unique index enforces one account per E.164 phone. Because the SMS OTP was verified by Firebase, possession of the number is proven before find-or-create. |
| **Account linking** | v1 does NOT auto-link a Firebase phone to an existing email account (avoids takeover where someone with a phone claims an existing email user). Phone login creates/uses a phone-keyed account. Linking is a deliberate future feature (§7). |
| **OTP not gating token issuance** | Note the existing `signup` already issues tokens with `is_email_verified=false`. Email OTP raises the verified flag but does not currently block app access — confirm with product whether unverified users should be access-limited (§7). |

---

## 7. Edge cases & open questions (for the spec author)

1. **Email column for phone-only users.** `users.email` is `UNIQUE NOT NULL` today.
   A phone-first user has no email. Options: (a) make `email` nullable in `000012`
   with a partial unique index (cleanest, but touches existing constraint); (b)
   synthesize a placeholder email (ugly, collision-prone). **Recommendation: (a)** —
   add to migration `000012`: drop the `NOT NULL` on `email`, replace the unique
   constraint with a partial unique index `WHERE email IS NOT NULL AND deleted_at IS
   NULL`. Spec author must confirm no code assumes non-null email beyond what we saw.
2. **Should unverified-email users be access-restricted?** Today signup issues full
   tokens. Decide whether some endpoints require `is_email_verified=true`.
3. **OTP request rate per user.** The global `AuthRateLimit()` covers per-client rate;
   consider a per-user/per-email cooldown (e.g. one code per 60s) to prevent email-bomb
   abuse. Could be enforced via `created_at` of the latest OTP. Decide if v1 needs it.
4. **Firebase revocation check** — plain `VerifyIDToken` vs `VerifyIDTokenAndCheckRevoked`.
5. **Account linking** — should a logged-in email user be able to attach a verified
   phone (and vice-versa)? Out of scope for v1; design a `/auth/phone/link` authed
   endpoint later.
6. **Expired-OTP cleanup.** `email_otps` grows unbounded. Decide: rely on a future
   periodic cleanup job, or `DELETE` consumed/expired rows opportunistically on request.
   Not blocking for v1 (volume is low).
7. **`StubFirebaseVerifier` proof format** — define the dev JSON shape (e.g.
   `{"uid":"...","phone_number":"+15551234567"}`) and gate on `APP_ENV=development`
   exactly like `StubVerifier` does.
8. **SMTP timeout** — `SMTPEmailer.SendOTP` must apply a context timeout
   (every external call gets one); pick a value (e.g. 10s, matching the FCM batch timeout).

---

## 8. Rollout / migration plan

1. **Migration ordering.** Single new migration pair `000012_add_phone_and_email_otp.{up,down}.sql`
   (latest applied is `000011`). It is purely additive to `users` (new nullable columns +
   index) plus a new table — safe to apply online; no data backfill. If open question #1
   is accepted, the same migration also relaxes `email` to nullable + partial unique
   index (review carefully: dropping a unique constraint and recreating as partial index
   should be done in one transaction; verify Postgres can do it without a long lock at
   current table size).
2. **Backward compatibility.** Existing `signup`/`login`/`refresh`/`oauth` paths are
   untouched. New columns default to `FALSE`/`NULL`; existing rows are valid. The new
   `NewService` signature is the only breaking change in code, and it is wired in exactly
   one place (`cmd/api/main.go`).
3. **Stub-by-default (dev runs with no new creds).** `email.New("")` → `StubEmailer`
   (logs the OTP code), `auth.NewFirebaseVerifier("")` → `StubFirebaseVerifier`. So a
   developer with no SMTP server and no Firebase service account can run both flows end
   to end locally — identical philosophy to the existing `StubPusher`/`StubVerifier`.
4. **Production enablement.** Set `SMTP_*` to enable real email; set
   `FIREBASE_CREDENTIALS_PATH` (or rely on `FCM_CREDENTIALS_PATH`) to enable real
   Firebase verification. No code change required to flip from stub to real.
5. **Rollback.** `000012` down migration drops the new table/columns. Since no existing
   flow depends on them, rollback is safe provided no production user has yet been
   created phone-only (if #1 made email nullable, rolling back requires those rows to
   have emails — coordinate before enabling phone signup in prod).

---

## 9. Handoff to Quill

Quill should produce an implementation plan covering, in dependency order:

1. Migration `000012` (decide #1 email-nullability first).
2. `internal/email/email.go` (Emailer + Stub + SMTP + `New`) — standalone, testable.
3. `internal/auth/firebase.go` (FirebaseVerifier + real + stub + `NewFirebaseVerifier`).
4. `dto.go` model + DTO additions; `repository.go` interface + impl additions.
5. `email_otp.go` (OTP helpers + service methods); phone-login service method.
6. `service.go` struct/constructor extension.
7. `handler.go` routes + handlers; `writeAuthError` review.
8. `config.go` + `.env.example`.
9. `cmd/api/main.go` wiring.

Key invariants for the plan to enforce:
- `crypto/rand` for codes; `subtle.ConstantTimeCompare` for verification.
- sha256 hashing of codes (reuse the existing `sha256Hash` helper).
- Stub-by-default selection in both `New(...)` constructors.
- Reuse `issueTokens` for all token issuance — do not duplicate token logic.
- All repo methods map `gorm.ErrRecordNotFound` → `ErrNotFound`.
- No new third-party dependency for email (stdlib `net/smtp`); Firebase Admin SDK is
  already vendored.
```
