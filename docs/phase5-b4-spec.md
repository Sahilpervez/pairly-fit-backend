# Phase 5 — B4 Storage (bucket, RLS, presign endpoint): Implementation Spec

**Status:** ready for Forge
**Design source:** `docs/phase5-supabase-chat-design.md` §§C.4, H, I.10, K-B4; `docs/phase5-supabase-chat-brief.md` constraint #10; `docs/supabase-chat-deferred-features.md`
**Author:** Quill
**Date:** 2026-05-27

---

## 1. Purpose and Scope

B4 adds the third and final new infrastructure element of Phase 5: the `chat-attachments` Supabase Storage bucket, its RLS policies, and the Go presign endpoint that mobile calls before uploading an image.

Deliverable groups:

1. **Supabase migration** — `supabase/migrations/<ts>_chat_attachments_bucket.sql`. Creates the private bucket and installs four `storage.objects` RLS policies gated by `chat_is_participant`.
2. **`internal/chatadmin/` (new 5-file package)** — `model.go`, `dto.go`, `repository.go`, `service.go`, `handler.go`. Exposes exactly ONE endpoint: `POST /api/v1/conversations/:id/attachments/presign`. The package's only job is to authorize a caller against `chat_participants` (in Supabase) and return a signed upload URL.
3. **`internal/supabase/client.go` extension** — new `CreatePresignedUploadURL` method (storage presign via service-role).
4. **Wiring** — `cmd/api/main.go` constructs `chatadmin.NewService` / `chatadmin.NewHandler` and registers the presign route alongside the existing `chat.Handler`. Both packages compile and serve in parallel; the old `chat.*` routes are untouched.

**Cohabitation with `internal/chat/`:**
B4 introduces `internal/chatadmin/` ALONGSIDE the existing `internal/chat/` package. Both compile. Both register routes on the `authed` group. The existing `POST /conversations/:id/upload` (backed by `internal/storage/supabase.go`) continues to serve the old App-PG-backed upload path; the new `POST /conversations/:id/attachments/presign` serves the new Supabase-Storage-backed path. B8 removes `internal/chat/` entirely and deregisters the old routes. This means during B4–B7 there will be two presign endpoints; mobile targets the new one. The old endpoint is NOT removed in B4.

B4 does NOT implement: conversation provisioning (B5/B6), presence FCM filter (B7), legacy chat removal (B8), signed download URL generation in Go (mobile uses its Supabase JWT directly — see §8 for the deferred hook), `message_reads` RLS (already in B1), messages INSERT RLS replacement (B5).

---

## 2. File-by-File Spec

---

### Group 1: Supabase Migration

---

#### `supabase/migrations/20260527000001_chat_attachments_bucket.sql` (new)

B3 used `20260526000001` and `20260526000002`. B4 uses the next available timestamp block `20260527000001`.

**Storage key format (document in the SQL header comment block):**
Keys follow the pattern `chat/<conversation_id>/<message_id>.<ext>`. Example: `chat/018f5e6c-0001-7000-8000-000000000001/018f5e6c-0001-7000-8000-000000000099.jpg`.

- First path segment is the literal string `chat` (aligns with the sequence diagram at design §I.10 which shows `chat/:convID/<uuid>.jpg`).
- Second segment is the `conversation_id` (UUID). This is extracted in RLS via `(storage.foldername(name))[1]` returning `chat`, then `(storage.foldername(name))[2]` returning the conversation UUID. **Alternatively**, use `split_part(name, '/', 2)::uuid` — both are equivalent and the design doc uses the `split_part` form. Use `split_part` for clarity; it is what the design's §C.4 text uses.
- Third segment is `<message_id>.<ext>` (the filename). `message_id` is generated in the Go service at presign time so the caller can immediately reference it in their subsequent `messages` INSERT.

Key format discrepancy note: the brief's §B4 scope description says `<conversation_id>/<message_id>.<ext>` (no `chat/` prefix). The design §C.4 text uses `split_part(name, '/', 2)` to extract `conv_id`, which implies a `chat/` prefix with conv_id as the second segment. The sequence diagram (§I.10) confirms `chat/:convID/<uuid>.jpg`. **Forge must use the `chat/<conv_id>/<msg_id>.<ext>` form** — it matches the authoritative sequence diagram and the `split_part(name, '/', 2)` RLS predicate. The brief description is the outlier and is overridden by the design doc.

```sql
-- supabase/migrations/20260527000001_chat_attachments_bucket.sql
-- Creates the chat-attachments storage bucket (private, 10 MB limit, image-only)
-- and installs RLS policies on storage.objects for the bucket.
--
-- Storage key format: chat/<conversation_id>/<message_id>.<ext>
--   Example: chat/018f5e6c-0001-7000-8000-000000000001/018f5e6c-0001-7000-8000-000000000099.jpg
--
-- RLS participant check: split_part(name, '/', 2)::uuid extracts the conversation_id
-- from the key and passes it to the existing chat_is_participant() helper (created in
-- supabase/migrations/20260525000001_chat_schema_baseline.sql).
--
-- See docs/phase5-supabase-chat-design.md §C.4 and §I.10 for design rationale.
-- See docs/phase5-supabase-chat-brief.md constraint #10 for storage layout decisions.

-- ---------------------------------------------------------------------------
-- 1. Bucket creation
-- ---------------------------------------------------------------------------
INSERT INTO storage.buckets (id, name, public, file_size_limit, allowed_mime_types)
VALUES (
  'chat-attachments',
  'chat-attachments',
  false,
  10485760,  -- 10 MB
  ARRAY['image/jpeg', 'image/png', 'image/webp', 'image/gif']
)
ON CONFLICT (id) DO NOTHING;

-- ---------------------------------------------------------------------------
-- 2. RLS policies on storage.objects
--
-- storage.objects has RLS enabled by default in Supabase — no ENABLE ROW LEVEL
-- SECURITY or FORCE ROW LEVEL SECURITY statement is required or valid here
-- (unlike the chat tables where we issued those DDL statements explicitly in
-- 20260525000002_chat_rls.sql). The policies are scoped to bucket_id.
-- ---------------------------------------------------------------------------

-- SELECT: caller must be a participant in the conversation whose id is the
--         second path segment of the storage key.
CREATE POLICY "chat_attachments_select"
  ON storage.objects
  FOR SELECT
  USING (
    bucket_id = 'chat-attachments'
    AND chat_is_participant(
      split_part(name, '/', 2)::uuid,
      auth.uid()::uuid
    )
  );

-- INSERT: same participant predicate. bucket_id guard prevents mis-targeting.
-- The mobile client PUTs bytes to the presigned URL returned by Go — this INSERT
-- policy is evaluated by Supabase Storage when the presigned token is redeemed.
CREATE POLICY "chat_attachments_insert"
  ON storage.objects
  FOR INSERT
  WITH CHECK (
    bucket_id = 'chat-attachments'
    AND chat_is_participant(
      split_part(name, '/', 2)::uuid,
      auth.uid()::uuid
    )
  );

-- UPDATE: deny. Attachments are immutable once uploaded.
CREATE POLICY "chat_attachments_update_deny"
  ON storage.objects
  FOR UPDATE
  USING (false);

-- DELETE: deny for v1. Sender-scoped deletion requires a join into the messages
-- table (verify sender_id = auth.uid() for the message referencing this key),
-- which is non-trivial in a single RLS predicate and risks cross-table scans on
-- every delete attempt. Deferred to the same phase as §DEFERRED message
-- soft-deletion. Until then, deletion is service_role-only (admin path).
-- See docs/supabase-chat-deferred-features.md §Message soft-deletion.
CREATE POLICY "chat_attachments_delete_deny"
  ON storage.objects
  FOR DELETE
  USING (false);
```

