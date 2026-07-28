package user

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/platform/cache/cachetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// --- fakes -------------------------------------------------------------------

// fakeDeleteRepo is a minimal hand-written fake that only implements the
// UserRepository methods exercised by DeleteAccount. Methods not under test
// panic to make accidental calls visible.
type fakeDeleteRepo struct {
	// deleteAccountErr controls what DeleteAccount returns.
	deleteAccountErr error

	// recorded captures arguments from each DeleteAccount call.
	recorded []deleteAccountCall
}

type deleteAccountCall struct {
	userID uuid.UUID
	outbox OutboxEnqueuer
}

func (r *fakeDeleteRepo) DeleteAccount(_ context.Context, userID uuid.UUID, outbox OutboxEnqueuer) error {
	r.recorded = append(r.recorded, deleteAccountCall{userID: userID, outbox: outbox})
	return r.deleteAccountErr
}

// Stub out every other UserRepository method — they must not be called by
// DeleteAccount. Each one panics so an accidental call surfaces clearly.

func (r *fakeDeleteRepo) GetProfile(_ context.Context, _ uuid.UUID) (*Profile, error) {
	panic("fakeDeleteRepo.GetProfile called unexpectedly")
}
func (r *fakeDeleteRepo) UpsertProfile(_ context.Context, _ *Profile) error {
	panic("fakeDeleteRepo.UpsertProfile called unexpectedly")
}
func (r *fakeDeleteRepo) SetLocation(_ context.Context, _ uuid.UUID, _, _ float64, _ string) error {
	panic("fakeDeleteRepo.SetLocation called unexpectedly")
}
func (r *fakeDeleteRepo) SetWomenOnlyMode(_ context.Context, _ uuid.UUID, _ bool) error {
	panic("fakeDeleteRepo.SetWomenOnlyMode called unexpectedly")
}
func (r *fakeDeleteRepo) GetVerifiedGender(_ context.Context, _ uuid.UUID) (string, error) {
	panic("fakeDeleteRepo.GetVerifiedGender called unexpectedly")
}
func (r *fakeDeleteRepo) GetPhotos(_ context.Context, _ uuid.UUID) ([]Photo, error) {
	panic("fakeDeleteRepo.GetPhotos called unexpectedly")
}
func (r *fakeDeleteRepo) AddPhoto(_ context.Context, _ *Photo) error {
	panic("fakeDeleteRepo.AddPhoto called unexpectedly")
}
func (r *fakeDeleteRepo) DeletePhoto(_ context.Context, _, _ uuid.UUID) error {
	panic("fakeDeleteRepo.DeletePhoto called unexpectedly")
}
func (r *fakeDeleteRepo) ReorderPhotos(_ context.Context, _ uuid.UUID, _ map[uuid.UUID]int) error {
	panic("fakeDeleteRepo.ReorderPhotos called unexpectedly")
}
func (r *fakeDeleteRepo) SetInterests(_ context.Context, _ uuid.UUID, _ []uuid.UUID) error {
	panic("fakeDeleteRepo.SetInterests called unexpectedly")
}
func (r *fakeDeleteRepo) GetInterests(_ context.Context, _ uuid.UUID) ([]string, error) {
	panic("fakeDeleteRepo.GetInterests called unexpectedly")
}
func (r *fakeDeleteRepo) SetWorkoutTimings(_ context.Context, _ uuid.UUID, _ []string) error {
	panic("fakeDeleteRepo.SetWorkoutTimings called unexpectedly")
}
func (r *fakeDeleteRepo) GetWorkoutTimings(_ context.Context, _ uuid.UUID) ([]string, error) {
	panic("fakeDeleteRepo.GetWorkoutTimings called unexpectedly")
}
func (r *fakeDeleteRepo) SetFitnessGoals(_ context.Context, _ uuid.UUID, _ []string) error {
	panic("fakeDeleteRepo.SetFitnessGoals called unexpectedly")
}
func (r *fakeDeleteRepo) GetFitnessGoals(_ context.Context, _ uuid.UUID) ([]string, error) {
	panic("fakeDeleteRepo.GetFitnessGoals called unexpectedly")
}
func (r *fakeDeleteRepo) CompleteOnboarding(_ context.Context, _ uuid.UUID) error {
	panic("fakeDeleteRepo.CompleteOnboarding called unexpectedly")
}
func (r *fakeDeleteRepo) GetPublicProfile(_ context.Context, _, _ uuid.UUID) (*PublicProfileResponse, error) {
	panic("fakeDeleteRepo.GetPublicProfile called unexpectedly")
}
func (r *fakeDeleteRepo) GetInterestsAll(_ context.Context) ([]Interest, error) {
	panic("fakeDeleteRepo.GetInterestsAll called unexpectedly")
}

