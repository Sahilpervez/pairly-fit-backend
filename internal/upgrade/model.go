package upgrade

import (
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

// UpgradeRequest maps to the upgrade_requests table.
type UpgradeRequest struct {
	ID              uuid.UUID  `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
	UserID          uuid.UUID  `gorm:"column:user_id;not null"`
	RequestedRole   string     `gorm:"column:requested_role;not null"`
	Certifications  *string        `gorm:"column:certifications"`
	Specialties     pq.StringArray `gorm:"type:text[];column:specialties"`
	HourlyRateCents *int           `gorm:"column:hourly_rate_cents"`
	Bio             *string    `gorm:"column:bio"`
	Status          string     `gorm:"not null;default:'pending'"`
	ReviewedBy      *uuid.UUID `gorm:"column:reviewed_by"`
	ReviewedAt      *time.Time `gorm:"column:reviewed_at"`
	RejectionReason *string    `gorm:"column:rejection_reason"`
	CreatedAt       time.Time  `gorm:"not null;default:now()"`
	UpdatedAt       time.Time  `gorm:"not null;default:now()"`
}

// TableName implements gorm.Tabler.
func (UpgradeRequest) TableName() string {
	return "upgrade_requests"
}