**Down migration** (`supabase/down-migrations/20260527000001_chat_attachments_bucket_down.sql`):

```sql
-- approved-destructive: drops all bucket policies and deletes the bucket.
-- WARNING: CASCADE deletes all stored objects in the chat-attachments bucket.
-- Only run during a schema reset, never in production.

DROP POLICY IF EXISTS "chat_attachments_delete_deny" ON storage.objects;
DROP POLICY IF EXISTS "chat_attachments_update_deny" ON storage.objects;
DROP POLICY IF EXISTS "chat_attachments_insert" ON storage.objects;
DROP POLICY IF EXISTS "chat_attachments_select" ON storage.objects;

DELETE FROM storage.buckets WHERE id = 'chat-attachments';
-- approved-destructive
```

**Acceptance:** After `supabase db push --linked`, `SELECT id, public, file_size_limit FROM storage.buckets WHERE id = 'chat-attachments'` returns one row with `public=false, file_size_limit=10485760`. `SELECT policyname FROM pg_policies WHERE tablename = 'objects' AND schemaname = 'storage'` lists all four new policies. Re-running `supabase db push` does not duplicate the bucket row (ON CONFLICT DO NOTHING guard).

---

### Group 2: `internal/chatadmin/` (new package)

All five files go in `internal/chatadmin/`. The package name is `chatadmin`. No GORM dependency — this package never touches App PG directly.

---

#### `internal/chatadmin/model.go` (new)

Minimal. No domain models needed — `chatadmin` does not own any database tables. Defines the two consumer-local interfaces the package depends on, keeping `chatadmin` free of concrete imports from `internal/supabase`.

```go
package chatadmin

import (
    "context"
    "time"

    "github.com/google/uuid"
)

// SupabaseClient is satisfied by *supabase.Client.
// Defined here (consumer package) so chatadmin does not import internal/supabase.
type SupabaseClient interface {
    GetConversationParticipants(ctx context.Context, conversationID uuid.UUID) ([]uuid.UUID, error)
    CreatePresignedUploadURL(ctx context.Context, bucket, key string, ttl time.Duration) (uploadURL, token string, err error)
}
```

No GORM models. No domain structs beyond what is in `dto.go`.

---

#### `internal/chatadmin/dto.go` (new)

Request and response shapes for the presign endpoint.

```go
package chatadmin

// PresignAttachmentUploadRequest is the JSON body for
// POST /conversations/:id/attachments/presign.
type PresignAttachmentUploadRequest struct {
    // ContentType must be one of the four allowed image MIME types.
    ContentType string `json:"content_type" binding:"required,oneof=image/jpeg image/png image/webp image/gif"`
}

// PresignAttachmentUploadResponse is the response for a successful presign.
type PresignAttachmentUploadResponse struct {
    // UploadURL is the presigned PUT URL. Mobile PUTs bytes directly here.
    UploadURL string `json:"upload_url"`
    // AttachmentKey is the storage key (chat/<conv_id>/<msg_id>.<ext>).
    // Mobile passes this as `attachment_key` when inserting the messages row.
    AttachmentKey string `json:"attachment_key"`
    // MessageID is the pre-generated UUID for the messages row.
    // Mobile uses this as the messages row's `id` on INSERT.
    MessageID string `json:"message_id"`
    // ExpiresIn is the number of seconds until the presigned URL expires (3600).
    ExpiresIn int `json:"expires_in"`
}
```

**Validation note:** The `oneof` tag on `ContentType` handles all validation. Forge does NOT need a custom validator — the existing `github.com/pairly/fit-backend/internal/platform/validator` package (which wraps `go-playground/validator`) handles `oneof` correctly. The `binding:"required"` tag is for gin's `ShouldBindJSON`; the `oneof` tag is for the subsequent `validator.Validate(req)` call, consistent with the pattern in `internal/chat/dto.go` (`SendMessageRequest`).

---

#### `internal/chatadmin/repository.go` (new)

Thin. Contains only the `IsParticipant` helper that wraps `GetConversationParticipants` with a membership scan. This file exists to preserve the 5-file convention and to isolate the participant-check logic from the service — it is a wrapper, not a separate data layer.

Design choice: `chatadmin` does not inject a separate `repository` struct. Instead, `repository.go` defines a package-level function `isParticipant(participants []uuid.UUID, userID uuid.UUID) bool` that the service calls after fetching the participant list from `SupabaseClient`. This avoids adding a redundant interface layer for a single slice-scan operation.

```go
package chatadmin

import "github.com/google/uuid"

// isParticipant returns true if userID appears in the participants slice.
// Used by Service.PresignAttachmentUpload after fetching chat_participants
// from Supabase. Kept in repository.go to preserve the 5-file convention and
// separate data-shape concerns from service orchestration logic.
func isParticipant(participants []uuid.UUID, userID uuid.UUID) bool {
    for _, p := range participants {
        if p == userID {
            return true
        }
    }
    return false
}
```

---

#### `internal/chatadmin/service.go` (new)

