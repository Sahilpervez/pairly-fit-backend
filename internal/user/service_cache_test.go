package user

import (
	"context"
	"errors"
	"sync"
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
	calls             int
	upsertCalled      bool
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

func (r *countingProfileRepo) GetVerifiedGender(_ context.Context, _ uuid.UUID) (string, error) {
	return "female", nil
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
	svc := NewService(repo, nil, minimalUserConfig(), &stubOutbox{}, fc, nil)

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
	svc := NewService(repo, nil, minimalUserConfig(), &stubOutbox{}, fc, nil)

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
	svc := NewService(repo, nil, minimalUserConfig(), &stubOutbox{}, fc, nil)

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
	svc := NewService(&countingProfileRepo{}, nil, minimalUserConfig(), &stubOutbox{}, &cachetest.ErrCache{}, nil)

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
			return svc.SetWomenOnlyMode(ctx, userID, false)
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
			svc := NewService(&countingProfileRepo{}, nil, minimalUserConfig(), &stubOutbox{}, fc, nil)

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

// --- singleflight tests -------------------------------------------------------

// concurrentCountingProfileRepo is a thread-safe counting repo for singleflight tests.
// GetProfile increments calls under a mutex; all other methods return safe zero values.
type concurrentCountingProfileRepo struct {
	mu    sync.Mutex
	calls int
}

func (r *concurrentCountingProfileRepo) GetProfile(_ context.Context, id uuid.UUID) (*Profile, error) {
	r.mu.Lock()
	r.calls++
	r.mu.Unlock()
	return &Profile{UserID: id}, nil
}

func (r *concurrentCountingProfileRepo) GetPhotos(_ context.Context, _ uuid.UUID) ([]Photo, error) {
	return []Photo{}, nil
}

func (r *concurrentCountingProfileRepo) GetInterests(_ context.Context, _ uuid.UUID) ([]string, error) {
	return []string{}, nil
}

func (r *concurrentCountingProfileRepo) GetWorkoutTimings(_ context.Context, _ uuid.UUID) ([]string, error) {
	return []string{}, nil
}

func (r *concurrentCountingProfileRepo) GetFitnessGoals(_ context.Context, _ uuid.UUID) ([]string, error) {
	return []string{}, nil
}

func (r *concurrentCountingProfileRepo) UpsertProfile(_ context.Context, _ *Profile) error {
	return nil
}

func (r *concurrentCountingProfileRepo) SetLocation(_ context.Context, _ uuid.UUID, _, _ float64, _ string) error {
	return nil
}

func (r *concurrentCountingProfileRepo) SetWomenOnlyMode(_ context.Context, _ uuid.UUID, _ bool) error {
	return nil
}

func (r *concurrentCountingProfileRepo) GetVerifiedGender(_ context.Context, _ uuid.UUID) (string, error) {
	return "female", nil
}

func (r *concurrentCountingProfileRepo) AddPhoto(_ context.Context, _ *Photo) error {
	return nil
}

func (r *concurrentCountingProfileRepo) DeletePhoto(_ context.Context, _, _ uuid.UUID) error {
	return nil
}

func (r *concurrentCountingProfileRepo) ReorderPhotos(_ context.Context, _ uuid.UUID, _ map[uuid.UUID]int) error {
	return nil
}

func (r *concurrentCountingProfileRepo) SetInterests(_ context.Context, _ uuid.UUID, _ []uuid.UUID) error {
	return nil
}

func (r *concurrentCountingProfileRepo) SetWorkoutTimings(_ context.Context, _ uuid.UUID, _ []string) error {
	return nil
}

func (r *concurrentCountingProfileRepo) SetFitnessGoals(_ context.Context, _ uuid.UUID, _ []string) error {
	return nil
}

func (r *concurrentCountingProfileRepo) CompleteOnboarding(_ context.Context, _ uuid.UUID) error {
	return nil
}

func (r *concurrentCountingProfileRepo) GetPublicProfile(_ context.Context, _, _ uuid.UUID) (*PublicProfileResponse, error) {
	return &PublicProfileResponse{}, nil
}

func (r *concurrentCountingProfileRepo) GetInterestsAll(_ context.Context) ([]Interest, error) {
	return []Interest{}, nil
}

func (r *concurrentCountingProfileRepo) DeleteAccount(_ context.Context, _ uuid.UUID, _ OutboxEnqueuer) error {
	return nil
}

// compile-time interface check.
var _ UserRepository = (*concurrentCountingProfileRepo)(nil)

// errProfileRepo implements UserRepository; GetProfile always returns wantErr.
type errProfileRepo struct {
	wantErr error
}

func (r *errProfileRepo) GetProfile(_ context.Context, _ uuid.UUID) (*Profile, error) {
	return nil, r.wantErr
}

func (r *errProfileRepo) GetPhotos(_ context.Context, _ uuid.UUID) ([]Photo, error) {
	return []Photo{}, nil
}

func (r *errProfileRepo) GetInterests(_ context.Context, _ uuid.UUID) ([]string, error) {
	return []string{}, nil
}

func (r *errProfileRepo) GetWorkoutTimings(_ context.Context, _ uuid.UUID) ([]string, error) {
	return []string{}, nil
}

func (r *errProfileRepo) GetFitnessGoals(_ context.Context, _ uuid.UUID) ([]string, error) {
	return []string{}, nil
}

func (r *errProfileRepo) UpsertProfile(_ context.Context, _ *Profile) error { return nil }
func (r *errProfileRepo) SetLocation(_ context.Context, _ uuid.UUID, _, _ float64, _ string) error {
	return nil
}
func (r *errProfileRepo) SetWomenOnlyMode(_ context.Context, _ uuid.UUID, _ bool) error { return nil }
func (r *errProfileRepo) GetVerifiedGender(_ context.Context, _ uuid.UUID) (string, error) {
	return "female", nil
}
func (r *errProfileRepo) AddPhoto(_ context.Context, _ *Photo) error          { return nil }
func (r *errProfileRepo) DeletePhoto(_ context.Context, _, _ uuid.UUID) error { return nil }
func (r *errProfileRepo) ReorderPhotos(_ context.Context, _ uuid.UUID, _ map[uuid.UUID]int) error {
	return nil
}
func (r *errProfileRepo) SetInterests(_ context.Context, _ uuid.UUID, _ []uuid.UUID) error {
	return nil
}
func (r *errProfileRepo) SetWorkoutTimings(_ context.Context, _ uuid.UUID, _ []string) error {
	return nil
}
func (r *errProfileRepo) SetFitnessGoals(_ context.Context, _ uuid.UUID, _ []string) error {
	return nil
}
func (r *errProfileRepo) CompleteOnboarding(_ context.Context, _ uuid.UUID) error { return nil }
func (r *errProfileRepo) GetPublicProfile(_ context.Context, _, _ uuid.UUID) (*PublicProfileResponse, error) {
	return &PublicProfileResponse{}, nil
}
func (r *errProfileRepo) GetInterestsAll(_ context.Context) ([]Interest, error) {
	return []Interest{}, nil
}
func (r *errProfileRepo) DeleteAccount(_ context.Context, _ uuid.UUID, _ OutboxEnqueuer) error {
	return nil
}

var _ UserRepository = (*errProfileRepo)(nil)

// TestGetProfile_SF_Coalescing proves that N concurrent misses on the same userID
// produce exactly one GetProfile repo call (singleflight leader-only load).
func TestGetProfile_SF_Coalescing(t *testing.T) {
	const n = 10
	fc := cachetest.NewFakeCache()
	repo := &concurrentCountingProfileRepo{}
	svc := NewService(repo, nil, minimalUserConfig(), &stubOutbox{}, fc, nil)

	ctx := context.Background()
	userID := uuid.New()

	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		results []*ProfileResponse
		errs    []error
		start   = make(chan struct{})
	)

	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			resp, err := svc.GetProfile(ctx, userID, "female")
			mu.Lock()
			results = append(results, resp)
			errs = append(errs, err)
			mu.Unlock()
		}()
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		require.NoError(t, err, "goroutine %d must not error", i)
	}

	repo.mu.Lock()
	calls := repo.calls
	repo.mu.Unlock()

	assert.Equal(t, 1, calls, "GetProfile repo call must be coalesced to 1")
	assert.Equal(t, 1, fc.Sets, "cache must be populated exactly once")

	for i, resp := range results {
		assert.NotNil(t, resp, "goroutine %d must receive a non-nil response", i)
	}
}

