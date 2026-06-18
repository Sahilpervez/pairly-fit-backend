package subscription

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/config"
	"github.com/pairly/fit-backend/internal/platform/cache"
	"github.com/pairly/fit-backend/internal/platform/cache/cachetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// --- fakes -------------------------------------------------------------------

// countingSubRepo counts GetNewestByUser calls and controls return values.
type countingSubRepo struct {
	getNewestCalls     int
	upsertCalled       bool
	getNewestResult    *Subscription
	getNewestErr       error
	getQuotaCalls      int
	incrementQuotaCalls int
	getQuotaResult     *DailyQuota
	getQuotaErr        error
	incrementQuotaErr  error
}

func (r *countingSubRepo) GetNewestByUser(_ context.Context, _ uuid.UUID) (*Subscription, error) {
	r.getNewestCalls++
	if r.getNewestErr != nil {
		return nil, r.getNewestErr
	}
	if r.getNewestResult != nil {
		return r.getNewestResult, nil
	}
	return nil, ErrNotFound
}

func (r *countingSubRepo) UpsertFromWebhook(_ context.Context, userID uuid.UUID, tier, status, providerRef string, periodEnd *time.Time) (*Subscription, error) {
	r.upsertCalled = true
	return &Subscription{
		ID:     uuid.New(),
		UserID: userID,
		Tier:   tier,
		Status: status,
	}, nil
}

func (r *countingSubRepo) GetQuota(_ context.Context, _ uuid.UUID, _ time.Time) (*DailyQuota, error) {
	r.getQuotaCalls++
	if r.getQuotaErr != nil {
		return nil, r.getQuotaErr
	}
	if r.getQuotaResult != nil {
		return r.getQuotaResult, nil
	}
	return &DailyQuota{}, nil
}

func (r *countingSubRepo) IncrementQuota(_ context.Context, _ uuid.UUID, _ time.Time, _ bool) error {
	r.incrementQuotaCalls++
	return r.incrementQuotaErr
}

// minimalSubConfig returns a config with a non-zero entitlement TTL and an
// optional webhook secret so HandleWebhook can pass signature validation.
func minimalSubConfig(secret string) *config.Config {
	cfg := &config.Config{}
	cfg.FaceScan.HMACSecret = secret
	cfg.Cache.EntitlementTTL = 2 * time.Minute
	cfg.FreeSwipesPerDay = 10
	cfg.FreeSuperlikesPerDay = 3
	return cfg
}

// newSubSvc constructs a subscription Service for cache tests.
func newSubSvc(repo Repository, c cache.Cache) *Service {
	return NewService(repo, minimalSubConfig(""), slog.Default(), c)
}

// --- tests -------------------------------------------------------------------

// TestGetMine_CacheHit verifies that a second GetMine call is served from cache
// and does not call the repository again.
func TestGetMine_CacheHit(t *testing.T) {
	fc := cachetest.NewFakeCache()
	repo := &countingSubRepo{} // ErrNotFound path → synthesized free
	svc := newSubSvc(repo, fc)

	ctx := context.Background()
	userID := uuid.New()

	resp, err := svc.GetMine(ctx, userID)
	require.NoError(t, err)
	assert.Equal(t, "free", resp.Tier)
	assert.Equal(t, 1, repo.getNewestCalls)
	assert.Equal(t, 1, fc.Sets, "first call must populate cache")

	// Second call — must hit cache.
	resp2, err := svc.GetMine(ctx, userID)
	require.NoError(t, err)
	assert.Equal(t, "free", resp2.Tier)
	assert.Equal(t, 1, repo.getNewestCalls, "repo must not be called on cache hit")
}

// TestGetMine_InvalidatedOnHandleWebhook verifies that a successful
// HandleWebhook call Del-s the entitlement cache so the next GetMine
// re-queries the repo with the updated subscription.
func TestGetMine_InvalidatedOnHandleWebhook(t *testing.T) {
	secret := "test-secret"
	cfg := minimalSubConfig(secret)
	fc := cachetest.NewFakeCache()
	repo := &countingSubRepo{}
	svc := NewService(repo, cfg, slog.Default(), fc)

	ctx := context.Background()
	userID := uuid.New()

	// Populate cache with synthesized free.
	_, err := svc.GetMine(ctx, userID)
	require.NoError(t, err)
	assert.Equal(t, 1, repo.getNewestCalls)

	// Simulate webhook upgrading the user to "plus".
	_, err = svc.HandleWebhook(ctx, WebhookRequest{
		Signature:   secret,
		UserID:      userID.String(),
		Tier:        "plus",
		Status:      "active",
		ProviderRef: "ref_123",
	})
	require.NoError(t, err)
	assert.True(t, repo.upsertCalled)
	assert.Contains(t, fc.Dels, entitlementKey(userID),
		"HandleWebhook must Del the entitlement cache key")

	// Next GetMine must re-query the repo (cache was invalidated).
	repo.getNewestResult = &Subscription{
		UserID: userID,
		Tier:   "plus",
		Status: "active",
	}
	callsBefore := repo.getNewestCalls
	_, err = svc.GetMine(ctx, userID)
	require.NoError(t, err)
	assert.Greater(t, repo.getNewestCalls, callsBefore,
		"repo must be called again after cache invalidation")
}

// TestGetMine_FailOpen verifies that a failing cache does not break GetMine.
func TestGetMine_FailOpen(t *testing.T) {
	repo := &countingSubRepo{}
	svc := NewService(repo, minimalSubConfig(""), slog.Default(), &cachetest.ErrCache{})

	resp, err := svc.GetMine(context.Background(), uuid.New())
	require.NoError(t, err, "cache error must never propagate to caller")
	assert.Equal(t, "free", resp.Tier)
	assert.Equal(t, 1, repo.getNewestCalls, "repo must be called when cache fails")
}