```go
package chatadmin

import (
    "context"
    "errors"
    "fmt"
    "log/slog"
    "time"

    "github.com/google/uuid"
)

// ErrForbidden is returned when the caller is not a participant in the conversation.
var ErrForbidden = errors.New("not a participant in this conversation")

// ErrInvalidContentType is returned when the content_type is not in the allowed set.
// NOTE: this sentinel is only reachable if the handler's binding+validator is bypassed
// (e.g. direct service calls from tests). The handler's oneof tag catches it first.
var ErrInvalidContentType = errors.New("unsupported content type")

// contentTypeExtensions maps allowed MIME types to file extensions.
// Only these four types may be uploaded to chat-attachments (matches bucket policy).
var contentTypeExtensions = map[string]string{
    "image/jpeg": "jpg",
    "image/png":  "png",
    "image/webp": "webp",
    "image/gif":  "gif",
}

const (
    chatAttachmentsBucket = "chat-attachments"
    presignTTL            = time.Hour // 1h per brief §10 egress mitigations
    presignTTLSeconds     = 3600
)

// Service handles presign-upload authorization and URL generation.
type Service struct {
    supabase SupabaseClient
    log      *slog.Logger
}

// NewService creates a chatadmin Service.
func NewService(supabase SupabaseClient, log *slog.Logger) *Service {
    return &Service{supabase: supabase, log: log}
}

// PresignAttachmentUpload authorizes the caller and returns a presigned upload URL
// for the chat-attachments bucket.
//
// Steps:
//  1. Validate contentType is in the allowed set.
//  2. Fetch conversation participants from Supabase (single PK GET).
//  3. Verify userID is among the participants → ErrForbidden if not.
//  4. Generate a new messageID (uuid.New()).
//  5. Derive the file extension from contentType.
//  6. Compute the storage key: chat/<convID>/<msgID>.<ext>.
//  7. Call supabase.CreatePresignedUploadURL to get the signed upload URL.
//  8. Return PresignAttachmentUploadResponse.
func (s *Service) PresignAttachmentUpload(
    ctx context.Context,
    userID uuid.UUID,
    conversationID uuid.UUID,
    contentType string,
) (*PresignAttachmentUploadResponse, error) {
    // Step 1 — content type guard (belt-and-suspenders; handler validates first).
    ext, ok := contentTypeExtensions[contentType]
    if !ok {
        return nil, ErrInvalidContentType
    }

    // Step 2 — fetch participants (Supabase round-trip, design risk §I.10 note 3).
    participants, err := s.supabase.GetConversationParticipants(ctx, conversationID)
    if err != nil {
        return nil, fmt.Errorf("chatadmin: get participants: %w", err)
    }

    // Step 3 — authorization.
    if !isParticipant(participants, userID) {
        s.log.WarnContext(ctx, "chatadmin: presign forbidden",
            "user_id", userID,
            "conversation_id", conversationID,
        )
        return nil, ErrForbidden
    }

    // Step 4 — pre-generate message ID.
    messageID := uuid.New()

    // Step 5+6 — storage key.
    key := fmt.Sprintf("chat/%s/%s.%s", conversationID, messageID, ext)

    // Step 7 — presign.
    uploadURL, _, err := s.supabase.CreatePresignedUploadURL(ctx, chatAttachmentsBucket, key, presignTTL)
    if err != nil {
        return nil, fmt.Errorf("chatadmin: create presigned url: %w", err)
    }

    s.log.InfoContext(ctx, "chatadmin: presign issued",
        "user_id", userID,
        "conversation_id", conversationID,
        "message_id", messageID,
        "key", key,
    )

    return &PresignAttachmentUploadResponse{
        UploadURL:     uploadURL,
        AttachmentKey: key,
        MessageID:     messageID.String(),
        ExpiresIn:     presignTTLSeconds,
    }, nil
}
```

**Token field note:** `CreatePresignedUploadURL` returns `(uploadURL, token string, err error)`. The `token` is discarded at the service level with `_` — the token is embedded inside `uploadURL` by the Supabase Storage API (see §3 for the exact shape). Mobile uses `uploadURL` directly.

---

#### `internal/chatadmin/handler.go` (new)

```go
package chatadmin

import (
    "errors"

    "github.com/gin-gonic/gin"
    "github.com/google/uuid"
    "github.com/pairly/fit-backend/internal/platform/httpx"
    "github.com/pairly/fit-backend/internal/platform/validator"
)

// Handler exposes the chatadmin presign endpoint via Gin.
type Handler struct {
    svc *Service
}

// NewHandler creates a chatadmin Handler.
func NewHandler(svc *Service) *Handler {
    return &Handler{svc: svc}
}

// writeChatAdminError translates chatadmin domain sentinels to httpx errors.
// Sentinel-translation pattern: mirrors auth.writeAuthError from internal/auth/handler.go.
func writeChatAdminError(c *gin.Context, err error) {
    switch {
    case errors.Is(err, ErrForbidden):
        httpx.WriteError(c, httpx.ErrForbidden)
    case errors.Is(err, ErrInvalidContentType):
        httpx.WriteError(c, httpx.ErrValidation)
    default:
        httpx.WriteError(c, err)
    }
}

// Register mounts the presign route on the authed group.
// Route: POST /conversations/:id/attachments/presign
func (h *Handler) Register(rg *gin.RouterGroup) {
    rg.POST("/conversations/:id/attachments/presign", h.presignAttachmentUpload)
}

// getUserID extracts the userID set by the auth middleware.
func (h *Handler) getUserID(c *gin.Context) (uuid.UUID, error) {
    userIDStr, _ := c.Get("userID")
    userID, err := uuid.Parse(userIDStr.(string))
    if err != nil {
        return uuid.Nil, httpx.ErrUnauthorized
    }
    return userID, nil
}

// presignAttachmentUpload handles POST /conversations/:id/attachments/presign.
//
//	@Summary		Presign attachment upload URL
//	@Description	Returns a presigned URL for uploading an image attachment to Supabase Storage.
//	@Description	Mobile PUTs bytes directly to upload_url; the returned message_id is used as
//	@Description	the messages row id when mobile POSTs to Supabase PostgREST.
//	@Tags			chat
//	@Accept			json
//	@Produce		json
//	@Security		BearerAuth
//	@Param			id		path		string							true	"Conversation ID (UUID)"
//	@Param			body	body		PresignAttachmentUploadRequest	true	"Presign request"
//	@Success		200		{object}	PresignAttachmentUploadResponse
//	@Failure		400		{object}	httpx.AppError
//	@Failure		401		{object}	httpx.AppError
//	@Failure		403		{object}	httpx.AppError
//	@Failure		422		{object}	httpx.AppError
//	@Failure		500		{object}	httpx.AppError
//	@Router			/conversations/{id}/attachments/presign [post]
func (h *Handler) presignAttachmentUpload(c *gin.Context) {
    userID, err := h.getUserID(c)
    if err != nil {
        httpx.WriteError(c, err)
        return
    }

    convID, err := uuid.Parse(c.Param("id"))
    if err != nil {
        httpx.BadRequest(c, "invalid conversation id", nil)
        return
    }

    var req PresignAttachmentUploadRequest
    if err := c.ShouldBindJSON(&req); err != nil {
        httpx.BadRequest(c, "invalid request body", nil)
        return
    }
    if err := validator.Validate(req); err != nil {
        httpx.ValidationError(c, err.Error())
        return
    }

    resp, err := h.svc.PresignAttachmentUpload(c.Request.Context(), userID, convID, req.ContentType)
    if err != nil {
        writeChatAdminError(c, err)
        return
    }

    httpx.OK(c, resp)
}
```

