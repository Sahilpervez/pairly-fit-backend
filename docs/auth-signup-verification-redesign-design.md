# Auth Signup & Verification Redesign — Design

**Date:** 2026-06-15
**Status:** Approved (design); pending implementation plan
**Owner:** backend
**Scope:** Email/password signup + email-OTP verification, phone (Firebase) signup/signin, and OAuth (Google/Apple) response consistency.

---

## 1. Context & problem

The current auth flow is inconsistent and insecure for email/password:

- `POST /auth/signup` (email+password) **returns full app tokens immediately** — there is no email-verification gate. An unverified email can use the app.
- `POST /auth/login` **does not check `is_email_verified`** — unverified users can log in.
- The existing `POST /auth/email/otp/request` + `/auth/email/otp/verify` are a bolt-on "verify an existing user" flow, disconnected from signup.
- Phone (`POST /auth/phone/firebase`) works (verifies a Firebase ID token, find-or-creates a user) but the response can't tell the app whether the user is new (→ onboarding) or returning (→ home), and returns no structured phone fields.

The DB already supports most of what we need: `users.is_email_verified`, `users.phone/phone_verified`, `users.onboarding_completed`, and an `email_otps` table (`code_hash`, `expires_at`, `consumed_at`, `attempts`). Missing: a binding token on the OTP, structured phone columns, and the gating/flow logic.

## 2. Goals / non-goals

**Goals**
- Email signup creates an **unverified** user, sends an OTP asynchronously, and returns only a short-lived **verification-identity token** (not app tokens).
- A dedicated verify endpoint exchanges (verification token + OTP) for full app tokens.
- Unverified users can **never** obtain app tokens via login — they are routed back to the OTP screen.
- Phone signup/signin returns full tokens plus an `auth_mode` so the app routes correctly; phone is represented as `country_code` + `phone_number`.
- A consistent `auth_mode` (`signup`|`signin`) on **all** token-issuing responses (email verify, login, phone, Google, Apple), plus `onboarding_completed` on the user object as the primary routing signal.

**Non-goals (this iteration)**
- A cleanup/expiry job for never-verified users (they linger; re-signup resumes — see §10).
- Changing OAuth (Google/Apple) verification logic — only their response gains `auth_mode`.
- Changing the bcrypt/JWT/refresh-token mechanics (cost 12, 15m access, 30d refresh) or the Supabase ES256 minting.

## 3. Design decisions (resolved)

1. **Async email delivery → background goroutine.** Signup returns immediately; a goroutine sends the OTP via SMTP. OTP is short-lived and the user can tap "Resend", so durable retry (outbox) is unnecessary overhead. (Dev still uses `StubEmailer`, which logs the code.)
2. **Routing signal → both `auth_mode` and `onboarding_completed`.** `auth_mode` (`signup`|`signin`) is on every token-issuing response; `user.onboarding_completed` is exposed and is the **primary** signal the app routes on (correctly handles a returning user who never finished onboarding). `auth_mode` is a supplementary hint.
3. **Phone format → client sends `country_code` + `phone_number`.** The mobile app already collected them. The backend re-verifies the Firebase ID token, asserts that `country_code + phone_number` compose the Firebase-verified E.164 (reject on mismatch), and stores/echoes all three. No new dependency.
4. **`auth_mode` on OAuth too.** Google/Apple responses also carry `auth_mode` (`signup` when the account was just created, `signin` when it already existed) for a uniform contract.

## 4. Data model changes

### Migration: `email_otps`
Add a per-send binding token (so a leaked code is useless without the token the signing client holds):
```sql
ALTER TABLE email_otps ADD COLUMN verify_token_hash TEXT NOT NULL DEFAULT '';
-- backfill default only for the migration; new rows always set it.
```
Semantics: exactly one **active** (unconsumed, unexpired) OTP per user. A resend consumes the old row and inserts a new one with a **fresh code and a fresh `verify_token_hash`**.

### Migration: `users` (phone breakdown)
```sql
ALTER TABLE users ADD COLUMN phone_country_code TEXT;  -- e.g. "+1"
ALTER TABLE users ADD COLUMN phone_national     TEXT;  -- e.g. "4155552671"
-- existing `phone` keeps the full E.164 ("+14155552671")
```

### Config
- `OTP_TTL` default **3m** (was 10m).
- New `OTP_RESEND_COOLDOWN` default **30s** — minimum interval between sends for a given user.
- Existing: `OTP_LENGTH=6`, `OTP_MAX_ATTEMPTS=5`, auth group rate limit 10/min/IP.

## 5. Endpoints

