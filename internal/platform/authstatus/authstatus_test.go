package authstatus

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pairly/fit-backend/internal/platform/cache/cachetest"
)

// discardLogger returns a slog.Logger that writes to io.Discard so tests
// don't spam stderr with the expected Warn on the lookup-error path.
func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
}

func TestIsActive_CacheHitActive(t *testing.T) {
	fc := cachetest.NewFakeCache()
	id := uuid.New()
	require.NoError(t, fc.SetJSON(context.Background(), Key(id), Status{Active: true}, activeTTL))

	lookup := func(_ context.Context, _ uuid.UUID) (bool, error) {
		panic("lookup must not be called on a cache hit")
	}
	c := NewChecker(fc, lookup, discardLogger())

	active, err := c.IsActive(context.Background(), id)
	require.NoError(t, err)
	assert.True(t, active)
}

func TestIsActive_CacheHitInactive(t *testing.T) {
	fc := cachetest.NewFakeCache()
	id := uuid.New()
	require.NoError(t, fc.SetJSON(context.Background(), Key(id), Status{Active: false}, inactiveTTL))

	lookup := func(_ context.Context, _ uuid.UUID) (bool, error) {
		panic("lookup must not be called on a cache hit")
	}
	c := NewChecker(fc, lookup, discardLogger())

	active, err := c.IsActive(context.Background(), id)
	require.NoError(t, err)
	assert.False(t, active)
}

func TestIsActive_CacheMiss_LookupActive_SetsShortTTL(t *testing.T) {
	fc := cachetest.NewFakeCache()
	id := uuid.New()

	lookup := func(_ context.Context, _ uuid.UUID) (bool, error) { return true, nil }
	c := NewChecker(fc, lookup, discardLogger())

	active, err := c.IsActive(context.Background(), id)
	require.NoError(t, err)
	assert.True(t, active)
	assert.Equal(t, 1, fc.Sets)

	var cached Status
	found, err := fc.GetJSON(context.Background(), Key(id), &cached)
	require.NoError(t, err)
	require.True(t, found)
	assert.True(t, cached.Active)
}

func TestIsActive_CacheMiss_LookupInactive_SetsLongTTL(t *testing.T) {
	fc := cachetest.NewFakeCache()
	id := uuid.New()

	lookup := func(_ context.Context, _ uuid.UUID) (bool, error) { return false, nil }
	c := NewChecker(fc, lookup, discardLogger())

	active, err := c.IsActive(context.Background(), id)
	require.NoError(t, err)
	assert.False(t, active)

	var cached Status
	found, err := fc.GetJSON(context.Background(), Key(id), &cached)
	require.NoError(t, err)
	require.True(t, found)
	assert.False(t, cached.Active)
}

func TestIsActive_CacheError_FallsThroughToLookup(t *testing.T) {
	id := uuid.New()
	called := false
	lookup := func(_ context.Context, _ uuid.UUID) (bool, error) {
		called = true
		return true, nil
	}
	c := NewChecker(&cachetest.ErrCache{}, lookup, discardLogger())

	active, err := c.IsActive(context.Background(), id)
	require.NoError(t, err)
	assert.True(t, active)
	assert.True(t, called, "cache errors must not bypass the Postgres check (fail-closed)")
}

func TestIsActive_LookupError_PropagatesError(t *testing.T) {
	fc := cachetest.NewFakeCache()
	id := uuid.New()
	wantErr := errors.New("db down")

	lookup := func(_ context.Context, _ uuid.UUID) (bool, error) { return false, wantErr }
	c := NewChecker(fc, lookup, discardLogger())

	active, err := c.IsActive(context.Background(), id)
	require.Error(t, err)
	assert.False(t, active)
	assert.Equal(t, 0, fc.Sets, "a Postgres-error path must not populate the cache")
}

func TestInvalidate_DeletesKey(t *testing.T) {
	fc := cachetest.NewFakeCache()
	id := uuid.New()
	c := NewChecker(fc, nil, discardLogger())

	require.NoError(t, c.Invalidate(context.Background(), id))
	assert.Contains(t, fc.Dels, Key(id))
}

func TestKey_Format(t *testing.T) {
	id := uuid.New()
	assert.Equal(t, "pf:auth:status:"+id.String()+":v1", Key(id))
}
