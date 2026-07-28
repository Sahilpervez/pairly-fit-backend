package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// SupabaseStore is a Supabase Storage implementation of BlobStore.
type SupabaseStore struct {
	baseURL        string
	serviceRoleKey string
	http           *http.Client
}

// NewSupabaseStore creates a new Supabase-backed BlobStore.
func NewSupabaseStore(baseURL, serviceRoleKey string) *SupabaseStore {
	return &SupabaseStore{
		baseURL:        baseURL,
		serviceRoleKey: serviceRoleKey,
		http:           &http.Client{Timeout: 10 * time.Second},
	}
}

func (s *SupabaseStore) PresignedUpload(ctx context.Context, key string, contentType string, ttl time.Duration) (UploadResult, error) {
	url := fmt.Sprintf("%s/storage/v1/object/upload/sign/%s?expiresIn=%d", s.baseURL, key, int(ttl.Seconds()))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader("{}"))
	if err != nil {
		return UploadResult{}, fmt.Errorf("creating presigned request: %w", err)
	}
	req.Header.Set("apikey", s.serviceRoleKey)
	req.Header.Set("Authorization", "Bearer "+s.serviceRoleKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := s.http.Do(req)
	if err != nil {
		return UploadResult{}, fmt.Errorf("requesting presigned url: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return UploadResult{}, fmt.Errorf("presign failed: status %d: %s", resp.StatusCode, string(body))
	}

	var result struct {
		URL   string `json:"url"`
		Token string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return UploadResult{}, fmt.Errorf("decoding presign response: %w", err)
	}

	// The response `url` field is relative to /storage/v1, not to project root.
	// Defensively prepend /storage/v1 if missing so the returned upload URL is
	// always a complete absolute URL (see internal/supabase/client.go).
	relativePath := result.URL
	if !strings.HasPrefix(relativePath, "/storage/v1") {
		relativePath = "/storage/v1" + relativePath
	}

	return UploadResult{
		URL:    s.baseURL + relativePath,
		Key:    key,
		Fields: map[string]string{},
	}, nil
}

func (s *SupabaseStore) PublicURL(key string) string {
	return fmt.Sprintf("%s/storage/v1/object/public/%s", s.baseURL, key)
}

func (s *SupabaseStore) Delete(ctx context.Context, key string) error {
	url := fmt.Sprintf("%s/storage/v1/object/%s", s.baseURL, key)
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, url, nil)
	if err != nil {
		return fmt.Errorf("creating delete request: %w", err)
	}
	req.Header.Set("apikey", s.serviceRoleKey)
	req.Header.Set("Authorization", "Bearer "+s.serviceRoleKey)

	resp, err := s.http.Do(req)
	if err != nil {
		return fmt.Errorf("deleting object: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("delete failed: status %d: %s", resp.StatusCode, string(body))
	}
	return nil
}

var _ BlobStore = (*SupabaseStore)(nil)
