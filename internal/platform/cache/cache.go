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
	"strconv"
	"time"

	"github.com/valkey-io/valkey-go"
)

// CounterResult is returned by TryConsume.
type CounterResult struct {
	Allowed        bool
	SwipesUsed     int
	SuperlikesUsed int
}

// QuotaKeys holds the two Valkey counter key strings for one user+day.
type QuotaKeys struct {
	Swipes     string
	Superlikes string
}

// QuotaLimits holds the per-day free-tier limits.
type QuotaLimits struct {
	Swipes     int
	Superlikes int
}

// quotaScript is the atomic check-and-increment Lua script.
// KEYS[1]=swipes key, KEYS[2]=superlikes key
// ARGV[1]=swipeLimit, ARGV[2]=superlikeLimit, ARGV[3]=isSuperlike (0|1),
// ARGV[4]=expireAtUnixSeconds
// Returns {allowed(0|1), swipesUsed, superlikesUsed}.
const quotaScript = `
local s  = tonumber(redis.call('GET', KEYS[1]) or '0')
local sl = tonumber(redis.call('GET', KEYS[2]) or '0')
local isSL = ARGV[3] == '1'
if s >= tonumber(ARGV[1]) then return {0, s, sl} end
if isSL and sl >= tonumber(ARGV[2]) then return {0, s, sl} end
local ns = redis.call('INCR', KEYS[1])
if ns == 1 then redis.call('EXPIREAT', KEYS[1], ARGV[4]) end
local nsl = sl
if isSL then
  nsl = redis.call('INCR', KEYS[2])
  if nsl == 1 then redis.call('EXPIREAT', KEYS[2], ARGV[4]) end
end
return {1, ns, nsl}
`

// rlScript is the atomic fixed-window rate-limit Lua script.
// KEYS[1] = counter key
// ARGV[1] = limit (int string)
// ARGV[2] = window seconds (int string); EXPIRE is set only on first INCR
// Returns {allowed(0|1), count_after}.
const rlScript = `
local n = tonumber(redis.call('INCR', KEYS[1]))
if n == 1 then redis.call('EXPIRE', KEYS[1], tonumber(ARGV[2])) end
if n > tonumber(ARGV[1]) then return {0, n} end
return {1, n}
`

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

	// TryConsume atomically checks and increments the per-day quota counters.
	// ok==false means the cache did not answer; caller must fall back to Postgres.
	TryConsume(ctx context.Context, keys QuotaKeys, limits QuotaLimits, isSuperlike bool, expireAt time.Time) (res CounterResult, ok bool, err error)

	// GetCounters reads current counter values for the read path.
	// ok==false means the cache did not answer; caller falls back to Postgres.
	// A nil/absent key is ok==true with value 0 (cold key is legitimately zero).
	GetCounters(ctx context.Context, keys QuotaKeys) (swipes, superlikes int, ok bool, err error)

	// SeedCounters best-effort SET…NX…EX seeds cold keys from Postgres counts.
	// Returns no fail-open signal; errors are logged internally.
	SeedCounters(ctx context.Context, keys QuotaKeys, swipes, superlikes int, expireAt time.Time) error

	// CountersExist reports whether both per-day quota counter keys are present in
	// Valkey. A single EXISTS command is issued for both keys together.
	//
	//   bothPresent=true,  ok=true  → both keys exist; caller may skip the PG seed.
	//   bothPresent=false, ok=true  → at least one key is absent; caller must seed from PG.
	//   ok=false                    → Valkey unreachable; caller skips the seed block and
	//                                 relies on TryConsume returning ok=false, triggering
	//                                 the existing PG-gate fallback.
	CountersExist(ctx context.Context, keys QuotaKeys) (bothPresent bool, ok bool, err error)

	// RateLimitAllow atomically increments a fixed-window counter.
	//   allowed=true,  ok=true  → request is within limit; allow.
	//   allowed=false, ok=true  → limit exceeded; deny.
	//   allowed=false, ok=false → Valkey unreachable; caller falls back to in-memory limiter.
	RateLimitAllow(ctx context.Context, key string, limit int, window time.Duration) (allowed bool, ok bool, err error)

	// SeenOnce atomically records key as first-seen via SET NX EX.
	//   firstSeen=true,  ok=true  → first occurrence; caller should process.
	//   firstSeen=false, ok=true  → duplicate; caller should skip.
	//   firstSeen=false, ok=false → Valkey unreachable; caller falls back to in-memory dedup.
	SeenOnce(ctx context.Context, key string, ttl time.Duration) (firstSeen bool, ok bool, err error)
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

