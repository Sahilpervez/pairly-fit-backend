package qr

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/pairly/fit-backend/internal/domain"
	"github.com/pairly/fit-backend/internal/platform/httpx"
)

var (
	ErrMeetupNotFound  = httpx.Coded("meetup_not_found", fmt.Errorf("%w: meetup not found", httpx.ErrNotFound))
	ErrEventNotFound   = httpx.Coded("event_not_found", fmt.Errorf("%w: event not found", httpx.ErrNotFound))
	ErrEventCancelled  = httpx.Coded("event_cancelled", fmt.Errorf("%w: event is cancelled", httpx.ErrConflict))
	ErrNotHost         = httpx.Coded("not_event_host", fmt.Errorf("%w: only the host can verify a meetup", httpx.ErrForbidden))
	ErrQRExpired       = httpx.Coded("qr_expired", fmt.Errorf("%w: QR code has expired", httpx.ErrGone))
	ErrAlreadyVerified = httpx.Coded("meetup_already_verified", fmt.Errorf("%w: meetup already verified", httpx.ErrConflict))
	// ErrNotAttendee is promoted from an inline errors.New("unauthorized") — see
	// docs/mobile-team-requirements/phase6-events.md item 4 / phase9-design.md §9.B/B1.
	ErrNotAttendee = httpx.Coded("not_meetup_attendee", fmt.Errorf("%w: not the meetup attendee", httpx.ErrForbidden))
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

// meetupQRWindow is how long after an event starts its meetup QRs stay valid.
const meetupQRWindow = 2 * time.Hour

// CreateMeetup issues a meetup QR for an attendee. Host-only.
//
// This moved here from event.Service (GAPS #10): the meetups table now has one
// owner. internal/event calls it through a consumer-local interface satisfied
// by an adapter in cmd/api/main.go, so no cross-domain import is introduced.
func (s *Service) CreateMeetup(ctx context.Context, eventID, hostID, attendeeID uuid.UUID) (*Meetup, error) {
	e, err := s.repo.GetEvent(ctx, eventID)
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, ErrEventNotFound
	}
	if e.HostID != hostID {
		return nil, ErrNotHost
	}
	if e.Status != string(domain.EventStatusOpen) {
		return nil, ErrEventCancelled
	}

	expiresAt := e.StartsAt.Add(meetupQRWindow)
	token, err := generateQRToken(s.qrHMACSecret, eventID, attendeeID, expiresAt)
	if err != nil {
		return nil, err
	}

	m := &Meetup{
		ID:          uuid.New(),
		EventID:     eventID,
		HostID:      hostID,
		AttendeeID:  attendeeID,
		QRToken:     token,
		QRExpiresAt: expiresAt,
	}
	if err := s.repo.CreateMeetup(ctx, m); err != nil {
		return nil, err
	}
	return m, nil
}

// GetMeetupForAttendee returns the caller's own meetup for an event.
func (s *Service) GetMeetupForAttendee(ctx context.Context, eventID, attendeeID uuid.UUID) (*Meetup, error) {
	m, err := s.repo.GetMeetupByEventAndAttendee(ctx, eventID, attendeeID)
	if err != nil {
		return nil, err
	}
	if m == nil {
		return nil, ErrMeetupNotFound
	}
	return m, nil
}

// GetQRPayload returns the QR token and expiry for a meetup (attendee only).
func (s *Service) GetQRPayload(ctx context.Context, meetupID, userID uuid.UUID) (QRTokenResponse, error) {
	m, err := s.repo.GetMeetup(ctx, meetupID)
	if err != nil {
		return QRTokenResponse{}, err
	}
	if m == nil {
		return QRTokenResponse{}, ErrMeetupNotFound
	}
	if m.AttendeeID != userID {
		return QRTokenResponse{}, ErrNotAttendee
	}
	return QRTokenResponse{QRToken: m.QRToken, QRExpiresAt: m.QRExpiresAt}, nil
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
	// Re-derive the MAC from the stored row. Before GAPS #10 the token was
	// accepted purely on string equality with the meetups row, so the HMAC
	// secret gated nothing; now a token only redeems against the exact
	// (event, attendee, expiry) triple it was issued for. A mismatch is
	// indistinguishable from an unknown token, so it answers the same way.
	if !verifyQRToken(s.qrHMACSecret, m.QRToken, m.EventID, m.AttendeeID, m.QRExpiresAt) {
		return nil, ErrMeetupNotFound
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
