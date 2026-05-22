package moderation

import (
	"time"

	"github.com/google/uuid"
)

// Report maps to the reports table.
type Report struct {
	ID           uuid.UUID `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
	ReporterID   uuid.UUID `gorm:"column:reporter_id;not null"`
	TargetUserID uuid.UUID `gorm:"column:target_user_id;not null"`
	Reason       string    `gorm:"not null"`
	Details      *string   `gorm:"column:details"`
	Status       string    `gorm:"not null;default:'open'"`
	CreatedAt    time.Time `gorm:"not null;default:now()"`
}

// TableName returns the table name for Report.
func (Report) TableName() string {
	return "reports"
}

// Block maps to the blocks table.
type Block struct {
	BlockerID uuid.UUID `gorm:"column:blocker_id;not null"`
	BlockedID uuid.UUID `gorm:"column:blocked_id;not null"`
	CreatedAt time.Time `gorm:"not null;default:now()"`
}

// TableName returns the table name for Block.
func (Block) TableName() string {
	return "blocks"
}