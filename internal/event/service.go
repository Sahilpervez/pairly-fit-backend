package event

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/domain"
	"github.com/pairly/fit-backend/internal/platform/geo"
	"github.com/pairly/fit-backend/internal/platform/httpx"
)

// ErrMeetupNotFound/ErrQRExpired/ErrAlreadyVerified are unused by any function
// in this package today — they exist for the cross-package parity contract
// with internal/qr's duplicate sentinels (rule #1 forbids importing across
// domains, so both packages declare their own). Do not remove them.
var (
	ErrEventNotFound   = httpx.Coded("event_not_found", fmt.Errorf("%w: event not found", httpx.ErrNotFound))
	ErrAlreadyJoined   = httpx.Coded("already_joined", fmt.Errorf("%w: already joined this event", httpx.ErrConflict))
	ErrEventCancelled  = httpx.Coded("event_cancelled", fmt.Errorf("%w: event is cancelled", httpx.ErrConflict))
	ErrMeetupNotFound  = httpx.Coded("meetup_not_found", fmt.Errorf("%w: meetup not found", httpx.ErrNotFound))
	ErrQRExpired       = httpx.Coded("qr_expired", fmt.Errorf("%w: QR code has expired", httpx.ErrGone))
	ErrAlreadyVerified = httpx.Coded("meetup_already_verified", fmt.Errorf("%w: meetup already verified", httpx.ErrConflict))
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
func (s *Service) CreateEvent(ctx context.Context, hostID uuid.UUID, req CreateEventRequest) (EventResponse, error) {
	startsAt, err := time.Parse(time.RFC3339, req.StartsAt)
	if err != nil {
		return EventResponse{}, fmt.Errorf("invalid starts_at format: %w", err)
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
		return EventResponse{}, err
	}
	return s.toEventResponse(e, nil, nil), nil
}

// ListEvents returns events filtered by sport, kind, location, and time range.
// IsJoined is populated via a single batched repo call keyed on the listed
// event IDs — never a per-event lookup.
func (s *Service) ListEvents(ctx context.Context, viewerID uuid.UUID, params ListEventsParams) ([]EventResponse, error) {
	events, err := s.repo.ListEvents(ctx, params)
	if err != nil {
		return nil, err
	}

	eventIDs := make([]uuid.UUID, len(events))
	for i, e := range events {
		eventIDs[i] = e.ID
	}
	var joinedSet map[uuid.UUID]bool
	if len(eventIDs) > 0 {
		joined, err := s.repo.JoinedEventIDs(ctx, eventIDs, viewerID)
		if err != nil {
			return nil, err
		}
		joinedSet = make(map[uuid.UUID]bool, len(joined))
		for _, id := range joined {
			joinedSet[id] = true
		}
	}

	responses := make([]EventResponse, 0, len(events))
	for _, e := range events {
		resp := s.toEventResponse(&e, params.Lat, params.Lng)
		resp.IsJoined = joinedSet[e.ID]
		responses = append(responses, resp)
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

func toMeetupResponse(m *Meetup) MeetupResponse {
	return MeetupResponse{
		ID:          m.ID,
		EventID:     m.EventID,
		HostID:      m.HostID,
		AttendeeID:  m.AttendeeID,
		QRToken:     m.QRToken,
		QRExpiresAt: m.QRExpiresAt,
		VerifiedAt:  m.VerifiedAt,
	}
}

func toParticipantResponse(r ParticipantRow) ParticipantResponse {
	displayName := ""
	if r.DisplayName != nil {
		displayName = *r.DisplayName
	}
	return ParticipantResponse{
		UserID:      r.UserID,
		Status:      r.Status,
		JoinedAt:    r.JoinedAt,
		DisplayName: displayName,
		PhotoURL:    r.PhotoURL,
	}
}

// GetEvent returns a single event by ID. viewerLat/viewerLng are optional and,
// when both present, populate DistanceKm on the response.
func (s *Service) GetEvent(ctx context.Context, eventID uuid.UUID, viewerLat, viewerLng *float64) (EventResponse, error) {
	e, err := s.repo.GetEvent(ctx, eventID)
	if err != nil {
		return EventResponse{}, err
	}
	if e == nil {
		return EventResponse{}, ErrEventNotFound
	}
	return s.toEventResponse(e, viewerLat, viewerLng), nil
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
	if e.Status != string(domain.EventStatusOpen) {
		return ErrEventCancelled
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

// CancelEvent cancels an event (host only). The host check and the status
// write happen inside one repo round trip (UpdateEventStatus) so they cannot
// interleave with a concurrent request on the same event.
func (s *Service) CancelEvent(ctx context.Context, eventID, hostID uuid.UUID) error {
	return s.repo.UpdateEventStatus(ctx, eventID, hostID, string(domain.EventStatusCancelled))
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
	if e.Status != string(domain.EventStatusOpen) {
		return nil, ErrEventCancelled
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

// ListParticipants returns an event's participants. The host sees every
// status; a non-host sees only accepted participants — this is what powers
// the attendee-count/avatar-stack UI without exposing pending requests to
// non-hosts. Returns an empty (never nil) slice when there are no matching
// rows; the caller (handler) must respond 200, never 404, in that case.
func (s *Service) ListParticipants(ctx context.Context, eventID, viewerID uuid.UUID) ([]ParticipantResponse, error) {
	e, err := s.repo.GetEvent(ctx, eventID)
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, ErrEventNotFound
	}

	var statuses []string
	if e.HostID != viewerID {
		statuses = []string{string(domain.ParticipantAccepted)}
	}

	rows, err := s.repo.ListParticipants(ctx, eventID, statuses)
	if err != nil {
		return nil, err
	}

	resp := make([]ParticipantResponse, 0, len(rows))
	for _, r := range rows {
		resp = append(resp, toParticipantResponse(r))
	}
	return resp, nil
}

// GetMyMeetup returns the caller's own meetup for an event (attendee-scoped).
func (s *Service) GetMyMeetup(ctx context.Context, eventID, attendeeID uuid.UUID) (MeetupResponse, error) {
	m, err := s.repo.GetMeetupByEventAndAttendee(ctx, eventID, attendeeID)
	if err != nil {
		return MeetupResponse{}, err
	}
	if m == nil {
		return MeetupResponse{}, ErrMeetupNotFound
	}
	return toMeetupResponse(m), nil
}

// generateQRToken creates an HMAC-SHA256 token for a meetup.
func generateQRToken(secret string, eventID uuid.UUID, attendeeID uuid.UUID, expiresAt time.Time) string {
	h := hmac.New(sha256.New, []byte(secret))
	h.Write([]byte(eventID.String() + ":" + attendeeID.String() + ":" + fmt.Sprintf("%d", expiresAt.Unix())))
	return hex.EncodeToString(h.Sum(nil))
}
