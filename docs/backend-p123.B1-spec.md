# Backend P3 + P2 — Interests DTO + photo IDs in ProfileResponse: Implementation Spec (B1)

**Status:** Spec — ready for codex relay (user approval pending), implement in pairly-fit-backend
**Repo:** `/home/sahilpervez/Desktop/work/pairly-fit-backend` (all changes there; this doc lives in the mobile repo)
**Design source:** `docs/backend-p123-design.md` (mobile repo) — authoritative, no redesign
**Author:** Quill · 2026-07-13

## Goal

1. **P3:** `GET /interests` returns the existing snake_case `InterestResponse` DTO instead of the raw GORM `Interest` model (capitalized keys today).
2. **P2:** `ProfileResponse.photos` becomes `[{id, url, position}]` so mobile can drive `DELETE /profile/me/photos/:photoId` and `PATCH /profile/me/photos/reorder`. **`PublicProfileResponse.Photos` stays `[]string` — untouched.**
3. First tests for `internal/user` (package has zero today), pattern from `internal/chatadmin/handler_test.go`.

No migrations, no route changes, no repository changes.

## Files to change

| File | Change |
|---|---|
| `internal/user/dto.go` | new `PhotoResponse`; `ProfileResponse.Photos []string` → `[]PhotoResponse` (line 59) |
| `internal/user/service.go` | `GetInterestsAll` maps to DTO (:311-313); photo mapping loop (:105-108); `profileKey` `:v1`→`:v2` (:317) |
| `internal/user/service_test.go`, `internal/user/handler_test.go` | new |
| `docs/` (generated) | `make swagger` (never hand-edit — repo rule 2) |

`internal/user/{handler,repository,model}.go` and `cmd/api/main.go` are **untouched**.

## P3 — interests DTO mapping

`Service.GetInterestsAll` (service.go:311) changes signature to return `[]InterestResponse` and maps explicitly (repo still returns `[]Interest`; `InterestResponse` already exists at dto.go:89):

```go
func (s *Service) GetInterestsAll(ctx context.Context) ([]InterestResponse, error) {
    interests, err := s.repo.GetInterestsAll(ctx)
    if err != nil { return nil, err }
    out := make([]InterestResponse, len(interests))
    for i, it := range interests {
        out[i] = InterestResponse{ID: it.ID, Slug: it.Slug, Label: it.Label, Category: it.Category}
    }
    return out, nil
}
```

Handler `getInterests` (handler.go:442) body unchanged — `httpx.OK(c, interests)` now serializes the DTO slice. Resulting JSON (inside the `{data:…}` envelope): `[{"id":"8f5e…","slug":"gym","label":"Gym","category":"sport"}, …]`. Do NOT add json tags to the GORM model instead.

## P2 — `PhotoResponse` + cache-key bump (one commit, inseparable)

New DTO in `dto.go` (next to the other responses):

```go
// PhotoResponse is one profile photo with the id needed for delete/reorder.
type PhotoResponse struct {
    ID       uuid.UUID `json:"id"`
    URL      string    `json:"url"`
    Position int       `json:"position"`
}
```

`ProfileResponse.Photos` becomes `[]PhotoResponse`. In `GetProfile` replace the `photoURLs` loop (service.go:105-108) — photos arrive position-ordered from `repo.GetPhotos`:

```go
photoResps := make([]PhotoResponse, len(photos))
for i, ph := range photos {
    photoResps[i] = PhotoResponse{ID: ph.ID, URL: ph.URL, Position: int(ph.Position)}
}
```

(`Photo.Position` is `int16` — cast.) Assign `Photos: photoResps` in the `resp` literal (:146).

**Non-negotiable in the SAME change:** `profileKey` (service.go:316-318) returns `"pf:user:profile:" + id.String() + ":v2"`. The cached struct changed; without the bump, live `:v1` entries holding `photos: []string` mis-deserialize until TTL expiry (repo convention: CLAUDE.md "bump v1 when the cached struct changes").

Deliberate breaking change for `GET /profile/me` — single client; mobile updates its `MyProfile` mapper the same window (tracker row M).

## Tests (new scaffolding — copy `internal/chatadmin/handler_test.go` idioms)

`gin.SetMode(gin.TestMode)` in `init()`; `buildHandlerEngine` helper mounting `user.Handler.Register` under `/api/v1` with a fake middleware injecting `c.Set("userID", seed)` **and** `c.Set("genderVerified", true)` (user handlers require both — see handler.go:250-254, unlike chatadmin). Hand-rolled `fakeUserRepository` implementing `UserRepository` (no mock lib); `cachetest.NewFakeCache()` from `internal/platform/cache/cachetest`; nil-safe outbox stub satisfying `OutboxEnqueuer`; fake `storage.BlobStore` (returns canned `UploadResult` — needed by `NewService`, exercised in B2). Table-driven, testify `require`/`assert`, decode the `{data:…}` envelope.

- **P3 service:** fake repo returns 2 `Interest` models → `[]InterestResponse` in order; `json.Marshal` one element and assert keys `"id"`, `"slug"`, `"label"`, `"category"` (snake_case, no `"ID"`/`"Slug"`).
- **P3 handler:** `GET /api/v1/interests` → 200, envelope decodes into `[]InterestResponse`, len matches.
- **P2 service:** `GetProfile` with fake repo returning 2 photos (distinct IDs, positions 0/1) → `resp.Photos` is `[]PhotoResponse` with matching id/url/position in order.
- **P2 cache key:** `assert.Contains(t, profileKey(uuid.New()), ":v2")` — guards design risk #2 (the easiest thing to regress).
- **P2 handler:** `GET /api/v1/profile/me` → 200; raw body contains `"photos":[{"id":` shape (or decode into a typed envelope and assert fields non-empty).

## Acceptance criteria

- [ ] `GET /interests` payload items have snake_case keys via `InterestResponse`; GORM `Interest` no longer serialized; handler body unchanged
- [ ] `ProfileResponse.Photos` is `[]PhotoResponse` `{id,url,position}`, position-ordered; `PublicProfileResponse` untouched (`[]string`)
- [ ] `profileKey` emits `:v2` — same commit as the DTO change
- [ ] No changes outside `internal/user/{dto,service}.go` + new test files + regenerated swagger
- [ ] `go build ./... && go vet ./...` exit 0
- [ ] `go test ./internal/user/... -race` passes (new tests above all present)
- [ ] `make swagger` run after DTO changes; generated `docs/` committed, not hand-edited
- [ ] Conventional Commit (e.g. `feat(user): photo ids in profile response + interests DTO`)

## Validation steps

1. `cd /home/sahilpervez/Desktop/work/pairly-fit-backend`
2. `go build ./... && go vet ./...`
3. `go test ./internal/user/... -race -v`
4. `make swagger` → confirm `docs/swagger.json` shows `PhotoResponse` and `InterestResponse` on the two endpoints
5. Optional live: `make docker-up`, `GET /api/v1/interests` → snake_case; `GET /api/v1/profile/me` twice (cache miss+hit) → identical `photos` objects

## Risks / notes

- `make test` runs the whole repo — fine to run, but the B1 gate is `./internal/user/...`; pre-existing failures elsewhere (if any) are out of scope.
- Do not "fix" the `workout_timings`/`fitness_goals` table-name mismatch noted in the design — out of scope.
- B2 builds on this scaffolding and also touches `dto.go`/`service.go`: **B1 must merge before B2 starts.**

## Handoff to Forge

Implement exactly the above in the backend repo. Report: files touched, test output tail, swagger diff summary.
