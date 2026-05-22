package event

import (
	"time"

	"github.com/google/uuid"
)

// Event represents a fitness event or partner request.
type Event struct {
	ID          uuid.UUID  `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
	HostID      uuid.UUID  `gorm:"column:host_id;not null"`
	Kind        string     `gorm:"not null;default:'event'"`
	Sport       string     `gorm:"not null"`
	Title       string     `gorm:"not null"`
	Description *string    `gorm:"column:description"`
	Lat         *float64   `gorm:"column:lat"`
	Lng         *float64   `gorm:"column:lng"`
	Geohash     *string    `gorm:"column:location_geohash"`
	Address     *string     `gorm:"column:address"`
	StartsAt    time.Time  `gorm:"column:starts_at;not null"`
	MaxParts    *int       `gorm:"column:max_participants"`
	Status      string     `gorm:"not null;default:'open'"`
	CreatedAt   time.Time  `gorm:"not null;default:now()"`
	UpdatedAt   time.Time  `gorm:"not null;default:now()"`
}

// EventParticipant tracks a user's participation in an event.
type EventParticipant struct {
	EventID  uuid.UUID `gorm:"column:event_id;not null"`
	UserID   uuid.UUID `gorm:"column:user_id;not null"`
	Status   string    `gorm:"not null;default:'requested'"`
	JoinedAt time.Time `gorm:"not null;default:now()"`
}

// Meetup represents a verified meetup between host and attendee for an event.
type Meetup struct {
	ID          uuid.UUID  `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
	EventID     uuid.UUID  `gorm:"column:event_id;not null"`
	HostID      uuid.UUID  `gorm:"column:host_id;not null"`
	AttendeeID  uuid.UUID  `gorm:"column:attendee_id;not null"`
	QRToken     string     `gorm:"column:qr_token;not null;uniqueIndex"`
	QRExpiresAt time.Time  `gorm:"column:qr_expires_at;not null"`
	VerifiedAt  *time.Time `gorm:"column:verified_at"`
	CreatedAt   time.Time  `gorm:"not null;default:now()"`
}