**Error mapping table:**

| Condition | HTTP status | Code |
|---|---|---|
| No/invalid JWT | 401 | `unauthorized` |
| `:id` not a valid UUID | 400 | `bad_request` |
| Missing `content_type` or bind failure | 400 | `bad_request` |
| `content_type` not in oneof set | 422 | `validation_error` |
| Caller not a participant (`ErrForbidden`) | 403 | `forbidden` |
| `ErrInvalidContentType` (belt-and-suspenders) | 422 | `validation_error` |
| Supabase client error (presign or participants) | 500 | `internal_error` |

---

### Group 3: `internal/supabase/client.go` extension

Add one new method to `*Client`. This keeps all Supabase HTTP calls in a single file alongside `GetConversationParticipants`, `IsPresent`, `UpsertChatUser`, and `SoftDeleteChatUser`.

---

#### `internal/supabase/client.go` — add `CreatePresignedUploadURL`

**API verification note (important):** The existing `internal/storage/supabase.go` calls `GET /storage/v1/object/upload/sign/<key>?expiresIn=N`. This is INCORRECT for the Supabase Storage presigned upload API. The correct verb is **POST**, not GET. The Supabase Storage API for presigned uploads is:

```
POST /storage/v1/object/upload/sign/<bucket>/<key>?expiresIn=<seconds>
Headers: apikey: <service_role>, Authorization: Bearer <service_role>
Body: (empty JSON object `{}` or empty body)
Response 200: { "url": "/storage/v1/object/upload/sign/<bucket>/<key>?token=<jwt>", "token": "<jwt>" }
```

The `url` in the response is a relative path. The full URL is `<SUPABASE_URL><url>`. Mobile PUTs bytes to this URL with `Authorization: Bearer <token>`.

The `internal/storage/supabase.go` `PresignedUpload` uses `GET` and is used only for user-avatar presigning (via the `pairly-fit-media` bucket in the abstract `BlobStore` interface). That code is NOT touched by B4. It may be a latent bug in the avatar path, but fixing it is out of scope. Forge should document this as a known discrepancy in a code comment in the new method — not fix the old one.

**Method to add:**

```go
// CreatePresignedUploadURL obtains a presigned upload URL from Supabase Storage
// using the service-role key. The mobile client PUTs bytes directly to the
// returned uploadURL.
//
// API endpoint (POST, not GET — see internal/storage/supabase.go for the
// separate avatar-path implementation which uses GET; that discrepancy is a
// known latent issue in the avatar path, out of scope for B4):
//
//	POST <baseURL>/storage/v1/object/upload/sign/<bucket>/<key>?expiresIn=<seconds>
//	Headers: apikey: <service_role>, Authorization: Bearer <service_role>
//	Body: {} (empty JSON object)
//	Response: { "url": "/storage/v1/object/upload/sign/<bucket>/<key>?token=<jwt>",
//	            "token": "<jwt>" }
//
// The returned uploadURL is the full absolute URL (baseURL + response.url).
// The token is the raw JWT embedded in the URL; callers may discard it.
func (c *Client) CreatePresignedUploadURL(
    ctx context.Context,
    bucket, key string,
    ttl time.Duration,
) (uploadURL, token string, err error) {
    seconds := int(ttl.Seconds())
    u := fmt.Sprintf(
        "%s/storage/v1/object/upload/sign/%s/%s?expiresIn=%d",
        c.baseURL, bucket, key, seconds,
    )
    req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, strings.NewReader("{}"))
    if err != nil {
        return "", "", fmt.Errorf("supabase presign upload request: %w", err)
    }
    req.Header.Set("apikey", c.serviceRoleKey)
    req.Header.Set("Authorization", "Bearer "+c.serviceRoleKey)
    req.Header.Set("Content-Type", "application/json")

    resp, err := c.http.Do(req)
    if err != nil {
        return "", "", fmt.Errorf("supabase presign upload: %w", err)
    }
    defer resp.Body.Close()

    body, err := io.ReadAll(resp.Body)
    if err != nil {
        return "", "", fmt.Errorf("supabase presign upload read body: %w", err)
    }
    if resp.StatusCode != http.StatusOK {
        return "", "", fmt.Errorf("supabase presign upload: status %d: %s", resp.StatusCode, string(body))
    }

    var result struct {
        URL   string `json:"url"`
        Token string `json:"token"`
    }
    if err := json.Unmarshal(body, &result); err != nil {
        return "", "", fmt.Errorf("supabase presign upload decode: %w", err)
    }

    // The response URL is a relative path; prefix with baseURL for the full URL.
    fullURL := c.baseURL + result.URL

    return fullURL, result.Token, nil
}
```

**Import additions needed:** `strings` (for `strings.NewReader`). All other imports (`context`, `fmt`, `io`, `net/http`, `time`, `encoding/json`) are already present in `client.go`.

**`CreateSignedDownloadURL` (deferred):** Mobile uses its Supabase JWT directly to download attachments — Go is not in the download path. Do NOT implement this method in B4. Add a one-line comment in `client.go` near `CreatePresignedUploadURL`:

```go
// CreateSignedDownloadURL is deferred — mobile downloads directly via its
// Supabase JWT; Go is not in the download path for v1. See
// docs/supabase-chat-deferred-features.md for context.
```

---

### Group 4: Wiring (`cmd/api/main.go`)

Two changes only. Do NOT modify `wireRoutes` signature or remove any existing construction.

**Change 1 — construction (after the existing `chatSvc` line, approx line 184):**

```go
chatadminSvc := chatadmin.NewService(supabaseClient, slogger)
chatadminH   := chatadmin.NewHandler(chatadminSvc)
```

**Change 2 — route registration (in `wireRoutes`, after `chatH.Register(authed)`):**

```go
chatadminH.Register(authed)
```

**Import addition:** `"github.com/pairly/fit-backend/internal/chatadmin"` in the import block.

`wireRoutes` signature does NOT change (no new parameter needed — `chatadminH` is constructed in `main()` and passed through as any other handler, mirroring the existing pattern). Forge will need to add `chatadminH *chatadmin.Handler` to both the `wireRoutes` function signature and the call site at `wireRoutes(rg, jwt, authH, ... chatH, chatadminH, ...)`.

**No config changes:** `chatAttachmentsBucket` is hardcoded as the string `"chat-attachments"` in `internal/chatadmin/service.go`. This is correct — the bucket name is a contract with the SQL migration, not a runtime configuration concern. No new env vars.

