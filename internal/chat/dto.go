package chat

import (
	"time"

	"github.com/google/uuid"
)

// MessageResponse is the API response for a message.
type MessageResponse struct {
	ID             uuid.UUID  `json:"id"`
	ConversationID uuid.UUID  `json:"conversation_id"`
	SenderID       uuid.UUID  `json:"sender_id"`
	Kind           string     `json:"kind"`
	Body           string     `json:"body"`
	CreatedAt      time.Time  `json:"created_at"`
	DeletedAt      *time.Time `json:"deleted_at,omitempty"`
}

// SendMessageRequest is the body for sending a message.
type SendMessageRequest struct {
	Kind string `json:"kind" binding:"required,oneof=text image gif"`
	Body string `json:"body" binding:"required"`
}

// MarkReadRequest is the body for marking messages as read.
type MarkReadRequest struct {
	UpToMessageID uuid.UUID `json:"up_to_message_id" binding:"required"`
}

// ConversationResponse is the API response for a conversation preview.
type ConversationResponse struct {
	ID            uuid.UUID        `json:"id"`
	MatchID       uuid.UUID        `json:"match_id"`
	LastMessage   *MessageResponse `json:"last_message,omitempty"`
	LastMessageAt *time.Time       `json:"last_message_at"`
	OtherUserID   uuid.UUID        `json:"other_user_id"`
}

// UploadURLResponse is the response for an upload URL request.
type UploadURLResponse struct {
	URL  string `json:"url"`
	Key  string `json:"key"`
	Host string `json:"host"`
}