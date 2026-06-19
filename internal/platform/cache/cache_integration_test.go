//go:build integration

package cache

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// valkeyURL returns VALKEY_URL or skips the test when it is unset.
func valkeyURL(t *testing.T) string {
	t.Helper()
	url := os.Getenv("VALKEY_URL")
	if url == "" {
		t.Skip("VALKEY_URL not set; skipping Valkey integration tests")
	}
	return url
}

// newIntegrationCache dials a real Valkey instance.
func newIntegrationCache(t *testing.T) Cache {
	t.Helper()
	c, err := New(valkeyURL(t), slog.Default(), 5*time.Second)
	require.NoError(t, err)
	return c
}

// uniqueKeys generates a unique QuotaKeys pair per test run to avoid cross-test interference.
func uniqueKeys(prefix string) QuotaKeys {
	id := uuid.New().String()
	return QuotaKeys{
		Swipes:     fmt.Sprintf("pf:test:%s:%s:swipes", prefix, id),
		Superlikes: fmt.Sprintf("pf:test:%s:%s:superlikes", prefix, id),
	}
}

// TestTryConsume_ConcurrentRace fires N+K concurrent TryConsume calls for the
// same keys and asserts exactly N are allowed and K are rejected.
func TestTryConsume_ConcurrentRace(t *testing.T) {
	c := newIntegrationCache(t)
	keys := uniqueKeys("race")
	expireAt := time.Now().Add(60 * time.Second)

	const N = 5
	const K = 3
	limits := QuotaLimits{Swipes: N, Superlikes: N}

	var (
		mu       sync.Mutex
		allowed  int
		rejected int
	)
	var wg sync.WaitGroup
	wg.Add(N + K)
	for i := 0; i < N+K; i++ {
		go func() {
			defer wg.Done()
			res, ok, err := c.TryConsume(context.Background(), keys, limits, false, expireAt)
			if !assert.NoError(t, err) || !assert.True(t, ok) {
				return
			}
			mu.Lock()
			if res.Allowed {
				allowed++
			} else {
				rejected++
			}
			mu.Unlock()
		}()
	}
	wg.Wait()

	assert.Equal(t, N, allowed, "exactly N calls must be allowed")
	assert.Equal(t, K, rejected, "exactly K calls must be rejected")

	// Final counter must equal N.
	sw, _, ok, err := c.GetCounters(context.Background(), keys)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, N, sw, "final swipe counter must equal N")
}

// TestSeedCounters_ColdKey verifies that a seeded counter allows one more
// swipe up to the limit and then rejects subsequent calls.
func TestSeedCounters_ColdKey(t *testing.T) {
	c := newIntegrationCache(t)
	keys := uniqueKeys("seed")
	expireAt := time.Now().Add(60 * time.Second)
	limits := QuotaLimits{Swipes: 5, Superlikes: 5}

	// Seed at limit-1 (4).
	require.NoError(t, c.SeedCounters(context.Background(), keys, 4, 0, expireAt))

	// One more allowed (4→5).
	res1, ok, err := c.TryConsume(context.Background(), keys, limits, false, expireAt)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.True(t, res1.Allowed, "swipe at count=4 must be allowed (limit=5)")
	assert.Equal(t, 5, res1.SwipesUsed)

	// Next rejected (5 already at limit).
	res2, ok, err := c.TryConsume(context.Background(), keys, limits, false, expireAt)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.False(t, res2.Allowed, "swipe at count=5 must be rejected (limit=5)")
}

// TestGetCounters_AbsentKey verifies that absent keys return ok=true with value 0.
func TestGetCounters_AbsentKey(t *testing.T) {
	c := newIntegrationCache(t)
	keys := uniqueKeys("absent")

	sw, sl, ok, err := c.GetCounters(context.Background(), keys)
	require.NoError(t, err)
	assert.True(t, ok, "absent key must still return ok=true")
	assert.Equal(t, 0, sw)
	assert.Equal(t, 0, sl)
}

// TestSeedCounters_NX_NoOverwrite verifies that a second SeedCounters call
// with a different value does not overwrite the first (NX semantics).
func TestSeedCounters_NX_NoOverwrite(t *testing.T) {
	c := newIntegrationCache(t)
	keys := uniqueKeys("nx")
	expireAt := time.Now().Add(60 * time.Second)

	require.NoError(t, c.SeedCounters(context.Background(), keys, 3, 1, expireAt))
	require.NoError(t, c.SeedCounters(context.Background(), keys, 7, 9, expireAt)) // must be no-op

	sw, sl, ok, err := c.GetCounters(context.Background(), keys)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.Equal(t, 3, sw, "NX must prevent overwrite: swipes must stay 3")
	assert.Equal(t, 1, sl, "NX must prevent overwrite: superlikes must stay 1")
}

