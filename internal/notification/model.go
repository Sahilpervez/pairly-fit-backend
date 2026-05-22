package notification

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// Notification maps to the notifications table.
type Notification struct {
	ID        uuid.UUID       `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
	UserID    uuid.UUID       `gorm:"column:user_id;not null"`
	Kind      string          `gorm:"column:kind;not null"`
	Payload   json.RawMessage `gorm:"column:payload;type:jsonb"`
	ReadAt    *time.Time      `gorm:"column:read_at"`
	CreatedAt time.Time       `gorm:"column:created_at;not null;default:now()"`
}

// TableName returns the table name for Notification.
func (Notification) TableName() string { return "notifications" }

// PushToken maps to the push_tokens table.
type PushToken struct {
	ID         uuid.UUID  `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
	UserID     uuid.UUID  `gorm:"column:user_id;not null"`
	Platform   string     `gorm:"column:platform;not null"`
	Token      string     `gorm:"column:token;not null"`
	LastUsedAt *time.Time `gorm:"column:last_used_at"`
	CreatedAt  time.Time  `gorm:"column:created_at;not null;default:now()"`
}

// TableName returns the table name for PushToken.
func (PushToken) TableName() string { return "push_tokens" }
