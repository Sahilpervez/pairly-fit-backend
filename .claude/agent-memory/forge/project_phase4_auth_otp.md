---
name: project-phase4-auth-otp
description: Email OTP + Firebase phone auth flows implemented; User.Email is now *string everywhere in auth package
metadata:
  type: project
---

Email OTP + Firebase phone auth added in migration 000012 + 11 source files.

**Why:** Two new mobile auth flows — backend-generated email OTP and Firebase phone verification — added to the Gin/GORM backend per spec `docs/auth-firebase-otp-spec.md`.

**Key facts:**
- `auth.User.Email` is now `*string` (was `string`). Admin package intentionally untouched (NULL scans as "" in GORM).
- `NewService` now takes 6 params: `(repo, jwt, cfg, faceVerif, email.Emailer, auth.FirebaseVerifier)`.
- Both new constructors (`email.New`, `auth.NewFirebaseVerifier`) return stubs when credential/host is empty.
- `firebase.google.com/go/v4` moved from indirect to direct in go.mod after `go mod tidy`.
- `github.com/stretchr/testify` added as a direct dependency (was transitive).
- 35 new unit tests: all green, no real DB or SMTP.

**Risks carried forward to @trace:**
- `net/smtp` timeout goroutine may outlive the 10s context timeout (noted in spec risks).
- Down migration (000012 down) is lossy if phone-only users exist — blocks rollback in prod.

**How to apply:** When extending auth or touching User model, remember Email is a pointer; always deref safely or use `stringPtr` helper.
