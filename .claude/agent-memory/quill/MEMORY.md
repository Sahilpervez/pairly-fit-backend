# Quill Memory Index

- [Project: pairly.fit backend](project_pairly_fit.md) — Greenfield Go+Gin+GORM+Postgres gym-buddy matching app; Phase 5 Atlas design + B1 spec written 2026-05-25; ready for Forge
- [Feedback: GORM vs sqlx tension](feedback_gorm_vs_sqlx.md) — Atlas spec mandates GORM; golang-database skill recommends sqlx/pgx; Atlas wins per CLAUDE.md hierarchy
- [Feedback: verify Atlas signatures](feedback_verify_atlas_signatures.md) — Atlas designs sometimes wrong about specific signatures and structural-satisfaction claims; re-grep both sides before promising "just works"
- [Project: email-OTP + Firebase-phone auth](project_auth_email_phone.md) — Spec at docs/auth-firebase-otp-spec.md; email-nullable cascade (User.Email→*string) is the key risk
