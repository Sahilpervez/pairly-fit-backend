package match

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// --- fakes -------------------------------------------------------------------

// fakeMatchRepo implements MatchRepository. Each method can be overridden
// via a function field; defaults return safe zero values.
type fakeMatchRepo struct {
	getMatches func(ctx context.Context, userID uuid.UUID) ([]MatchWithPreview, error)
	getMatch   func(ctx context.Context, matchID uuid.UUID) (*Match, error)
	unmatch    func(ctx context.Context, matchID uuid.UUID, by uuid.UUID) error
	unmatchTx  func(ctx context.Context, tx *gorm.DB, matchID uuid.UUID, by uuid.UUID) error
}

func (r *fakeMatchRepo) GetMatches(ctx context.Context, userID uuid.UUID) ([]MatchWithPreview, error) {
	if r.getMatches != nil {
		return r.getMatches(ctx, userID)
	}
	return []MatchWithPreview{}, nil
}

func (r *fakeMatchRepo) GetMatch(ctx context.Context, matchID uuid.UUID) (*Match, error) {
	if r.getMatch != nil {
		return r.getMatch(ctx, matchID)
	}
	return nil, nil
}

func (r *fakeMatchRepo) Unmatch(ctx context.Context, matchID uuid.UUID, by uuid.UUID) error {
	if r.unmatch != nil {
		return r.unmatch(ctx, matchID, by)
	}
	return nil
}

func (r *fakeMatchRepo) UnmatchTx(ctx context.Context, tx *gorm.DB, matchID uuid.UUID, by uuid.UUID) error {
	if r.unmatchTx != nil {
		return r.unmatchTx(ctx, tx, matchID, by)
	}
	return nil
}

// fakeOutboxEnqueuerMatch records Enqueue calls for the match package tests.
type fakeOutboxEnqueuerMatch struct {
	calls []matchEnqueueCall
	err   error
}

type matchEnqueueCall struct {
	eventType   string
	aggregateID uuid.UUID
	payload     any
}

func (e *fakeOutboxEnqueuerMatch) Enqueue(
	_ context.Context,
	_ *gorm.DB,
	eventType string,
	aggregateID uuid.UUID,
	payload any,
) error {
	e.calls = append(e.calls, matchEnqueueCall{
		eventType:   eventType,
		aggregateID: aggregateID,
		payload:     payload,
	})
	return e.err
}

// buildMatchWithUsers returns a Match whose UserAID and UserBID are set.
func buildMatchWithUsers(userAID, userBID uuid.UUID) *Match {
	return &Match{
		ID:        uuid.New(),
		UserAID:   userAID,
		UserBID:   userBID,
		CreatedAt: time.Now(),
	}
}

// --- tests -------------------------------------------------------------------

