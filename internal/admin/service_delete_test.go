package admin

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// --- fakes -------------------------------------------------------------------

// fakeAdminRepo is a hand-written fake that implements AdminRepository.
// DeleteUser, BanUser, and UnbanUser are exercised in these tests; ListUsers/
// ListReports/ResolveReport panic so accidental calls surface immediately.
type fakeAdminRepo struct {
	// deleteUserErr controls what DeleteUser returns.
	deleteUserErr error
	// banUserErr / unbanUserErr control what BanUser / UnbanUser return.
	banUserErr   error
	unbanUserErr error

	// recorded captures the arguments of each DeleteUser call.
	recorded []deleteUserCall
	// bannedIDs / unbannedIDs record the userID argument of each BanUser /
	// UnbanUser call, in call order.
	bannedIDs   []uuid.UUID
	unbannedIDs []uuid.UUID
}

type deleteUserCall struct {
	adminID  uuid.UUID
	targetID uuid.UUID
	reason   string
	outbox   OutboxEnqueuer
}

func (r *fakeAdminRepo) DeleteUser(_ context.Context, adminID, targetID uuid.UUID, reason string, outbox OutboxEnqueuer) error {
	r.recorded = append(r.recorded, deleteUserCall{
		adminID:  adminID,
		targetID: targetID,
		reason:   reason,
		outbox:   outbox,
	})
	return r.deleteUserErr
}

func (r *fakeAdminRepo) ListUsers(_ context.Context, _ string, _, _ int) ([]UserListItem, int64, error) {
	panic("fakeAdminRepo.ListUsers called unexpectedly")
}
func (r *fakeAdminRepo) BanUser(_ context.Context, userID uuid.UUID) error {
	r.bannedIDs = append(r.bannedIDs, userID)
	return r.banUserErr
}
func (r *fakeAdminRepo) UnbanUser(_ context.Context, userID uuid.UUID) error {
	r.unbannedIDs = append(r.unbannedIDs, userID)
	return r.unbanUserErr
}
func (r *fakeAdminRepo) ListReports(_ context.Context, _ string, _, _ int) ([]ReportListItem, int64, error) {
	panic("fakeAdminRepo.ListReports called unexpectedly")
}
func (r *fakeAdminRepo) ResolveReport(_ context.Context, _ uuid.UUID, _ string) error {
	panic("fakeAdminRepo.ResolveReport called unexpectedly")
}

// fakeAdminAuthInvalidator records every Invalidate call for assertion.
type fakeAdminAuthInvalidator struct {
	calls []uuid.UUID
	err   error
}

func (f *fakeAdminAuthInvalidator) Invalidate(_ context.Context, userID uuid.UUID) error {
	f.calls = append(f.calls, userID)
	return f.err
}

// fakeAdminOutbox records Enqueue calls (used only to verify same-instance
// forwarding — no calls are expected in these unit tests because the actual
// Enqueue happens inside PGRepository.DeleteUser, not in Service.DeleteUser).
type fakeAdminOutbox struct {
	calls int
}

func (o *fakeAdminOutbox) Enqueue(_ context.Context, _ *gorm.DB, _ string, _ uuid.UUID, _ any) error {
	o.calls++
	return nil
}

// --- tests -------------------------------------------------------------------

// TestService_DeleteUser_HappyPath verifies that when the repository returns
// nil, the service returns nil.
func TestService_DeleteUser_HappyPath(t *testing.T) {
	repo := &fakeAdminRepo{}
	outbox := &fakeAdminOutbox{}
	svc := NewService(repo, outbox, nil)

	adminID := uuid.New()
	targetID := uuid.New()
	err := svc.DeleteUser(context.Background(), adminID, targetID, "policy violation")

	require.NoError(t, err)
	require.Len(t, repo.recorded, 1, "repo.DeleteUser must be called exactly once")
	assert.Equal(t, adminID, repo.recorded[0].adminID, "repo must receive the correct adminID")
	assert.Equal(t, targetID, repo.recorded[0].targetID, "repo must receive the correct targetID")
	assert.Equal(t, "policy violation", repo.recorded[0].reason, "repo must receive the correct reason")
}