| Method | Path | Body | Success | Notes |
|---|---|---|---|---|
| POST | `/auth/signup` | `{email, password}` | **201** `{verification_token, expires_in, email}` | creates unverified user; fires OTP email in a goroutine; **no app tokens** |
| POST | `/auth/email/verify` *(new)* | `{verification_token, code}` | **200** `AuthResponse` (`auth_mode:"signup"`) | marks verified, consumes OTP, issues tokens |
| POST | `/auth/email/otp/resend` *(new)* | `{verification_token}` | **200** `{verification_token, expires_in}` | rotates code+token; cooldown-guarded |
| POST | `/auth/login` | `{email, password}` | verified → **200** `AuthResponse` (`auth_mode:"signin"`); unverified → **403** `{code:"email_not_verified", verification_token}` (+ auto-resend OTP) | the gate |
| POST | `/auth/phone/firebase` | `{id_token, country_code, phone_number}` | **200** `AuthResponse` (`auth_mode:"signup"|"signin"`) | re-verifies Firebase token; asserts E.164 match |
| POST | `/auth/oauth/google` | `{id_token}` | **200** `AuthResponse` (`auth_mode:"signup"|"signin"`) | unchanged logic + `auth_mode` |
| POST | `/auth/oauth/apple` | `{id_token}` | **200** `AuthResponse` (`auth_mode:"signup"|"signin"`) | unchanged logic + `auth_mode` |

**Removed:** `POST /auth/email/otp/request` (its role is folded into signup + resend).

## 6. Response contract

`AuthResponse` (all token-issuing endpoints):
```jsonc
{
  "data": {
    "auth_mode": "signup",                 // "signup" | "signin"
    "access_token": "...",
    "refresh_token": "...",
    "expires_in": 1800,
    "supabase_token": "...",
    "supabase_token_expires_in": 3600,
    "user": {
      "id": "...",
      "role": "...",
      "verified_gender": "...",
      "is_premium": false,
      "created_at": "...",
      "onboarding_completed": false,        // primary routing signal
      "email": "a@b.com",                    // null for phone-only accounts
      "phone": "+14155552671",               // null for email-only accounts
      "country_code": "+1",                  // null for email-only accounts
      "phone_number": "4155552671"           // null for email-only accounts
    }
  }
}
```

Signup response (not yet authenticated):
```jsonc
{ "data": { "verification_token": "<base64url>", "expires_in": 180, "email": "a@b.com" } }
```

Unverified-login response (`403`):
```jsonc
{ "error": { "code": "email_not_verified", "message": "..." },
  "data": { "verification_token": "<base64url>", "expires_in": 180 } }
```
*(Exact envelope follows the existing `httpx` error shape; `verification_token` is surfaced so the app can resume verification. Final envelope confirmed during implementation.)*

One **unified** `UserResponse` carries both email and phone fields (nullable) rather than two shapes. **snake_case** throughout (`country_code`, `phone_number`).

## 7. Flow logic

### Email signup — `POST /auth/signup`
1. Validate `{email, password}` (email format; password ≥ 8).
2. If email exists:
   - **verified** → `409` "account exists, please log in."
   - **unverified** → treat as resend (continue at step 4 with the existing user).
3. Else create user with `is_email_verified=false`, `password_hash=bcrypt(pw, cost 12)`.
4. Consume any active OTP for the user; generate `code` (6-digit `crypto/rand`) and `verify_token` (32 random bytes, base64url). Store an `email_otps` row with `code_hash=sha256(code)`, `verify_token_hash=sha256(verify_token)`, `expires_at=now+3m`, `attempts=0`.
5. `go sendOTPEmail(email, code)` (background; logged in dev via `StubEmailer`).
6. Return `201 {verification_token, expires_in, email}`.

### Email verify — `POST /auth/email/verify`
1. Find the active OTP whose `verify_token_hash == sha256(verification_token)`.
2. Reject (`400`/`401` per envelope) if: not found, expired, `attempts >= 5`.
3. Constant-time compare `sha256(code) == code_hash`. Mismatch → increment `attempts`, reject.
4. On match → consume OTP, set `is_email_verified=true`, issue tokens with `auth_mode="signup"`.

### Email resend — `POST /auth/email/otp/resend`
1. Resolve the user from the `verification_token` (active OTP lookup).
2. Enforce `OTP_RESEND_COOLDOWN` since the last send (else `429`).
3. Rotate: consume old OTP, create a new one (new `code`, new `verify_token`), `go sendOTPEmail`.
4. Return `200 {verification_token, expires_in}` (the **new** token).

### Login — `POST /auth/login`
1. Find user by email; bcrypt-compare. Generic `401` on any credential failure (no enumeration).
2. **If `is_email_verified == false`:** do **not** issue tokens. Generate a fresh OTP+token (subject to cooldown), `go sendOTPEmail`, return `403 {code:"email_not_verified", verification_token, expires_in}`.
3. Else update `last_seen_at`, issue tokens with `auth_mode="signin"`.