func (c *valkeyCache) TryConsume(
	ctx context.Context,
	keys QuotaKeys,
	limits QuotaLimits,
	isSuperlike bool,
	expireAt time.Time,
) (CounterResult, bool, error) {
	opCtx, cancel := c.opCtx(ctx)
	defer cancel()

	isSLArg := "0"
	if isSuperlike {
		isSLArg = "1"
	}
	expireArg := strconv.FormatInt(expireAt.Unix(), 10)

	cmd := c.client.B().Eval().
		Script(quotaScript).
		Numkeys(2).
		Key(keys.Swipes, keys.Superlikes).
		Arg(
			strconv.Itoa(limits.Swipes),
			strconv.Itoa(limits.Superlikes),
			isSLArg,
			expireArg,
		).
		Build()

	result := c.client.Do(opCtx, cmd)
	if err := result.Error(); err != nil {
		c.log.WarnContext(ctx, "cache quota TryConsume failed",
			slog.String("swipes_key", keys.Swipes), slog.Any("err", err))
		return CounterResult{}, false, err
	}

	vals, err := result.AsIntSlice()
	if err != nil {
		c.log.WarnContext(ctx, "cache quota TryConsume decode failed",
			slog.String("swipes_key", keys.Swipes), slog.Any("err", err))
		return CounterResult{}, false, err
	}
	if len(vals) != 3 {
		c.log.WarnContext(ctx, "cache quota TryConsume unexpected array length",
			slog.String("swipes_key", keys.Swipes), slog.Int("len", len(vals)))
		return CounterResult{}, false, fmt.Errorf("cache: unexpected TryConsume result length %d", len(vals))
	}

	return CounterResult{
		Allowed:        vals[0] == 1,
		SwipesUsed:     int(vals[1]),
		SuperlikesUsed: int(vals[2]),
	}, true, nil
}

func (c *valkeyCache) GetCounters(
	ctx context.Context,
	keys QuotaKeys,
) (swipes, superlikes int, ok bool, err error) {
	opCtx, cancel := c.opCtx(ctx)
	defer cancel()

	swResult := c.client.Do(opCtx, c.client.B().Get().Key(keys.Swipes).Build())
	if e := swResult.Error(); e != nil {
		if valkey.IsValkeyNil(e) {
			// Key absent = cold = legitimately 0; still ok=true.
			swipes = 0
		} else {
			c.log.WarnContext(ctx, "cache GetCounters swipes failed",
				slog.String("key", keys.Swipes), slog.Any("err", e))
			return 0, 0, false, e
		}
	} else {
		n, decErr := swResult.AsInt64()
		if decErr != nil {
			c.log.WarnContext(ctx, "cache GetCounters swipes decode failed",
				slog.String("key", keys.Swipes), slog.Any("err", decErr))
			return 0, 0, false, decErr
		}
		swipes = int(n)
	}

	slResult := c.client.Do(opCtx, c.client.B().Get().Key(keys.Superlikes).Build())
	if e := slResult.Error(); e != nil {
		if valkey.IsValkeyNil(e) {
			superlikes = 0
		} else {
			c.log.WarnContext(ctx, "cache GetCounters superlikes failed",
				slog.String("key", keys.Superlikes), slog.Any("err", e))
			return 0, 0, false, e
		}
	} else {
		n, decErr := slResult.AsInt64()
		if decErr != nil {
			c.log.WarnContext(ctx, "cache GetCounters superlikes decode failed",
				slog.String("key", keys.Superlikes), slog.Any("err", decErr))
			return 0, 0, false, decErr
		}
		superlikes = int(n)
	}

	return swipes, superlikes, true, nil
}

func (c *valkeyCache) SeedCounters(
	ctx context.Context,
	keys QuotaKeys,
	swipes, superlikes int,
	expireAt time.Time,
) error {
	ttl := time.Until(expireAt)
	if ttl <= 0 {
		// Expiry already passed; do not seed a key that would be immediately stale.
		return nil
	}

	opCtx, cancel := c.opCtx(ctx)
	defer cancel()

	swCmd := c.client.B().Set().Key(keys.Swipes).
		Value(strconv.Itoa(swipes)).
		Nx().Ex(ttl).Build()
	if err := c.client.Do(opCtx, swCmd).Error(); err != nil && !valkey.IsValkeyNil(err) {
		c.log.WarnContext(ctx, "cache SeedCounters swipes failed",
			slog.String("key", keys.Swipes), slog.Any("err", err))
	}

	slCmd := c.client.B().Set().Key(keys.Superlikes).
		Value(strconv.Itoa(superlikes)).
		Nx().Ex(ttl).Build()
	if err := c.client.Do(opCtx, slCmd).Error(); err != nil && !valkey.IsValkeyNil(err) {
		c.log.WarnContext(ctx, "cache SeedCounters superlikes failed",
			slog.String("key", keys.Superlikes), slog.Any("err", err))
	}

	return nil
}

