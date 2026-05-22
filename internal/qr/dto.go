package qr

import "github.com/google/uuid"

// VerifyQRRequest is the payload for host QR verification.
type VerifyQRRequest struct {
	QRToken string `json:"qr_token" validate:"required"`
}

// QRResponse is returned after a successful QR verification.
type QRResponse struct {
	MeetupID   uuid.UUID `json:"meetup_id"`
	VerifiedAt string    `json:"verified_at"`
}