package discovery

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/config"
	"github.com/pairly/fit-backend/internal/platform/cache"
	"github.com/pairly/fit-backend/internal/platform/cache/cachetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// --- helpers -----------------------------------------------------------------

// countingFeedRepo wraps fakeDiscoveryRepo and counts ListCandidates calls.
type countingFeedRepo struct {
	fakeDiscoveryRepo
	listCandidatesCalls int
}

func (r *countingFeedRepo) ListCandidates(ctx context.Context, viewerID uuid.UUID, q CandidateQuery) ([]CandidateRow, error) {
	r.listCandidatesCalls++
	if r.fakeDiscoveryRepo.listCandidates != nil {
		return r.fakeDiscoveryRepo.listCandidates(ctx, viewerID, q)
	}
	return []CandidateRow{}, nil
}

// feedCfg returns a config with a meaningful feed TTL so entries survive the test.
func feedCfg() *config.Config {
	cfg := minimalConfig()
	cfg.Cache.FeedTTL = 5 * time.Minute
	return cfg
}

// newFeedSvc constructs a Service wired for GetFeed tests.
func newFeedSvc(repo DiscoveryRepository, c cache.Cache) *Service {
	return NewService(repo, &fakeUserRepository{}, nil, nil, feedCfg(), c)
}

// intPtr is a convenience helper for *int FeedParams fields.
func intPtr(v int) *int { return &v }

// --- tests -------------------------------------------------------------------

// TestGetFeed_CacheHit verifies that a second call with identical params is
// served from cache and does not call the repository again.
func TestGetFeed_CacheHit(t *testing.T) {
	fc := cachetest.NewFakeCache()
	repo := &countingFeedRepo{}
	svc := newFeedSvc(repo, fc)

	ctx := context.Background()
	viewerID := uuid.New()
	params := FeedParams{MinAge: intPtr(25), MaxAge: intPtr(35), RadiusKm: 10}

	_, err := svc.GetFeed(ctx, viewerID, params)
	require.NoError(t, err)
	assert.Equal(t, 1, fc.Sets, "first call must populate the cache")
	callsAfterFirst := repo.listCandidatesCalls

	// Second call — must serve from cache.
	_, err = svc.GetFeed(ctx, viewerID, params)
	require.NoError(t, err)
	assert.Equal(t, callsAfterFirst, repo.listCandidatesCalls,
		"repo must not be called again on a cache hit")
}

// TestGetFeed_CacheHitDistinctPtrs verifies that two separate requests carrying
// value-equal but pointer-distinct *int age bounds (the real-world case: each
// HTTP request allocates its own MinAge/MaxAge) resolve to the SAME cache key
// and therefore hit. Regression guard for feedKey formatting the pointer
// address instead of the pointed-to value.
func TestGetFeed_CacheHitDistinctPtrs(t *testing.T) {
	fc := cachetest.NewFakeCache()
	repo := &countingFeedRepo{}
	svc := newFeedSvc(repo, fc)

	ctx := context.Background()
	viewerID := uuid.New()

	// First request — fresh pointers.
	_, err := svc.GetFeed(ctx, viewerID, FeedParams{MinAge: intPtr(25), MaxAge: intPtr(35), RadiusKm: 10})
	require.NoError(t, err)
	callsAfterFirst := repo.listCandidatesCalls

	// Second request — value-identical filters but DIFFERENT pointer allocations.
	_, err = svc.GetFeed(ctx, viewerID, FeedParams{MinAge: intPtr(25), MaxAge: intPtr(35), RadiusKm: 10})
	require.NoError(t, err)

	assert.Equal(t, callsAfterFirst, repo.listCandidatesCalls,
		"value-equal age filters from distinct requests must share a cache key and hit")
	assert.Equal(t, 1, fc.Sets, "the second value-equal request must not re-populate a different key")
}

// TestFeedKey_DeterministicByValue asserts feedKey depends only on param values,
// not on pointer identity, and that nil bounds differ from set bounds.
func TestFeedKey_DeterministicByValue(t *testing.T) {
	viewerID := uuid.New()

	k1 := feedKey(viewerID, FeedParams{MinAge: intPtr(18), MaxAge: intPtr(99), Interests: []string{"b", "a"}})
	k2 := feedKey(viewerID, FeedParams{MinAge: intPtr(18), MaxAge: intPtr(99), Interests: []string{"a", "b"}})
	assert.Equal(t, k1, k2, "same values (interests order-insensitive) must yield the same key")

	kNil := feedKey(viewerID, FeedParams{})
	assert.NotEqual(t, k1, kNil, "nil age bounds must not collide with set bounds")
}

// TestGetFeed_ParamVariation verifies that different FeedParams produce
// independent cache entries (no cross-slot collisions).
func TestGetFeed_ParamVariation(t *testing.T) {
	fc := cachetest.NewFakeCache()
	repo := &countingFeedRepo{}
	svc := newFeedSvc(repo, fc)

	ctx := context.Background()
	viewerID := uuid.New()

	paramsA := FeedParams{MinAge: intPtr(20), MaxAge: intPtr(30), RadiusKm: 5}
	paramsB := FeedParams{MinAge: intPtr(25), MaxAge: intPtr(35), RadiusKm: 10}

	_, err := svc.GetFeed(ctx, viewerID, paramsA)
	require.NoError(t, err)
	callsAfterA := repo.listCandidatesCalls

	_, err = svc.GetFeed(ctx, viewerID, paramsB)
	require.NoError(t, err)

	// Both params must trigger real repo calls (no cross-key hit).
	assert.Greater(t, repo.listCandidatesCalls, callsAfterA,
		"different FeedParams must cause a fresh repo call")
	assert.Equal(t, 2, fc.Sets, "each unique param set must populate its own cache entry")
}

