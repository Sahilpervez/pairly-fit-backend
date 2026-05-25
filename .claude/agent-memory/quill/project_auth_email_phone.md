---
name: auth-email-otp-firebase-phone
description: Email-OTP + Firebase-phone auth feature for pairly-fit; spec at docs/auth-firebase-otp-spec.md; the email-nullable ripple is the key risk
metadata:
  type: project
---

Two new auth flows specced 2026-05-23 (spec: `docs/auth-firebase-otp-spec.md`, design: `docs/auth-firebase-otp-design.md`): backend-generated email OTP, and Firebase phone (verify client ID token, find-or-create phone-keyed user). Migration `000012`. New `internal/email` package + `internal/auth/firebase.go` + `internal/auth/email_otp.go`.

**Why:** Phone-only users have no email, so `000012` makes `users.email` nullable. The orchestrator pre-resolved the design's 8 open questions (no gating, no cooldown, plain VerifyIDToken, no linking, no cleanup, stub gated on APP_ENV=development, 10s SMTP timeout).

**How to apply:** The load-bearing risk is the email-nullable cascade — auth `User.Email` must become `*string`, touching `service.go` signup/oauth literals and `ToResponse`. The `admin` package is intentionally NOT changed (GORM scans NULL→""). Firebase Admin auth subpackage (`app.Auth`, `tok.UID`, `tok.Claims["phone_number"]`) ships in the already-vendored `firebase.google.com/go/v4 v4.19.0` (currently `// indirect`). Related: [[feedback-verify-atlas-signatures]], [[project-pairly-fit]].
