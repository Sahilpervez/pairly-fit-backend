package discovery

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/platform/cache/cachetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// premiumUserRepo returns a viewer whose IsPremium is controllable.
type premiumUserRepo struct {
	isPremium bool
	err       error
}

func (r *premiumUserRepo) FindUserByID(_ context.Context, id uuid.UUID) (*UserProfile, error) {
	if r.err != nil {
		return nil, r.err
	}
	return &UserProfile{ID: id, IsPremium: r.isPremium, FitnessLevel: "beginner"}, nil
}

// ---------------------------------------------------------------------------
// GAPS #6 — duplicate swipe loses the unique-constraint race
// ---------------------------------------------------------------------------

// TestSwipe_RecordSwipeUniqueViolation_SurfacesAlreadySwiped covers the
// double-tap race: two identical swipes both pass HasSwiped, both consume
// quota, and the second insert violates UNIQUE(swiper_id, target_id). The
// repository translates pg 23505 to ErrAlreadySwiped; the service must pass it
// through untouched so the handler answers 409 rather than 500.
func TestSwipe_RecordSwipeUniqueViolation_SurfacesAlreadySwiped(t *testing.T) {
	repo := &fakeDiscoveryRepo{
		hasSwiped: func(_ context.Context, _, _ uuid.UUID) (bool, error) {
			return false, nil // lost the race: the other request has not committed yet
		},
		recordSwipe: func(_ context.Context, _ *Swipe) error {
			return ErrAlreadySwiped // what PGRepository.RecordSwipe returns on 23505
		},
	}
	svc := NewService(repo, &fakeUserRepository{}, nil, nil, minimalConfig(), cachetest.NewFakeCache())

	_, err := svc.Swipe(context.Background(), uuid.New(), SwipeRequest{
		TargetID: uuid.New(),
		Action:   "like",
	})
	require.ErrorIs(t, err, ErrAlreadySwiped)
}

// ---------------------------------------------------------------------------
// GAPS #11 — ActivateBoost returned "no active boost" when one WAS active
// ---------------------------------------------------------------------------

func TestActivateBoost_ExistingBoost_ReturnsAlreadyActive(t *testing.T) {
	userID := uuid.New()
	repo := &fakeDiscoveryRepo{
		getBoost: func(_ context.Context, _ uuid.UUID) (*Boost, error) {
			return &Boost{ID: uuid.New(), UserID: userID, Kind: "boost", ExpiresAt: time.Now().Add(time.Minute)}, nil
		},
		createBoost: func(_ context.Context, _ *Boost) error {
			t.Fatal("must not create a second boost while one is active")
			return nil
		},
	}
	svc := NewService(repo, &premiumUserRepo{isPremium: true}, nil, nil, minimalConfig(), cachetest.NewFakeCache())

	err := svc.ActivateBoost(context.Background(), userID, BoostRequest{Kind: "boost"})
	require.ErrorIs(t, err, ErrBoostAlreadyActive)
	assert.NotErrorIs(t, err, ErrNoActiveBoost, "ErrNoActiveBoost belongs to the status path only")
}

func TestActivateBoost_NoExistingBoost_Creates(t *testing.T) {
	var created *Boost
	repo := &fakeDiscoveryRepo{
		getBoost: func(_ context.Context, _ uuid.UUID) (*Boost, error) { return nil, nil },
		createBoost: func(_ context.Context, b *Boost) error {
			created = b
			return nil
		},
	}
	svc := NewService(repo, &premiumUserRepo{isPremium: true}, nil, nil, minimalConfig(), cachetest.NewFakeCache())

	require.NoError(t, svc.ActivateBoost(context.Background(), uuid.New(), BoostRequest{Kind: "superboost"}))
	require.NotNil(t, created)
	assert.Equal(t, "superboost", created.Kind)
	assert.WithinDuration(t, created.StartedAt.Add(30*time.Minute), created.ExpiresAt, time.Second)
}

// ---------------------------------------------------------------------------
// GAPS #12 — WhoLikedMe was a stub returning nil with no premium gate
// ---------------------------------------------------------------------------

func TestWhoLikedMe_FreeUser_RequiresPremium(t *testing.T) {
	repo := &fakeDiscoveryRepo{
		listLikedBy: func(_ context.Context, _ uuid.UUID, _ int) ([]CandidateRow, error) {
			t.Fatal("must not query inbound likes for a non-premium viewer")
			return nil, nil
		},
	}
	svc := NewService(repo, &premiumUserRepo{isPremium: false}, nil, nil, minimalConfig(), cachetest.NewFakeCache())

	_, err := svc.WhoLikedMe(context.Background(), uuid.New())
	require.ErrorIs(t, err, ErrPremiumRequired)
}

func TestWhoLikedMe_NoProfile_RequiresPremium(t *testing.T) {
	svc := NewService(&fakeDiscoveryRepo{}, &premiumUserRepo{err: ErrProfileNotFound}, nil, nil, minimalConfig(), cachetest.NewFakeCache())

	_, err := svc.WhoLikedMe(context.Background(), uuid.New())
	require.ErrorIs(t, err, ErrPremiumRequired)
}

func TestWhoLikedMe_PremiumUser_ReturnsCards(t *testing.T) {
	viewerID := uuid.New()
	likerID := uuid.New()
	name := "Riley"
	bio := "lifts heavy"
	photo := "https://cdn.example/riley.jpg"
	// Jan 1 keeps calcAge's YearDay adjustment out of the assertion (an exact
	// -30y AddDate lands on a different YearDay in leap years).
	birthdate := time.Date(time.Now().Year()-30, time.January, 1, 0, 0, 0, 0, time.UTC)

	var gotViewer uuid.UUID
	var gotLimit int
	repo := &fakeDiscoveryRepo{
		listLikedBy: func(_ context.Context, v uuid.UUID, limit int) ([]CandidateRow, error) {
			gotViewer, gotLimit = v, limit
			return []CandidateRow{{
				UserID:       likerID,
				DisplayName:  &name,
				Bio:          &bio,
				Birthdate:    &birthdate,
				FitnessLevel: "advanced",
				PhotoURL:     &photo,
			}}, nil
		},
	}
	svc := NewService(repo, &premiumUserRepo{isPremium: true}, nil, nil, minimalConfig(), cachetest.NewFakeCache())

	cards, err := svc.WhoLikedMe(context.Background(), viewerID)
	require.NoError(t, err)
	require.Len(t, cards, 1)

	assert.Equal(t, viewerID, gotViewer)
	assert.Equal(t, whoLikedMeLimit, gotLimit)
	assert.Equal(t, likerID, cards[0].UserID)
	assert.Equal(t, name, cards[0].Name)
	assert.Equal(t, bio, cards[0].Bio)
	assert.Equal(t, 30, cards[0].Age)
	assert.Equal(t, []string{photo}, cards[0].Photos)
}

// TestWhoLikedMe_PremiumUserNoLikes_ReturnsEmptyNotNil keeps the JSON body a
// list (`[]`) rather than `null`.
func TestWhoLikedMe_PremiumUserNoLikes_ReturnsEmptyNotNil(t *testing.T) {
	svc := NewService(&fakeDiscoveryRepo{}, &premiumUserRepo{isPremium: true}, nil, nil, minimalConfig(), cachetest.NewFakeCache())

	cards, err := svc.WhoLikedMe(context.Background(), uuid.New())
	require.NoError(t, err)
	require.NotNil(t, cards)
	assert.Empty(t, cards)
}
