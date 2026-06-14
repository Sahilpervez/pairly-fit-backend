package match

import (
	"time"

	"github.com/google/uuid"
)

// Match represents a mutual like between two users.
type Match struct {
	ID             uuid.UUID  `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
	UserAID        uuid.UUID  `gorm:"column:user_a_id;not null"`
	UserBID        uuid.UUID  `gorm:"column:user_b_id;not null"`
	ConversationID *uuid.UUID `gorm:"column:conversation_id"`
	CreatedAt      time.Time  `gorm:"not null;default:now()"`
	UnmatchedAt    *time.Time `gorm:"column:unmatched_at"`
	UnmatchedBy    *uuid.UUID `gorm:"column:unmatched_by"`
}
