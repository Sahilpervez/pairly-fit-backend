package cache_test

import (
	"context"
	"testing"

	"github.com/pairly/fit-backend/internal/platform/cache"
	"github.com/pairly/fit-backend/internal/platform/cache/cachetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type testPayload struct {
	Name  string `json:"name"`
	Score int    `json:"score"`
}

// TestNoopCache_Miss asserts that NoopCache.GetJSON always reports a miss and
// never returns an error.
func TestNoopCache_Miss(t *testing.T) {
	var n cache.NoopCache
	var dest testPayload

	found, err := n.GetJSON(context.Background(), "any-key", &dest)

	require.NoError(t, err)
	assert.False(t, found)
	assert.Empty(t, dest.Name)
}

// TestFakeCache_RoundTrip verifies that a value stored via SetJSON is
// retrieved correctly by GetJSON (found=true, value round-trips).
func TestFakeCache_RoundTrip(t *testing.T) {
	fc := cachetest.NewFakeCache()
	ctx := context.Background()
	key := "test:roundtrip"
	want := testPayload{Name: "alice", Score: 42}

	err := fc.SetJSON(ctx, key, want, 0)
	require.NoError(t, err)

	var got testPayload
	found, err := fc.GetJSON(ctx, key, &got)

	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, want, got)
	assert.Equal(t, 1, fc.Sets)
}

// TestFakeCache_Del verifies that Del causes a subsequent GetJSON to report a
// miss for the deleted key.
func TestFakeCache_Del(t *testing.T) {
	fc := cachetest.NewFakeCache()
	ctx := context.Background()
	key := "test:del"

	require.NoError(t, fc.SetJSON(ctx, key, testPayload{Name: "bob"}, 0))

	// Confirm the value is present.
	var tmp testPayload
	found, _ := fc.GetJSON(ctx, key, &tmp)
	require.True(t, found)

	// Delete and verify miss.
	require.NoError(t, fc.Del(ctx, key))

	var after testPayload
	found, err := fc.GetJSON(ctx, key, &after)

	require.NoError(t, err)
	assert.False(t, found)
	assert.Contains(t, fc.Dels, key)
}

// TestErrCache_FailOpen verifies that ErrCache.GetJSON always returns
// (false, nil) — cache errors must never propagate to callers.
func TestErrCache_FailOpen(t *testing.T) {
	var ec cachetest.ErrCache
	var dest testPayload

	found, err := ec.GetJSON(context.Background(), "any-key", &dest)

	require.NoError(t, err, "cache error must not propagate to caller")
	assert.False(t, found)
}
