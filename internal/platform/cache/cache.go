// Package cache provides a thin Cache interface backed by Valkey (or a no-op
// for local/test environments) with fail-open semantics: every cache error is
// logged at Warn level and swallowed so that callers are never impacted by a
// degraded cache. The only error that ever escapes the package is a
// dial/ping failure in New(), which signals a misconfiguration at boot.
package cache

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/valkey-io/valkey-go"
)

// Cache is the minimal interface used throughout the service layer.
// All implementations must be fail-open: cache errors must never propagate
// to callers; they are logged at Warn level and the operation continues as if
// the cache were absent.
type Cache interface {
	// GetJSON deserialises a cached value into dest.
	// Returns (true, nil) on hit, (false, nil) on miss or any cache error.
	GetJSON(ctx context.Context, key string, dest any) (found bool, err error)

	// SetJSON serialises v and stores it under key with the given TTL.
	// Returns nil — swallows errors fail-open.
	SetJSON(ctx context.Context, key string, v any, ttl time.Duration) error

	// Del removes one or more keys.
	// Returns nil — swallows errors fail-open.
	Del(ctx context.Context, keys ...string) error

	// Incr atomically increments key and sets its TTL on first creation.
	// Phase-2 stub: currently returns (0, nil). Phase 2 replaces this.
	Incr(ctx context.Context, key string, ttl time.Duration) (int64, error)
}

// Compile-time interface checks.
var _ Cache = (*valkeyCache)(nil)
var _ Cache = (*NoopCache)(nil)

// New constructs a Cache from url.
//   - Empty url → returns &NoopCache{} (always miss, never errors).
//   - Non-empty url → dials Valkey, PINGs with a 2 s timeout, and returns
//     a fully operational *valkeyCache. Returns an error on dial or ping
//     failure (treated as fatal misconfiguration at boot).
func New(url string, log *slog.Logger, opTimeout time.Duration) (Cache, error) {
	if url == "" {
		return &NoopCache{}, nil
	}

	opt, err := valkey.ParseURL(url)
	if err != nil {
		return nil, fmt.Errorf("cache: parse valkey url: %w", err)
	}

	client, err := valkey.NewClient(opt)
	if err != nil {
		return nil, fmt.Errorf("cache: dial valkey: %w", err)
	}

	pingCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := client.Do(pingCtx, client.B().Ping().Build()).Error(); err != nil {
		client.Close()
		return nil, fmt.Errorf("cache: ping valkey: %w", err)
	}

	return &valkeyCache{
		client:    client,
		log:       log,
		opTimeout: opTimeout,
	}, nil
}

// ---- valkeyCache --------------------------------------------------------

type valkeyCache struct {
	client    valkey.Client
	log       *slog.Logger
	opTimeout time.Duration
}

func (c *valkeyCache) opCtx(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, c.opTimeout)
}

func (c *valkeyCache) GetJSON(ctx context.Context, key string, dest any) (bool, error) {
	opCtx, cancel := c.opCtx(ctx)
	defer cancel()

	result := c.client.Do(opCtx, c.client.B().Get().Key(key).Build())
	if err := result.Error(); err != nil {
		if valkey.IsValkeyNil(err) {
			return false, nil
		}
		c.log.WarnContext(ctx, "cache get failed", slog.String("key", key), slog.Any("err", err))
		return false, nil
	}

	b, err := result.AsBytes()
	if err != nil {
		c.log.WarnContext(ctx, "cache get failed", slog.String("key", key), slog.Any("err", err))
		return false, nil
	}

	if err := json.Unmarshal(b, dest); err != nil {
		c.log.WarnContext(ctx, "cache get failed", slog.String("key", key), slog.Any("err", err))
		return false, nil
	}

	return true, nil
}

func (c *valkeyCache) SetJSON(ctx context.Context, key string, v any, ttl time.Duration) error {
	b, err := json.Marshal(v)
	if err != nil {
		c.log.WarnContext(ctx, "cache set failed", slog.String("key", key), slog.Any("err", err))
		return nil
	}

	opCtx, cancel := c.opCtx(ctx)
	defer cancel()

	if err := c.client.Do(opCtx, c.client.B().Set().Key(key).Value(string(b)).Ex(ttl).Build()).Error(); err != nil {
		c.log.WarnContext(ctx, "cache set failed", slog.String("key", key), slog.Any("err", err))
	}
	return nil
}

func (c *valkeyCache) Del(ctx context.Context, keys ...string) error {
	if len(keys) == 0 {
		return nil
	}

	opCtx, cancel := c.opCtx(ctx)
	defer cancel()

	if err := c.client.Do(opCtx, c.client.B().Del().Key(keys...).Build()).Error(); err != nil {
		c.log.WarnContext(ctx, "cache del failed", slog.Any("keys", keys), slog.Any("err", err))
	}
	return nil
}

// Incr is a Phase-2 stub. Returns (0, nil) unconditionally.
func (c *valkeyCache) Incr(_ context.Context, _ string, _ time.Duration) (int64, error) {
	return 0, nil
}

// ---- NoopCache ----------------------------------------------------------

// NoopCache is a no-op implementation used when no Valkey URL is configured.
// Every read is a miss; every write is silently discarded.
type NoopCache struct{}

func (n *NoopCache) GetJSON(_ context.Context, _ string, _ any) (bool, error) {
	return false, nil
}

func (n *NoopCache) SetJSON(_ context.Context, _ string, _ any, _ time.Duration) error {
	return nil
}

func (n *NoopCache) Del(_ context.Context, _ ...string) error {
	return nil
}

func (n *NoopCache) Incr(_ context.Context, _ string, _ time.Duration) (int64, error) {
	return 0, nil
}