---

### Group 5: Tests

---

#### `internal/chatadmin/service_test.go` (new)

Use the same hand-written fake pattern as `internal/auth/supabase_jwt_test.go` and `internal/outbox/service_test.go`. No testify/mock.

Define a `fakeSupabaseClient` implementing `SupabaseClient`. Fields:
- `participantsFunc func(ctx, convID) ([]uuid.UUID, error)` — controls `GetConversationParticipants`.
- `presignFunc func(ctx, bucket, key string, ttl) (string, string, error)` — controls `CreatePresignedUploadURL`.

**Tests (minimum):**

1. `TestPresignAttachmentUpload_HappyPath` — caller IS a participant; valid content type. Assert:
   - Response non-nil.
   - `AttachmentKey` starts with `"chat/"` and ends with `".jpg"`.
   - `MessageID` parses as valid UUID.
   - `UploadURL` equals what `presignFunc` returned.
   - `ExpiresIn == 3600`.

2. `TestPresignAttachmentUpload_NotParticipant` — `participantsFunc` returns two UUIDs that are not `userID`. Assert `errors.Is(err, ErrForbidden)`.

3. `TestPresignAttachmentUpload_InvalidContentType` — call service directly with `contentType = "application/x-malicious"`. Assert `errors.Is(err, ErrInvalidContentType)`.

4. `TestPresignAttachmentUpload_ParticipantFetchError` — `participantsFunc` returns `errors.New("network timeout")`. Assert `err != nil` and `!errors.Is(err, ErrForbidden)` (error wraps, not sentinel).

5. `TestPresignAttachmentUpload_PresignClientError` — participants succeed, `presignFunc` returns error. Assert error propagates and is not `ErrForbidden`.

6. `TestPresignAttachmentUpload_KeyFormat` — assert `AttachmentKey == "chat/<convID>/<msgID>.png"` for `content_type = image/png`. Parse `MessageID` from response, reconstruct expected key, assert equality.

---

#### `internal/chatadmin/handler_test.go` (new)

Use `net/http/httptest` + `gin.New()`, same pattern as `internal/notification/webhook_test.go`.

**Tests (minimum):**

1. `TestPresignAttachmentUpload_HandlerHappyPath` — set `userID` in gin context, valid body, `fakeSupabaseClient` returns success. Assert HTTP 200 + JSON body has `upload_url`, `attachment_key`, `message_id`, `expires_in`.

2. `TestPresignAttachmentUpload_HandlerForbidden` — service returns `ErrForbidden`. Assert HTTP 403.

3. `TestPresignAttachmentUpload_HandlerInvalidContentType` — body with `content_type = "video/mp4"`. Assert HTTP 422 (oneof validation fails at ShouldBindJSON or validator.Validate).

4. `TestPresignAttachmentUpload_HandlerInvalidConvID` — `:id` param is `"not-a-uuid"`. Assert HTTP 400.

5. `TestPresignAttachmentUpload_HandlerMissingBody` — empty body. Assert HTTP 400.

6. `TestPresignAttachmentUpload_HandlerServiceError` — service returns `fmt.Errorf("transient error")`. Assert HTTP 500.

7. `TestPresignAttachmentUpload_HandlerNoJWT` — no `userID` in gin context (or non-parseable). Assert HTTP 401.

---

#### `internal/supabase/client_test.go` — extend

Add 3 tests for `CreatePresignedUploadURL` using `net/http/httptest`. Follow the same shape as the existing `UpsertChatUser` tests.

1. `TestCreatePresignedUploadURL_HappyPath` — httptest server returns `{"url":"/storage/v1/object/upload/sign/chat-attachments/chat/x.jpg?token=abc","token":"abc"}`. Assert:
   - Request method is `POST`.
   - URL path contains `/storage/v1/object/upload/sign/chat-attachments/`.
   - Query param `expiresIn=3600` (for 1h TTL).
   - `apikey` and `Authorization` headers are set to the service-role key.
   - Returned `uploadURL` equals `<serverURL>/storage/v1/object/upload/sign/...`.
   - Returned `token` equals `"abc"`.
   - Error is nil.

2. `TestCreatePresignedUploadURL_ServerError` — server returns HTTP 500. Assert error non-nil and no panic.

3. `TestCreatePresignedUploadURL_InvalidJSON` — server returns HTTP 200 with `"not json"`. Assert error wraps a JSON decode error.

---

## 3. Migration SQL Summary

| File | What it does |
|---|---|
| `supabase/migrations/20260527000001_chat_attachments_bucket.sql` | Creates `chat-attachments` bucket (`public=false`, `file_size_limit=10485760`, `allowed_mime_types=['image/jpeg','image/png','image/webp','image/gif']`) + 4 `storage.objects` RLS policies. Idempotent via `ON CONFLICT (id) DO NOTHING`. |
| `supabase/down-migrations/20260527000001_chat_attachments_bucket_down.sql` | Drops 4 policies + deletes bucket (cascade-deletes objects). Marked `approved-destructive`. |

Running total of Supabase migrations after B4:
- `20260525000001_chat_schema_baseline.sql` (B1)
- `20260525000002_chat_rls.sql` (B1)
- `20260526000001_webhook_vault_placeholders.sql` (B3)
- `20260526000002_message_webhook_trigger.sql` (B3)
- `20260527000001_chat_attachments_bucket.sql` (B4) ← new

---

## 4. New Environment Variables

None. The bucket name `chat-attachments` is hardcoded in `internal/chatadmin/service.go`. This is intentional — the bucket name is a migration-level contract, not a deployment configuration. Changing it would require a new migration regardless.

---

## 5. Egress Mitigations (mobile-side contract, documented here for completeness)

Per brief constraint #10 and design §C.4:

**Image transforms (thumbnails):** Supabase Storage exposes `/render/image/authenticated/<bucket>/<key>?width=200&height=200&resize=cover`. Mobile uses this URL for chat-list attachment thumbnails. Go is not in this path — mobile constructs the URL from `attachment_key` directly.

**Signed download URLs:** Mobile uses its Supabase JWT (minted by Go at login) to download attachments via `Authorization: Bearer <supabase_jwt>`. The JWT has a 1h TTL (per `internal/auth/supabase_jwt.go`). The SELECT RLS policy on `storage.objects` enforces participant membership at download time. Go is not in the download path.

**Cache control on upload:** When mobile PUTs bytes to the presigned URL, it should set `Cache-Control: max-age=86400` (24h). This is a mobile-side contract. Go cannot enforce it through a presigned URL — the header must be set by the mobile HTTP client at PUT time. Document this in the `PresignAttachmentUploadResponse` struct comment if desired, but do NOT add a `cache_control` field to the response DTO.

