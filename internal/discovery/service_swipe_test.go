package discovery

import (
	"context"
	"errors"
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

// fakeDiscoveryRepo implements DiscoveryRepository. Each method can be overridden
// via a function field; defaults return safe zero values.
type fakeDiscoveryRepo struct {
	hasSwiped               func(ctx context.Context, swiperID, targetID uuid.UUID) (bool, error)
	getDailyQuota           func(ctx context.Context, userID uuid.UUID, day time.Time) (*DailyQuota, error)
	incrementSwipes         func(ctx context.Context, userID uuid.UUID, day time.Time, isSuperlike bool) error
	tryConsumeQuota         func(ctx context.Context, userID uuid.UUID, isSuperlike bool) (bool, *DailyQuota, error)
	recordSwipe             func(ctx context.Context, swipe *Swipe) error
	findReverseSwipe        func(ctx context.Context, swiperID, targetID uuid.UUID, actions []string) (*Swipe, error)
	findMatch               func(ctx context.Context, userAID, userBID uuid.UUID) (*Match, error)
	createMatch             func(ctx context.Context, match *Match) error
	createMatchWithOutbox   func(ctx context.Context, match *Match, convID uuid.UUID, enqueuer OutboxEnqueuer, userAID, userBID uuid.UUID) error
	getBoost                func(ctx context.Context, userID uuid.UUID) (*Boost, error)
	createBoost             func(ctx context.Context, boost *Boost) error
	listCandidates          func(ctx context.Context, viewerID uuid.UUID, q CandidateQuery) ([]CandidateRow, error)
	listLikedBy             func(ctx context.Context, viewerID uuid.UUID, limit int) ([]CandidateRow, error)
	getActiveBoostedUserIDs func(ctx context.Context) ([]uuid.UUID, error)
}

func (r *fakeDiscoveryRepo) HasSwiped(ctx context.Context, swiperID, targetID uuid.UUID) (bool, error) {
	if r.hasSwiped != nil {
		return r.hasSwiped(ctx, swiperID, targetID)
	}
	return false, nil
}

func (r *fakeDiscoveryRepo) GetDailyQuota(ctx context.Context, userID uuid.UUID, day time.Time) (*DailyQuota, error) {
	if r.getDailyQuota != nil {
		return r.getDailyQuota(ctx, userID, day)
	}
	return &DailyQuota{IsPremium: true}, nil // premium: skip quota check
}

func (r *fakeDiscoveryRepo) IncrementSwipes(ctx context.Context, userID uuid.UUID, day time.Time, isSuperlike bool) error {
	if r.incrementSwipes != nil {
		return r.incrementSwipes(ctx, userID, day, isSuperlike)
	}
	return nil
}

func (r *fakeDiscoveryRepo) TryConsumeQuota(ctx context.Context, userID uuid.UUID, isSuperlike bool) (bool, *DailyQuota, error) {
	if r.tryConsumeQuota != nil {
		return r.tryConsumeQuota(ctx, userID, isSuperlike)
	}
	return true, &DailyQuota{IsPremium: true}, nil // default: allowed, premium
}

func (r *fakeDiscoveryRepo) RecordSwipe(ctx context.Context, swipe *Swipe) error {
	if r.recordSwipe != nil {
		return r.recordSwipe(ctx, swipe)
	}
	return nil
}

func (r *fakeDiscoveryRepo) FindReverseSwipe(ctx context.Context, swiperID, targetID uuid.UUID, actions []string) (*Swipe, error) {
	if r.findReverseSwipe != nil {
		return r.findReverseSwipe(ctx, swiperID, targetID, actions)
	}
	return nil, nil
}

func (r *fakeDiscoveryRepo) FindMatch(ctx context.Context, userAID, userBID uuid.UUID) (*Match, error) {
	if r.findMatch != nil {
		return r.findMatch(ctx, userAID, userBID)
	}
	return nil, nil
}

func (r *fakeDiscoveryRepo) CreateMatch(ctx context.Context, match *Match) error {
	if r.createMatch != nil {
		return r.createMatch(ctx, match)
	}
	return nil
}

func (r *fakeDiscoveryRepo) CreateMatchWithOutbox(
	ctx context.Context,
	match *Match,
	convID uuid.UUID,
	enqueuer OutboxEnqueuer,
	userAID uuid.UUID,
	userBID uuid.UUID,
) error {
	if r.createMatchWithOutbox != nil {
		return r.createMatchWithOutbox(ctx, match, convID, enqueuer, userAID, userBID)
	}
	return nil
}

func (r *fakeDiscoveryRepo) GetBoost(ctx context.Context, userID uuid.UUID) (*Boost, error) {
	if r.getBoost != nil {
		return r.getBoost(ctx, userID)
	}
	return nil, nil
}

func (r *fakeDiscoveryRepo) CreateBoost(ctx context.Context, boost *Boost) error {
	if r.createBoost != nil {
		return r.createBoost(ctx, boost)
	}
	return nil
}

func (r *fakeDiscoveryRepo) ListCandidates(ctx context.Context, viewerID uuid.UUID, q CandidateQuery) ([]CandidateRow, error) {
	if r.listCandidates != nil {
		return r.listCandidates(ctx, viewerID, q)
	}
	return []CandidateRow{}, nil
}

func (r *fakeDiscoveryRepo) ListLikedBy(ctx context.Context, viewerID uuid.UUID, limit int) ([]CandidateRow, error) {
	if r.listLikedBy != nil {
		return r.listLikedBy(ctx, viewerID, limit)
	}
	return []CandidateRow{}, nil
}

func (r *fakeDiscoveryRepo) GetActiveBoostedUserIDs(ctx context.Context) ([]uuid.UUID, error) {
	if r.getActiveBoostedUserIDs != nil {
		return r.getActiveBoostedUserIDs(ctx)
	}
	return []uuid.UUID{}, nil
}

// fakeUserRepository implements UserRepository. FindUserByID defaults to
// returning ErrProfileNotFound (safe for Swipe tests which don't use feed).
type fakeUserRepository struct{}

func (r *fakeUserRepository) FindUserByID(_ context.Context, _ uuid.UUID) (*UserProfile, error) {
	return nil, ErrProfileNotFound
}

// fakeOutboxEnqueuer records Enqueue calls.
type fakeOutboxEnqueuer struct {
	calls []enqueueCall
	err   error
}

type enqueueCall struct {
	eventType   string
	aggregateID uuid.UUID
	payload     any
}

func (e *fakeOutboxEnqueuer) Enqueue(_ context.Context, _ *gorm.DB, eventType string, aggregateID uuid.UUID, payload any) error {
	e.calls = append(e.calls, enqueueCall{eventType: eventType, aggregateID: aggregateID, payload: payload})
	return e.err
}

// minimalConfig returns a config that allows unlimited swipes.
func minimalConfig() *config.Config {
	return &config.Config{
		FreeSwipesPerDay:     100,
		FreeSuperlikesPerDay: 10,
	}
}

// --- tests -------------------------------------------------------------------

// TestSwipe_MutualMatch_EnqueuesConversationCreateDM verifies that a mutual
// like triggers exactly one Enqueue call with eventType="conversation.create.dm",
// that SwipeResponse.ConversationID is non-nil, and that the Match passed to
// CreateMatchWithOutbox carries a non-nil ConversationID.
func TestSwipe_MutualMatch_EnqueuesConversationCreateDM(t *testing.T) {
	swiperID := uuid.New()
	targetID := uuid.New()

	enqueuer := &fakeOutboxEnqueuer{}
	var capturedMatch *Match
	repo := &fakeDiscoveryRepo{
		findReverseSwipe: func(_ context.Context, _, _ uuid.UUID, _ []string) (*Swipe, error) {
			return &Swipe{ID: uuid.New(), SwiperID: targetID, TargetID: swiperID, Action: "like"}, nil
		},
		createMatchWithOutbox: func(_ context.Context, m *Match, convID uuid.UUID, e OutboxEnqueuer, _, _ uuid.UUID) error {
			capturedMatch = m
			// Simulate what the real implementation does: call enqueuer.Enqueue.
			return e.Enqueue(context.Background(), nil, "conversation.create.dm", convID, nil)
		},
	}

	svc := NewService(repo, &fakeUserRepository{}, nil, enqueuer, minimalConfig(), cachetest.NewFakeCache())
	resp, err := svc.Swipe(context.Background(), swiperID, SwipeRequest{
		TargetID: targetID,
		Action:   "like",
	})

	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.True(t, resp.Matched, "response must have Matched=true")
	assert.NotNil(t, resp.MatchID, "response must have a non-nil MatchID")
	assert.NotNil(t, resp.ConversationID, "response must have a non-nil ConversationID")

	require.NotNil(t, capturedMatch, "CreateMatchWithOutbox must have been called")
	assert.NotNil(t, capturedMatch.ConversationID, "match passed to CreateMatchWithOutbox must have ConversationID set")

	require.Len(t, enqueuer.calls, 1, "Enqueue must be called exactly once")
	assert.Equal(t, "conversation.create.dm", enqueuer.calls[0].eventType)
}

// TestSwipe_NoMatch_NoEnqueue verifies that a one-sided like (no reverse swipe)
// does not call Enqueue and returns ConversationID==nil.
func TestSwipe_NoMatch_NoEnqueue(t *testing.T) {
	swiperID := uuid.New()
	targetID := uuid.New()

	enqueuer := &fakeOutboxEnqueuer{}
	repo := &fakeDiscoveryRepo{
		// FindReverseSwipe returns nil — no mutual match.
		findReverseSwipe: func(_ context.Context, _, _ uuid.UUID, _ []string) (*Swipe, error) {
			return nil, nil
		},
	}

	svc := NewService(repo, &fakeUserRepository{}, nil, enqueuer, minimalConfig(), cachetest.NewFakeCache())
	resp, err := svc.Swipe(context.Background(), swiperID, SwipeRequest{
		TargetID: targetID,
		Action:   "like",
	})

	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.False(t, resp.Matched, "response must have Matched=false")
	assert.Nil(t, resp.ConversationID, "ConversationID must be nil when no match")
	assert.Empty(t, enqueuer.calls, "Enqueue must not be called when no match")
}

// TestSwipe_IdempotentRematch_NoSecondEnqueue verifies the re-match guard:
// when a match for the canonically-ordered pair already exists (FindMatch
// returns non-nil), Swipe returns the existing match WITHOUT inserting a second
// match row or enqueueing a second conversation.create.dm event.
// This prevents duplicate Supabase provisioning when the same pair re-swipes.
func TestSwipe_IdempotentRematch_NoSecondEnqueue(t *testing.T) {
	swiperID := uuid.New()
	targetID := uuid.New()
	existingMatchID := uuid.New()

	var createMatchWithOutboxCalled bool
	enqueuer := &fakeOutboxEnqueuer{}
	repo := &fakeDiscoveryRepo{
		findReverseSwipe: func(_ context.Context, _, _ uuid.UUID, _ []string) (*Swipe, error) {
			return &Swipe{ID: uuid.New(), SwiperID: targetID, TargetID: swiperID, Action: "like"}, nil
		},
		findMatch: func(_ context.Context, _, _ uuid.UUID) (*Match, error) {
			return &Match{ID: existingMatchID}, nil // a match already exists
		},
		createMatchWithOutbox: func(_ context.Context, _ *Match, _ uuid.UUID, _ OutboxEnqueuer, _, _ uuid.UUID) error {
			createMatchWithOutboxCalled = true
			return nil
		},
	}

	svc := NewService(repo, &fakeUserRepository{}, nil, enqueuer, minimalConfig(), cachetest.NewFakeCache())
	resp, err := svc.Swipe(context.Background(), swiperID, SwipeRequest{
		TargetID: targetID,
		Action:   "like",
	})

	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.True(t, resp.Matched, "an existing match must still report Matched=true")
	require.NotNil(t, resp.MatchID)
	assert.Equal(t, existingMatchID, *resp.MatchID, "must return the existing match id")
	assert.False(t, createMatchWithOutboxCalled,
		"re-match guard must not create a second match")
	assert.Empty(t, enqueuer.calls,
		"re-match guard must not enqueue a second conversation.create.dm")
}

// TestSwipe_NilEnqueuer_DoesNotPanic verifies that NewService with a nil
// enqueuer completes the mutual-match path without panicking (soft-fail).
func TestSwipe_NilEnqueuer_DoesNotPanic(t *testing.T) {
	swiperID := uuid.New()
	targetID := uuid.New()

	repo := &fakeDiscoveryRepo{
		findReverseSwipe: func(_ context.Context, _, _ uuid.UUID, _ []string) (*Swipe, error) {
			return &Swipe{ID: uuid.New(), SwiperID: targetID, TargetID: swiperID, Action: "like"}, nil
		},
	}

	// nil enqueuer — service must not panic and must fall back to match-only create.
	svc := NewService(repo, &fakeUserRepository{}, nil, nil, minimalConfig(), cachetest.NewFakeCache())

	assert.NotPanics(t, func() {
		resp, err := svc.Swipe(context.Background(), swiperID, SwipeRequest{
			TargetID: targetID,
			Action:   "like",
		})
		require.NoError(t, err)
		assert.True(t, resp.Matched)
	})
}

// TestSwipe_MatchRepoError_Propagates verifies that an error from
// CreateMatchWithOutbox is propagated to the caller and Enqueue is not called
// independently (the error originates from within the transaction closure).
func TestSwipe_MatchRepoError_Propagates(t *testing.T) {
	swiperID := uuid.New()
	targetID := uuid.New()

	wantErr := errors.New("db tx failed")
	enqueuer := &fakeOutboxEnqueuer{}
	repo := &fakeDiscoveryRepo{
		findReverseSwipe: func(_ context.Context, _, _ uuid.UUID, _ []string) (*Swipe, error) {
			return &Swipe{ID: uuid.New(), SwiperID: targetID, TargetID: swiperID, Action: "like"}, nil
		},
		createMatchWithOutbox: func(_ context.Context, _ *Match, _ uuid.UUID, _ OutboxEnqueuer, _, _ uuid.UUID) error {
			return wantErr
		},
	}

	svc := NewService(repo, &fakeUserRepository{}, nil, enqueuer, minimalConfig(), cachetest.NewFakeCache())
	_, err := svc.Swipe(context.Background(), swiperID, SwipeRequest{
		TargetID: targetID,
		Action:   "like",
	})

	require.Error(t, err)
	assert.True(t, errors.Is(err, wantErr) || err.Error() == wantErr.Error(),
		"CreateMatchWithOutbox error must propagate; got: %v", err)
	// The enqueuer was not called independently — the error came from inside
	// the repo's transaction closure.
	assert.Empty(t, enqueuer.calls, "Enqueue must not be called when repo fails")
}

// TestSwipe_QuotaExceeded verifies that when TryConsumeQuota returns
// (false, ..., nil), Swipe returns ErrQuotaExceeded.
func TestSwipe_QuotaExceeded(t *testing.T) {
	swiperID := uuid.New()
	targetID := uuid.New()

	repo := &fakeDiscoveryRepo{
		tryConsumeQuota: func(_ context.Context, _ uuid.UUID, _ bool) (bool, *DailyQuota, error) {
			return false, &DailyQuota{}, nil
		},
	}

	svc := NewService(repo, &fakeUserRepository{}, nil, nil, minimalConfig(), cachetest.NewFakeCache())
	_, err := svc.Swipe(context.Background(), swiperID, SwipeRequest{
		TargetID: targetID,
		Action:   "like",
	})

	require.Error(t, err)
	assert.ErrorIs(t, err, ErrQuotaExceeded)
}
