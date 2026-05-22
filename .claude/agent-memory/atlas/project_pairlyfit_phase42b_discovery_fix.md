---
name: pairlyfit-phase42b-discovery-fix
description: Phase 4.2b design fixes 2 discovery bugs; ordering site, single match-insert path, and the latent UNIQUE-500 trap are the load-bearing facts.
metadata:
  type: project
---

Phase 4.2b design doc: `docs/phase4.2b-discovery-fix-design.md`. Fixes two
pre-existing discovery bugs found by @trace during Phase 4.2 verification.

**Why:** the swipe→match→chat flow was fully broken via the API — BUG #4 made
~50% of mutual likes 500 (unordered pair violates `matches`
`CHECK (user_a_id < user_b_id)`), so no conversation/chat could exist
API-natively; BUG #3 made the feed 500 for every pre-onboarding user.

**How to apply (non-obvious facts worth keeping):**
- There is exactly ONE match-row INSERT path in the whole repo:
  `discovery.Service.Swipe` → `discovery/repository.go:112 CreateMatch`.
  `match`/`chat` only read/update matches. Audit-confirmed — don't re-derive.
- Ordering decision: canonicalize the pair in `discovery.Service.Swipe` via an
  unexported `orderUserPair` using `bytes.Compare` on the UUID's 16 bytes
  (smaller → `user_a_id`); matches Postgres uuid comparison so the CHECK holds.
- Load-bearing trap: fixing only the CHECK (ordering the insert) without an
  ordered duplicate guard converts the `23514` 500 into a latent `23505`
  (UNIQUE) 500 under retry/concurrency. The fix adds
  `DiscoveryRepository.FindMatch(ordered pair)` and drives an idempotent 200.
- BUG #3 behavior: profile-less feed returns `{"data":[]}` 200, tolerance lives
  in `discovery.Service.GetFeed`. `discovery` must NOT import `user`; the
  not-found signal is translated at the `discoveryUserAdapter` seam in
  `cmd/api/main.go` via a new `discovery.ErrProfileNotFound` sentinel.
  `user.GetProfile` already returns the distinct `user.ErrNotFound`.
- No schema/migration change: the `matches` CHECK is correct and stays.

Relates to [[project_pairlyfit_phase42_chat_design]] (chat aliases
`match.Conversation` and depends on `conversations` rows that only
`discovery.Swipe` creates).
