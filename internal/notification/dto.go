package notification

import (
	"encoding/json"

	"github.com/google/uuid"
)

// RegisterPushTokenRequest is the payload for registering a push token.
type RegisterPushTokenRequest struct {
	Platform string `json:"platform" validate:"required,oneof=ios android"`
	Token    string `json:"token" validate:"required"`
}

// NotificationResponse is the API view of a notification.
type NotificationResponse struct {
	ID        uuid.UUID       `json:"id"`
	Kind      string          `json:"kind"`
	Payload   json.RawMessage `json:"payload,omitempty"`
	Read      bool            `json:"read"`
	CreatedAt string          `json:"created_at"`
}

// PushTokenResponse is the API view of a push token.
type PushTokenResponse struct {
	ID        uuid.UUID `json:"id"`
	Platform  string    `json:"platform"`
	CreatedAt string    `json:"created_at"`
}
