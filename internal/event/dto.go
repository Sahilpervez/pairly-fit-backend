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
	ID          uuid.UUID `json:"id"`
	HostID      uuid.UUID `json:"host_id"`
	Kind        string    `json:"kind"`
	Sport       string    `json:"sport"`
	Title       string    `json:"title"`
	Description *string   `json:"description,omitempty"`
	Lat         *float64  `json:"lat,omitempty"`
	Lng         *float64  `json:"lng,omitempty"`
	Address     *string   `json:"address,omitempty"`
	StartsAt    time.Time `json:"starts_at"`
	MaxParts    *int      `json:"max_participants,omitempty"`
	Status      string    `json:"status"`
	DistanceKm  float64   `json:"distance_km,omitempty"`
	IsJoined    bool      `json:"is_joined"`
}

// JoinRequest is the payload for joining an event.
type JoinRequest struct {
	Message string `json:"message,omitempty"`
}

// MeetupResponse is the API view of a meetup — shared by the meetup-create
// 201 (B2) and GET /events/:id/meetups/me (B5). created_at is deliberately
// omitted (mobile flagged it as a leak). VerifiedAt has no omitempty so the
// key is always present for mobile to branch on null vs a timestamp.
type MeetupResponse struct {
	ID          uuid.UUID  `json:"id"`
	EventID     uuid.UUID  `json:"event_id"`
	HostID      uuid.UUID  `json:"host_id"`
	AttendeeID  uuid.UUID  `json:"attendee_id"`
	QRToken     string     `json:"qr_token"`
	QRExpiresAt time.Time  `json:"qr_expires_at"`
	VerifiedAt  *time.Time `json:"verified_at"`
}

// ParticipantResponse is the API view of one event participant.
// PhotoURL has no omitempty (users without photos are common; mobile needs
// a stable key to check against null).
type ParticipantResponse struct {
	UserID      uuid.UUID `json:"user_id"`
	Status      string    `json:"status"`
	JoinedAt    time.Time `json:"joined_at"`
	DisplayName string    `json:"display_name"`
	PhotoURL    *string   `json:"photo_url"`
}