---

## 6. Acceptance Criteria

Each criterion is individually checkable.

**Migration:**
- [ ] `SELECT id, public, file_size_limit, allowed_mime_types FROM storage.buckets WHERE id = 'chat-attachments'` returns one row with `public=false`, `file_size_limit=10485760`, `allowed_mime_types={image/jpeg,image/png,image/webp,image/gif}`.
- [ ] Running `supabase db push --linked` a second time does not duplicate the bucket row (ON CONFLICT guard verified).
- [ ] `SELECT policyname FROM pg_policies WHERE tablename = 'objects' AND schemaname = 'storage'` lists `chat_attachments_select`, `chat_attachments_insert`, `chat_attachments_update_deny`, `chat_attachments_delete_deny`.
- [ ] An anon-role SELECT on `storage.objects` WHERE `bucket_id = 'chat-attachments'` returns zero rows (RLS denies unauthenticated reads).

**Presign endpoint — happy path:**
- [ ] `POST /api/v1/conversations/:id/attachments/presign` with a valid participant JWT and `{"content_type":"image/jpeg"}` returns HTTP 200 with `upload_url` (non-empty string), `attachment_key` (starts with `"chat/"`, ends with `".jpg"`), `message_id` (valid UUID string), `expires_in=3600`.
- [ ] The `attachment_key` second segment (between first and second `/`) matches the conversation UUID from the path parameter.

**Presign endpoint — error paths:**
- [ ] With a non-participant user JWT returns HTTP 403 `{"error":{"code":"forbidden",...}}`.
- [ ] With `{"content_type":"application/x-malicious"}` returns HTTP 422 `{"error":{"code":"validation_error",...}}`.
- [ ] With `{"content_type":"video/mp4"}` returns HTTP 422.
- [ ] With no body returns HTTP 400.
- [ ] With an invalid conversation UUID in the path returns HTTP 400.
- [ ] With no `Authorization` header returns HTTP 401.

**Cohabitation:**
- [ ] The existing `POST /conversations/:id/upload` route (from `internal/chat/handler.go`) still serves HTTP 200 after B4 is wired (no regression to old routes).
- [ ] `go build ./...` is clean with both `internal/chat/` and `internal/chatadmin/` present.

**Supabase client:**
- [ ] `*supabase.Client` satisfies `chatadmin.SupabaseClient` at compile time (Forge adds a `var _ chatadmin.SupabaseClient = (*supabase.Client)(nil)` line at the bottom of `internal/supabase/client.go` or in `internal/chatadmin/model.go` via a build-time check).
- [ ] Unit tests for `CreatePresignedUploadURL` pass: POST method, correct URL path, `expiresIn` query param, service-role headers, response unmarshal.

**Tests:**
- [ ] `go test ./internal/chatadmin/... -race -count=1` passes (all 13 tests: 6 service + 7 handler).
- [ ] `go test ./internal/supabase/... -race -count=1` passes (extends existing 17 tests by 3 = 20 total).

---

## 7. Test Strategy

**Unit tests (Forge writes these in the same pass as the implementation):**

- `internal/chatadmin/service_test.go` — 6 tests (see §2 Group 5 for test names and assertions).
- `internal/chatadmin/handler_test.go` — 7 tests (see §2 Group 5).
- `internal/supabase/client_test.go` — 3 new tests (extending the existing file at `internal/supabase/client_test.go`).

All fakes are hand-written interfaces (no testify/mock), consistent with every prior B-phase.

**Integration (smoke, not a test file):** Covered by the docker smoke in §8. No `_integration_test.go` file is needed.

**What is NOT tested by unit tests and is NOT required for this phase:**
- Real Supabase Storage bucket interaction (smoke layer covers this).
- RLS policy correctness against real Postgres (smoke layer covers this).
- Content delivery / CDN caching (out of scope entirely).

---

## 8. Smoke Test

Run after `docker compose up --build` with a working `SUPABASE_SERVICE_ROLE_KEY` and valid hosted Supabase project. Requires `jq`.

### Step 0 — seed test data in Supabase (service-role)

Use the same `psql` tunnel to the hosted Supabase project used in the B3 smoke. Note: the B3 smoke cleaned up its test rows. Fresh seed required.

```bash
# Replace with actual values from .env
SUPABASE_DB_URL="postgresql://postgres.<project-ref>:<db-password>@aws-0-ap-south-1.pooler.supabase.com:5432/postgres"
# Note: if pooler returns "tenant/user not found", use the direct hostname:
# postgresql://postgres:<db-password>@db.<project-ref>.supabase.co:5432/postgres

# Generate fixed UUIDs for repeatability
CONV_ID="018f5e6c-b4b4-7000-8000-000000000001"
USER_A="018f5e6c-b4b4-7000-8000-0000000000a1"  # will be the presigning user (participant)
USER_B="018f5e6c-b4b4-7000-8000-0000000000b1"  # second participant
USER_C="018f5e6c-b4b4-7000-8000-0000000000c1"  # NOT a participant (for 403 test)

psql "$SUPABASE_DB_URL" <<'EOF'
INSERT INTO chat_users (id, display_name) VALUES
  ('018f5e6c-b4b4-7000-8000-0000000000a1', 'b4smoke-userA'),
  ('018f5e6c-b4b4-7000-8000-0000000000b1', 'b4smoke-userB'),
  ('018f5e6c-b4b4-7000-8000-0000000000c1', 'b4smoke-userC')
ON CONFLICT (id) DO NOTHING;

INSERT INTO conversations (id, kind, source_id) VALUES
  ('018f5e6c-b4b4-7000-8000-000000000001', 'dm', gen_random_uuid())
ON CONFLICT (id) DO NOTHING;

INSERT INTO chat_participants (conversation_id, user_id) VALUES
  ('018f5e6c-b4b4-7000-8000-000000000001', '018f5e6c-b4b4-7000-8000-0000000000a1'),
  ('018f5e6c-b4b4-7000-8000-000000000001', '018f5e6c-b4b4-7000-8000-0000000000b1')
ON CONFLICT DO NOTHING;
EOF
```

### Step 1 — mint app JWT for USER_A and USER_C

