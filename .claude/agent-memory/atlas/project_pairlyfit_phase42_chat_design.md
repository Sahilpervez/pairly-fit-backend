---
name: project-pairlyfit-phase42-chat-design
description: Phase 4.2 internal/chat design decisions — repo repair, match.Conversation alias kept, no new migration, offset pagination, structural notification seam
metadata:
  type: project
---

Phase 4.2 (`internal/chat`) design lives at `docs/phase4.2-chat-design.md`. Authored 2026-05-16.
Builds on [[project-pairlyfit-phase3-design]] and [[project-pairlyfit-phase2-actual]].

**Why:** `internal/chat` was PARTIAL/BROKEN — `repository.go` had a placeholder empty `DB`
struct and a `NewGormChatRepository` returning `&GormChatRepository{}` with no db (every method
nil-panics), zero method impls, no service.go/handler.go. Phase 4.2 repairs + completes it.

**How to apply:** When the user asks about chat, Phase 4.2, the realtime boundary, or downstream
Phase 4 wiring, this doc is the source of truth, not PLAN.md.

## Decisions baked in (do not let forge/quill "clean these up")
- **Keep `type Conversation = match.Conversation` alias + the `match` import.** `conversations`
  is one physical table 1:1 with `matches`. A duplicate chat-owned struct over a shared table is
  a worse coupling (silent schema drift) than the plain-struct import. No circular dep.
- **Migration verdict: NO new migration.** `migrations/000006_create_chat_tables.up.sql` lines
  31-36 already `ALTER PUBLICATION supabase_realtime ADD TABLE messages, message_reads` (guarded
  by `pg_publication` existence). The plan's "one-off realtime migration" exception is NOT
  triggered. Local docker Postgres has no `supabase_realtime` pub so the ALTER is skipped and
  realtime broadcast is absent locally — smoke asserts INSERT+201 only.
- **Pagination: offset** (`?limit&?offset` + `httpx.PaginationMeta{HasMore,Total}`), matching
  notification/event. Change the misleading `GetMessages(...cursor string...)` interface sig to
  `(ctx, convID, limit, offset) ([]Message, int64, error)` — safe, zero other impls/callers.
- **Repo repair:** drop placeholder `DB` struct + bogus constructor arg; `PGRepository{db
  *gorm.DB}` + `NewPGRepository`; mirror `notification.PGRepository` exactly.
- **Notification seam:** `ChatNotifier` interface (1 method `Notify`) defined in
  `chat/service.go`, satisfied structurally by `*notification.Service` (signature already
  matches) — no adapter in main.go. Unread push fired in detached `context.Background()`+recover
  goroutine (mirror `notification.SendToTokens`).
- **Participant authz** in service `authorize()`: conv→match; nil conv/match → 404 (hide
  existence), `UnmatchedAt != nil` → 403, non-participant → 404. New chat-repo methods
  `GetConversationByID`, `GetMatchByID` (chat owns its own reads, no match.Service dep).
- **No WS/SSE/supabase publish** (supabase.Client only has Ping). Service is a pure writer.
- **No moderation/block dependency** in Phase 4.2 (scope cut, documented gap).
- Service-layer tombstoning of `DeletedAt != nil` messages — fixes existing
  `Message.ToResponse()` body leak (no delete endpoint in scope, but pre-existing tombstones
  must not leak body/kind).
- **main.go wiring is additive:** 1 import, `chatRepo`/`chatSvc`/`chatH` lines, 1 wireRoutes
  signature arg, 1 `chatH.Register(authed)`. `blob` + `notifSvc` already in scope.

## Sequencing handoff
atlas → quill → forge → trace. Steps: (1) repo repair (2) service (3) handler (4) main wire
(5) swagger in Phase-4 close sweep (6) trace docker smoke. Each step build+vet exit 0,
independently revert-friendly.
