# Backend P1 — Profile-photo presign endpoint + bucket + storage fix: Implementation Spec (B2)

**Status:** Spec — ready for codex relay (user approval pending), implement in pairly-fit-backend
**Repo:** `/home/sahilpervez/Desktop/work/pairly-fit-backend`
**Design source:** `docs/backend-p123-design.md` (mobile repo) — authoritative, no redesign
**Depends on:** B1 merged (`backend-p123.B1-spec.md` — shares `internal/user/{dto,service}.go` + test scaffolding)
**Author:** Quill · 2026-07-13

## Goal

`POST /api/v1/profile/me/photos/presign` returning a presigned upload URL + public URL for a new public-read `profile-photos` bucket. Prerequisite inside the same batch: fix the broken GET presign in `storage.SupabaseStore.PresignedUpload` (backend GAPS #15). Unblocks mobile 1.2b.

## Files to change

| File | Change |
|---|---|
| `internal/storage/supabase.go` | fix `PresignedUpload` (:28-61): GET → POST + relative-URL handling |
| `internal/user/dto.go` | + `PhotoPresignRequest`, `PhotoPresignResponse` |
| `internal/user/service.go` | + `ErrPhotoLimitReached` sentinel (reuse in `AddPhoto` :239-241), + `PresignPhotoUpload` |
| `internal/user/handler.go` | + route in `profile` group (:43-53), + `presignPhotoUpload` handler, + `writeUserError` |
| `internal/user/{service,handler}_test.go`, `internal/storage/supabase_test.go` | extend / new |
| `supabase/migrations/20260713000001_profile_photos_bucket.sql` + `supabase/down-migrations/20260713000001_profile_photos_bucket_down.sql` | new bucket + policies + manual rollback |
| `docs/` (generated) | `make swagger` |

`cmd/api/main.go`, `internal/config`, `internal/user/{repository,model}.go` untouched — `user.Service` already holds `storage.BlobStore` (main.go:185).

## 1. `SupabaseStore.PresignedUpload` fix (GAPS #15)

Port the working pattern from `internal/supabase/client.go CreatePresignedUploadURL` (:389-439) into `internal/storage/supabase.go:28`, keeping the `BlobStore` bucket-in-key signature (`key = "<bucket>/<path>"` — no separate bucket arg). Do NOT create a second presign client or change chatadmin.

- `http.MethodPost` to `<base>/storage/v1/object/upload/sign/<key>?expiresIn=<seconds>` with body `strings.NewReader("{}")` and headers `apikey`, `Authorization: Bearer <serviceRoleKey>`, `Content-Type: application/json`.
- Decode `{url, token}`. The `url` is **relative to `/storage/v1`**: if `!strings.HasPrefix(result.URL, "/storage/v1")` prepend `"/storage/v1"`, then prepend `s.baseURL` — copy the working code's comment rationale.
- Return `UploadResult{URL: <absolute>, Key: key, Fields: map[string]string{}}` — semantics unchanged. Error wrapping style as-is.

## 2. DTOs (`internal/user/dto.go`)

```go
// PhotoPresignRequest asks for a presigned profile-photo upload URL.
type PhotoPresignRequest struct {
    ContentType string `json:"content_type" validate:"required,oneof=image/jpeg image/png image/webp"`
}

// PhotoPresignResponse is the presigned upload grant.
type PhotoPresignResponse struct {
    UploadURL string `json:"upload_url"` // presigned PUT target
    PublicURL string `json:"public_url"` // what mobile passes to POST /onboarding/photos {url}
    Key       string `json:"key"`        // profile-photos/<user_id>/<photo_uuid>.<ext>
    ExpiresIn int    `json:"expires_in"` // 3600
}
```

(Repo uses `validate:` tags + `validator.Validate`, not gin `binding:` — the design sketch's `binding:"required"` is dropped. No `image/gif`; no client-supplied filename.)

## 3. Service (`internal/user/service.go`)

```go
var ErrPhotoLimitReached = errors.New("maximum of 6 photos allowed")
```

Replace `AddPhoto`'s inline `errors.New` (:239-241) with the sentinel (today it surfaces as a 500). New method:

```go
// PresignPhotoUpload: quota guard → key → presign → public URL.
func (s *Service) PresignPhotoUpload(ctx context.Context, userID uuid.UUID, contentType string) (*PhotoPresignResponse, error)
```

1. Package-level `var photoContentTypeExtensions = map[string]string{"image/jpeg": "jpg", "image/png": "png", "image/webp": "webp"}`; unknown → `ErrInvalidContentType` sentinel (belt-and-suspenders behind `oneof`, like chatadmin service.go:19-28).
2. Quota guard: `repo.GetPhotos(ctx, userID)`; `len >= 6` → `ErrPhotoLimitReached`. Advisory (TOCTOU fine) — `AddPhoto` stays the authoritative gate.
3. `key := fmt.Sprintf("profile-photos/%s/%s.%s", userID, uuid.New(), ext)` (bucket-in-key).
4. `res, err := s.storage.PresignedUpload(ctx, key, contentType, time.Hour)` (wrap errors `fmt.Errorf("presigning photo upload: %w", err)`); `publicURL := s.storage.PublicURL(key)`.
5. Return `{UploadURL: res.URL, PublicURL: publicURL, Key: key, ExpiresIn: 3600}`. **No cache invalidation** — nothing persisted until `POST /onboarding/photos`.

## 4. Handler (`internal/user/handler.go`)

Register `profile.POST("/me/photos/presign", h.presignPhotoUpload)` in the existing `profile` group. Handler: `h.getUserID(c)` → 401 path; `ShouldBindJSON` fail → `httpx.BadRequest`; `validator.Validate` fail → `httpx.ValidationError` (422); service error → new `writeUserError(c, err)` mirroring `writeChatAdminError` (chatadmin/handler.go:24-33): `ErrPhotoLimitReached`/`ErrInvalidContentType` → `httpx.WriteError(c, httpx.ErrValidation)` (422), default → `httpx.WriteError(c, err)`. Success → `httpx.OK(c, resp)` (`{data:…}` envelope). Add swagger annotations in the chatadmin `presignAttachmentUpload` style (@Security BearerAuth, 200/400/401/422/500, @Router /profile/me/photos/presign [post]).

## 5. Bucket migration + rollback

`supabase/migrations/20260713000001_profile_photos_bucket.sql`, modeled on `20260527000001_chat_attachments_bucket.sql` (header comment documents key format `profile-photos/<user_id>/<photo_uuid>.<ext>` and cites `docs/backend-p123-design.md`):

- `INSERT INTO storage.buckets (id, name, public, file_size_limit, allowed_mime_types) VALUES ('profile-photos','profile-photos', true, 10485760, ARRAY['image/jpeg','image/png','image/webp']) ON CONFLICT (id) DO NOTHING;`
- INSERT policy (defense-in-depth; uploads are service-role presigned): `CREATE POLICY "profile_photos_insert" ON storage.objects FOR INSERT WITH CHECK (bucket_id = 'profile-photos' AND split_part(name, '/', 1)::uuid = auth.uid()::uuid);`
- UPDATE + DELETE deny policies (`USING (false)`), named `"profile_photos_update_deny"` / `"profile_photos_delete_deny"` — immutable objects, deletion service-role-only. Public bucket → no SELECT policy (reads via `/object/public/*`).

Down script `…_profile_photos_bucket_down.sql` (naming per existing `down-migrations/`): `DROP POLICY IF EXISTS` × 3 on `storage.objects`, then `DELETE FROM storage.buckets WHERE id = 'profile-photos';`. CI `.github/workflows/supabase-migrate.yml` picks the up-migration automatically.

**Out of scope:** blob GC for `DeletePhoto` orphans (accepted gap, matches chat's stance) — do not grow into it.

## Tests (extend B1 scaffolding)

- **Handler (table-driven `POST /api/v1/profile/me/photos/presign`):** happy 200 → all four fields non-empty, `expires_in == 3600`, key has `profile-photos/<uid>/` prefix; missing/invalid `content_type` (`{}`, `image/gif`) → 400/422; no userID middleware → 401; fake repo returns 6 photos → 422.
- **Service:** key shape — split key, parse the uuid segment, ext matches content type for all 3 types; fake BlobStore error propagates wrapped; `AddPhoto` at 6 photos returns `ErrPhotoLimitReached` via `errors.Is`.
- **Storage (`internal/storage/supabase_test.go`, mirror `internal/supabase/client_test.go`):** `httptest.Server` asserts method POST, body `{}`, headers set; response `{"url":"/object/upload/sign/…","token":"t"}` → returned URL == `<server>/storage/v1/object/upload/sign/…`; non-200 → error.

## Acceptance criteria

- [ ] `SupabaseStore.PresignedUpload` uses POST + relative-URL prefixing, ported not duplicated; chatadmin untouched; GAPS #15 closable
- [ ] Endpoint registered in the `profile` group; request/response JSON exactly as §2 (`upload_url`, `public_url`, `key`, `expires_in`)
- [ ] `ErrPhotoLimitReached` sentinel shared by `PresignPhotoUpload` and `AddPhoto`; both → 422 not 500
- [ ] Migration + down script pair exists; up applies and re-applies cleanly (ON CONFLICT/IF EXISTS); down verified against a local/linked Supabase (`supabase db …`) or, minimum, SQL-reviewed for exact object names
- [ ] `go build ./... && go vet ./...` exit 0; `go test ./internal/user/... ./internal/storage/... -race` passes
- [ ] `make swagger` regenerated and committed; Conventional Commit (`feat(user): profile photo presign endpoint`)

## Validation steps

1. `cd /home/sahilpervez/Desktop/work/pairly-fit-backend && go build ./... && go vet ./...`
2. `go test ./internal/user/... ./internal/storage/... -race -v`
3. `make swagger` → new path present in `docs/swagger.json`
4. Live (trace, post-deploy): presign via curl with a real token → PUT bytes to `upload_url` → 200; **also** attempt the PUT from an unauthenticated curl with a doctored key → expect storage to reject per policy (design risk #4); GET `public_url` → image bytes.

## Handoff to Forge

Implement in the backend repo after B1 merges. Report: files touched, test output tail, migration filenames, swagger diff summary.
