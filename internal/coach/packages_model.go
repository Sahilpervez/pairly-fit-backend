package coach

import (
	"time"

	"github.com/google/uuid"
)

// CoachPackage maps to the coach_packages table (migration 000021, Phase 9 D2).
type CoachPackage struct {
	ID               uuid.UUID `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
	CoachID          uuid.UUID `gorm:"column:coach_id;not null"`
	Name             string    `gorm:"column:name;not null"`
	Description      *string   `gorm:"column:description"`
	PriceCents       int       `gorm:"column:price_cents;not null"`
	SessionsPerMonth int       `gorm:"column:sessions_per_month;not null"`
	IsPublished      bool      `gorm:"column:is_published;not null;default:false"`
	CreatedAt        time.Time `gorm:"column:created_at;not null;default:now()"`
	UpdatedAt        time.Time `gorm:"column:updated_at;not null;default:now()"`
}

// TableName implements gorm.Tabler.
func (CoachPackage) TableName() string { return "coach_packages" }

// ToResponse converts a CoachPackage to its API view.
func (p *CoachPackage) ToResponse() CoachPackageResponse {
	return CoachPackageResponse{
		ID:               p.ID,
		CoachID:          p.CoachID,
		Name:             p.Name,
		Description:      p.Description,
		PriceCents:       p.PriceCents,
		SessionsPerMonth: p.SessionsPerMonth,
		IsPublished:      p.IsPublished,
		CreatedAt:        p.CreatedAt,
	}
}
