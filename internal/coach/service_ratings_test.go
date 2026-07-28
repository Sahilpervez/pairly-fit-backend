package coach

import (
	"context"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/platform/cache/cachetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fixedCoachRepo returns a single profile with a fixed UserID and configurable
// certifications JSON, so tests can assert ratings merge and is_certified.
type fixedCoachRepo struct {
	userID uuid.UUID
	certs  *string
}

func (r *fixedCoachRepo) ListCoaches(_ context.Context, _, _ string, _ *int, _, _ int) ([]CoachProfileWithUser, error) {
	return []CoachProfileWithUser{
		{CoachProfile: CoachProfile{UserID: r.userID, IsActive: true, Certifications: r.certs}},
	}, nil
}

func (r *fixedCoachRepo) GetProfile(_ context.Context, _ uuid.UUID) (*CoachProfile, error) {
	return &CoachProfile{UserID: r.userID, IsActive: true, Certifications: r.certs}, nil
}

func (r *fixedCoachRepo) UpsertProfile(_ context.Context, _ *CoachProfile) error       { return nil }
func (r *fixedCoachRepo) SetAvailability(_ context.Context, _ uuid.UUID, _ []CoachAvailability) error {
	return nil
}
func (r *fixedCoachRepo) GetAvailability(_ context.Context, _ uuid.UUID) ([]CoachAvailability, error) {
	return []CoachAvailability{}, nil
}

func newRatingsSvc(repo Repository, rs RatingSource) *Service {
	return NewService(repo, &stubCoachUserRepo{}, rs, slog.Default(), cachetest.NewFakeCache(), 5*time.Minute, noopPackageRepo{})
}

func certsJSON(t *testing.T, certs []Cert) *string {
	t.Helper()
	b, err := json.Marshal(certs)
	require.NoError(t, err)
	s := string(b)
	return &s
}

// TestListCoaches_RatingsMerged verifies aggregate ratings are attached to the
// matching coach row.
func TestListCoaches_RatingsMerged(t *testing.T) {
	id := uuid.New()
	repo := &fixedCoachRepo{userID: id}
	rs := &stubRatingSource{ratings: map[uuid.UUID]RatingAgg{id: {Avg: 4.5, Count: 3}}}
	svc := newRatingsSvc(repo, rs)

	res, err := svc.ListCoaches(context.Background(), "", "", nil, 20, 0)
	require.NoError(t, err)
	require.Len(t, res, 1)
	require.NotNil(t, res[0].RatingAvg)
	assert.Equal(t, 4.5, *res[0].RatingAvg)
	require.NotNil(t, res[0].RatingCount)
	assert.Equal(t, 3, *res[0].RatingCount)
}

// TestListCoaches_NoRating omits the fields when the coach is absent from the map.
func TestListCoaches_NoRating(t *testing.T) {
	id := uuid.New()
	repo := &fixedCoachRepo{userID: id}
	svc := newRatingsSvc(repo, &stubRatingSource{ratings: map[uuid.UUID]RatingAgg{}})

	res, err := svc.ListCoaches(context.Background(), "", "", nil, 20, 0)
	require.NoError(t, err)
	require.Len(t, res, 1)
	assert.Nil(t, res[0].RatingAvg)
	assert.Nil(t, res[0].RatingCount)
}

// TestListCoaches_RatingsFailOpen verifies a RatingSource error does not fail the
// list — rows render without rating fields.
func TestListCoaches_RatingsFailOpen(t *testing.T) {
	id := uuid.New()
	repo := &fixedCoachRepo{userID: id}
	svc := newRatingsSvc(repo, &stubRatingSource{err: assertErr{}})

	res, err := svc.ListCoaches(context.Background(), "", "", nil, 20, 0)
	require.NoError(t, err)
	require.Len(t, res, 1)
	assert.Nil(t, res[0].RatingAvg)
}

type assertErr struct{}

func (assertErr) Error() string { return "boom" }

// TestListCoaches_IsCertified covers null/empty/non-empty certifications.
func TestListCoaches_IsCertified(t *testing.T) {
	cases := []struct {
		name  string
		certs *string
		want  bool
	}{
		{"nil", nil, false},
		{"empty", certsJSON(t, []Cert{}), false},
		{"one", certsJSON(t, []Cert{{Name: "NASM"}}), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			id := uuid.New()
			repo := &fixedCoachRepo{userID: id, certs: tc.certs}
			svc := newRatingsSvc(repo, &stubRatingSource{})
			res, err := svc.ListCoaches(context.Background(), "", "", nil, 20, 0)
			require.NoError(t, err)
			require.Len(t, res, 1)
			assert.Equal(t, tc.want, res[0].IsCertified)
		})
	}
}

// TestGetProfile_RatingsMerged verifies detail also carries ratings.
func TestGetProfile_RatingsMerged(t *testing.T) {
	id := uuid.New()
	repo := &fixedCoachRepo{userID: id}
	rs := &stubRatingSource{ratings: map[uuid.UUID]RatingAgg{id: {Avg: 5.0, Count: 1}}}
	svc := newRatingsSvc(repo, rs)

	resp, err := svc.GetProfile(context.Background(), id)
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.NotNil(t, resp.RatingAvg)
	assert.Equal(t, 5.0, *resp.RatingAvg)
	require.NotNil(t, resp.RatingCount)
	assert.Equal(t, 1, *resp.RatingCount)
}
