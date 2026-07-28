package coach

import (
	"time"

	"github.com/google/uuid"
)

// CoachPackageResponse is the API view of a coach training package.
type CoachPackageResponse struct {
	ID               uuid.UUID `json:"id"`
	CoachID          uuid.UUID `json:"coach_id"`
	Name             string    `json:"name"`
	Description      *string   `json:"description"`
	PriceCents       int       `json:"price_cents"`
	SessionsPerMonth int       `json:"sessions_per_month"`
	IsPublished      bool      `json:"is_published"`
	CreatedAt        time.Time `json:"created_at"`
}

// CreateCoachPackageRequest is the payload for POST /coaches/me/packages.
type CreateCoachPackageRequest struct {
	Name             string  `json:"name" validate:"required,max=100"`
	Description      *string `json:"description" validate:"omitempty,max=1000"`
	PriceCents       int     `json:"price_cents" validate:"min=0"`
	SessionsPerMonth int     `json:"sessions_per_month" validate:"required,min=1"`
}

// UpdateCoachPackageRequest is the payload for PATCH /coaches/me/packages/:package_id.
// All fields are pointers so an absent field is distinguishable from a zero value.
type UpdateCoachPackageRequest struct {
	Name             *string `json:"name" validate:"omitempty,max=100"`
	Description      *string `json:"description" validate:"omitempty,max=1000"`
	PriceCents       *int    `json:"price_cents" validate:"omitempty,min=0"`
	SessionsPerMonth *int    `json:"sessions_per_month" validate:"omitempty,min=1"`
	IsPublished      *bool   `json:"is_published"`
}
