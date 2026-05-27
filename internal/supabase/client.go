package supabase

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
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
	defer resp.Body.Close()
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
	defer resp.Body.Close()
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
	defer resp.Body.Close()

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
	defer resp.Body.Close()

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
	defer resp.Body.Close()
	if resp.StatusCode >= 500 {
		return fmt.Errorf("supabase unhealthy: status %d", resp.StatusCode)
	}
	return nil
}
