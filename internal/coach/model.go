package coach

import (
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

// CoachProfile maps to the coach_profiles table.
type CoachProfile struct {
	UserID          uuid.UUID  `gorm:"type:uuid;primary_key"`
	Specialties     pq.StringArray `gorm:"type:text[];column:specialties"`
	Certifications  *string        `gorm:"column:certifications"`
	SessionModes    pq.StringArray `gorm:"type:text[];column:session_modes"`
	HourlyRateCents *int       `gorm:"column:hourly_rate_cents"`
	Bio             *string    `gorm:"column:bio"`
	IsActive        bool       `gorm:"column:is_active;not null;default:true"`
	CreatedAt       time.Time  `gorm:"not null;default:now()"`
	UpdatedAt       time.Time  `gorm:"not null;default:now()"`
}

// TableName implements gorm.Tabler.
func (CoachProfile) TableName() string {
	return "coach_profiles"
}

// CoachAvailability maps to the coach_availability table.
type CoachAvailability struct {
	ID        uuid.UUID `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
	CoachID   uuid.UUID `gorm:"column:coach_id;not null"`
	Weekday   int16     `gorm:"not null"`
	StartTime string    `gorm:"not null"`
	EndTime   string    `gorm:"not null"`
	Tz        string    `gorm:"not null;default:'UTC'"`
}

// TableName implements gorm.Tabler.
func (CoachAvailability) TableName() string {
	return "coach_availability"
}

// CoachProfileWithUser combines coach profile with basic user info.
type CoachProfileWithUser struct {
	CoachProfile
	DisplayName string `json:"display_name"`
	City        string `json:"city"`
	PhotoURL    string `json:"photo_url"`
}

// UpdateProfileRequest is the payload for updating a coach profile.
type UpdateProfileRequest struct {
	Specialties     []string `json:"specialties"`
	Certifications  []Cert   `json:"certifications"`
	SessionModes    []string `json:"session_modes"`
	HourlyRateCents *int     `json:"hourly_rate_cents"`
	Bio             string   `json:"bio" validate:"max=500"`
}

// Cert represents a certification credential.
type Cert struct {
	Name     string `json:"name"`
	URL      string `json:"url"`
	IssuedAt string `json:"issued_at"`
}

// SetAvailabilityRequest is the payload for setting coach availability.
type SetAvailabilityRequest struct {
	Slots []AvailabilitySlot `json:"slots" validate:"required,dive"`
}

// AvailabilitySlot represents a single availability window.
type AvailabilitySlot struct {
	Weekday   int16  `json:"weekday" validate:"min=0,max=6"`
	StartTime string `json:"start_time" validate:"required"`
	EndTime   string `json:"end_time" validate:"required"`
	Tz        string `json:"tz"`
}

// CoachListResponse is returned when listing coaches.
type CoachListResponse struct {
	ID              uuid.UUID `json:"id"`
	UserID          uuid.UUID `json:"user_id"`
	DisplayName     string    `json:"display_name"`
	City            string    `json:"city"`
	PhotoURL        string    `json:"photo_url"`
	Specialties     []string  `json:"specialties,omitempty"`
	SessionModes    []string  `json:"session_modes,omitempty"`
	HourlyRateCents *int      `json:"hourly_rate_cents,omitempty"`
	Bio             string    `json:"bio,omitempty"`
	RatingAvg       *float64  `json:"rating_avg,omitempty"`
	RatingCount     *int      `json:"rating_count,omitempty"`
	IsCertified     bool      `json:"is_certified"` // always emitted (no omitempty)
}

// CoachDetailResponse is returned when getting a single coach.
type CoachDetailResponse struct {
	ID              uuid.UUID            `json:"id"`
	UserID          uuid.UUID            `json:"user_id"`
	DisplayName     string               `json:"display_name"`
	City            string               `json:"city"`
	PhotoURL        string               `json:"photo_url"`
	Specialties     []string             `json:"specialties,omitempty"`
	Certifications  []Cert               `json:"certifications,omitempty"`
	SessionModes    []string             `json:"session_modes,omitempty"`
	HourlyRateCents *int                 `json:"hourly_rate_cents,omitempty"`
	Bio             string               `json:"bio,omitempty"`
	Availability    []AvailabilitySlot   `json:"availability,omitempty"`
	RatingAvg       *float64             `json:"rating_avg,omitempty"`
	RatingCount     *int                 `json:"rating_count,omitempty"`
}