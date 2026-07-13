# Backend B3 — Quota 429 mapping, women-only enable fix, match conversation_id: Implementation Spec

**Status:** Spec — ready for codex relay (user approval pending), implement in pairly-fit-backend
**Repo:** `/home/sahilpervez/Desktop/work/pairly-fit-backend` (all changes there; this doc lives in the mobile repo)
**Design source:** `docs/phase2-design.md` (mobile repo) §"Backend gaps found" items 1–3 — authoritative
**Depends on:** B1 merged (`backend-p123.B1-spec.md` — B3 extends the `internal/user` test scaffolding and fake repository it creates). Run after B2.
**Author:** Quill · 2026-07-13

## Goal

Three small contract fixes, no migrations (all columns already exist):

1. **Swipe daily-limit responses return 429**, not 500. Today `discovery/handler.go:137-145` maps only `ErrAlreadySwiped`→409 and `ErrSelfSwipe`→400; `ErrQuotaExceeded` (`discovery/service.go:24`, returned at :346) falls to `httpx.WriteError`, which has no 429 case (`platform/httpx/errors.go:31-48`) → 500 `internal_error`.
2. **Enabling women-only mode works for gender-verified female users.** Today it returns 403 for everyone: `user/handler.go:339-342` converts the JWT's boolean `genderVerified` claim into the literal string `"verified"`, but `user/service.go:223` compares against `domain.GenderFemale` (`"female"`, `internal/domain/types.go:7`) — the check can never pass. The boolean claim cannot carry which gender; the string lives in the `users.verified_gender` column (managed by the auth package).
3. **`GET /matches` includes `conversation_id`.** The model has it (`match/model.go:14`), the repo query already selects it (`match/repository.go:50` via embedded `Match` in `MatchWithPreview`), but `MatchListItem` (`match/dto.go:19-25`) omits it, so the app can't open the right chat from the likes screen.

## Files to change

| File | Change |
|---|---|
| `internal/platform/httpx/errors.go` | + `ErrQuotaExceeded` sentinel, + 429 case in `WriteError` |
| `internal/discovery/handler.go` | + `case ErrQuotaExceeded` in the swipe switch (:137-145); + `@Failure 429` annotation |
| `internal/user/repository.go` | + `GetVerifiedGender` on the `UserRepository` interface + `PGRepository` |
| `internal/user/service.go` | `SetWomenOnlyMode` loads gender from repo (:222-231); drop the `verifiedGender` param |
| `internal/user/handler.go` | `patchWomenOnly` (:326-359) drops the `"verified"` placeholder plumbing |
| `internal/match/dto.go` | + `ConversationID` on `MatchListItem` |
| `internal/match/service.go` | map it in `ListMatches` (:56-70) |
| test files | `httpx`, `discovery` handler case, `user` women-mode cases (extend B1 scaffolding), `match/service_test.go` |
| `docs/` (generated) | `make swagger` (DTO + annotation changes) |

## Fix 1 — 429 for exhausted swipe quota

`platform/httpx/errors.go`: add to the sentinel block `ErrQuotaExceeded = errors.New("quota_exceeded")`, and to `WriteError` (before the default case):

```go
case errors.Is(err, ErrQuotaExceeded):
    c.JSON(http.StatusTooManyRequests, errorEnvelope{Error: AppError{Code: "quota_exceeded", Message: err.Error()}})
```

`discovery/handler.go` swipe switch — add alongside the existing cases (same `switch err` style; the service returns the bare sentinel so this matches):

```go
case ErrQuotaExceeded:
    httpx.WriteError(c, httpx.ErrQuotaExceeded)
```

Add `@Failure 429 {object} httpx.AppError "daily swipe limit reached"` to the swipe annotations. **Envelope the app will receive** (HTTP status 429; the client keys on status + `code`):

```json
{ "error": { "code": "quota_exceeded", "message": "quota_exceeded" } }
```

## Fix 2 — women-only mode enable, per the intended contract

The intended contract: a user whose account-verified gender is female may enable the mode; anyone may disable it. Load the gender from the user record instead of the unusable placeholder.