// fakeOutbox records every Enqueue call for assertion.
type fakeOutbox struct {
	calls []enqueueCall
}

type enqueueCall struct {
	eventType   string
	aggregateID uuid.UUID
	payload     any
}

func (o *fakeOutbox) Enqueue(_ context.Context, _ *gorm.DB, eventType string, aggregateID uuid.UUID, payload any) error {
	o.calls = append(o.calls, enqueueCall{
		eventType:   eventType,
		aggregateID: aggregateID,
		payload:     payload,
	})
	return nil
}

// fakeAuthInvalidator records every Invalidate call for assertion.
type fakeAuthInvalidator struct {
	calls []uuid.UUID
	err   error
}

func (f *fakeAuthInvalidator) Invalidate(_ context.Context, userID uuid.UUID) error {
	f.calls = append(f.calls, userID)
	return f.err
}

// --- tests -------------------------------------------------------------------

// TestService_DeleteAccount_HappyPath verifies that when the repository
// returns nil, the service returns nil and the repo was called exactly once
// with the correct userID.
func TestService_DeleteAccount_HappyPath(t *testing.T) {
	repo := &fakeDeleteRepo{}
	outbox := &fakeOutbox{}
	fc := cachetest.NewFakeCache()
	svc := &Service{repo: repo, outbox: outbox, cache: fc}

	userID := uuid.New()
	err := svc.DeleteAccount(context.Background(), userID)

	require.NoError(t, err)
	require.Len(t, repo.recorded, 1, "repo.DeleteAccount must be called exactly once")
	assert.Equal(t, userID, repo.recorded[0].userID, "repo must receive the correct userID")
	assert.Contains(t, fc.Dels, profileKey(userID),
		"a successful soft-delete must invalidate the cached profile")
}

// TestService_DeleteAccount_PropagatesRepoError verifies that a repository
// error is returned to the caller unchanged.
func TestService_DeleteAccount_PropagatesRepoError(t *testing.T) {
	repoErr := errors.New("db connection lost")
	repo := &fakeDeleteRepo{deleteAccountErr: repoErr}
	outbox := &fakeOutbox{}
	fc := cachetest.NewFakeCache()
	svc := &Service{repo: repo, outbox: outbox, cache: fc}

	err := svc.DeleteAccount(context.Background(), uuid.New())

	require.Error(t, err)
	assert.True(t, errors.Is(err, repoErr) || err.Error() == repoErr.Error(),
		"service must propagate the repo error; got: %v", err)
	assert.Empty(t, fc.Dels,
		"on repo error the cache must NOT be invalidated (Del fires only after a successful write)")
}

// TestService_DeleteAccount_EnqueuesUserDelete verifies that the service
// passes its outbox field to repo.DeleteAccount, ensuring the call site is
// wired. The repo fake captures which OutboxEnqueuer it received and we
// confirm it is the same instance the service holds.
//
// Note: the actual Enqueue call (event_type="user.delete", payload) happens
// inside PGRepository.DeleteAccount, which is integration-level (needs a
// real Postgres). The unit boundary here is that Service forwards its outbox
// to the repo — exercising the full enqueue path is the docker smoke's job.
func TestService_DeleteAccount_EnqueuesUserDelete(t *testing.T) {
	repo := &fakeDeleteRepo{}
	outbox := &fakeOutbox{}
	svc := &Service{repo: repo, outbox: outbox, cache: cachetest.NewFakeCache()}

	userID := uuid.New()
	err := svc.DeleteAccount(context.Background(), userID)
	require.NoError(t, err)

	require.Len(t, repo.recorded, 1)
	assert.Same(t, outbox, repo.recorded[0].outbox,
		"service must pass its own outbox to repo.DeleteAccount")
}

// --- A2 invalidator tests ----------------------------------------------------

