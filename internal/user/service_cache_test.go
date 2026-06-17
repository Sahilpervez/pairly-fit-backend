package user

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/config"
	"github.com/pairly/fit-backend/internal/platform/cache/cachetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// --- fakes -------------------------------------------------------------------

// countingProfileRepo counts GetProfile calls and returns a minimal profile.
type countingProfileRepo struct {
	calls            int
	upsertCalled     bool
	setLocationCalled bool
}

func (r *countingProfileRepo) GetProfile(_ context.Context, id uuid.UUID) (*Profile, error) {
	r.calls++
	return &Profile{UserID: id}, nil
}

func (r *countingProfileRepo) GetPhotos(_ context.Context, _ uuid.UUID) ([]Photo, error) {
	return []Photo{}, nil
}

func (r *countingProfileRepo) GetInterests(_ context.Context, _ uuid.UUID) ([]string, error) {
	return []string{}, nil
}

func (r *countingProfileRepo) GetWorkoutTimings(_ context.Context, _ uuid.UUID) ([]string, error) {
	return []string{}, nil
}

func (r *countingProfileRepo) GetFitnessGoals(_ context.Context, _ uuid.UUID) ([]string, error) {
	return []string{}, nil
}

func (r *countingProfileRepo) UpsertProfile(_ context.Context, _ *Profile) error {
	r.upsertCalled = true
	return nil
}

func (r *countingProfileRepo) SetLocation(_ context.Context, _ uuid.UUID, _, _ float64, _ string) error {
	r.setLocationCalled = true
	return nil
}

func (r *countingProfileRepo) SetWomenOnlyMode(_ context.Context, _ uuid.UUID, _ bool) error {
	return nil
}

func (r *countingProfileRepo) AddPhoto(_ context.Context, _ *Photo) error {
	return nil
}

func (r *countingProfileRepo) DeletePhoto(_ context.Context, _, _ uuid.UUID) error {
	return nil
}

func (r *countingProfileRepo) ReorderPhotos(_ context.Context, _ uuid.UUID, _ map[uuid.UUID]int) error {
	return nil
}

func (r *countingProfileRepo) SetInterests(_ context.Context, _ uuid.UUID, _ []uuid.UUID) error {
	return nil
}

func (r *countingProfileRepo) SetWorkoutTimings(_ context.Context, _ uuid.UUID, _ []string) error {
	return nil
}

func (r *countingProfileRepo) SetFitnessGoals(_ context.Context, _ uuid.UUID, _ []string) error {
	return nil
}

func (r *countingProfileRepo) CompleteOnboarding(_ context.Context, _ uuid.UUID) error {
	return nil
}

func (r *countingProfileRepo) GetPublicProfile(_ context.Context, _, _ uuid.UUID) (*PublicProfileResponse, error) {
	return &PublicProfileResponse{}, nil
}

func (r *countingProfileRepo) GetInterestsAll(_ context.Context) ([]Interest, error) {
	return []Interest{}, nil
}

func (r *countingProfileRepo) DeleteAccount(_ context.Context, _ uuid.UUID, _ OutboxEnqueuer) error {
	return nil
}

// stubOutbox is a no-op outbox enqueuer.
type stubOutbox struct{}

func (o *stubOutbox) Enqueue(_ context.Context, _ *gorm.DB, _ string, _ uuid.UUID, _ any) error {
	return nil
}

// minimalUserConfig returns a config with all required cache TTLs set.
func minimalUserConfig() *config.Config {
	return &config.Config{
		Cache: struct {
			ValkeyURL      string
			OpTimeout      time.Duration
			ProfileTTL     time.Duration
			FeedTTL        time.Duration
			CatalogTTL     time.Duration
			EntitlementTTL time.Duration
		}{
			ProfileTTL: 5 * time.Minute,
		},
	}
}

// --- tests -------------------------------------------------------------------

// TestGetProfile_CacheHit verifies that a second call to GetProfile is served
// from cache and does not call the repository again.
func TestGetProfile_CacheHit(t *testing.T) {
	fc := cachetest.NewFakeCache()
	repo := &countingProfileRepo{}
	svc := NewService(repo, nil, minimalUserConfig(), &stubOutbox{}, fc)

	ctx := context.Background()
	userID := uuid.New()

	_, err := svc.GetProfile(ctx, userID, "female")
	require.NoError(t, err)
	assert.Equal(t, 1, repo.calls)

	// Second call — should hit cache.
	_, err = svc.GetProfile(ctx, userID, "female")
	require.NoError(t, err)
	assert.Equal(t, 1, repo.calls, "repo must not be called on cache hit")
	assert.Equal(t, 1, fc.Sets, "cache must have been populated after the first call")
}