- `internal/user/repository.go` — new interface method + implementation. Raw SQL on the `users` table, same precedent as `DeleteAccount` (:345-363), which keeps domain packages import-free of each other (repo rule #1):

```go
// GetVerifiedGender returns users.verified_gender ("female" | "male" | "unverified").
func (r *PGRepository) GetVerifiedGender(ctx context.Context, userID uuid.UUID) (string, error) {
    var gender string
    if err := r.db.WithContext(ctx).Raw(
        `SELECT verified_gender FROM users WHERE id = ?`, userID).Scan(&gender).Error; err != nil {
        return "", fmt.Errorf("getting verified gender: %w", err)
    }
    return gender, nil
}
```

- `internal/user/service.go` — signature becomes `SetWomenOnlyMode(ctx context.Context, userID uuid.UUID, enabled bool) error`. When `enabled`, call `s.repo.GetVerifiedGender`; if the value != `string(domain.GenderFemale)` return `ErrForbidden`. Disable path performs no gender check (current behavior, preserved). Keep the existing repo write + `cache.Del(profileKey(userID))`.
- `internal/user/handler.go` `patchWomenOnly` — delete the `genderVerified` context read and `genderStr` block (:333-342); call the new two-value signature. The existing `ErrForbidden` → `httpx.Forbidden` mapping (:351-354) stays. The handler is the only caller of this service method.

**Out of scope, note for the tracker:** `getMe`/`getUserID` still stamp the same `"verified"` placeholder into `ProfileResponse.verified_gender` (handler.go:256-261) — a display-accuracy issue, not a functional block; separate follow-up.

## Fix 3 — `conversation_id` in the match list

`match/dto.go` — add to `MatchListItem`: `ConversationID *uuid.UUID \`json:"conversation_id"\`` (pointer: matches created before migration 000015 have NULL; the field serializes as `null` for those). `match/service.go ListMatches` — add `ConversationID: m.ConversationID,` to the struct literal (:58). The repo query already selects `matches.conversation_id`; no repository or model change.

**Cache-key implications: none.** Unlike P2's profile cache, the match package has no Valkey usage — `GET /matches` is served straight from Postgres on every call (verified: zero cache references in `internal/match`). No key bump, no invalidation work.

## Tests

- **httpx** (`internal/platform/httpx/errors_test.go`, new or extend): `WriteError(c, ErrQuotaExceeded)` → 429, body decodes to `{error:{code:"quota_exceeded"}}`.
- **discovery** (extend `service_swipe_test.go` scaffolding, which already builds a quota-exhausted service at :337-355): mount `NewHandler(svc)` on a test engine (chatadmin `buildHandlerEngine` pattern, inject `userID`); POST `/api/v1/discovery/swipe` with a valid body → assert 429 + code `quota_exceeded`.
- **user** (extend B1 scaffolding; fake repo gains `GetVerifiedGender`): table-driven `PATCH /profile/me/women-only` — enable + fake gender `"female"` → 204 and repo write called; enable + `"male"` and `"unverified"` → 403; disable + `"unverified"` → 204 with no gender lookup required.
- **match** (extend `service_test.go`): `ListMatches` — row with a conversation ID → item carries it; row with nil → JSON field is `null` (marshal one item, assert `"conversation_id":null` present, key not dropped).

## Acceptance criteria

- [ ] Exhausted swipe quota → HTTP 429 with code `quota_exceeded`; 409/400 mappings unchanged; no other `WriteError` case altered
- [ ] Gender-verified female user can enable women-only mode; male/unverified get 403; disable works for everyone; gender read from the user record, not the JWT boolean
- [ ] `SetWomenOnlyMode` has the two-value signature; `"verified"` placeholder gone from `patchWomenOnly` (the `getMe` placeholder is untouched — separate follow-up)
- [ ] `MatchListItem` carries `conversation_id` (`null` for pre-000015 matches); repo/model untouched; no cache work needed
- [ ] `go build ./... && go vet ./...` exit 0
- [ ] `go test ./internal/user/... ./internal/discovery/... ./internal/match/... ./internal/platform/httpx/... -race` passes
- [ ] `make swagger` regenerated and committed; Conventional Commit (e.g. `fix(api): quota 429, women-only enable, match conversation_id`)

## Validation steps

1. `cd /home/sahilpervez/Desktop/work/pairly-fit-backend && go build ./... && go vet ./...`
2. `go test ./internal/user/... ./internal/discovery/... ./internal/match/... ./internal/platform/httpx/... -race -v`
3. `make swagger` → swipe shows a 429 response; `MatchListItem` shows `conversation_id`
4. Live (post-deploy): swipe past the daily limit → 429 envelope above; PATCH women-only as a verified-female test account → 204 then `GET /profile/me` shows `women_only_mode: true`; `GET /matches` items include `conversation_id`

## Future hardening (noted, NOT in scope)

Report reasons have no server-side allow-list (`oneof`) matching the app's canonical list (phase2-design item 4) — worth adding once the app's list is frozen.

## Handoff

Implement in the backend repo after B1 and B2 merge (shared `internal/user` files and test scaffolding). Report: files touched, test output tail, swagger diff summary.