### Phone — `POST /auth/phone/firebase`
1. Re-verify `id_token` via Firebase Admin SDK → get verified E.164 phone claim.
2. Assert `normalize(country_code + phone_number) == verified_e164`; mismatch → `400`.
3. Find user by phone (E.164):
   - found → `auth_mode="signin"`.
   - not found → create (`phone`, `phone_country_code`, `phone_national`, `phone_verified=true`), `auth_mode="signup"`.
4. Issue tokens.

### OAuth — `POST /auth/oauth/{google,apple}`
Unchanged verification + find-or-create. Set `auth_mode="signup"` when the account is created in this call, `"signin"` otherwise. Issue tokens.

## 8. Edge cases
- **Re-signup, unverified email** → resend (new code+token), **`201`** (same shape as a fresh signup). **Re-signup, verified email** → `409`.
- **Resend/login spam** → `OTP_RESEND_COOLDOWN` + the 10/min/IP auth limiter.
- **Expired OTP at verify** → reject; the app calls resend.
- **Wrong code 5×** → OTP locked (`attempts` cap); the app calls resend for a fresh one.
- **E.164 mismatch on phone** → `400` (client-supplied parts must match the Firebase-verified number).
- **Stale `verification_token` after a resend** → old token's OTP row is consumed, so it fails verify (intended).

## 9. Security / hardening
- `verify_token`: 32 random bytes (`crypto/rand`), returned base64url, stored **hashed** (`sha256`); rotated every send.
- OTP: 6-digit `crypto/rand`, `sha256`-hashed, 3-min TTL, 5-attempt cap, **constant-time** compare.
- Login never leaks credential validity (generic `401`); the verified/unverified branch only triggers **after** a successful password check, so it doesn't reveal password validity for unverified accounts beyond what the user already knows.
- Email/password verification is fully first-party (no Firebase). Firebase is used **only** for phone OTP and Google/Apple; in all those cases the backend re-verifies the provider token via the Admin SDK / provider keys and then mints its own JWTs.

## 10. Out of scope / future
- Cleanup job for never-verified users (purge `is_email_verified=false` accounts older than N days). For now they linger and re-signup resumes.
- Configurable resend max-per-hour beyond the simple cooldown.
- "Magic link" email verification as an alternative to OTP.

## 11. File-by-file change map (for planning)
- `migrations/0000NN_email_otp_verify_token.{up,down}.sql` — `email_otps.verify_token_hash`.
- `migrations/0000NN_users_phone_breakdown.{up,down}.sql` — `users.phone_country_code`, `users.phone_national`.
- `internal/config/config.go` — `OTP_TTL` default 3m; `OTP_RESEND_COOLDOWN`.
- `internal/auth/dto.go` — `SignUpResponse`, `VerifyEmailRequest`, `ResendOTPRequest`; `PhoneFirebaseRequest` (+country_code, phone_number); `AuthResponse.auth_mode`; `UserResponse` (+onboarding_completed, phone, country_code, phone_number); `EmailOTP.VerifyTokenHash`.
- `internal/auth/email_otp.go` — rewrite `RequestEmailOTP`/`VerifyEmailOTP` into `SignUp`-driven OTP issue + `VerifyEmail` + `ResendOTP`; helpers for token gen/hash; phone E.164 assembly+check in `PhoneFirebaseLogin`.
- `internal/auth/service.go` — `SignUp` (unverified + OTP + token), `Login` gate, `issueTokens(authMode)`, OAuth `auth_mode`.
- `internal/auth/handler.go` — new routes (`/email/verify`, `/email/otp/resend`), modified `signUp`/`login`/`phoneFirebase` responses; remove `/email/otp/request`; updated Swagger annotations.
- `internal/auth/repository.go` — OTP queries for the token-based lookup + cooldown timestamp; phone column writes.
- `internal/email/email.go` — unchanged interface; confirm `SendOTP` is goroutine-safe.
- Tests: `internal/auth/*_test.go` per §6 testing in the parent design.

## 12. Testing strategy
- **Unit (hand-written fakes; testify assert/require only):** signup (new / existing-unverified / existing-verified-409), verify (valid / expired / wrong-code / wrong-token / max-attempts), resend (cooldown 429), login (verified-signin / unverified-403-gate), phone (new=signup / existing=signin / E.164-mismatch-400), oauth auth_mode (new vs existing).
- **Live smoke (StubEmailer logs the code):** signup → read OTP from `docker compose logs api` → verify → tokens; resend within cooldown → 429; unverified login → 403 + token; phone signup vs signin; assert `auth_mode` + `onboarding_completed` + phone fields in responses.
