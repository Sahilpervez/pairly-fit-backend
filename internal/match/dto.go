package match

import (
	"time"

	"github.com/google/uuid"
)

// MatchResponse is the API view of a match.
type MatchResponse struct {
	ID        uuid.UUID      `json:"id"`
	UserAID   uuid.UUID      `json:"user_a_id"`
	UserBID   uuid.UUID      `json:"user_b_id"`
	CreatedAt time.Time      `json:"created_at"`
	OtherUser *OtherUserInfo `json:"other_user,omitempty"`
	Preview   *MessagePreview `json:"preview,omitempty"`
}

// MatchListItem is the API view returned in list operations.
type MatchListItem struct {
	ID        uuid.UUID      `json:"id"`
	UserAID   uuid.UUID      `json:"user_a_id"`
	UserBID   uuid.UUID      `json:"user_b_id"`
	CreatedAt time.Time      `json:"created_at"`
	OtherUser *OtherUserInfo `json:"other_user,omitempty"`
}

// OtherUserInfo holds basic info about the other user in a match.
type OtherUserInfo struct {
	ID            uuid.UUID `json:"id"`
	Name          string    `json:"name"`
	Photos        []string  `json:"photos"`
	FitnessLevel  string    `json:"fitness_level"`
}

// MessagePreview holds the last message in a conversation.
type MessagePreview struct {
	Text       string    `json:"text,omitempty"`
	SentAt     time.Time `json:"sent_at,omitempty"`
	IsFromMe   bool      `json:"is_from_me"`
}