---
name: pairly.fit backend project context
description: Greenfield Go backend for gym-buddy matching app; full Atlas architecture defined; B1 spec written 2026-05-25
metadata:
  type: project
---

Greenfield Go + Gin + GORM + PostgreSQL backend for pairly.fit (Tinder-style gym-buddy matching). Full Atlas system design exists for Phase 5 (Supabase chat migration). Quill implementation plan produced 2026-05-07. Phase 5 Atlas design at docs/phase5-supabase-chat-design.md (§J.2 all resolved 2026-05-25). Phase 5 B1 spec at docs/phase5-b1-spec.md (written 2026-05-25, ready for Forge).

**Why:** New product, no existing code. All decisions flow from the Atlas design doc.

**How to apply:** When asked to plan or review any Phase 5 feature, start from docs/phase5-supabase-chat-design.md. For B1 implementation, the spec is at docs/phase5-b1-spec.md. B1 exit criteria: supabase db push clean, go build clean, login returns supabase_token, DELETE /users/me returns 204.
