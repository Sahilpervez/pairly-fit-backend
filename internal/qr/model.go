package qr

import (
	"time"

	"github.com/google/uuid"
)

// Meetup is used by both the qr and event packages.
// It represents a host-attendee meetup for a specific event.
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