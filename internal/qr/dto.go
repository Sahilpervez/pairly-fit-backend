package qr

import (
	"time"

	"github.com/google/uuid"
)

// VerifyQRRequest is the payload for host QR verification.
type VerifyQRRequest struct {
	QRToken string `json:"qr_token" validate:"required"`
}

// QRResponse is returned after a successful QR verification.
type QRResponse struct {
	MeetupID   uuid.UUID `json:"meetup_id"`
	VerifiedAt string    `json:"verified_at"`
}

// QRTokenResponse is the JSON body of GET /meetups/:id/qr (B7 — previously
// raw token bytes mislabeled image/png). The token is also echoed in the
// X-QR-Token response header for the shipped client, which reads only that.
type QRTokenResponse struct {
	QRToken     string    `json:"qr_token"`
	QRExpiresAt time.Time `json:"qr_expires_at"`
}
