package user

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/platform/cache/cachetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeUserRepository struct {
	profile                *Profile
	photos                 []Photo
	interests              []string
	timings                []string
	goals                  []string
	interestRows           []Interest
	public                 *PublicProfileResponse
	verifiedGender         string
	getVerifiedGenderCalls int
	setWomenOnlyCalls      int
	lastWomenOnlyEnabled   bool
}

func (r *fakeUserRepository) GetProfile(_ context.Context, userID uuid.UUID) (*Profile, error) {
	if r.profile != nil {
		return r.profile, nil
	}
	return &Profile{UserID: userID, FitnessLevel: "beginner"}, nil
}

func (r *fakeUserRepository) UpsertProfile(_ context.Context, _ *Profile) error {
	return nil
}

func (r *fakeUserRepository) SetLocation(_ context.Context, _ uuid.UUID, _, _ float64, _ string) error {
	return nil
}

func (r *fakeUserRepository) SetWomenOnlyMode(_ context.Context, _ uuid.UUID, enabled bool) error {
	r.setWomenOnlyCalls++
	r.lastWomenOnlyEnabled = enabled
	return nil
}

func (r *fakeUserRepository) GetVerifiedGender(_ context.Context, _ uuid.UUID) (string, error) {
	r.getVerifiedGenderCalls++
	return r.verifiedGender, nil
}

func (r *fakeUserRepository) GetPhotos(_ context.Context, _ uuid.UUID) ([]Photo, error) {
	return r.photos, nil
}

func (r *fakeUserRepository) AddPhoto(_ context.Context, _ *Photo) error {
	return nil
}

func (r *fakeUserRepository) DeletePhoto(_ context.Context, _, _ uuid.UUID) error {
	return nil
}

func (r *fakeUserRepository) ReorderPhotos(_ context.Context, _ uuid.UUID, _ map[uuid.UUID]int) error {
	return nil
}

func (r *fakeUserRepository) SetInterests(_ context.Context, _ uuid.UUID, _ []uuid.UUID) error {
	return nil
}

func (r *fakeUserRepository) GetInterests(_ context.Context, _ uuid.UUID) ([]string, error) {
	return r.interests, nil
}

func (r *fakeUserRepository) SetWorkoutTimings(_ context.Context, _ uuid.UUID, _ []string) error {
	return nil
}

func (r *fakeUserRepository) GetWorkoutTimings(_ context.Context, _ uuid.UUID) ([]string, error) {
	return r.timings, nil
}

func (r *fakeUserRepository) SetFitnessGoals(_ context.Context, _ uuid.UUID, _ []string) error {
	return nil
}

func (r *fakeUserRepository) GetFitnessGoals(_ context.Context, _ uuid.UUID) ([]string, error) {
	return r.goals, nil
}

func (r *fakeUserRepository) CompleteOnboarding(_ context.Context, _ uuid.UUID) error {
	return nil
}

func (r *fakeUserRepository) GetPublicProfile(_ context.Context, _, _ uuid.UUID) (*PublicProfileResponse, error) {
	if r.public != nil {
		return r.public, nil
	}
	return &PublicProfileResponse{}, nil
}

func (r *fakeUserRepository) GetInterestsAll(_ context.Context) ([]Interest, error) {
	return r.interestRows, nil
}

func (r *fakeUserRepository) DeleteAccount(_ context.Context, _ uuid.UUID, _ OutboxEnqueuer) error {
	return nil
}

var _ UserRepository = (*fakeUserRepository)(nil)

func TestService_GetInterestsAll_MapsToInterestResponse(t *testing.T) {
	interestA := uuid.New()
	interestB := uuid.New()

	tests := []struct {
		name      string
		interests []Interest
		want      []InterestResponse
	}{
		{
			name: "maps rows in repository order",
			interests: []Interest{
				{ID: interestA, Slug: "gym", Label: "Gym", Category: "sport"},
				{ID: interestB, Slug: "yoga", Label: "Yoga", Category: "wellness"},
			},
			want: []InterestResponse{
				{ID: interestA, Slug: "gym", Label: "Gym", Category: "sport"},
				{ID: interestB, Slug: "yoga", Label: "Yoga", Category: "wellness"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := NewService(
				&fakeUserRepository{interestRows: tt.interests},
				nil,
				minimalUserConfig(),
				&stubOutbox{},
				cachetest.NewFakeCache(),
				nil)

			got, err := svc.GetInterestsAll(context.Background())
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)

			raw, err := json.Marshal(got[0])
			require.NoError(t, err)
			var keys map[string]any
			require.NoError(t, json.Unmarshal(raw, &keys))
			assert.Contains(t, keys, "id")
			assert.Contains(t, keys, "slug")
			assert.Contains(t, keys, "label")
			assert.Contains(t, keys, "category")
			assert.NotContains(t, keys, "ID")
			assert.NotContains(t, keys, "Slug")
		})
	}
}

