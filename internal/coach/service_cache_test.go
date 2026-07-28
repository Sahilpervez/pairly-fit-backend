package coach

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/platform/cache"
	"github.com/pairly/fit-backend/internal/platform/cache/cachetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// --- fakes -------------------------------------------------------------------

// countingCoachRepo counts ListCoaches calls and returns a single profile per call.
type countingCoachRepo struct {
	listCoachesCalls int
	upsertCalled     bool
}

func (r *countingCoachRepo) ListCoaches(_ context.Context, _, _ string, _ *int, _, _ int) ([]CoachProfileWithUser, error) {
	r.listCoachesCalls++
	return []CoachProfileWithUser{
		{CoachProfile: CoachProfile{UserID: uuid.New(), IsActive: true}},
	}, nil
}

func (r *countingCoachRepo) GetProfile(_ context.Context, _ uuid.UUID) (*CoachProfile, error) {
	return nil, nil
}

func (r *countingCoachRepo) UpsertProfile(_ context.Context, _ *CoachProfile) error {
	r.upsertCalled = true
	return nil
}

func (r *countingCoachRepo) SetAvailability(_ context.Context, _ uuid.UUID, _ []CoachAvailability) error {
	return nil
}

func (r *countingCoachRepo) GetAvailability(_ context.Context, _ uuid.UUID) ([]CoachAvailability, error) {
	return []CoachAvailability{}, nil
}

// stubCoachUserRepo returns zero-value UserInfo for every lookup.
type stubCoachUserRepo struct{}

func (r *stubCoachUserRepo) FindByID(_ context.Context, _ uuid.UUID) (UserInfo, error) {
	return UserInfo{}, nil
}

// stubRatingSource returns a configurable ratings map (empty by default) and error.
type stubRatingSource struct {
	ratings map[uuid.UUID]RatingAgg
	err     error
}

func (r *stubRatingSource) RatingsForCoaches(_ context.Context, _ []uuid.UUID) (map[uuid.UUID]RatingAgg, error) {
	return r.ratings, r.err
}

// noopPackageRepo satisfies PackageRepository for tests that never exercise
// package methods (every test in this file).
type noopPackageRepo struct{}

func (noopPackageRepo) ListPublished(context.Context, uuid.UUID) ([]CoachPackage, error) { return nil, nil }
func (noopPackageRepo) ListByCoach(context.Context, uuid.UUID) ([]CoachPackage, error)   { return nil, nil }
func (noopPackageRepo) CreatePackage(context.Context, *CoachPackage) error               { return nil }
func (noopPackageRepo) UpdateOwned(context.Context, uuid.UUID, uuid.UUID, map[string]any) (*CoachPackage, error) {
	return nil, nil
}
func (noopPackageRepo) DeleteOwned(context.Context, uuid.UUID, uuid.UUID) error { return nil }

// newCoachSvc constructs a Service with a 5-minute catalog TTL.
func newCoachSvc(repo Repository, c cache.Cache) *Service {
	return NewService(repo, &stubCoachUserRepo{}, &stubRatingSource{}, slog.Default(), c, 5*time.Minute, noopPackageRepo{})
}

// --- tests -------------------------------------------------------------------

// TestListCoaches_CacheHit verifies that a second unfiltered ListCoaches call
// is served from cache and does not call the repository again.
func TestListCoaches_CacheHit(t *testing.T) {
	fc := cachetest.NewFakeCache()
	repo := &countingCoachRepo{}
	svc := newCoachSvc(repo, fc)

	ctx := context.Background()

	_, err := svc.ListCoaches(ctx, "", "", nil, 20, 0)
	require.NoError(t, err)
	assert.Equal(t, 1, repo.listCoachesCalls)
	assert.Equal(t, 1, fc.Sets, "first call must populate cache")

	// Second call — must hit cache.
	_, err = svc.ListCoaches(ctx, "", "", nil, 20, 0)
	require.NoError(t, err)
	assert.Equal(t, 1, repo.listCoachesCalls, "repo must not be called on cache hit")
}

// TestListCoaches_FilteredBypass verifies that filtered requests never populate
// or read from the cache.
func TestListCoaches_FilteredBypass(t *testing.T) {
	fc := cachetest.NewFakeCache()
	repo := &countingCoachRepo{}
	svc := newCoachSvc(repo, fc)

	ctx := context.Background()

	// Filtered call — specialty set.
	_, err := svc.ListCoaches(ctx, "yoga", "", nil, 20, 0)
	require.NoError(t, err)
	assert.Equal(t, 1, repo.listCoachesCalls)
	assert.Equal(t, 0, fc.Sets, "filtered requests must never write to cache")

	// Filtered call — sessionMode set.
	price := 100
	_, err = svc.ListCoaches(ctx, "", "online", &price, 20, 0)
	require.NoError(t, err)
	assert.Equal(t, 2, repo.listCoachesCalls)
	assert.Equal(t, 0, fc.Sets, "filtered requests must never write to cache")
}

// TestListCoaches_InvalidatedOnUpdateProfile verifies that UpdateProfile calls
// Del on the catalog cache key, causing the next ListCoaches to re-query.
func TestListCoaches_InvalidatedOnUpdateProfile(t *testing.T) {
	fc := cachetest.NewFakeCache()
	repo := &countingCoachRepo{}
	svc := newCoachSvc(repo, fc)

	ctx := context.Background()
	coachID := uuid.New()

	// Populate the cache.
	_, err := svc.ListCoaches(ctx, "", "", nil, 20, 0)
	require.NoError(t, err)
	assert.Equal(t, 1, repo.listCoachesCalls)

	// Invalidate via UpdateProfile.
	err = svc.UpdateProfile(ctx, coachID, UpdateProfileRequest{})
	require.NoError(t, err)

	assert.Contains(t, fc.Dels, coachCatalogListKey,
		"UpdateProfile must Del the catalog list cache key")

	// Next ListCoaches must re-query the repo.
	_, err = svc.ListCoaches(ctx, "", "", nil, 20, 0)
	require.NoError(t, err)
	assert.Equal(t, 2, repo.listCoachesCalls, "repo must be called again after cache invalidation")
}

// TestListCoaches_FailOpen verifies that an always-failing cache does not break
// ListCoaches — the service must still return valid data.
func TestListCoaches_FailOpen(t *testing.T) {
	repo := &countingCoachRepo{}
	svc := NewService(repo, &stubCoachUserRepo{}, &stubRatingSource{}, slog.Default(), &cachetest.ErrCache{}, 5*time.Minute, noopPackageRepo{})

	result, err := svc.ListCoaches(context.Background(), "", "", nil, 20, 0)
	require.NoError(t, err, "cache error must never propagate to caller")
	assert.NotEmpty(t, result)
	assert.Equal(t, 1, repo.listCoachesCalls, "repo must be called when cache fails")
}