// TestService_DeleteUser_PropagatesRepoError verifies that a repository error
// is returned to the caller unchanged.
func TestService_DeleteUser_PropagatesRepoError(t *testing.T) {
	repoErr := errors.New("deadlock detected")
	repo := &fakeAdminRepo{deleteUserErr: repoErr}
	outbox := &fakeAdminOutbox{}
	svc := NewService(repo, outbox, nil)

	err := svc.DeleteUser(context.Background(), uuid.New(), uuid.New(), "test")

	require.Error(t, err)
	assert.True(t, errors.Is(err, repoErr) || err.Error() == repoErr.Error(),
		"service must propagate the repo error; got: %v", err)
}

// TestService_DeleteUser_PassesEnqueuerToRepo verifies that Service.DeleteUser
// passes its outbox field to repo.DeleteUser. Per the B1 spec design, the
// repository is responsible for calling outbox.Enqueue inside its transaction;
// the service's unit-testable contract is simply that it forwards its own
// outbox instance correctly.
func TestService_DeleteUser_PassesEnqueuerToRepo(t *testing.T) {
	repo := &fakeAdminRepo{}
	outbox := &fakeAdminOutbox{}
	svc := NewService(repo, outbox, nil)

	err := svc.DeleteUser(context.Background(), uuid.New(), uuid.New(), "forwarding check")
	require.NoError(t, err)

	require.Len(t, repo.recorded, 1)
	assert.Same(t, outbox, repo.recorded[0].outbox,
		"service must pass its own outbox to repo.DeleteUser")
}

// --- A2 invalidator tests ----------------------------------------------------

func TestService_BanUser_InvalidatesAuthStatus(t *testing.T) {
	repo := &fakeAdminRepo{}
	invalidator := &fakeAdminAuthInvalidator{}
	svc := NewService(repo, &fakeAdminOutbox{}, invalidator)

	userID := uuid.New()
	err := svc.BanUser(context.Background(), userID)

	require.NoError(t, err)
	require.Len(t, invalidator.calls, 1)
	assert.Equal(t, userID, invalidator.calls[0])
}

func TestService_BanUser_RepoError_DoesNotInvalidate(t *testing.T) {
	repo := &fakeAdminRepo{banUserErr: errors.New("db error")}
	invalidator := &fakeAdminAuthInvalidator{}
	svc := NewService(repo, &fakeAdminOutbox{}, invalidator)

	err := svc.BanUser(context.Background(), uuid.New())

	require.Error(t, err)
	assert.Empty(t, invalidator.calls)
}

func TestService_UnbanUser_InvalidatesAuthStatus(t *testing.T) {
	repo := &fakeAdminRepo{}
	invalidator := &fakeAdminAuthInvalidator{}
	svc := NewService(repo, &fakeAdminOutbox{}, invalidator)

	userID := uuid.New()
	err := svc.UnbanUser(context.Background(), userID)

	require.NoError(t, err)
	require.Len(t, invalidator.calls, 1)
	assert.Equal(t, userID, invalidator.calls[0])
}

func TestService_UnbanUser_RepoError_DoesNotInvalidate(t *testing.T) {
	repo := &fakeAdminRepo{unbanUserErr: errors.New("db error")}
	invalidator := &fakeAdminAuthInvalidator{}
	svc := NewService(repo, &fakeAdminOutbox{}, invalidator)

	err := svc.UnbanUser(context.Background(), uuid.New())

	require.Error(t, err)
	assert.Empty(t, invalidator.calls)
}

func TestService_DeleteUser_InvalidatesAuthStatus(t *testing.T) {
	repo := &fakeAdminRepo{}
	invalidator := &fakeAdminAuthInvalidator{}
	svc := NewService(repo, &fakeAdminOutbox{}, invalidator)

	adminID := uuid.New()
	targetID := uuid.New()
	err := svc.DeleteUser(context.Background(), adminID, targetID, "policy violation")

	require.NoError(t, err)
	require.Len(t, invalidator.calls, 1)
	assert.Equal(t, targetID, invalidator.calls[0])
}

func TestService_DeleteUser_RepoError_DoesNotInvalidate(t *testing.T) {
	repo := &fakeAdminRepo{deleteUserErr: errors.New("deadlock detected")}
	invalidator := &fakeAdminAuthInvalidator{}
	svc := NewService(repo, &fakeAdminOutbox{}, invalidator)

	err := svc.DeleteUser(context.Background(), uuid.New(), uuid.New(), "test")

	require.Error(t, err)
	assert.Empty(t, invalidator.calls)
}
