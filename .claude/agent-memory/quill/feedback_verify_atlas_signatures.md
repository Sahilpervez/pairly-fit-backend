---
name: feedback-verify-atlas-signatures
description: Always re-verify constructor signatures and interface contracts when turning an Atlas design doc into a Quill spec — Atlas designs are sometimes wrong about specifics
metadata:
  type: feedback
---

When turning an Atlas design doc into a file-by-file Quill spec, do NOT trust the design doc's specific function signatures, factory names, or "structural satisfaction will just work" claims. Re-verify each one with Read/Grep before writing the spec.

**Why:** On the pairly-fit Phase 3 spec (2026-05-15), the Atlas design doc claimed:
- `auth.NewFaceScanVerifier(cfg)` exists — it does NOT; only `&auth.StubVerifier{}` does.
- `push.New()` and `storage.New()` are single-return — both are `(T, error)` two-return.
- `*match.PGRepository` satisfies `discovery.MatchNotifier` structurally — it does NOT (no `NotifyMatch` method).
- `*user.PGRepository` satisfies `discovery.UserRepository` structurally — it does NOT (no `FindUserByID` returning `*discovery.UserProfile`).
- `*coach.PGRepository` satisfies `upgrade.CoachRepository` — types differ (`coach.CoachProfile` vs `upgrade.CoachProfile`), so a field-copy adapter is required.

Catching these in the spec phase prevents @forge from hitting compile errors mid-implementation. Each was caught by a single targeted grep against the consumer-side interface declaration and the producer-side method list.

**How to apply:** For each cross-domain wiring claim in an Atlas doc, grep both sides (the interface and the candidate implementation). If method names or types don't line up exactly, the spec must call out the adapter explicitly with a code sketch. Treat Atlas's "should just work structurally" hedges as red flags requiring verification, not as accepted design.

Related: [[project-pairly-fit]] for the project context, [[feedback-gorm-vs-sqlx]] for another instance of Atlas vs reality.
