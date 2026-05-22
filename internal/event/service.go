package event

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/domain"
	"github.com/pairly/fit-backend/internal/platform/geo"
)

var (
	ErrEventNotFound    = errors.New("event not found")
	ErrAlreadyJoined    = errors.New("already joined this event")
	ErrMeetupNotFound  = errors.New("meetup not found")
	ErrQRExpired       = errors.New("QR code has expired")
	ErrAlreadyVerified = errors.New("meetup already verified")
)

// Service handles event business logic.
type Service struct {
	repo         EventRepository
	qrHMACSecret string
}

// NewService creates a new event Service.
func NewService(repo EventRepository, qrHMACSecret string) *Service {
	return &Service{
		repo:         repo,
		qrHMACSecret: qrHMACSecret,
	}
}

// CreateEvent creates a new event hosted by the given user.
func (s *Service) CreateEvent(ctx context.Context, hostID uuid.UUID, req CreateEventRequest) (*Event, error) {
	startsAt, err := time.Parse(time.RFC3339, req.StartsAt)
	if err != nil {
		return nil, fmt.Errorf("invalid starts_at format: %w", err)
	}

	var geohashStr *string
	if req.Lat != nil && req.Lng != nil {
		h := geo.Encode(*req.Lat, *req.Lng)
		geohashStr = &h
	}

	e := &Event{
		ID:          uuid.New(),
		HostID:      hostID,
		Kind:        req.Kind,
		Sport:       req.Sport,
		Title:       req.Title,
		Description: req.Description,
		Lat:         req.Lat,
		Lng:         req.Lng,
		Geohash:     geohashStr,
		Address:     req.Address,
		StartsAt:    startsAt,
		MaxParts:    req.MaxParts,
		Status:      string(domain.EventStatusOpen),
	}

	if err := s.repo.CreateEvent(ctx, e); err != nil {
		return nil, err
	}
	return e, nil
}

// ListEvents returns events filtered by sport, kind, location, and time range.
func (s *Service) ListEvents(ctx context.Context, params ListEventsParams) ([]EventResponse, error) {
	events, err := s.repo.ListEvents(ctx, params)
	if err != nil {
		return nil, err
	}

	var responses []EventResponse
	for _, e := range events {
		responses = append(responses, s.toEventResponse(&e, params.Lat, params.Lng))
	}
	return responses, nil
}

func (s *Service) toEventResponse(e *Event, viewerLat, viewerLng *float64) EventResponse {
	resp := EventResponse{
		ID:          e.ID,
		HostID:      e.HostID,
		Kind:        e.Kind,
		Sport:       e.Sport,
		Title:       e.Title,
		Description: e.Description,
		Lat:         e.Lat,
		Lng:         e.Lng,
		Address:     e.Address,
		StartsAt:    e.StartsAt,
		MaxParts:    e.MaxParts,
		Status:      e.Status,
	}
	if viewerLat != nil && viewerLng != nil && e.Lat != nil && e.Lng != nil {
		resp.DistanceKm = geo.Distance(*viewerLat, *viewerLng, *e.Lat, *e.Lng)
	}
	return resp
}

// GetEvent returns a single event by ID.
func (s *Service) GetEvent(ctx context.Context, eventID uuid.UUID) (*Event, error) {
	e, err := s.repo.GetEvent(ctx, eventID)
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, ErrEventNotFound
	}
	return e, nil
}

// JoinEvent adds a participant to an event.
func (s *Service) JoinEvent(ctx context.Context, eventID, userID uuid.UUID) error {
	existing, err := s.repo.GetParticipant(ctx, eventID, userID)
	if err != nil {
		return err
	}
	if existing != nil {
		return ErrAlreadyJoined
	}

	e, err := s.repo.GetEvent(ctx, eventID)
	if err != nil {
		return err
	}
	if e == nil {
		return ErrEventNotFound
	}

	status := string(domain.ParticipantRequested)
	if e.Kind == string(domain.EventKindPartnerRequest) {
		status = string(domain.ParticipantAccepted)
	}

	return s.repo.JoinEvent(ctx, eventID, userID, status)
}

// AcceptParticipant approves a join request (host only).
func (s *Service) AcceptParticipant(ctx context.Context, eventID, userID, hostID uuid.UUID) error {
	return s.repo.UpdateParticipantStatus(ctx, eventID, userID, hostID, string(domain.ParticipantAccepted))
}

// DeclineParticipant declines a join request (host only).
func (s *Service) DeclineParticipant(ctx context.Context, eventID, userID, hostID uuid.UUID) error {
	return s.repo.UpdateParticipantStatus(ctx, eventID, userID, hostID, string(domain.ParticipantDeclined))
}

// CancelEvent cancels an event (host only).
func (s *Service) CancelEvent(ctx context.Context, eventID, hostID uuid.UUID) error {
	e, err := s.repo.GetEvent(ctx, eventID)
	if err != nil {
		return err
	}
	if e == nil {
		return ErrEventNotFound
	}
	if e.HostID != hostID {
		return ErrNotHost
	}
	return nil
}

// CreateMeetup generates a meetup QR token for an attendee.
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

	expiresAt := e.StartsAt.Add(2 * time.Hour)
	token := generateQRToken(s.qrHMACSecret, eventID, attendeeID, expiresAt)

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

// generateQRToken creates an HMAC-SHA256 token for a meetup.
func generateQRToken(secret string, eventID uuid.UUID, attendeeID uuid.UUID, expiresAt time.Time) string {
	h := hmac.New(sha256.New, []byte(secret))
	h.Write([]byte(eventID.String() + ":" + attendeeID.String() + ":" + fmt.Sprintf("%d", expiresAt.Unix())))
	return hex.EncodeToString(h.Sum(nil))
}