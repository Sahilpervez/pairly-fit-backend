package supabase

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/outbox"
)

type Client struct {
	baseURL        string
	serviceRoleKey string
	http           *http.Client
}

func New(baseURL, serviceRoleKey string) *Client {
	return &Client{
		baseURL:        baseURL,
		serviceRoleKey: serviceRoleKey,
		http:           &http.Client{Timeout: 5 * time.Second},
	}
}

// UpsertChatUser calls the Supabase PostgREST REST API to upsert a row into
// chat_users using the service-role key.
// URL: POST {baseURL}/rest/v1/chat_users?on_conflict=id
// Headers: apikey: service_role, Authorization: Bearer service_role,
//
//	Content-Type: application/json, Prefer: resolution=merge-duplicates,return=minimal
//
// Body: JSON of the chat_users row fields.
// Duplicate-key responses (409 or 200 with merge) are treated as success.
func (c *Client) UpsertChatUser(ctx context.Context, payload outbox.UserUpsertPayload) error {
	row := map[string]any{
		"id":              payload.UserID.String(),
		"display_name":    payload.DisplayName,
		"avatar_url":      payload.AvatarURL,
		"verified_gender": payload.VerifiedGender,
		"is_banned":       payload.IsBanned,
		"deleted_at":      payload.DeletedAt,
		"updated_at":      time.Now().UTC(),
	}
	body, err := json.Marshal(row)
	if err != nil {
		return fmt.Errorf("supabase upsert chat_user marshal: %w", err)
	}

	url := c.baseURL + "/rest/v1/chat_users?on_conflict=id"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("supabase upsert chat_user request: %w", err)
	}
	req.Header.Set("apikey", c.serviceRoleKey)
	req.Header.Set("Authorization", "Bearer "+c.serviceRoleKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Prefer", "resolution=merge-duplicates,return=minimal")

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("supabase upsert chat_user: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.ReadAll(resp.Body) // drain body for connection reuse

	// 200, 201, 204 are all success for PostgREST upsert.
	if resp.StatusCode >= 500 {
		return fmt.Errorf("supabase upsert chat_user: status %d", resp.StatusCode)
	}
	// 4xx that is not 409 is likely a schema mismatch or auth failure —
	// treat as retryable error so the row gets retried/dead-lettered.
	if resp.StatusCode >= 400 && resp.StatusCode != 409 {
		return fmt.Errorf("supabase upsert chat_user: status %d", resp.StatusCode)
	}
	// 409 conflict with merge-duplicates header is treated as success (idempotent).
	return nil
}

// CreateConversationDM calls the provision_dm_conversation() Postgres RPC via
// PostgREST to atomically insert one conversations row and two chat_participants
// rows for a DM conversation. The RPC runs as SECURITY DEFINER inside a single
// Postgres transaction, giving full atomicity in one network round-trip.
//
// URL: POST {baseURL}/rest/v1/rpc/provision_dm_conversation
// Headers: apikey: service_role, Authorization: Bearer service_role,
//
//	Content-Type: application/json
//
// Body: { "p_conv_id": uuid, "p_match_id": uuid, "p_user_a": uuid, "p_user_b": uuid }
// The RPC returns VOID; PostgREST returns 204 on success. Any 2xx is success.
func (c *Client) CreateConversationDM(ctx context.Context, payload outbox.ConversationCreateDMPayload) error {
	body, err := json.Marshal(map[string]any{
		"p_conv_id":  payload.ConversationID.String(),
		"p_match_id": payload.MatchID.String(),
		"p_user_a":   payload.UserAID.String(),
		"p_user_b":   payload.UserBID.String(),
	})
	if err != nil {
		return fmt.Errorf("supabase create conversation dm marshal: %w", err)
	}

	url := c.baseURL + "/rest/v1/rpc/provision_dm_conversation"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("supabase create conversation dm request: %w", err)
	}
	req.Header.Set("apikey", c.serviceRoleKey)
	req.Header.Set("Authorization", "Bearer "+c.serviceRoleKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("supabase create conversation dm: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.ReadAll(resp.Body) // drain body for connection reuse

	if resp.StatusCode >= 500 {
		return fmt.Errorf("supabase create conversation dm: status %d", resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("supabase create conversation dm: status %d", resp.StatusCode)
	}
	return nil
}

// CreateConversationCoachDM calls the provision_coach_dm_conversation() Postgres RPC
// via PostgREST to atomically insert one conversations row and two chat_participants
// rows for a coach DM conversation. Parallel to CreateConversationDM (B5) but
// hardcodes kind='coach_dm' and uses p_booking_id as source_id.
//
// URL: POST {baseURL}/rest/v1/rpc/provision_coach_dm_conversation
// Headers: apikey: service_role, Authorization: Bearer service_role,
//
//	Content-Type: application/json
//
// Body: { "p_conv_id": uuid, "p_booking_id": uuid, "p_client": uuid, "p_provider": uuid }
// The RPC returns VOID; PostgREST returns 204 on success. Any 2xx is success.
func (c *Client) CreateConversationCoachDM(ctx context.Context, payload outbox.ConversationCreateCoachDMPayload) error {
	body, err := json.Marshal(map[string]any{
		"p_conv_id":    payload.ConversationID.String(),
		"p_booking_id": payload.BookingID.String(),
		"p_client":     payload.ClientID.String(),
		"p_provider":   payload.ProviderID.String(),
	})
	if err != nil {
		return fmt.Errorf("supabase create conversation coach_dm marshal: %w", err)
	}

	url := c.baseURL + "/rest/v1/rpc/provision_coach_dm_conversation"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("supabase create conversation coach_dm request: %w", err)
	}
	req.Header.Set("apikey", c.serviceRoleKey)
	req.Header.Set("Authorization", "Bearer "+c.serviceRoleKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("supabase create conversation coach_dm: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.ReadAll(resp.Body) // drain body for connection reuse

	if resp.StatusCode >= 500 {
		return fmt.Errorf("supabase create conversation coach_dm: status %d", resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("supabase create conversation coach_dm: status %d", resp.StatusCode)
	}
	return nil
}

// ArchiveConversation sets deleted_at = now() on a conversations row via
// Supabase PostgREST PATCH. The operation is idempotent — writing deleted_at
// on an already-archived row is a no-op semantically.
//
// URL: PATCH {baseURL}/rest/v1/conversations?id=eq.<conversationID>
// Headers: apikey: service_role, Authorization: Bearer service_role,
//
//	Content-Type: application/json, Prefer: return=minimal
//
// Body: { "deleted_at": "<now UTC>" }
// Returns 204 on success.
func (c *Client) ArchiveConversation(ctx context.Context, conversationID uuid.UUID) error {
	body, err := json.Marshal(map[string]any{
		"deleted_at": time.Now().UTC(),
	})
	if err != nil {
		return fmt.Errorf("supabase archive conversation marshal: %w", err)
	}

	url := c.baseURL + "/rest/v1/conversations?id=eq." + conversationID.String()
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("supabase archive conversation request: %w", err)
	}
	req.Header.Set("apikey", c.serviceRoleKey)
	req.Header.Set("Authorization", "Bearer "+c.serviceRoleKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Prefer", "return=minimal")

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("supabase archive conversation: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.ReadAll(resp.Body) // drain body for connection reuse

	if resp.StatusCode >= 500 {
		return fmt.Errorf("supabase archive conversation: status %d", resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("supabase archive conversation: status %d", resp.StatusCode)
	}
	return nil
}

// SoftDeleteChatUser sets deleted_at = now() on a chat_users row via Supabase
// PostgREST PATCH. The operation is idempotent — an already soft-deleted row
// accepts the same UPDATE without error.
func (c *Client) SoftDeleteChatUser(ctx context.Context, userID uuid.UUID) error {
	body, err := json.Marshal(map[string]any{
		"deleted_at": time.Now().UTC(),
	})
	if err != nil {
		return fmt.Errorf("supabase soft delete chat_user marshal: %w", err)
	}

	url := c.baseURL + "/rest/v1/chat_users?id=eq." + userID.String()
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("supabase soft delete chat_user request: %w", err)
	}
	req.Header.Set("apikey", c.serviceRoleKey)
	req.Header.Set("Authorization", "Bearer "+c.serviceRoleKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Prefer", "return=minimal")

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("supabase soft delete chat_user: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.ReadAll(resp.Body) // drain body for connection reuse

	if resp.StatusCode >= 500 {
		return fmt.Errorf("supabase soft delete chat_user: status %d", resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("supabase soft delete chat_user: status %d", resp.StatusCode)
	}
	return nil
}

// IsPresent reports whether a user has an active (non-stale) presence row for
// the given conversation. A row is "active" if joined_at >= now() - 5 minutes.
// Returns false (not present) on any error — fail-open for push delivery.
//
// URL pattern:
//
//	GET /rest/v1/chat_presence?user_id=eq.<uid>&conversation_id=eq.<cid>
//	             &joined_at=gte.<5minago>&select=joined_at&limit=1
func (c *Client) IsPresent(ctx context.Context, conversationID, userID uuid.UUID) (bool, error) {
	threshold := time.Now().UTC().Add(-5 * time.Minute).Format(time.RFC3339)
	u := fmt.Sprintf(
		"%s/rest/v1/chat_presence?user_id=eq.%s&conversation_id=eq.%s&joined_at=gte.%s&select=joined_at&limit=1",
		c.baseURL,
		userID.String(),
		conversationID.String(),
		threshold,
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return false, fmt.Errorf("supabase is_present request: %w", err)
	}
	req.Header.Set("apikey", c.serviceRoleKey)
	req.Header.Set("Authorization", "Bearer "+c.serviceRoleKey)
	req.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return false, fmt.Errorf("supabase is_present: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return false, fmt.Errorf("supabase is_present read body: %w", err)
	}

	if resp.StatusCode >= 400 {
		return false, fmt.Errorf("supabase is_present: status %d", resp.StatusCode)
	}

	// PostgREST returns a JSON array. Presence = non-empty array.
	var rows []json.RawMessage
	if err := json.Unmarshal(body, &rows); err != nil {
		return false, fmt.Errorf("supabase is_present decode: %w", err)
	}
	return len(rows) > 0, nil
}

// GetConversationParticipants returns all user_ids for a given conversation.
// For v1 DM / coach_dm conversations the slice always has length 2.
// Retained as a utility method (not used in the B3 webhook path directly —
// the trigger resolves the recipient in SQL — but useful for tests and future paths).
//
// URL pattern:
//
//	GET /rest/v1/chat_participants?conversation_id=eq.<cid>&select=user_id
func (c *Client) GetConversationParticipants(ctx context.Context, conversationID uuid.UUID) ([]uuid.UUID, error) {
	u := fmt.Sprintf(
		"%s/rest/v1/chat_participants?conversation_id=eq.%s&select=user_id",
		c.baseURL,
		conversationID.String(),
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("supabase get_participants request: %w", err)
	}
	req.Header.Set("apikey", c.serviceRoleKey)
	req.Header.Set("Authorization", "Bearer "+c.serviceRoleKey)
	req.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("supabase get_participants: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("supabase get_participants read body: %w", err)
	}

	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("supabase get_participants: status %d", resp.StatusCode)
	}

	var rows []struct {
		UserID uuid.UUID `json:"user_id"`
	}
	if err := json.Unmarshal(body, &rows); err != nil {
		return nil, fmt.Errorf("supabase get_participants decode: %w", err)
	}

	out := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.UserID)
	}
	return out, nil
}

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
//	Response: { "url": "/object/upload/sign/<bucket>/<key>?token=<jwt>",
//	            "token": "<jwt>" }
//
// IMPORTANT: The current Supabase Storage API returns `url` *relative to*
// `/storage/v1`, NOT absolute from the project root. We defensively prepend
// `/storage/v1` if it's missing so the returned uploadURL is always the full
// absolute URL the caller can PUT to without further surgery.
// (Verified via B4 smoke 2026-05-27: PUT to the raw response URL returned
// 404 'requested path is invalid'; PUT to the /storage/v1-prefixed form
// returned 200 with the uploaded Key.)
//
// The token is the raw JWT embedded in the URL; callers may discard it.
//
// CreateSignedDownloadURL is deferred — mobile downloads directly via its
// Supabase JWT; Go is not in the download path for v1. See
// docs/supabase-chat-deferred-features.md for context.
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
	defer func() { _ = resp.Body.Close() }()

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

	// The response `url` field is relative to /storage/v1, not to project root.
	// Defensively prepend /storage/v1 if missing so the returned uploadURL is
	// always a complete absolute URL (see the long comment on this function).
	relativePath := result.URL
	if !strings.HasPrefix(relativePath, "/storage/v1") {
		relativePath = "/storage/v1" + relativePath
	}
	fullURL := c.baseURL + relativePath

	return fullURL, result.Token, nil
}

func (c *Client) Ping(ctx context.Context) error {
	if c.baseURL == "" {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/rest/v1/", nil)
	if err != nil {
		return fmt.Errorf("supabase ping request: %w", err)
	}
	req.Header.Set("apikey", c.serviceRoleKey)
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("supabase ping: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 500 {
		return fmt.Errorf("supabase unhealthy: status %d", resp.StatusCode)
	}
	return nil
}
