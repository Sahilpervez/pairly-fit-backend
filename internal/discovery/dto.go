package discovery

import (
	"time"

	"github.com/google/uuid"
)

// FeedParams defines filtering and pagination for the discovery feed.
type FeedParams struct {
	RadiusKm  float64
	MinAge    *int
	MaxAge    *int
	Interests []string
	Cursor    string
	Limit     int
}

// SwipeRequest is the payload for a swipe action.
type SwipeRequest struct {
	TargetID uuid.UUID `json:"target_id" validate:"required"`
	Action   string    `json:"action" validate:"required,oneof=like pass superlike"`
}

// SwipeResponse is returned after a swipe.
type SwipeResponse struct {
	Matched        bool       `json:"matched"`
	MatchID        *uuid.UUID `json:"match_id,omitempty"`
	ConversationID *uuid.UUID `json:"conversation_id,omitempty"` // set only when Matched==true
}

// DiscoveryCard represents a user's profile card in the feed.
type DiscoveryCard struct {
	UserID        uuid.UUID `json:"user_id"`
	Name          string    `json:"name"`
	Age           int       `json:"age"`
	Bio           string    `json:"bio"`
	Photos        []string  `json:"photos"`
	DistanceKm    float64   `json:"distance_km"`
	Interests     []string  `json:"interests"`
	FitnessLevel  string    `json:"fitness_level"`
	IsBoosted     bool      `json:"is_boosted"`
}

// BoostRequest is the payload for activating a boost.
type BoostRequest struct {
	Kind string `json:"kind" validate:"required,oneof=boost superboost"`
}

// BoostStatusResponse is the API view of an active discovery boost.
type BoostStatusResponse struct {
	ID        uuid.UUID `json:"id"`
	Kind      string    `json:"kind"`
	ExpiresAt time.Time `json:"expires_at"`
}