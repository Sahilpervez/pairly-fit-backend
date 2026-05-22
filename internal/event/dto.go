package event

import (
	"time"

	"github.com/google/uuid"
)

// CreateEventRequest is the payload for creating an event.
type CreateEventRequest struct {
	Kind        string   `json:"kind" validate:"required,oneof=event partner_request"`
	Sport       string   `json:"sport" validate:"required"`
	Title       string   `json:"title" validate:"required"`
	Description *string  `json:"description,omitempty"`
	Lat         *float64 `json:"lat,omitempty"`
	Lng         *float64 `json:"lng,omitempty"`
	Address     *string  `json:"address,omitempty"`
	StartsAt    string   `json:"starts_at" validate:"required"`
	MaxParts    *int     `json:"max_participants,omitempty"`
}

// EventResponse is the API view of an event.
type EventResponse struct {
	ID          uuid.UUID  `json:"id"`
	HostID      uuid.UUID  `json:"host_id"`
	Kind        string     `json:"kind"`
	Sport       string     `json:"sport"`
	Title       string     `json:"title"`
	Description *string    `json:"description,omitempty"`
	Lat         *float64   `json:"lat,omitempty"`
	Lng         *float64   `json:"lng,omitempty"`
	Address     *string    `json:"address,omitempty"`
	StartsAt    time.Time  `json:"starts_at"`
	MaxParts    *int       `json:"max_participants,omitempty"`
	Status      string     `json:"status"`
	DistanceKm  float64    `json:"distance_km,omitempty"`
	IsJoined    bool       `json:"is_joined"`
}

// JoinRequest is the payload for joining an event.
type JoinRequest struct {
	Message string `json:"message,omitempty"`
}