// TestCountersExist_WarmAndCold verifies the Phase 3 EXISTS gate against a real Valkey.
// Cold path: fresh keyspace → CountersExist must report bothPresent=false.
// Warm path: after SeedCounters → CountersExist must report bothPresent=true.
func TestCountersExist_WarmAndCold(t *testing.T) {
	c := newIntegrationCache(t)
	keys := uniqueKeys("exists")
	expireAt := time.Now().Add(60 * time.Second)

	// Cold: neither key exists yet.
	bothPresent, ok, err := c.CountersExist(context.Background(), keys)
	require.NoError(t, err)
	assert.True(t, ok, "cold CountersExist must return ok=true (Valkey reachable)")
	assert.False(t, bothPresent, "cold CountersExist must return bothPresent=false (keys absent)")

	// Warm: seed both keys.
	require.NoError(t, c.SeedCounters(context.Background(), keys, 3, 1, expireAt))

	bothPresent2, ok2, err2 := c.CountersExist(context.Background(), keys)
	require.NoError(t, err2)
	assert.True(t, ok2, "warm CountersExist must return ok=true")
	assert.True(t, bothPresent2, "warm CountersExist must return bothPresent=true after SeedCounters")

	// Partial: only the swipes key exists (simulate uneven state).
	keysPartial := uniqueKeys("exists-partial")
	swCmd := c.(*valkeyCache).client.B().Set().Key(keysPartial.Swipes).Value("1").Ex(60 * time.Second).Build()
	c.(*valkeyCache).client.Do(context.Background(), swCmd)

	bothPresent3, ok3, err3 := c.CountersExist(context.Background(), keysPartial)
	require.NoError(t, err3)
	assert.True(t, ok3)
	assert.False(t, bothPresent3, "partial CountersExist (one key absent) must return bothPresent=false")
}

// ---------------------------------------------------------------------------
// Phase 4: RateLimitAllow + SeenOnce integration tests
// ---------------------------------------------------------------------------

// uniqueRLKey returns a unique rate-limit key per test run.
func uniqueRLKey(prefix string) string {
	return fmt.Sprintf("pf:test:rl:%s:%s", prefix, uuid.New().String())
}

// uniqueSeenKey returns a unique idempotency key per test run.
func uniqueSeenKey(prefix string) string {
	return fmt.Sprintf("pf:test:seen:%s:%s", prefix, uuid.New().String())
}

// TestRateLimitAllow_DistributedCounter verifies that N requests within the
// limit are allowed and the (N+1)th is rejected.
func TestRateLimitAllow_DistributedCounter(t *testing.T) {
	c := newIntegrationCache(t)
	key := uniqueRLKey("counter")
	const limit = 3

	for i := 1; i <= limit; i++ {
		allowed, ok, err := c.RateLimitAllow(context.Background(), key, limit, 60*time.Second)
		require.NoError(t, err)
		assert.True(t, ok, "call %d: ok must be true", i)
		assert.True(t, allowed, "call %d: must be allowed (within limit=%d)", i, limit)
	}

	// N+1: must be rejected.
	allowed, ok, err := c.RateLimitAllow(context.Background(), key, limit, 60*time.Second)
	require.NoError(t, err)
	assert.True(t, ok, "limit+1 call: ok must be true")
	assert.False(t, allowed, "limit+1 call: must be rejected")
}

// TestRateLimitAllow_WindowReset verifies that a key with a 1-second window
// auto-expires and the counter resets in the next window.
func TestRateLimitAllow_WindowReset(t *testing.T) {
	c := newIntegrationCache(t)
	key := uniqueRLKey("window")
	const limit = 2

	// Fill the window.
	for i := 0; i < limit; i++ {
		allowed, ok, err := c.RateLimitAllow(context.Background(), key, limit, time.Second)
		require.NoError(t, err)
		assert.True(t, ok)
		assert.True(t, allowed, "fill call %d must be allowed", i+1)
	}

	// Wait for window to expire.
	time.Sleep(1100 * time.Millisecond)

	// After expiry, counter resets — should be allowed again.
	allowed, ok, err := c.RateLimitAllow(context.Background(), key, limit, time.Second)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.True(t, allowed, "first call in new window must be allowed after TTL expiry")
}

// TestSeenOnce_FirstAndDuplicate verifies the SET NX EX semantics:
// first call returns firstSeen=true, subsequent calls return firstSeen=false.
func TestSeenOnce_FirstAndDuplicate(t *testing.T) {
	c := newIntegrationCache(t)
	key := uniqueSeenKey("dedup")

	firstSeen, ok, err := c.SeenOnce(context.Background(), key, 24*time.Hour)
	require.NoError(t, err)
	assert.True(t, ok, "first SeenOnce: ok must be true")
	assert.True(t, firstSeen, "first SeenOnce: firstSeen must be true")

	// Second call — duplicate.
	firstSeen2, ok2, err2 := c.SeenOnce(context.Background(), key, 24*time.Hour)
	require.NoError(t, err2)
	assert.True(t, ok2, "second SeenOnce: ok must be true")
	assert.False(t, firstSeen2, "second SeenOnce: firstSeen must be false (duplicate)")

	// Third call — still a duplicate.
	firstSeen3, ok3, err3 := c.SeenOnce(context.Background(), key, 24*time.Hour)
	require.NoError(t, err3)
	assert.True(t, ok3)
	assert.False(t, firstSeen3, "third SeenOnce: firstSeen must be false (still duplicate)")
}

// TestSeenOnce_ConcurrentRace fires N concurrent SeenOnce calls for the same
// key and asserts exactly 1 first-seen and N-1 duplicates.
func TestSeenOnce_ConcurrentRace(t *testing.T) {
	c := newIntegrationCache(t)
	key := uniqueSeenKey("race")

	const N = 10
	var (
		mu         sync.Mutex
		firstSeen  int
		duplicates int
	)

	var wg sync.WaitGroup
	wg.Add(N)
	for range N {
		go func() {
			defer wg.Done()
			fs, ok, err := c.SeenOnce(context.Background(), key, 24*time.Hour)
			if !assert.NoError(t, err) || !assert.True(t, ok) {
				return
			}
			mu.Lock()
			if fs {
				firstSeen++
			} else {
				duplicates++
			}
			mu.Unlock()
		}()
	}
	wg.Wait()

	assert.Equal(t, 1, firstSeen, "exactly 1 goroutine must see firstSeen=true")
	assert.Equal(t, N-1, duplicates, "exactly N-1 goroutines must see firstSeen=false (duplicate)")
}
