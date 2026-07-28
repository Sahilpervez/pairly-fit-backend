package nutritionist

import (
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

// NutritionistProfile maps to the nutritionist_profiles table.
type NutritionistProfile struct {
	UserID          uuid.UUID  `gorm:"type:uuid;primary_key"`
	Specialties     pq.StringArray `gorm:"type:text[];column:specialties"`
	Certifications  *string        `gorm:"column:certifications"`
	PlanPriceCents  *int       `gorm:"column:plan_price_cents"`
	Bio             *string    `gorm:"column:bio"`
	IsActive        bool       `gorm:"column:is_active;not null;default:true"`
	CreatedAt       time.Time  `gorm:"not null;default:now()"`
	UpdatedAt       time.Time  `gorm:"not null;default:now()"`
}

// TableName implements gorm.Tabler.
func (NutritionistProfile) TableName() string {
	return "nutritionist_profiles"
}

// DietPlan maps to the diet_plans table.
type DietPlan struct {
	ID            uuid.UUID  `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
	NutritionistID uuid.UUID  `gorm:"column:nutritionist_id;not null"`
	Title         string     `gorm:"not null"`
	Description   *string     `gorm:"column:description"`
	PriceCents    int        `gorm:"column:price_cents"`
	ContentURL    *string    `gorm:"column:content_url"`
	IsPublished   bool       `gorm:"column:is_published;not null;default:false"`
	CreatedAt     time.Time  `gorm:"not null;default:now()"`
	UpdatedAt     time.Time  `gorm:"not null;default:now()"`
}

// TableName implements gorm.Tabler.
func (DietPlan) TableName() string {
	return "diet_plans"
}

// NutritionistProfileWithUser combines nutritionist profile with basic user info.
type NutritionistProfileWithUser struct {
	NutritionistProfile
	DisplayName string `json:"display_name"`
	City        string `json:"city"`
	PhotoURL    string `json:"photo_url"`
}

// UpdateProfileRequest is the payload for updating a nutritionist profile.
type UpdateProfileRequest struct {
	Specialties    []string `json:"specialties"`
	Certifications []Cert   `json:"certifications"`
	PlanPriceCents *int     `json:"plan_price_cents"`
	Bio            string   `json:"bio" validate:"max=500"`
}

// Cert represents a certification credential.
type Cert struct {
	Name     string `json:"name"`
	URL      string `json:"url"`
	IssuedAt string `json:"issued_at"`
}

// CreateDietPlanRequest is the payload for creating a diet plan.
type CreateDietPlanRequest struct {
	Title       string `json:"title" validate:"required,max=200"`
	Description string `json:"description" validate:"max=1000"`
	PriceCents  int    `json:"price_cents" validate:"min=0"`
	ContentURL  string `json:"content_url"`
}

// UpdateDietPlanRequest is the payload for updating a diet plan.
type UpdateDietPlanRequest struct {
	Title       string `json:"title" validate:"max=200"`
	Description string `json:"description" validate:"max=1000"`
	PriceCents  *int   `json:"price_cents" validate:"omitempty,min=0"`
	ContentURL  string `json:"content_url"`
	IsPublished *bool  `json:"is_published"`
}

// NutritionistListResponse is returned when listing nutritionists.
type NutritionistListResponse struct {
	ID             uuid.UUID `json:"id"`
	UserID         uuid.UUID `json:"user_id"`
	DisplayName    string    `json:"display_name"`
	City           string    `json:"city"`
	PhotoURL       string    `json:"photo_url"`
	Specialties    []string  `json:"specialties,omitempty"`
	PlanPriceCents *int      `json:"plan_price_cents,omitempty"`
	Bio            string    `json:"bio,omitempty"`
}

// NutritionistDetailResponse is returned when getting a single nutritionist.
type NutritionistDetailResponse struct {
	ID             uuid.UUID `json:"id"`
	UserID         uuid.UUID `json:"user_id"`
	DisplayName    string    `json:"display_name"`
	City           string    `json:"city"`
	PhotoURL       string    `json:"photo_url"`
	Specialties    []string  `json:"specialties,omitempty"`
	Certifications []Cert    `json:"certifications,omitempty"`
	PlanPriceCents *int      `json:"plan_price_cents,omitempty"`
	Bio            string    `json:"bio,omitempty"`
}

// PublicDietPlanResponse is the athlete-facing diet plan shape (no content_url).
type PublicDietPlanResponse struct {
	ID             uuid.UUID `json:"id"`
	NutritionistID uuid.UUID `json:"nutritionist_id"`
	Title          string    `json:"title"`
	Description    string    `json:"description,omitempty"`
	PriceCents     int       `json:"price_cents"`
	IsPublished    bool      `json:"is_published"`
	CreatedAt      time.Time `json:"created_at"`
}

// DietPlanResponse is returned when listing or getting a diet plan.
type DietPlanResponse struct {
	ID             uuid.UUID  `json:"id"`
	NutritionistID uuid.UUID  `json:"nutritionist_id"`
	Title          string     `json:"title"`
	Description    string     `json:"description,omitempty"`
	PriceCents     int        `json:"price_cents"`
	ContentURL     string     `json:"content_url,omitempty"`
	IsPublished    bool       `json:"is_published"`
	CreatedAt      time.Time  `json:"created_at"`
}