---
name: GORM vs sqlx — Atlas decision wins
description: Atlas spec mandates GORM; golang-database skill recommends sqlx/pgx; Atlas design is authoritative
type: feedback
---

Use GORM (not sqlx/pgx) in the pairly.fit backend because the Atlas design explicitly specifies it.

**Why:** The golang-database skill recommends sqlx/pgx over ORMs for safety and query visibility. However, per CLAUDE.md the Atlas design is the authority for system-level decisions; the skill guides code style within that decision, not against it. The Atlas designer made a deliberate product-team choice.

**How to apply:** When writing or reviewing pairly.fit backend code, use GORM as the ORM. Do not suggest switching to sqlx/pgx unless the user asks Atlas to revisit the choice. Flag the tradeoff in plans so the user is aware, but do not block on it.
