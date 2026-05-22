package upgrade

import (
	"time"

	"github.com/google/uuid"
)

// SubmitUpgradeRequest is the payload for submitting an upgrade request.
type SubmitUpgradeRequest struct {
	RequestedRole   string   `json:"requested_role" validate:"required,oneof=coach nutritionist"`
	Certifications  []Cert   `json:"certifications"`
	Specialties     []string `json:"specialties"`
	HourlyRateCents *int     `json:"hourly_rate_cents"`
	Bio             string   `json:"bio" validate:"max=500"`
}

// Cert represents a certification credential.
type Cert struct {
	Name     string `json:"name"`
	URL      string `json:"url"`
	IssuedAt string `json:"issued_at"`
}

// UpgradeStatusResponse is returned when checking upgrade request status.
type UpgradeStatusResponse struct {
	ID            uuid.UUID `json:"id"`
	Status        string    `json:"status"`
	RequestedRole string    `json:"requested_role"`
	CreatedAt     time.Time `json:"created_at"`
}

// AdminReviewRequest is the payload for approving or rejecting an upgrade request.
type AdminReviewRequest struct {
	Reason string `json:"reason,omitempty"`
}