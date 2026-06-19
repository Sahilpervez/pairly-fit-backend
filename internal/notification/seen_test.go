package notification

import (
	"context"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/config"
	"github.com/pairly/fit-backend/internal/platform/cache/cachetest"
	"github.com/stretchr/testify/assert"
)

// buildSeenSvcFake returns a *Service backed by FakeCache.
func buildSeenSvcFake(t *testing.T) (*Service, *cachetest.FakeCache) {
	t.Helper()
	fc := cachetest.NewFakeCache()
	cfg := &config.Config{}
	cfg.RateLimit.NotifSeenTTL = 24 * time.Hour
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	svc := &Service{
		repo:    &fakeRepo{},
		idCache: NewMessageIDCache(128),
		cache:   fc,
		cfg:     cfg,
		log:     log,
	}
	return svc, fc
}

// buildSeenSvcErr returns a *Service backed by ErrCache (always ok=false).
func buildSeenSvcErr(t *testing.T) *Service {
	t.Helper()
	ec := &cachetest.ErrCache{}
	cfg := &config.Config{}
	cfg.RateLimit.NotifSeenTTL = 24 * time.Hour
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	return &Service{
		repo:    &fakeRepo{},
		idCache: NewMessageIDCache(128),
		cache:   ec,
		cfg:     cfg,
		log:     log,
	}
}

// buildSeenSvcNilCache returns a *Service with nil cache (in-memory only).
func buildSeenSvcNilCache(t *testing.T) *Service {
	t.Helper()
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	return &Service{
		repo:    &fakeRepo{},
		idCache: NewMessageIDCache(128),
		cache:   nil,
		cfg:     nil,
		log:     log,
	}
}

func TestSeenOrMark_FirstSeen_FakeCache(t *testing.T) {
	svc, _ := buildSeenSvcFake(t)
	id := uuid.New()

	// First call: not a duplicate.
	isDup := svc.seenOrMark(context.Background(), id)
	assert.False(t, isDup, "first seenOrMark call must return false (not a duplicate)")

	// Second call with same id: now it's a duplicate.
	isDup2 := svc.seenOrMark(context.Background(), id)
	assert.True(t, isDup2, "second seenOrMark call with same id must return true (duplicate)")
}

func TestSeenOrMark_ErrCache_FallsToInMemory(t *testing.T) {
	// ErrCache returns ok=false — seenOrMark falls through to in-memory MessageIDCache.
	svc := buildSeenSvcErr(t)
	id := uuid.New()

	// First call: in-memory cache says not seen → seenOrMark adds it and returns false.
	isDup := svc.seenOrMark(context.Background(), id)
	assert.False(t, isDup, "first call must return false (not a duplicate via in-memory)")

	// Second call: in-memory cache now contains it → returns true.
	isDup2 := svc.seenOrMark(context.Background(), id)
	assert.True(t, isDup2, "second call must return true (duplicate via in-memory fallback)")
}

func TestSeenOrMark_NilCache_FallsToInMemory(t *testing.T) {
	// nil cache means the in-memory MessageIDCache is the only gate.
	svc := buildSeenSvcNilCache(t)
	id := uuid.New()

	isDup := svc.seenOrMark(context.Background(), id)
	assert.False(t, isDup, "first call must return false with nil cache")

	isDup2 := svc.seenOrMark(context.Background(), id)
	assert.True(t, isDup2, "second call must return true with nil cache")
}

func TestSeenOrMark_DifferentIDs_NotDuplicate(t *testing.T) {
	svc, _ := buildSeenSvcFake(t)

	id1 := uuid.New()
	id2 := uuid.New()

	// id1 — first time.
	assert.False(t, svc.seenOrMark(context.Background(), id1))
	// id2 — also first time (different id).
	assert.False(t, svc.seenOrMark(context.Background(), id2))
	// id1 — second time, now a duplicate.
	assert.True(t, svc.seenOrMark(context.Background(), id1))
}
