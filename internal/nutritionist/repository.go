package nutritionist

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Repository defines data access for nutritionist profiles and diet plans.
type Repository interface {
	GetProfile(ctx context.Context, userID uuid.UUID) (*NutritionistProfile, error)
	UpsertProfile(ctx context.Context, p *NutritionistProfile) error
	ListDietPlans(ctx context.Context, nutritionistID uuid.UUID, publishedOnly bool) ([]DietPlan, error)
	GetDietPlan(ctx context.Context, planID uuid.UUID) (*DietPlan, error)
	CreateDietPlan(ctx context.Context, plan *DietPlan) error
	UpdateDietPlan(ctx context.Context, plan *DietPlan) error
	DeleteDietPlan(ctx context.Context, planID uuid.UUID) error
	ListNutritionists(ctx context.Context) ([]NutritionistProfileWithUser, error)
}

// PGRepository is the PostgreSQL implementation.
type PGRepository struct {
	db *gorm.DB
}

// NewPGRepository creates a new PGRepository.
func NewPGRepository(db *gorm.DB) *PGRepository {
	return &PGRepository{db: db}
}

var _ Repository = (*PGRepository)(nil)

// GetProfile retrieves a nutritionist profile by user ID. Returns (nil, nil)
// if the nutritionist is soft-deleted — same not-found shape as a missing row.
func (r *PGRepository) GetProfile(ctx context.Context, userID uuid.UUID) (*NutritionistProfile, error) {
	var p NutritionistProfile
	if err := r.db.WithContext(ctx).
		Where("user_id = ?", userID).
		Where("EXISTS (SELECT 1 FROM users u WHERE u.id = nutritionist_profiles.user_id AND u.deleted_at IS NULL)").
		First(&p).Error; err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, fmt.Errorf("getting nutritionist profile: %w", err)
	}
	return &p, nil
}

// UpsertProfile creates or updates a nutritionist profile.
func (r *PGRepository) UpsertProfile(ctx context.Context, p *NutritionistProfile) error {
	if err := r.db.WithContext(ctx).
		Where("user_id = ?", p.UserID).
		Assign(p).
		FirstOrCreate(p).Error; err != nil {
		return fmt.Errorf("upserting nutritionist profile: %w", err)
	}
	return nil
}

// ListDietPlans retrieves diet plans for a nutritionist.
func (r *PGRepository) ListDietPlans(ctx context.Context, nutritionistID uuid.UUID, publishedOnly bool) ([]DietPlan, error) {
	var plans []DietPlan
	query := r.db.WithContext(ctx).Where("nutritionist_id = ?", nutritionistID)
	if publishedOnly {
		query = query.Where("is_published = ?", true)
	}
	if err := query.Order("created_at DESC").Find(&plans).Error; err != nil {
		return nil, fmt.Errorf("listing diet plans: %w", err)
	}
	return plans, nil
}

// GetDietPlan retrieves a diet plan by ID.
func (r *PGRepository) GetDietPlan(ctx context.Context, planID uuid.UUID) (*DietPlan, error) {
	var plan DietPlan
	if err := r.db.WithContext(ctx).Where("id = ?", planID).First(&plan).Error; err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, fmt.Errorf("getting diet plan: %w", err)
	}
	return &plan, nil
}

// CreateDietPlan creates a new diet plan.
func (r *PGRepository) CreateDietPlan(ctx context.Context, plan *DietPlan) error {
	if err := r.db.WithContext(ctx).Create(plan).Error; err != nil {
		return fmt.Errorf("creating diet plan: %w", err)
	}
	return nil
}

// UpdateDietPlan updates an existing diet plan.
func (r *PGRepository) UpdateDietPlan(ctx context.Context, plan *DietPlan) error {
	if err := r.db.WithContext(ctx).Save(plan).Error; err != nil {
		return fmt.Errorf("updating diet plan: %w", err)
	}
	return nil
}

// DeleteDietPlan soft-deletes a diet plan by setting is_published=false.
func (r *PGRepository) DeleteDietPlan(ctx context.Context, planID uuid.UUID) error {
	if err := r.db.WithContext(ctx).
		Model(&DietPlan{}).
		Where("id = ?", planID).
		Update("is_published", false).Error; err != nil {
		return fmt.Errorf("deleting diet plan: %w", err)
	}
	return nil
}

// ListNutritionists retrieves all active, non-deleted nutritionists.
func (r *PGRepository) ListNutritionists(ctx context.Context) ([]NutritionistProfileWithUser, error) {
	var profiles []NutritionistProfile
	if err := r.db.WithContext(ctx).
		Where("is_active = ?", true).
		Where("EXISTS (SELECT 1 FROM users u WHERE u.id = nutritionist_profiles.user_id AND u.deleted_at IS NULL)").
		Order("created_at DESC").
		Find(&profiles).Error; err != nil {
		return nil, fmt.Errorf("listing nutritionists: %w", err)
	}

	result := make([]NutritionistProfileWithUser, len(profiles))
	for i, p := range profiles {
		result[i] = NutritionistProfileWithUser{NutritionistProfile: p}
	}
	return result, nil
}