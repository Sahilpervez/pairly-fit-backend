package chat

import (
	"time"

	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/match"
)

// Message represents a chat message.
type Message struct {
	ID             uuid.UUID  `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
	ConversationID uuid.UUID  `gorm:"column:conversation_id;not null"`
	SenderID       uuid.UUID  `gorm:"column:sender_id;not null"`
	Kind           string     `gorm:"not null;default:'text'"`
	Body           string     `gorm:"not null"`
	CreatedAt      time.Time  `gorm:"not null;default:now()"`
	DeletedAt      *time.Time `gorm:"column:deleted_at"`
}

// MessageRead records when a user has read a message.
type MessageRead struct {
	MessageID uuid.UUID `gorm:"column:message_id;not null"`
	UserID    uuid.UUID `gorm:"column:user_id;not null"`
	ReadAt    time.Time `gorm:"not null;default:now()"`
}

// ConversationPreview is a lightweight conversation for list views.
type ConversationPreview struct {
	ConversationID uuid.UUID
	MatchID        uuid.UUID
	LastMessage    *Message
	LastMessageAt  *time.Time
	OtherUserID    uuid.UUID
}

// GetTableName overrides the table name for Conversation to use the existing schema.
func (Message) TableName() string { return "messages" }

func (MessageRead) TableName() string { return "message_reads" }

// ToResponse converts a Message to MessageResponse.
// Soft-deleted messages are tombstoned: kind is set to "deleted" and body is cleared.
func (m *Message) ToResponse() MessageResponse {
	if m.DeletedAt != nil {
		return MessageResponse{
			ID:             m.ID,
			ConversationID: m.ConversationID,
			SenderID:       m.SenderID,
			Kind:           "deleted",
			Body:           "",
			CreatedAt:      m.CreatedAt,
			DeletedAt:      m.DeletedAt,
		}
	}
	return MessageResponse{
		ID:             m.ID,
		ConversationID: m.ConversationID,
		SenderID:       m.SenderID,
		Kind:           m.Kind,
		Body:           m.Body,
		CreatedAt:      m.CreatedAt,
	}
}

type Conversation = match.Conversation