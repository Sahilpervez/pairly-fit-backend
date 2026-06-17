package nutritionist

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

// countingNutriRepo counts ListNutritionists calls and returns a single profile per call.
type countingNutriRepo struct {
	listNutriCalls int
	upsertCalled   bool
}

func (r *countingNutriRepo) ListNutritionists(_ context.Context) ([]NutritionistProfileWithUser, error) {
	r.listNutriCalls++
	return []NutritionistProfileWithUser{
		{NutritionistProfile: NutritionistProfile{UserID: uuid.New(), IsActive: true}},
	}, nil
}

func (r *countingNutriRepo) GetProfile(_ context.Context, _ uuid.UUID) (*NutritionistProfile, error) {
	return nil, nil
}

func (r *countingNutriRepo) UpsertProfile(_ context.Context, _ *NutritionistProfile) error {
	r.upsertCalled = true
	return nil
}

func (r *countingNutriRepo) ListDietPlans(_ context.Context, _ uuid.UUID, _ bool) ([]DietPlan, error) {
	return []DietPlan{}, nil
}

func (r *countingNutriRepo) GetDietPlan(_ context.Context, _ uuid.UUID) (*DietPlan, error) {
	return nil, nil
}

func (r *countingNutriRepo) CreateDietPlan(_ context.Context, _ *DietPlan) error {
	return nil
}

func (r *countingNutriRepo) UpdateDietPlan(_ context.Context, _ *DietPlan) error {
	return nil
}

func (r *countingNutriRepo) DeleteDietPlan(_ context.Context, _ uuid.UUID) error {
	return nil
}

// stubNutriUserRepo returns zero-value UserInfo for every lookup.
type stubNutriUserRepo struct{}

func (r *stubNutriUserRepo) FindByID(_ context.Context, _ uuid.UUID) (UserInfo, error) {
	return UserInfo{}, nil
}

// stubBookingRepo always reports no access (not used in catalog tests).
type stubBookingRepo struct{}

func (r *stubBookingRepo) HasConfirmedDietPlanAccess(_ context.Context, _, _ uuid.UUID) (bool, error) {
	return false, nil
}

// newNutriSvc constructs a Service with a 5-minute catalog TTL.
func newNutriSvc(repo Repository, c cache.Cache) *Service {
	return NewService(repo, &stubNutriUserRepo{}, &stubBookingRepo{}, slog.Default(), c, 5*time.Minute)
}

// --- tests -------------------------------------------------------------------

// TestListNutritionists_CacheHit verifies that a second call is served from
// cache and does not call the repository again.
func TestListNutritionists_CacheHit(t *testing.T) {
	fc := cachetest.NewFakeCache()
	repo := &countingNutriRepo{}
	svc := newNutriSvc(repo, fc)

	ctx := context.Background()

	_, err := svc.ListNutritionists(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, repo.listNutriCalls)
	assert.Equal(t, 1, fc.Sets, "first call must populate cache")

	// Second call — must hit cache.
	_, err = svc.ListNutritionists(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, repo.listNutriCalls, "repo must not be called on cache hit")
}

// TestListNutritionists_InvalidatedOnUpdateProfile verifies that UpdateProfile
// invalidates the catalog cache, causing the next call to re-query the repo.
func TestListNutritionists_InvalidatedOnUpdateProfile(t *testing.T) {
	fc := cachetest.NewFakeCache()
	repo := &countingNutriRepo{}
	svc := newNutriSvc(repo, fc)

	ctx := context.Background()
	nutriID := uuid.New()

	// Populate cache.
	_, err := svc.ListNutritionists(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, repo.listNutriCalls)

	// Invalidate via UpdateProfile.
	err = svc.UpdateProfile(ctx, nutriID, UpdateProfileRequest{})
	require.NoError(t, err)

	assert.Contains(t, fc.Dels, nutritionistCatalogListKey,
		"UpdateProfile must Del the catalog list cache key")

	// Next ListNutritionists must re-query the repo.
	_, err = svc.ListNutritionists(ctx)
	require.NoError(t, err)
	assert.Equal(t, 2, repo.listNutriCalls, "repo must be called again after cache invalidation")
}

// TestListNutritionists_FailOpen verifies that a failing cache does not break
// ListNutritionists — the service must return valid data regardless.
func TestListNutritionists_FailOpen(t *testing.T) {
	repo := &countingNutriRepo{}
	svc := NewService(repo, &stubNutriUserRepo{}, &stubBookingRepo{}, slog.Default(), &cachetest.ErrCache{}, 5*time.Minute)

	result, err := svc.ListNutritionists(context.Background())
	require.NoError(t, err, "cache error must never propagate to caller")
	assert.NotEmpty(t, result)
	assert.Equal(t, 1, repo.listNutriCalls, "repo must be called when cache fails")
}