// TestService_DeleteAccount_InvalidatesAuthStatus verifies that a successful
// DeleteAccount invalidates the cached auth-status entry for the deleted user.
func TestService_DeleteAccount_InvalidatesAuthStatus(t *testing.T) {
	repo := &fakeDeleteRepo{}
	outbox := &fakeOutbox{}
	fc := cachetest.NewFakeCache()
	invalidator := &fakeAuthInvalidator{}
	svc := &Service{repo: repo, outbox: outbox, cache: fc, authInvalidator: invalidator}

	userID := uuid.New()
	err := svc.DeleteAccount(context.Background(), userID)

	require.NoError(t, err)
	require.Len(t, invalidator.calls, 1)
	assert.Equal(t, userID, invalidator.calls[0])
}

// TestService_DeleteAccount_RepoError_DoesNotInvalidate verifies that a
// repository error skips the auth-status invalidation entirely (mirrors the
// existing cache-not-touched-on-error test).
func TestService_DeleteAccount_RepoError_DoesNotInvalidate(t *testing.T) {
	repoErr := errors.New("db connection lost")
	repo := &fakeDeleteRepo{deleteAccountErr: repoErr}
	outbox := &fakeOutbox{}
	fc := cachetest.NewFakeCache()
	invalidator := &fakeAuthInvalidator{}
	svc := &Service{repo: repo, outbox: outbox, cache: fc, authInvalidator: invalidator}

	err := svc.DeleteAccount(context.Background(), uuid.New())

	require.Error(t, err)
	assert.Empty(t, invalidator.calls)
}

// TestService_DeleteAccount_NilInvalidator_NoPanic proves the D7 nil-guard:
// a nil authInvalidator must not panic DeleteAccount.
func TestService_DeleteAccount_NilInvalidator_NoPanic(t *testing.T) {
	repo := &fakeDeleteRepo{}
	outbox := &fakeOutbox{}
	fc := cachetest.NewFakeCache()
	svc := &Service{repo: repo, outbox: outbox, cache: fc, authInvalidator: nil}

	assert.NotPanics(t, func() {
		err := svc.DeleteAccount(context.Background(), uuid.New())
		require.NoError(t, err)
	})
}

// --- A3 catalog invalidator tests --------------------------------------------

// fakeCatalogInvalidator records every InvalidateCatalogs call for assertion.
type fakeCatalogInvalidator struct {
	calls int
	err   error
}

func (f *fakeCatalogInvalidator) InvalidateCatalogs(_ context.Context) error {
	f.calls++
	return f.err
}

// TestService_DeleteAccount_InvalidatesCatalogs verifies that a successful
// DeleteAccount fans out to the marketplace catalog-cache invalidator, so a
// deleted coach/nutritionist stops being served by GET /coaches and
// GET /nutritionists within one request rather than after CatalogTTL.
func TestService_DeleteAccount_InvalidatesCatalogs(t *testing.T) {
	repo := &fakeDeleteRepo{}
	outbox := &fakeOutbox{}
	fc := cachetest.NewFakeCache()
	catInv := &fakeCatalogInvalidator{}
	svc := &Service{repo: repo, outbox: outbox, cache: fc}
	svc.SetCatalogInvalidator(catInv)

	err := svc.DeleteAccount(context.Background(), uuid.New())

	require.NoError(t, err)
	assert.Equal(t, 1, catInv.calls,
		"a successful soft-delete must invalidate the catalog list caches")
}

// TestService_DeleteAccount_RepoError_DoesNotInvalidateCatalogs verifies the
// catalog invalidation is skipped when the delete write itself failed.
func TestService_DeleteAccount_RepoError_DoesNotInvalidateCatalogs(t *testing.T) {
	repo := &fakeDeleteRepo{deleteAccountErr: errors.New("db connection lost")}
	outbox := &fakeOutbox{}
	catInv := &fakeCatalogInvalidator{}
	svc := &Service{repo: repo, outbox: outbox, cache: cachetest.NewFakeCache()}
	svc.SetCatalogInvalidator(catInv)

	err := svc.DeleteAccount(context.Background(), uuid.New())

	require.Error(t, err)
	assert.Zero(t, catInv.calls, "on repo error the catalog caches must NOT be invalidated")
}

// TestService_DeleteAccount_NilCatalogInvalidator_NoPanic proves the nil-guard:
// an unset catalog invalidator must not panic DeleteAccount.
func TestService_DeleteAccount_NilCatalogInvalidator_NoPanic(t *testing.T) {
	repo := &fakeDeleteRepo{}
	outbox := &fakeOutbox{}
	svc := &Service{repo: repo, outbox: outbox, cache: cachetest.NewFakeCache()}

	assert.NotPanics(t, func() {
		require.NoError(t, svc.DeleteAccount(context.Background(), uuid.New()))
	})
}