// TestGetProfile_SF_HitShortCircuits verifies that the outer fast-path GetJSON hit
// bypasses sfGroup.Do entirely — the repo is not called a second time.
func TestGetProfile_SF_HitShortCircuits(t *testing.T) {
	fc := cachetest.NewFakeCache()
	repo := &concurrentCountingProfileRepo{}
	svc := NewService(repo, nil, minimalUserConfig(), &stubOutbox{}, fc, nil)

	ctx := context.Background()
	userID := uuid.New()

	// First call — populates cache.
	_, err := svc.GetProfile(ctx, userID, "female")
	require.NoError(t, err)

	repo.mu.Lock()
	callsAfterFirst := repo.calls
	repo.mu.Unlock()

	// Second call — must hit the outer fast path.
	_, err = svc.GetProfile(ctx, userID, "female")
	require.NoError(t, err)

	repo.mu.Lock()
	callsAfterSecond := repo.calls
	repo.mu.Unlock()

	assert.Equal(t, callsAfterFirst, callsAfterSecond,
		"cache hit must not increment GetProfile repo calls")
}

// TestGetProfile_SF_ErrorPropagates verifies that the leader's repo error
// propagates to all concurrent waiters.
func TestGetProfile_SF_ErrorPropagates(t *testing.T) {
	wantErr := errors.New("pg unavailable")

	const n = 5
	// ErrCache forces every GetJSON call to miss so all goroutines enter Do.
	svc := NewService(
		&errProfileRepo{wantErr: wantErr},
		nil, minimalUserConfig(), &stubOutbox{}, &cachetest.ErrCache{},
		nil)

	ctx := context.Background()
	userID := uuid.New()

	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		errs  []error
		start = make(chan struct{})
	)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := svc.GetProfile(ctx, userID, "female")
			mu.Lock()
			errs = append(errs, err)
			mu.Unlock()
		}()
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		assert.True(t, errors.Is(err, wantErr),
			"goroutine %d must receive wantErr; got %v", i, err)
	}
}