func (c *valkeyCache) CountersExist(
	ctx context.Context,
	keys QuotaKeys,
) (bothPresent bool, ok bool, err error) {
	opCtx, cancel := c.opCtx(ctx)
	defer cancel()

	cmd := c.client.B().Exists().Key(keys.Swipes, keys.Superlikes).Build()
	result := c.client.Do(opCtx, cmd)
	if err := result.Error(); err != nil {
		c.log.WarnContext(ctx, "cache CountersExist failed",
			slog.String("swipes_key", keys.Swipes), slog.Any("err", err))
		return false, false, err
	}

	n, err := result.AsInt64()
	if err != nil {
		c.log.WarnContext(ctx, "cache CountersExist decode failed",
			slog.String("swipes_key", keys.Swipes), slog.Any("err", err))
		return false, false, err
	}

	return n == 2, true, nil
}

func (c *valkeyCache) RateLimitAllow(
	ctx context.Context,
	key string,
	limit int,
	window time.Duration,
) (allowed bool, ok bool, err error) {
	opCtx, cancel := c.opCtx(ctx)
	defer cancel()

	windowSecs := strconv.FormatInt(int64(window.Seconds()), 10)

	cmd := c.client.B().Eval().
		Script(rlScript).
		Numkeys(1).
		Key(key).
		Arg(strconv.Itoa(limit), windowSecs).
		Build()

	result := c.client.Do(opCtx, cmd)
	if err := result.Error(); err != nil {
		c.log.WarnContext(ctx, "cache RateLimitAllow failed",
			slog.String("key", key), slog.Any("err", err))
		return false, false, err
	}

	vals, err := result.AsIntSlice()
	if err != nil {
		c.log.WarnContext(ctx, "cache RateLimitAllow decode failed",
			slog.String("key", key), slog.Any("err", err))
		return false, false, err
	}
	if len(vals) != 2 {
		c.log.WarnContext(ctx, "cache RateLimitAllow unexpected array length",
			slog.String("key", key), slog.Int("len", len(vals)))
		return false, false, fmt.Errorf("cache: unexpected RateLimitAllow result length %d", len(vals))
	}

	return vals[0] == 1, true, nil
}

func (c *valkeyCache) SeenOnce(
	ctx context.Context,
	key string,
	ttl time.Duration,
) (firstSeen bool, ok bool, err error) {
	opCtx, cancel := c.opCtx(ctx)
	defer cancel()

	cmd := c.client.B().Set().Key(key).Value("1").Nx().Ex(ttl).Build()
	result := c.client.Do(opCtx, cmd)
	if err := result.Error(); err != nil {
		if valkey.IsValkeyNil(err) {
			// NX conflict: key already exists → duplicate.
			return false, true, nil
		}
		c.log.WarnContext(ctx, "cache SeenOnce failed",
			slog.String("key", key), slog.Any("err", err))
		return false, false, err
	}
	// SET NX succeeded (returned OK) → first occurrence.
	return true, true, nil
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

func (n *NoopCache) TryConsume(_ context.Context, _ QuotaKeys, _ QuotaLimits, _ bool, _ time.Time) (CounterResult, bool, error) {
	return CounterResult{}, false, nil
}

func (n *NoopCache) GetCounters(_ context.Context, _ QuotaKeys) (int, int, bool, error) {
	return 0, 0, false, nil
}

func (n *NoopCache) SeedCounters(_ context.Context, _ QuotaKeys, _, _ int, _ time.Time) error {
	return nil
}

func (n *NoopCache) CountersExist(_ context.Context, _ QuotaKeys) (bool, bool, error) {
	return false, false, nil
}

func (n *NoopCache) RateLimitAllow(_ context.Context, _ string, _ int, _ time.Duration) (bool, bool, error) {
	return false, false, nil // ok=false → caller falls to in-memory limiter
}

func (n *NoopCache) SeenOnce(_ context.Context, _ string, _ time.Duration) (bool, bool, error) {
	return false, false, nil // ok=false → caller falls to in-memory MessageIDCache
}
