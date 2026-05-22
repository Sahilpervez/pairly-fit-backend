package discovery

import (
	"time"

	"github.com/google/uuid"
)

// DailyQuota tracks a user's daily swipe quota consumption.
type DailyQuota struct {
	Swipes      int
	Superlikes  int
	QuotaDate   string // "2006-01-02"
	IsPremium   bool
	FreeSwipes  int
	FreeSuperlikes int
}

// Boost represents a discovery boost activation.
type Boost struct {
	ID        uuid.UUID `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
	UserID    uuid.UUID `gorm:"column:user_id;not null"`
	Kind      string    `gorm:"column:kind;not null"` // "boost" or "superboost"
	ExpiresAt time.Time `gorm:"column:expires_at;not null"`
	StartedAt time.Time `gorm:"column:started_at;not null;default:now()"`
}

// Match is created when two users mutually like each other.
type Match struct {
	ID        uuid.UUID  `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
	UserAID   uuid.UUID  `gorm:"column:user_a_id;not null"`
	UserBID   uuid.UUID  `gorm:"column:user_b_id;not null"`
	CreatedAt time.Time `gorm:"not null;default:now()"`
}

// Conversation is created alongside a match for messaging.
type Conversation struct {
	ID            uuid.UUID  `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
	MatchID       uuid.UUID  `gorm:"column:match_id;not null;uniqueIndex"`
	LastMessageAt *time.Time `gorm:"column:last_message_at"`
	CreatedAt     time.Time  `gorm:"not null;default:now()"`
}