package booking

import (
	"errors"
	"time"

	"github.com/google/uuid"
)

// Booking maps to the bookings table (migration 000009).
type Booking struct {
	ID                 uuid.UUID  `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
	ClientID           uuid.UUID  `gorm:"column:client_id;not null"`
	ProviderID         uuid.UUID  `gorm:"column:provider_id;not null"`
	Kind               string     `gorm:"column:kind;not null"`
	DietPlanID         *uuid.UUID `gorm:"column:diet_plan_id"`
	ConversationID     *uuid.UUID `gorm:"column:conversation_id"` // set on Confirm (B6); null before confirmation
	ScheduledAt        *time.Time `gorm:"column:scheduled_at"`
	DurationMinutes    *int       `gorm:"column:duration_minutes"`
	LocationAddress    *string    `gorm:"column:location_address"`
	MeetingURL         *string    `gorm:"column:meeting_url"`
	Status             string     `gorm:"column:status;not null;default:'pending'"`
	PriceCents         int        `gorm:"column:price_cents;not null;default:0"`
	Currency           string     `gorm:"column:currency;not null;default:'USD'"`
	PaymentProviderRef *string    `gorm:"column:payment_provider_ref"`
	CreatedAt          time.Time  `gorm:"column:created_at;not null;default:now()"`
	UpdatedAt          time.Time  `gorm:"column:updated_at;not null;default:now()"`
}

// TableName returns the bookings table name.
func (Booking) TableName() string { return "bookings" }

// DietPlanRef is a minimal read struct for diet plan lookups.
// booking does NOT import internal/nutritionist; it reads diet_plans directly.
type DietPlanRef struct {
	ID             uuid.UUID
	NutritionistID uuid.UUID
	PriceCents     int
	IsPublished    bool
}

// SessionFeedback maps to the session_feedback table (migration 000020).
type SessionFeedback struct {
	BookingID uuid.UUID `gorm:"column:booking_id;primary_key"`
	CoachID   uuid.UUID `gorm:"column:coach_id;not null"`
	ClientID  uuid.UUID `gorm:"column:client_id;not null"`
	Rating    int16     `gorm:"column:rating;not null"`
	Comment   *string   `gorm:"column:comment"`
	CreatedAt time.Time `gorm:"column:created_at;not null;default:now()"`
}

// TableName returns the session_feedback table name.
func (SessionFeedback) TableName() string { return "session_feedback" }

// Domain sentinels.
var (
	ErrBookingNotFound    = errors.New("booking not found")
	ErrForbidden          = errors.New("forbidden")
	ErrInvalidTransition  = errors.New("invalid status transition")
	ErrInvalidProvider    = errors.New("invalid provider")
	ErrPlanNotFound       = errors.New("diet plan not found")
	ErrNotOnlineKind      = errors.New("booking is not an online session")
	ErrNotClient          = errors.New("only the client can leave feedback")
	ErrAlreadyRated       = errors.New("booking already has feedback")
	ErrInvalidScheduledAt = errors.New("scheduled_at must be RFC3339")
)