func TestListMatches_MapsConversationID(t *testing.T) {
	userID := uuid.New()
	otherUserID := uuid.New()
	conversationID := uuid.New()

	repo := &fakeMatchRepo{
		getMatches: func(_ context.Context, _ uuid.UUID) ([]MatchWithPreview, error) {
			return []MatchWithPreview{
				{
					Match: Match{
						ID:             uuid.New(),
						UserAID:        userID,
						UserBID:        otherUserID,
						ConversationID: &conversationID,
						CreatedAt:      time.Now(),
					},
					OtherUserID: otherUserID,
				},
				{
					Match: Match{
						ID:        uuid.New(),
						UserAID:   userID,
						UserBID:   uuid.New(),
						CreatedAt: time.Now(),
					},
				},
			}, nil
		},
	}

	svc := NewService(repo, nil, nil)
	got, err := svc.ListMatches(context.Background(), userID)
	require.NoError(t, err)
	require.Len(t, got, 2)

	require.NotNil(t, got[0].ConversationID)
	assert.Equal(t, conversationID, *got[0].ConversationID)
	assert.Nil(t, got[1].ConversationID)

	raw, err := json.Marshal(got[1])
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"conversation_id":null`)
}

// TestUnmatch_NilDBFallback_UsesLegacyPath verifies the spec-D5 nil-db guard:
// when s.db is nil (unit-test only — production always injects a real db), the
// service falls back to the legacy non-transactional repo.Unmatch and emits NO
// archive event, even when a conversation_id is set on the match. This is by
// design: without a transaction handle the service cannot atomically pair the
// match update with the outbox enqueue, so it skips the enqueue rather than
// risk a non-atomic write.
//
// NOTE: the transactional HAPPY PATH (a real *gorm.DB → Enqueue of
// conversation.archive with reason="unmatched") cannot be exercised in a unit
// test because s.db.Transaction(...) needs a live connection and the repo has no
// sqlite/sqlmock driver. That invariant is covered by the lead's live-Supabase
// smoke (spec §3 criterion 2). See the trace report "cannot verify" section.
func TestUnmatch_NilDBFallback_UsesLegacyPath(t *testing.T) {
	userID := uuid.New()
	convID := uuid.New()
	match := buildMatchWithUsers(userID, uuid.New())
	match.ConversationID = &convID

	var unmatchCalled bool
	enqueuer := &fakeOutboxEnqueuerMatch{}
	repo := &fakeMatchRepo{
		getMatch: func(_ context.Context, _ uuid.UUID) (*Match, error) {
			return match, nil
		},
		unmatch: func(_ context.Context, gotMatchID uuid.UUID, gotBy uuid.UUID) error {
			unmatchCalled = true
			assert.Equal(t, match.ID, gotMatchID, "legacy Unmatch must receive the match id")
			assert.Equal(t, userID, gotBy, "legacy Unmatch must receive the caller id")
			return nil
		},
	}

	svc := NewService(repo, enqueuer, nil) // nil db → legacy fallback
	err := svc.Unmatch(context.Background(), match.ID, userID)

	require.NoError(t, err)
	assert.True(t, unmatchCalled, "legacy repo.Unmatch must be called on the nil-db path")
	assert.Empty(t, enqueuer.calls,
		"nil-db fallback must NOT enqueue an archive event (no txn → no atomic outbox)")
}

// TestUnmatch_NoConversation_SkipsEnqueue verifies that when the match has no
// conversation_id (nil), Unmatch succeeds and Enqueue is NOT called. This
// handles legacy matches that pre-date B8 migration 000015.
func TestUnmatch_NoConversation_SkipsEnqueue(t *testing.T) {
	userID := uuid.New()
	match := buildMatchWithUsers(userID, uuid.New())
	// ConversationID is nil — pre-B8 legacy match

	enqueuer := &fakeOutboxEnqueuerMatch{}
	repo := &fakeMatchRepo{
		getMatch: func(_ context.Context, _ uuid.UUID) (*Match, error) {
			return match, nil
		},
	}

	svc := NewService(repo, enqueuer, nil)
	err := svc.Unmatch(context.Background(), match.ID, userID)

	require.NoError(t, err, "Unmatch must succeed when no conversation_id is set")
	assert.Empty(t, enqueuer.calls, "Enqueue must not be called when conversation_id is nil")
}

// TestUnmatch_NotFound_ReturnsError verifies that when GetMatch returns nil
// the service returns ErrMatchNotFound.
func TestUnmatch_NotFound_ReturnsError(t *testing.T) {
	repo := &fakeMatchRepo{
		getMatch: func(_ context.Context, _ uuid.UUID) (*Match, error) {
			return nil, nil // not found
		},
	}

	svc := NewService(repo, nil, nil)
	err := svc.Unmatch(context.Background(), uuid.New(), uuid.New())

	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrMatchNotFound),
		"must return ErrMatchNotFound; got: %v", err)
}

// TestUnmatch_NotAuthorized_ReturnsError verifies that when the caller is not
// a participant in the match, ErrNotAuthorized is returned.
func TestUnmatch_NotAuthorized_ReturnsError(t *testing.T) {
	match := buildMatchWithUsers(uuid.New(), uuid.New())

	repo := &fakeMatchRepo{
		getMatch: func(_ context.Context, _ uuid.UUID) (*Match, error) {
			return match, nil
		},
	}

	svc := NewService(repo, nil, nil)
	// caller is a stranger — not userAID or userBID
	err := svc.Unmatch(context.Background(), match.ID, uuid.New())

	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrNotAuthorized),
		"must return ErrNotAuthorized; got: %v", err)
}

// TestUnmatch_GetMatchError_Propagates verifies that a non-nil error from
// GetMatch (e.g. a DB outage) is returned as-is and short-circuits before any
// transaction or enqueue.
func TestUnmatch_GetMatchError_Propagates(t *testing.T) {
	wantErr := errors.New("db down")
	enqueuer := &fakeOutboxEnqueuerMatch{}
	repo := &fakeMatchRepo{
		getMatch: func(_ context.Context, _ uuid.UUID) (*Match, error) {
			return nil, wantErr
		},
	}

	svc := NewService(repo, enqueuer, nil)
	err := svc.Unmatch(context.Background(), uuid.New(), uuid.New())

	require.Error(t, err)
	assert.True(t, errors.Is(err, wantErr), "GetMatch error must propagate; got: %v", err)
	assert.Empty(t, enqueuer.calls, "must not enqueue when GetMatch errors")
}

// TestUnmatch_UnmatchTxError_Propagates verifies that an error from
// repo.Unmatch (non-transactional fallback when db is nil) is propagated.
func TestUnmatch_UnmatchTxError_Propagates(t *testing.T) {
	userID := uuid.New()
	match := buildMatchWithUsers(userID, uuid.New())

	wantErr := errors.New("db update failed")
	repo := &fakeMatchRepo{
		getMatch: func(_ context.Context, _ uuid.UUID) (*Match, error) {
			return match, nil
		},
		unmatch: func(_ context.Context, _ uuid.UUID, _ uuid.UUID) error {
			return wantErr
		},
	}

	svc := NewService(repo, nil, nil) // nil db → fallback path calls repo.Unmatch
	err := svc.Unmatch(context.Background(), match.ID, userID)

	require.Error(t, err)
	assert.True(t, errors.Is(err, wantErr) || err.Error() == wantErr.Error(),
		"repo.Unmatch error must propagate; got: %v", err)
}
