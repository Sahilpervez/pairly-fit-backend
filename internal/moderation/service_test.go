package moderation

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeModerationRepo implements ModerationRepository with overridable function
// fields, matching the house style (see internal/booking/service_test.go).
type fakeModerationRepo struct {
	createReportFn func(ctx context.Context, r *Report) error
	blockFn        func(ctx context.Context, blockerID, blockedID uuid.UUID) error
	unblockFn      func(ctx context.Context, blockerID, blockedID uuid.UUID) error
	getBlocksFn    func(ctx context.Context, userID uuid.UUID) ([]uuid.UUID, error)
	removeMatchsFn func(ctx context.Context, userA, userB uuid.UUID) error

	removeMatchesCalls int
}

func (r *fakeModerationRepo) CreateReport(ctx context.Context, rep *Report) error {
	if r.createReportFn != nil {
		return r.createReportFn(ctx, rep)
	}
	return nil
}

func (r *fakeModerationRepo) IsBlocked(_ context.Context, _, _ uuid.UUID) (bool, error) {
	return false, nil
}

func (r *fakeModerationRepo) Block(ctx context.Context, blockerID, blockedID uuid.UUID) error {
	if r.blockFn != nil {
		return r.blockFn(ctx, blockerID, blockedID)
	}
	return nil
}

func (r *fakeModerationRepo) Unblock(ctx context.Context, blockerID, blockedID uuid.UUID) error {
	if r.unblockFn != nil {
		return r.unblockFn(ctx, blockerID, blockedID)
	}
	return nil
}

func (r *fakeModerationRepo) GetBlocks(ctx context.Context, userID uuid.UUID) ([]uuid.UUID, error) {
	if r.getBlocksFn != nil {
		return r.getBlocksFn(ctx, userID)
	}
	return nil, nil
}

func (r *fakeModerationRepo) RemoveMatchesBetween(ctx context.Context, userA, userB uuid.UUID) error {
	r.removeMatchesCalls++
	if r.removeMatchsFn != nil {
		return r.removeMatchsFn(ctx, userA, userB)
	}
	return nil
}

var _ ModerationRepository = (*fakeModerationRepo)(nil)

func TestReportUser_PersistsOpenReport(t *testing.T) {
	reporterID, targetID := uuid.New(), uuid.New()
	details := "sent abusive messages"

	var got *Report
	repo := &fakeModerationRepo{createReportFn: func(_ context.Context, r *Report) error {
		got = r
		return nil
	}}
	svc := NewService(repo)

	require.NoError(t, svc.ReportUser(context.Background(), reporterID, targetID, "harassment", &details))
	require.NotNil(t, got)
	assert.Equal(t, reporterID, got.ReporterID)
	assert.Equal(t, targetID, got.TargetUserID)
	assert.Equal(t, "harassment", got.Reason)
	assert.Equal(t, "open", got.Status, "a new report must land in the moderation queue as open")
	assert.NotEqual(t, uuid.Nil, got.ID)
}

func TestReportUser_RepoErrorIsWrapped(t *testing.T) {
	sentinel := errors.New("db down")
	repo := &fakeModerationRepo{createReportFn: func(_ context.Context, _ *Report) error { return sentinel }}
	svc := NewService(repo)

	err := svc.ReportUser(context.Background(), uuid.New(), uuid.New(), "spam", nil)
	require.ErrorIs(t, err, sentinel)
}

// TestBlockUser_AlsoRemovesMatches pins the reason BlockUser is two calls and
// not one: blocking someone you are matched with must also drop the match, or
// the pair keeps a live conversation.
func TestBlockUser_AlsoRemovesMatches(t *testing.T) {
	blockerID, blockedID := uuid.New(), uuid.New()

	var blockedPair, matchPair [2]uuid.UUID
	repo := &fakeModerationRepo{
		blockFn: func(_ context.Context, a, b uuid.UUID) error {
			blockedPair = [2]uuid.UUID{a, b}
			return nil
		},
		removeMatchsFn: func(_ context.Context, a, b uuid.UUID) error {
			matchPair = [2]uuid.UUID{a, b}
			return nil
		},
	}
	svc := NewService(repo)

	require.NoError(t, svc.BlockUser(context.Background(), blockerID, blockedID))
	assert.Equal(t, [2]uuid.UUID{blockerID, blockedID}, blockedPair)
	assert.Equal(t, [2]uuid.UUID{blockerID, blockedID}, matchPair)
	assert.Equal(t, 1, repo.removeMatchesCalls)
}

// TestBlockUser_BlockFailureSkipsMatchRemoval: if the block itself did not
// land, tearing down the match would destroy data for a block that does not
// exist.
func TestBlockUser_BlockFailureSkipsMatchRemoval(t *testing.T) {
	sentinel := errors.New("block insert failed")
	repo := &fakeModerationRepo{
		blockFn: func(_ context.Context, _, _ uuid.UUID) error { return sentinel },
	}
	svc := NewService(repo)

	err := svc.BlockUser(context.Background(), uuid.New(), uuid.New())
	require.ErrorIs(t, err, sentinel)
	assert.Zero(t, repo.removeMatchesCalls, "matches must survive a failed block")
}

func TestUnblockUser_Delegates(t *testing.T) {
	blockerID, blockedID := uuid.New(), uuid.New()
	called := false
	repo := &fakeModerationRepo{unblockFn: func(_ context.Context, a, b uuid.UUID) error {
		called = true
		assert.Equal(t, blockerID, a)
		assert.Equal(t, blockedID, b)
		return nil
	}}
	svc := NewService(repo)

	require.NoError(t, svc.UnblockUser(context.Background(), blockerID, blockedID))
	assert.True(t, called)
}

func TestGetBlocks_ReturnsRepoResult(t *testing.T) {
	want := []uuid.UUID{uuid.New(), uuid.New()}
	repo := &fakeModerationRepo{getBlocksFn: func(_ context.Context, _ uuid.UUID) ([]uuid.UUID, error) {
		return want, nil
	}}
	svc := NewService(repo)

	got, err := svc.GetBlocks(context.Background(), uuid.New())
	require.NoError(t, err)
	assert.Equal(t, want, got)
}