```bash
# Start the API (docker compose up api) and sign up two smoke users to get app JWTs.
# The app JWT is what the Go auth middleware reads (not the Supabase JWT).
BASE_URL="http://localhost:8080/api/v1"

# Signup USER_A (or use existing account — adjust email to match USER_A uuid via direct DB lookup)
# Simplest: use the debug/test helper from the B3 smoke — create a user and get a JWT.
# Alternatively: use a pre-existing test user's JWT from previous smoke tests.
# The user does NOT need to exist in App PG's users table for chatadmin to work
# (chatadmin only checks Supabase chat_participants). However, the auth middleware
# reads App PG for the JWT subject claim, so the user MUST exist there.
#
# Forge note: use the same signup pattern as the B3 smoke for simplicity.
TS=$(date +%s)
RESP_A=$(curl -s -X POST "$BASE_URL/auth/signup" \
  -H "Content-Type: application/json" \
  -d "{\"email\":\"b4smoke+a+$TS@test.io\",\"password\":\"Test1234!\",\"name\":\"B4SmokeA\",\"date_of_birth\":\"1995-01-01\",\"gender\":\"male\"}")
TOKEN_A=$(echo "$RESP_A" | jq -r '.access_token')
USER_A_ID=$(echo "$RESP_A" | jq -r '.user.id')
echo "USER_A app JWT: $TOKEN_A"
echo "USER_A id: $USER_A_ID"

RESP_C=$(curl -s -X POST "$BASE_URL/auth/signup" \
  -H "Content-Type: application/json" \
  -d "{\"email\":\"b4smoke+c+$TS@test.io\",\"password\":\"Test1234!\",\"name\":\"B4SmokeC\",\"date_of_birth\":\"1995-01-01\",\"gender\":\"male\"}")
TOKEN_C=$(echo "$RESP_C" | jq -r '.access_token')
USER_C_ID=$(echo "$RESP_C" | jq -r '.user.id')
echo "USER_C app JWT: $TOKEN_C"
```

Then update the Supabase seed to use the actual App PG user IDs:

```bash
psql "$SUPABASE_DB_URL" <<EOF
-- Re-seed with real App PG user IDs
INSERT INTO chat_users (id, display_name) VALUES
  ('$USER_A_ID', 'b4smoke-userA'),
  ('$USER_C_ID', 'b4smoke-userC')
ON CONFLICT (id) DO NOTHING;

-- Add USER_A to the test conversation
INSERT INTO chat_participants (conversation_id, user_id) VALUES
  ('$CONV_ID', '$USER_A_ID')
ON CONFLICT DO NOTHING;
-- USER_C is intentionally NOT added to chat_participants
EOF
```

### Step 2 — happy path: participant presigns

```bash
PRESIGN_RESP=$(curl -s -X POST "$BASE_URL/conversations/$CONV_ID/attachments/presign" \
  -H "Authorization: Bearer $TOKEN_A" \
  -H "Content-Type: application/json" \
  -d '{"content_type":"image/jpeg"}')

echo "$PRESIGN_RESP" | jq .
# Expected: HTTP 200 with upload_url, attachment_key, message_id, expires_in=3600

UPLOAD_URL=$(echo "$PRESIGN_RESP" | jq -r '.upload_url')
ATTACHMENT_KEY=$(echo "$PRESIGN_RESP" | jq -r '.attachment_key')
MESSAGE_ID=$(echo "$PRESIGN_RESP" | jq -r '.message_id')

echo "upload_url: $UPLOAD_URL"
echo "attachment_key: $ATTACHMENT_KEY"
echo "message_id: $MESSAGE_ID"

# Verify key format: should be chat/<CONV_ID>/<MESSAGE_ID>.jpg
echo "Key starts with 'chat/': $(echo $ATTACHMENT_KEY | grep -c '^chat/')"
```

### Step 3 — PUT bytes to the presigned URL (file upload)

```bash
# Create a minimal valid JPEG (1x1 pixel)
curl -s https://httpbin.org/bytes/100 -o /tmp/smoke_attachment.jpg  # placeholder bytes for smoke
# Or use any local image file

curl -s -X PUT "$UPLOAD_URL" \
  -H "Content-Type: image/jpeg" \
  --data-binary @/tmp/smoke_attachment.jpg
# Expected: HTTP 200 from Supabase Storage
```

### Step 4 — verify object exists (service-role SELECT)

```bash
psql "$SUPABASE_DB_URL" <<EOF
SELECT name, bucket_id, created_at
FROM storage.objects
WHERE bucket_id = 'chat-attachments'
  AND name LIKE 'chat/$CONV_ID/%';
EOF
# Expected: one row with name = <ATTACHMENT_KEY>
```

### Step 5 — 403 test: non-participant cannot presign

```bash
RESP_403=$(curl -s -o /dev/null -w "%{http_code}" \
  -X POST "$BASE_URL/conversations/$CONV_ID/attachments/presign" \
  -H "Authorization: Bearer $TOKEN_C" \
  -H "Content-Type: application/json" \
  -d '{"content_type":"image/jpeg"}')
echo "Non-participant presign HTTP status: $RESP_403"
# Expected: 403
```

### Step 6 — 422 test: invalid content type

```bash
RESP_422=$(curl -s -o /dev/null -w "%{http_code}" \
  -X POST "$BASE_URL/conversations/$CONV_ID/attachments/presign" \
  -H "Authorization: Bearer $TOKEN_A" \
  -H "Content-Type: application/json" \
  -d '{"content_type":"application/x-malicious"}')
echo "Invalid content_type HTTP status: $RESP_422"
# Expected: 422
```

### Step 7 — RLS: non-participant cannot download via Supabase JWT

```bash
# Mint a Supabase JWT for USER_C (non-participant) using the supabase-token endpoint
SUPABASE_TOKEN_C=$(curl -s -X POST "$BASE_URL/auth/supabase-token" \
  -H "Authorization: Bearer $TOKEN_C" | jq -r '.supabase_token')

# Attempt to GET the object using USER_C's Supabase JWT
SUPABASE_URL=$(grep SUPABASE_URL .env | cut -d= -f2)
RLS_RESP=$(curl -s -o /dev/null -w "%{http_code}" \
  "$SUPABASE_URL/storage/v1/object/authenticated/chat-attachments/$ATTACHMENT_KEY" \
  -H "Authorization: Bearer $SUPABASE_TOKEN_C" \
  -H "apikey: $(grep SUPABASE_ANON_KEY .env | cut -d= -f2)")
echo "Non-participant download HTTP status: $RLS_RESP"
# Expected: 400 or 403 (Supabase Storage returns these for RLS denials on storage.objects)
```

### Step 8 — cleanup

```bash
psql "$SUPABASE_DB_URL" <<EOF
-- Delete the uploaded object from storage.objects
DELETE FROM storage.objects
WHERE bucket_id = 'chat-attachments'
  AND name LIKE 'chat/$CONV_ID/%';

-- Delete test participants and conversation
DELETE FROM chat_participants WHERE conversation_id = '$CONV_ID';
DELETE FROM conversations WHERE id = '$CONV_ID';
DELETE FROM chat_users WHERE display_name LIKE 'b4smoke-%';
EOF

# Also clean up App PG smoke users (soft-delete via the API or directly in DB)
docker exec -it <api-container> psql $DATABASE_URL \
  -c "UPDATE users SET deleted_at=NOW() WHERE email LIKE 'b4smoke%@test.io';"
```