// TestGetFeed_FailOpen verifies that a broken cache does not surface an error
// to the caller — the service must still return real data from the repo.
func TestGetFeed_FailOpen(t *testing.T) {
	repo := &countingFeedRepo{}
	svc := NewService(repo, &fakeUserRepository{}, nil, nil, feedCfg(), &cachetest.ErrCache{})

	_, err := svc.GetFeed(context.Background(), uuid.New(), FeedParams{})
	require.NoError(t, err, "cache errors must never propagate to caller")
}

// --- singleflight tests -------------------------------------------------------

// countingUserRepo counts FindUserByID calls for singleflight coalescing tests.
// A mutex guards the counter so the struct is safe under concurrent access.
type countingUserRepo struct {
	mu    sync.Mutex
	calls int
}

func (r *countingUserRepo) FindUserByID(_ context.Context, id uuid.UUID) (*UserProfile, error) {
	r.mu.Lock()
	r.calls++
	r.mu.Unlock()
	return &UserProfile{ID: id}, nil
}

// errFindUserRepo implements UserRepository; FindUserByID always returns wantErr.
type errFindUserRepo struct {
	wantErr error
}

func (r *errFindUserRepo) FindUserByID(_ context.Context, _ uuid.UUID) (*UserProfile, error) {
	return nil, r.wantErr
}

// TestGetFeed_SF_Coalescing proves that N concurrent misses on the same key
// produce exactly one FindUserByID call (singleflight leader-only load).
func TestGetFeed_SF_Coalescing(t *testing.T) {
	const n = 10
	fc := cachetest.NewFakeCache()
	feedRepo := &countingFeedRepo{}
	userRepo := &countingUserRepo{}
	svc := NewService(feedRepo, userRepo, nil, nil, feedCfg(), fc)

	ctx := context.Background()
	viewerID := uuid.New()
	params := FeedParams{}

	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		results [][]DiscoveryCard
		errs    []error
		start   = make(chan struct{})
	)

	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			cards, err := svc.GetFeed(ctx, viewerID, params)
			mu.Lock()
			results = append(results, cards)
			errs = append(errs, err)
			mu.Unlock()
		}()
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		require.NoError(t, err, "goroutine %d must not error", i)
	}

	userRepo.mu.Lock()
	calls := userRepo.calls
	userRepo.mu.Unlock()

	assert.Equal(t, 1, calls, "FindUserByID must be called exactly once (leader only)")
	assert.Equal(t, 1, fc.Sets, "cache must be populated exactly once")

	for i, cards := range results {
		assert.Equal(t, results[0], cards, "waiter %d must get same cards as leader", i)
	}
}

// TestGetFeed_SF_HitShortCircuits verifies that the outer fast-path GetJSON hit
// bypasses sfGroup.Do entirely — FindUserByID is not called a second time.
func TestGetFeed_SF_HitShortCircuits(t *testing.T) {
	fc := cachetest.NewFakeCache()
	feedRepo := &countingFeedRepo{}
	userRepo := &countingUserRepo{}
	svc := NewService(feedRepo, userRepo, nil, nil, feedCfg(), fc)

	ctx := context.Background()
	viewerID := uuid.New()
	params := FeedParams{}

	// First call — populates cache and records the leader's repo calls.
	_, err := svc.GetFeed(ctx, viewerID, params)
	require.NoError(t, err)

	userRepo.mu.Lock()
	callsAfterFirst := userRepo.calls
	userRepo.mu.Unlock()

	// Second call — must hit the outer fast path and not enter Do.
	_, err = svc.GetFeed(ctx, viewerID, params)
	require.NoError(t, err)

	userRepo.mu.Lock()
	callsAfterSecond := userRepo.calls
	userRepo.mu.Unlock()

	assert.Equal(t, callsAfterFirst, callsAfterSecond,
		"cache hit must not increment FindUserByID calls")
}

// TestGetFeed_SF_ErrorPropagates verifies that when the leader's FindUserByID
// returns an unexpected error, all concurrent waiters receive that error.
func TestGetFeed_SF_ErrorPropagates(t *testing.T) {
	wantErr := errors.New("pg down")

	const n = 5
	// ErrCache forces every GetJSON call to miss so all goroutines enter Do.
	svc := NewService(
		&countingFeedRepo{},
		&errFindUserRepo{wantErr: wantErr},
		nil, nil, feedCfg(), &cachetest.ErrCache{},
	)

	ctx := context.Background()
	viewerID := uuid.New()
	params := FeedParams{}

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
			_, err := svc.GetFeed(ctx, viewerID, params)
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

// TestGetFeed_SF_DistinctKeysIndependent verifies that two different viewerIDs
// produce independent cache keys and each elects its own leader.
func TestGetFeed_SF_DistinctKeysIndependent(t *testing.T) {
	fc := cachetest.NewFakeCache()
	feedRepo := &countingFeedRepo{}
	userRepo := &countingUserRepo{}
	svc := NewService(feedRepo, userRepo, nil, nil, feedCfg(), fc)

	ctx := context.Background()
	viewerID1 := uuid.New()
	viewerID2 := uuid.New()
	params := FeedParams{}

	_, err := svc.GetFeed(ctx, viewerID1, params)
	require.NoError(t, err)

	_, err = svc.GetFeed(ctx, viewerID2, params)
	require.NoError(t, err)

	userRepo.mu.Lock()
	calls := userRepo.calls
	userRepo.mu.Unlock()

	assert.Equal(t, 2, calls, "distinct viewerIDs must each elect their own leader")
}