func TestService_GetProfile_PhotosIncludeIDURLAndPosition(t *testing.T) {
	photoA := uuid.New()
	photoB := uuid.New()
	userID := uuid.New()

	tests := []struct {
		name   string
		photos []Photo
		want   []PhotoResponse
	}{
		{
			name: "maps photos in repository order",
			photos: []Photo{
				{ID: photoA, UserID: userID, URL: "https://cdn.example.com/0.jpg", Position: 0},
				{ID: photoB, UserID: userID, URL: "https://cdn.example.com/1.jpg", Position: 1},
			},
			want: []PhotoResponse{
				{ID: photoA, URL: "https://cdn.example.com/0.jpg", Position: 0},
				{ID: photoB, URL: "https://cdn.example.com/1.jpg", Position: 1},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := NewService(
				&fakeUserRepository{photos: tt.photos},
				nil,
				minimalUserConfig(),
				&stubOutbox{},
				cachetest.NewFakeCache(),
				nil)

			got, err := svc.GetProfile(context.Background(), userID, "verified")
			require.NoError(t, err)
			assert.Equal(t, tt.want, got.Photos)
		})
	}
}

func TestProfileKey_UsesV2(t *testing.T) {
	assert.Contains(t, profileKey(uuid.New()), ":v2")
}

func TestService_PresignPhotoUpload_KeyShape(t *testing.T) {
	userID := uuid.New()

	tests := []struct {
		name        string
		contentType string
		wantExt     string
	}{
		{
			name:        "jpeg",
			contentType: "image/jpeg",
			wantExt:     "jpg",
		},
		{
			name:        "png",
			contentType: "image/png",
			wantExt:     "png",
		},
		{
			name:        "webp",
			contentType: "image/webp",
			wantExt:     "webp",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &fakeBlobStore{}
			svc := NewService(
				&fakeUserRepository{},
				store,
				minimalUserConfig(),
				&stubOutbox{},
				cachetest.NewFakeCache(),
				nil)

			got, err := svc.PresignPhotoUpload(context.Background(), userID, tt.contentType)
			require.NoError(t, err)
			require.NotNil(t, got)

			assert.Equal(t, "https://upload.example.com/"+got.Key, got.UploadURL)
			assert.Equal(t, "https://cdn.example.com/"+got.Key, got.PublicURL)
			assert.Equal(t, 3600, got.ExpiresIn)
			assert.Equal(t, got.Key, store.lastKey)
			assert.Equal(t, tt.contentType, store.lastContentType)
			assert.Equal(t, time.Hour, store.lastTTL)

			segments := strings.Split(got.Key, "/")
			require.Len(t, segments, 3)
			assert.Equal(t, "profile-photos", segments[0])
			assert.Equal(t, userID.String(), segments[1])
			assert.True(t, strings.HasSuffix(segments[2], "."+tt.wantExt))

			photoID := strings.TrimSuffix(segments[2], "."+tt.wantExt)
			_, parseErr := uuid.Parse(photoID)
			assert.NoError(t, parseErr)
		})
	}
}

func TestService_PresignPhotoUpload_StorageError(t *testing.T) {
	presignErr := errors.New("storage unavailable")
	svc := NewService(
		&fakeUserRepository{},
		&fakeBlobStore{uploadErr: presignErr},
		minimalUserConfig(),
		&stubOutbox{},
		cachetest.NewFakeCache(),
		nil)

	got, err := svc.PresignPhotoUpload(context.Background(), uuid.New(), "image/jpeg")
	assert.Nil(t, got)
	require.Error(t, err)
	assert.True(t, errors.Is(err, presignErr))
	assert.Contains(t, err.Error(), "presigning photo upload")
}

func TestService_PresignPhotoUpload_InvalidContentType(t *testing.T) {
	svc := NewService(
		&fakeUserRepository{},
		&fakeBlobStore{},
		minimalUserConfig(),
		&stubOutbox{},
		cachetest.NewFakeCache(),
		nil)

	got, err := svc.PresignPhotoUpload(context.Background(), uuid.New(), "application/octet-stream")
	assert.Nil(t, got)
	assert.True(t, errors.Is(err, ErrInvalidContentType))
}

func TestService_AddPhoto_PhotoLimitReached(t *testing.T) {
	svc := NewService(
		&fakeUserRepository{photos: make([]Photo, 6)},
		&fakeBlobStore{},
		minimalUserConfig(),
		&stubOutbox{},
		cachetest.NewFakeCache(),
		nil)

	err := svc.AddPhoto(context.Background(), uuid.New(), "https://cdn.example.com/a.jpg", 0)
	assert.True(t, errors.Is(err, ErrPhotoLimitReached))
}
