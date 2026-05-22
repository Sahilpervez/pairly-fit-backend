package supabase

import (
	"context"
	"fmt"
	"net/http"
	"time"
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
