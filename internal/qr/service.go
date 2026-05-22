package qr

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

var (
	ErrMeetupNotFound  = errors.New("meetup not found")
	ErrNotHost         = errors.New("only the host can verify a meetup")
	ErrQRExpired       = errors.New("QR code has expired")
	ErrAlreadyVerified = errors.New("meetup already verified")
)

// Service handles QR meetup business logic.
type Service struct {
	repo         QRRepository
	qrHMACSecret string
}

// NewService creates a new qr Service.
func NewService(repo QRRepository, qrHMACSecret string) *Service {
	return &Service{
		repo:         repo,
		qrHMACSecret: qrHMACSecret,
	}
}

// GetQRImage returns QR PNG bytes for a meetup.
func (s *Service) GetQRImage(ctx context.Context, meetupID, userID uuid.UUID) ([]byte, string, error) {
	m, err := s.repo.GetMeetup(ctx, meetupID)
	if err != nil {
		return nil, "", err
	}
	if m == nil {
		return nil, "", ErrMeetupNotFound
	}
	if m.AttendeeID != userID {
		return nil, "", errors.New("unauthorized")
	}
	return []byte(m.QRToken), m.QRToken, nil
}

// VerifyQR verifies a meetup QR token as a host.
func (s *Service) VerifyQR(ctx context.Context, hostID uuid.UUID, qrToken string) (*QRResponse, error) {
	m, err := s.repo.GetMeetupByQRToken(ctx, qrToken)
	if err != nil {
		return nil, err
	}
	if m == nil {
		return nil, ErrMeetupNotFound
	}
	if m.HostID != hostID {
		return nil, ErrNotHost
	}
	if m.QRExpiresAt.Before(time.Now()) {
		return nil, ErrQRExpired
	}
	if m.VerifiedAt != nil {
		return nil, ErrAlreadyVerified
	}

	if err := s.repo.VerifyMeetup(ctx, m.ID); err != nil {
		return nil, err
	}

	return &QRResponse{
		MeetupID:   m.ID,
		VerifiedAt: time.Now().Format(time.RFC3339),
	}, nil
}

// GetMeetup returns a meetup by ID.
func (s *Service) GetMeetup(ctx context.Context, meetupID uuid.UUID) (*Meetup, error) {
	m, err := s.repo.GetMeetup(ctx, meetupID)
	if err != nil {
		return nil, err
	}
	if m == nil {
		return nil, ErrMeetupNotFound
	}
	return m, nil
}