---

## 9. Open Questions

1. **`storage.foldername` vs `split_part` in RLS policies.** The brief's deliverable description says to use `(storage.foldername(name))[1]` to extract the conversation UUID. The design §C.4 uses `split_part(name, '/', 2)`. These two expressions are NOT equivalent for the `chat/<conv_id>/<file>` key format: `split_part(name, '/', 2)` returns the second slash-delimited segment (`<conv_id>`); `(storage.foldername(name))[1]` returns the FIRST folder (which would be `chat`, not the conv_id). The spec uses `split_part(name, '/', 2)` (design §C.4 form). **Forge must not use `foldername` here.** If there is any doubt, verify on the hosted project before merging.

2. **`internal/storage/supabase.go` uses GET for presigning (latent bug).** The existing avatar-path presign code issues a `GET` request to the Supabase Storage presign endpoint. The correct verb for Supabase Storage presigned uploads is `POST`. This was confirmed by reading the Supabase Storage REST API reference. The avatar presign path (`PresignedUpload` in `internal/storage/supabase.go`) is out of scope for B4. Forge should add a `// TODO B9: PresignedUpload uses GET; the correct verb is POST per Supabase Storage API` comment but NOT fix it. Filing this as a known gap. If the avatar path is actively broken in production, fix it in a dedicated PR.

3. **`expiresIn` in the sequence diagram is 600 (10 minutes).** The design's §I.10 sequence diagram shows `?expiresIn=600`. The brief and design §C.4 both say "Signed-URL TTL is 1h" and the spec uses `3600`. The spec's 3600 is authoritative (matches the brief). The `600` in the diagram appears to be a stale placeholder. Do NOT use 600.

4. **Compile-time interface satisfaction check placement.** The spec suggests `var _ chatadmin.SupabaseClient = (*supabase.Client)(nil)`. This creates a circular import if placed in `internal/supabase/`. It should be placed in `internal/chatadmin/model.go` as a build-time assertion comment only (or in a `_test.go` file). Do NOT add an import of `internal/chatadmin` into `internal/supabase/`. The check is optional — if it creates import cycle issues, drop it.

5. **`token` field in `PresignAttachmentUploadResponse`.** The Supabase Storage presign response returns a `token` (JWT) separately from the full URL. The spec currently discards the token at the service level and does NOT include it in the response DTO. Mobile can extract the token from the `upload_url` query string if needed. If the mobile team needs the raw `token` as a separate field (e.g. to set it as a header independently), this can be added additively. For v1, exclude it.

6. **Supabase Storage RLS on `storage.objects` — no `ENABLE ROW LEVEL SECURITY` needed.** Confirmed: Supabase's hosted project has `storage.objects` RLS enabled by default. The migration should NOT issue `ALTER TABLE storage.objects ENABLE ROW LEVEL SECURITY` — this would either be a no-op or fail with insufficient privileges depending on the Supabase Postgres version. The policies themselves are sufficient.

---

## 10. Handoff to Forge

**Pre-conditions verified:**
- B3 is committed (`dbf3396` per resume doc — note: B3 smoke is complete but the commit hash in the resume doc may be stale; verify with `git log --oneline -5`).
- `go build ./...` and `go vet ./...` are clean on current HEAD.
- Hosted Supabase has B1 + B3 migrations applied (`20260525000001`, `20260525000002`, `20260526000001`, `20260526000002`).

**Implementation order for Forge:**

1. Write `supabase/migrations/20260527000001_chat_attachments_bucket.sql` + down migration.
2. Write `internal/chatadmin/model.go`, `dto.go`, `repository.go`, `service.go`, `handler.go`.
3. Add `CreatePresignedUploadURL` to `internal/supabase/client.go` (add `strings` import).
4. Wire in `cmd/api/main.go` (`chatadminSvc`, `chatadminH`, `wireRoutes` signature + call site).
5. Write tests: `internal/chatadmin/service_test.go`, `internal/chatadmin/handler_test.go`, extend `internal/supabase/client_test.go`.
6. `go build ./... && go vet ./... && go test ./internal/chatadmin/... ./internal/supabase/... -race -count=1`.
7. `make swagger` (regenerate swagger docs for the new endpoint).

**Files to create:**
- `/home/sahilpervez/Desktop/work/pairly-fit-backend/supabase/migrations/20260527000001_chat_attachments_bucket.sql`
- `/home/sahilpervez/Desktop/work/pairly-fit-backend/supabase/down-migrations/20260527000001_chat_attachments_bucket_down.sql`
- `/home/sahilpervez/Desktop/work/pairly-fit-backend/internal/chatadmin/model.go`
- `/home/sahilpervez/Desktop/work/pairly-fit-backend/internal/chatadmin/dto.go`
- `/home/sahilpervez/Desktop/work/pairly-fit-backend/internal/chatadmin/repository.go`
- `/home/sahilpervez/Desktop/work/pairly-fit-backend/internal/chatadmin/service.go`
- `/home/sahilpervez/Desktop/work/pairly-fit-backend/internal/chatadmin/handler.go`
- `/home/sahilpervez/Desktop/work/pairly-fit-backend/internal/chatadmin/service_test.go`
- `/home/sahilpervez/Desktop/work/pairly-fit-backend/internal/chatadmin/handler_test.go`

**Files to modify:**
- `/home/sahilpervez/Desktop/work/pairly-fit-backend/internal/supabase/client.go` — add `CreatePresignedUploadURL` method + `strings` import
- `/home/sahilpervez/Desktop/work/pairly-fit-backend/internal/supabase/client_test.go` — add 3 new tests
- `/home/sahilpervez/Desktop/work/pairly-fit-backend/cmd/api/main.go` — construct `chatadminSvc`/`chatadminH`, add `chatadmin` import, extend `wireRoutes`
- `/home/sahilpervez/Desktop/work/pairly-fit-backend/docs/docs.go`, `docs/swagger.json`, `docs/swagger.yaml` — regenerated by `make swagger`

**Files NOT to touch:**
- `internal/chat/*` — B8 removes this.
- `internal/storage/supabase.go` — avatar path, out of scope.
- Any existing migration files.
- Any B1/B2/B3 Go files (unless a compile error forces a trivial import fix).

**Suggested commit message** (Conventional Commits):
```
feat(chat): phase 5 B4 — chat-attachments bucket + RLS + presign endpoint
```
