package nutritionist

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

// publishedNutriRepo returns a configurable profile and plan list.
type publishedNutriRepo struct {
	profile *NutritionistProfile
	plans   []DietPlan
}

func (r *publishedNutriRepo) GetProfile(_ context.Context, _ uuid.UUID) (*NutritionistProfile, error) {
	return r.profile, nil
}
func (r *publishedNutriRepo) ListDietPlans(_ context.Context, _ uuid.UUID, _ bool) ([]DietPlan, error) {
	return r.plans, nil
}
func (r *publishedNutriRepo) UpsertProfile(_ context.Context, _ *NutritionistProfile) error { return nil }
func (r *publishedNutriRepo) GetDietPlan(_ context.Context, _ uuid.UUID) (*DietPlan, error) {
	return nil, nil
}
func (r *publishedNutriRepo) CreateDietPlan(_ context.Context, _ *DietPlan) error { return nil }
func (r *publishedNutriRepo) UpdateDietPlan(_ context.Context, _ *DietPlan) error { return nil }
func (r *publishedNutriRepo) DeleteDietPlan(_ context.Context, _ uuid.UUID) error { return nil }
func (r *publishedNutriRepo) ListNutritionists(_ context.Context) ([]NutritionistProfileWithUser, error) {
	return nil, nil
}

func newPublishedSvc(repo Repository) *Service {
	return NewService(repo, &stubNutriUserRepo{}, &stubBookingRepo{}, slog.Default(), cachetest.NewFakeCache(), 5*time.Minute)
}

// TestListPublishedDietPlans_UnknownNutritionist returns ErrNutritionistNotFound.
func TestListPublishedDietPlans_UnknownNutritionist(t *testing.T) {
	svc := newPublishedSvc(&publishedNutriRepo{profile: nil})
	_, err := svc.ListPublishedDietPlans(context.Background(), uuid.New())
	require.ErrorIs(t, err, ErrNutritionistNotFound)
}

// TestListPublishedDietPlans_None returns an empty (non-nil) slice for a known
// nutritionist with no published plans.
func TestListPublishedDietPlans_None(t *testing.T) {
	id := uuid.New()
	svc := newPublishedSvc(&publishedNutriRepo{profile: &NutritionistProfile{UserID: id}, plans: []DietPlan{}})
	out, err := svc.ListPublishedDietPlans(context.Background(), id)
	require.NoError(t, err)
	assert.NotNil(t, out)
	assert.Len(t, out, 0)
}

// TestListPublishedDietPlans_NoContentURL verifies the response omits content_url.
func TestListPublishedDietPlans_NoContentURL(t *testing.T) {
	id := uuid.New()
	url := "https://example.com/secret.pdf"
	repo := &publishedNutriRepo{
		profile: &NutritionistProfile{UserID: id},
		plans: []DietPlan{
			{ID: uuid.New(), NutritionistID: id, Title: "Cut", PriceCents: 999, ContentURL: &url, IsPublished: true},
		},
	}
	svc := newPublishedSvc(repo)

	out, err := svc.ListPublishedDietPlans(context.Background(), id)
	require.NoError(t, err)
	require.Len(t, out, 1)
	assert.Equal(t, "Cut", out[0].Title)

	b, err := json.Marshal(out)
	require.NoError(t, err)
	assert.NotContains(t, string(b), "content_url")
}