// TestGetProfile_VerifiedGenderStampedOnHit verifies that verifiedGender from
// the JWT claim (not stored in cache) is correctly stamped onto cache hits.
func TestGetProfile_VerifiedGenderStampedOnHit(t *testing.T) {
	fc := cachetest.NewFakeCache()
	repo := &countingProfileRepo{}
	svc := NewService(repo, nil, minimalUserConfig(), &stubOutbox{}, fc)

	ctx := context.Background()
	userID := uuid.New()

	// First call with "female" — populates cache.
	_, err := svc.GetProfile(ctx, userID, "female")
	require.NoError(t, err)

	// Second call with "male" — cache hit, but verifiedGender must be from arg.
	resp, err := svc.GetProfile(ctx, userID, "male")
	require.NoError(t, err)
	assert.Equal(t, "male", resp.VerifiedGender, "verifiedGender must be stamped from JWT claim, not cached value")
}

// TestGetProfile_InvalidatedOnUpdate verifies that UpdateProfile invalidates the
// profile cache, causing the next GetProfile call to re-query the repo.
func TestGetProfile_InvalidatedOnUpdate(t *testing.T) {
	fc := cachetest.NewFakeCache()
	repo := &countingProfileRepo{}
	svc := NewService(repo, nil, minimalUserConfig(), &stubOutbox{}, fc)

	ctx := context.Background()
	userID := uuid.New()

	_, err := svc.GetProfile(ctx, userID, "female")
	require.NoError(t, err)
	assert.Equal(t, 1, repo.calls)

	err = svc.UpdateProfile(ctx, userID, &OnboardingProfileRequest{})
	require.NoError(t, err)

	// Cache should have been invalidated — repo called again.
	_, err = svc.GetProfile(ctx, userID, "female")
	require.NoError(t, err)
	assert.Equal(t, 2, repo.calls, "repo must be called again after cache invalidation")
}

// TestGetProfile_FailOpen verifies that an always-failing cache does not break
// GetProfile — the service must still return valid data.
func TestGetProfile_FailOpen(t *testing.T) {
	svc := NewService(&countingProfileRepo{}, nil, minimalUserConfig(), &stubOutbox{}, &cachetest.ErrCache{})

	result, err := svc.GetProfile(context.Background(), uuid.New(), "female")
	require.NoError(t, err, "cache error must never propagate to caller")
	assert.NotNil(t, result)
}

// TestGetProfile_DelCalledOnWriteMethods verifies that each write method that
// mutates profile state calls Del on the cache.
func TestGetProfile_DelCalledOnWriteMethods(t *testing.T) {
	ctx := context.Background()
	userID := uuid.New()

	tests := []struct {
		name string
		fn   func(svc *Service) error
	}{
		{"UpdateProfile", func(svc *Service) error {
			return svc.UpdateProfile(ctx, userID, &OnboardingProfileRequest{})
		}},
		{"SetLocation", func(svc *Service) error {
			return svc.SetLocation(ctx, userID, 1.0, 2.0)
		}},
		{"SetWomenOnlyMode", func(svc *Service) error {
			return svc.SetWomenOnlyMode(ctx, userID, false, "male")
		}},
		{"AddPhoto", func(svc *Service) error {
			return svc.AddPhoto(ctx, userID, "http://example.com/photo.jpg", 0)
		}},
		{"DeletePhoto", func(svc *Service) error {
			return svc.DeletePhoto(ctx, uuid.New(), userID)
		}},
		{"ReorderPhotos", func(svc *Service) error {
			return svc.ReorderPhotos(ctx, userID, map[uuid.UUID]int{})
		}},
		{"SetInterests", func(svc *Service) error {
			return svc.SetInterests(ctx, userID, []uuid.UUID{})
		}},
		{"SetWorkoutTimings", func(svc *Service) error {
			return svc.SetWorkoutTimings(ctx, userID, []string{})
		}},
		{"SetFitnessGoals", func(svc *Service) error {
			return svc.SetFitnessGoals(ctx, userID, []string{})
		}},
		{"CompleteOnboarding", func(svc *Service) error {
			return svc.CompleteOnboarding(ctx, userID)
		}},
		{"DeleteAccount", func(svc *Service) error {
			return svc.DeleteAccount(ctx, userID)
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fc := cachetest.NewFakeCache()
			svc := NewService(&countingProfileRepo{}, nil, minimalUserConfig(), &stubOutbox{}, fc)

			// Populate cache.
			_, _ = svc.GetProfile(ctx, userID, "female")

			err := tt.fn(svc)
			require.NoError(t, err)

			expectedKey := profileKey(userID)
			assert.Contains(t, fc.Dels, expectedKey,
				"write method %q must Del the profile cache key", tt.name)
		})
	}
}