// TestGetProfile_SF_DistinctUsersIndependent verifies that two different userIDs
// produce independent leaders; repo.GetProfile must be called twice total.
func TestGetProfile_SF_DistinctUsersIndependent(t *testing.T) {
	fc := cachetest.NewFakeCache()
	repo := &concurrentCountingProfileRepo{}
	svc := NewService(repo, nil, minimalUserConfig(), &stubOutbox{}, fc, nil)

	ctx := context.Background()
	userID1 := uuid.New()
	userID2 := uuid.New()

	_, err := svc.GetProfile(ctx, userID1, "female")
	require.NoError(t, err)

	_, err = svc.GetProfile(ctx, userID2, "male")
	require.NoError(t, err)

	repo.mu.Lock()
	calls := repo.calls
	repo.mu.Unlock()

	assert.Equal(t, 2, calls, "distinct userIDs must each elect their own leader")
}

// TestGetProfile_SF_VerifiedGenderIsolation is the critical aliasing regression guard.
// Two concurrent waiters with different verifiedGender values on a cold key must each
// receive their own gender in the response, not the other waiter's.
// This test must pass under -race.
func TestGetProfile_SF_VerifiedGenderIsolation(t *testing.T) {
	fc := cachetest.NewFakeCache()
	repo := &concurrentCountingProfileRepo{}
	svc := NewService(repo, nil, minimalUserConfig(), &stubOutbox{}, fc, nil)

	ctx := context.Background()
	userID := uuid.New()

	var (
		wg    sync.WaitGroup
		respA *ProfileResponse
		respB *ProfileResponse
		errA  error
		errB  error
		start = make(chan struct{})
	)

	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		respA, errA = svc.GetProfile(ctx, userID, "female")
	}()
	go func() {
		defer wg.Done()
		<-start
		respB, errB = svc.GetProfile(ctx, userID, "male")
	}()
	close(start)
	wg.Wait()

	require.NoError(t, errA)
	require.NoError(t, errB)

	assert.Equal(t, "female", respA.VerifiedGender,
		"goroutine A must get its own verifiedGender, not goroutine B's")
	assert.Equal(t, "male", respB.VerifiedGender,
		"goroutine B must get its own verifiedGender, not goroutine A's")
	assert.Equal(t, respA.ID, respB.ID,
		"both goroutines must receive the same underlying profile ID")
}
