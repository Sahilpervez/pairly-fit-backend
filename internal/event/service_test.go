package event

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pairly/fit-backend/internal/domain"
)

// --- fakes -------------------------------------------------------------------

// fakeEventRepo implements EventRepository. Each method can be overridden via
// a function field; nil falls back to a safe zero-value default. Mirrors
// booking's fakeBookingRepo shape.
type fakeEventRepo struct {
	createEventFn                 func(ctx context.Context, e *Event) error
	getEventFn                    func(ctx context.Context, eventID uuid.UUID) (*Event, error)
	listEventsFn                  func(ctx context.Context, params ListEventsParams) ([]Event, error)
	joinEventFn                   func(ctx context.Context, eventID, userID uuid.UUID, status string) error
	getParticipantFn              func(ctx context.Context, eventID, userID uuid.UUID) (*EventParticipant, error)
	updateParticipantStatusFn     func(ctx context.Context, eventID, userID, hostID uuid.UUID, status string) error
	updateEventStatusFn           func(ctx context.Context, eventID, hostID uuid.UUID, status string) error
	getEventHostFn                func(ctx context.Context, eventID uuid.UUID) (uuid.UUID, error)
	getMeetupByQRTokenFn          func(ctx context.Context, token string) (*Meetup, error)
	createMeetupFn                func(ctx context.Context, m *Meetup) error
	getMeetupFn                   func(ctx context.Context, meetupID uuid.UUID) (*Meetup, error)
	getMeetupByEventAndAttendeeFn func(ctx context.Context, eventID, attendeeID uuid.UUID) (*Meetup, error)
	verifyMeetupFn                func(ctx context.Context, meetupID uuid.UUID) error
	listParticipantsFn            func(ctx context.Context, eventID uuid.UUID, statuses []string) ([]ParticipantRow, error)
	joinedEventIDsFn              func(ctx context.Context, eventIDs []uuid.UUID, userID uuid.UUID) ([]uuid.UUID, error)

	// call-count instrumentation for the N+1 assertion (B6)
	joinedEventIDsCalls int
}

func (r *fakeEventRepo) CreateEvent(ctx context.Context, e *Event) error {
	if r.createEventFn != nil {
		return r.createEventFn(ctx, e)
	}
	return nil
}

func (r *fakeEventRepo) GetEvent(ctx context.Context, id uuid.UUID) (*Event, error) {
	if r.getEventFn != nil {
		return r.getEventFn(ctx, id)
	}
	return nil, nil
}

func (r *fakeEventRepo) ListEvents(ctx context.Context, params ListEventsParams) ([]Event, error) {
	if r.listEventsFn != nil {
		return r.listEventsFn(ctx, params)
	}
	return nil, nil
}

func (r *fakeEventRepo) JoinEvent(ctx context.Context, eventID, userID uuid.UUID, status string) error {
	if r.joinEventFn != nil {
		return r.joinEventFn(ctx, eventID, userID, status)
	}
	return nil
}

func (r *fakeEventRepo) GetParticipant(ctx context.Context, eventID, userID uuid.UUID) (*EventParticipant, error) {
	if r.getParticipantFn != nil {
		return r.getParticipantFn(ctx, eventID, userID)
	}
	return nil, nil
}

func (r *fakeEventRepo) UpdateParticipantStatus(ctx context.Context, eventID, userID, hostID uuid.UUID, status string) error {
	if r.updateParticipantStatusFn != nil {
		return r.updateParticipantStatusFn(ctx, eventID, userID, hostID, status)
	}
	return nil
}

func (r *fakeEventRepo) UpdateEventStatus(ctx context.Context, eventID, hostID uuid.UUID, status string) error {
	if r.updateEventStatusFn != nil {
		return r.updateEventStatusFn(ctx, eventID, hostID, status)
	}
	return nil
}

func (r *fakeEventRepo) GetEventHost(ctx context.Context, eventID uuid.UUID) (uuid.UUID, error) {
	if r.getEventHostFn != nil {
		return r.getEventHostFn(ctx, eventID)
	}
	return uuid.Nil, nil
}

func (r *fakeEventRepo) GetMeetupByQRToken(ctx context.Context, token string) (*Meetup, error) {
	if r.getMeetupByQRTokenFn != nil {
		return r.getMeetupByQRTokenFn(ctx, token)
	}
	return nil, nil
}

func (r *fakeEventRepo) CreateMeetup(ctx context.Context, m *Meetup) error {
	if r.createMeetupFn != nil {
		return r.createMeetupFn(ctx, m)
	}
	return nil
}

func (r *fakeEventRepo) GetMeetup(ctx context.Context, meetupID uuid.UUID) (*Meetup, error) {
	if r.getMeetupFn != nil {
		return r.getMeetupFn(ctx, meetupID)
	}
	return nil, nil
}

func (r *fakeEventRepo) GetMeetupByEventAndAttendee(ctx context.Context, eventID, attendeeID uuid.UUID) (*Meetup, error) {
	if r.getMeetupByEventAndAttendeeFn != nil {
		return r.getMeetupByEventAndAttendeeFn(ctx, eventID, attendeeID)
	}
	return nil, nil
}

func (r *fakeEventRepo) VerifyMeetup(ctx context.Context, meetupID uuid.UUID) error {
	if r.verifyMeetupFn != nil {
		return r.verifyMeetupFn(ctx, meetupID)
	}
	return nil
}

func (r *fakeEventRepo) ListParticipants(ctx context.Context, eventID uuid.UUID, statuses []string) ([]ParticipantRow, error) {
	if r.listParticipantsFn != nil {
		return r.listParticipantsFn(ctx, eventID, statuses)
	}
	return nil, nil
}

func (r *fakeEventRepo) JoinedEventIDs(ctx context.Context, ids []uuid.UUID, userID uuid.UUID) ([]uuid.UUID, error) {
	r.joinedEventIDsCalls++
	if r.joinedEventIDsFn != nil {
		return r.joinedEventIDsFn(ctx, ids, userID)
	}
	return nil, nil
}

var _ EventRepository = (*fakeEventRepo)(nil)

// --- CancelEvent tests ---------------------------------------------------

// TestCancelEvent_WritesStatusCancelled is the regression test for GAPS #2:
// CancelEvent must actually write the status via UpdateEventStatus.
func TestCancelEvent_WritesStatusCancelled(t *testing.T) {
	eventID := uuid.New()
	hostID := uuid.New()

	var capturedStatus string
	repo := &fakeEventRepo{
		updateEventStatusFn: func(_ context.Context, _, _ uuid.UUID, status string) error {
			capturedStatus = status
			return nil
		},
	}
	svc := NewService(repo, "secret")

	err := svc.CancelEvent(context.Background(), eventID, hostID)
	require.NoError(t, err)
	assert.Equal(t, string(domain.EventStatusCancelled), capturedStatus)
}

func TestCancelEvent_NotHost_ReturnsErrNotHost(t *testing.T) {
	repo := &fakeEventRepo{
		updateEventStatusFn: func(_ context.Context, _, _ uuid.UUID, _ string) error {
			return ErrNotHost
		},
	}
	svc := NewService(repo, "secret")

	err := svc.CancelEvent(context.Background(), uuid.New(), uuid.New())
	require.ErrorIs(t, err, ErrNotHost)
}

func TestCancelEvent_NotFound_ReturnsErrEventNotFound(t *testing.T) {
	repo := &fakeEventRepo{
		updateEventStatusFn: func(_ context.Context, _, _ uuid.UUID, _ string) error {
			return ErrEventNotFound
		},
	}
	svc := NewService(repo, "secret")

	err := svc.CancelEvent(context.Background(), uuid.New(), uuid.New())
	require.ErrorIs(t, err, ErrEventNotFound)
}

// --- JoinEvent tests -------------------------------------------------------

func TestJoinEvent_CancelledEvent_ReturnsErrEventCancelled(t *testing.T) {
	eventID := uuid.New()
	userID := uuid.New()

	joinCalled := false
	repo := &fakeEventRepo{
		getParticipantFn: func(_ context.Context, _, _ uuid.UUID) (*EventParticipant, error) {
			return nil, nil
		},
		getEventFn: func(_ context.Context, id uuid.UUID) (*Event, error) {
			return &Event{ID: id, Kind: string(domain.EventKindEvent), Status: string(domain.EventStatusCancelled)}, nil
		},
		joinEventFn: func(_ context.Context, _, _ uuid.UUID, _ string) error {
			joinCalled = true
			return nil
		},
	}
	svc := NewService(repo, "secret")

	err := svc.JoinEvent(context.Background(), eventID, userID)
	require.ErrorIs(t, err, ErrEventCancelled)
	assert.False(t, joinCalled, "JoinEvent repo insert must not be called on a cancelled event")
}

func TestJoinEvent_OpenEvent_Success(t *testing.T) {
	eventID := uuid.New()
	userID := uuid.New()

	var capturedStatus string
	repo := &fakeEventRepo{
		getParticipantFn: func(_ context.Context, _, _ uuid.UUID) (*EventParticipant, error) {
			return nil, nil
		},
		getEventFn: func(_ context.Context, id uuid.UUID) (*Event, error) {
			return &Event{ID: id, Kind: string(domain.EventKindEvent), Status: string(domain.EventStatusOpen)}, nil
		},
		joinEventFn: func(_ context.Context, _, _ uuid.UUID, status string) error {
			capturedStatus = status
			return nil
		},
	}
	svc := NewService(repo, "secret")

	err := svc.JoinEvent(context.Background(), eventID, userID)
	require.NoError(t, err)
	assert.Equal(t, string(domain.ParticipantRequested), capturedStatus)

	// partner_request kind auto-accepts.
	repo2 := &fakeEventRepo{
		getParticipantFn: func(_ context.Context, _, _ uuid.UUID) (*EventParticipant, error) {
			return nil, nil
		},
		getEventFn: func(_ context.Context, id uuid.UUID) (*Event, error) {
			return &Event{ID: id, Kind: string(domain.EventKindPartnerRequest), Status: string(domain.EventStatusOpen)}, nil
		},
		joinEventFn: func(_ context.Context, _, _ uuid.UUID, status string) error {
			capturedStatus = status
			return nil
		},
	}
	svc2 := NewService(repo2, "secret")
	err = svc2.JoinEvent(context.Background(), eventID, userID)
	require.NoError(t, err)
	assert.Equal(t, string(domain.ParticipantAccepted), capturedStatus)
}

func TestJoinEvent_AlreadyJoined_ReturnsErrAlreadyJoined(t *testing.T) {
	getEventCalled := false
	repo := &fakeEventRepo{
		getParticipantFn: func(_ context.Context, _, _ uuid.UUID) (*EventParticipant, error) {
			return &EventParticipant{}, nil
		},
		getEventFn: func(_ context.Context, id uuid.UUID) (*Event, error) {
			getEventCalled = true
			return &Event{ID: id, Status: string(domain.EventStatusOpen)}, nil
		},
	}
	svc := NewService(repo, "secret")

	err := svc.JoinEvent(context.Background(), uuid.New(), uuid.New())
	require.ErrorIs(t, err, ErrAlreadyJoined)
	assert.False(t, getEventCalled, "existing-participant short-circuit happens before GetEvent")
}

// --- CreateMeetup tests -----------------------------------------------------

func TestCreateMeetup_CancelledEvent_ReturnsErrEventCancelled(t *testing.T) {
	eventID := uuid.New()
	hostID := uuid.New()

	createCalled := false
	repo := &fakeEventRepo{
		getEventFn: func(_ context.Context, id uuid.UUID) (*Event, error) {
			return &Event{ID: id, HostID: hostID, Status: string(domain.EventStatusCancelled)}, nil
		},
		createMeetupFn: func(_ context.Context, _ *Meetup) error {
			createCalled = true
			return nil
		},
	}
	svc := NewService(repo, "secret")

	_, err := svc.CreateMeetup(context.Background(), eventID, hostID, uuid.New())
	require.ErrorIs(t, err, ErrEventCancelled)
	assert.False(t, createCalled)
}

func TestCreateMeetup_NotHost_ReturnsErrNotHost(t *testing.T) {
	eventID := uuid.New()
	hostID := uuid.New()
	other := uuid.New()

	repo := &fakeEventRepo{
		getEventFn: func(_ context.Context, id uuid.UUID) (*Event, error) {
			return &Event{ID: id, HostID: hostID, Status: string(domain.EventStatusOpen)}, nil
		},
	}
	svc := NewService(repo, "secret")

	_, err := svc.CreateMeetup(context.Background(), eventID, other, uuid.New())
	require.ErrorIs(t, err, ErrNotHost)
}

// --- GetEvent tests ----------------------------------------------------------

func TestGetEvent_WithLatLng_PopulatesDistanceKm(t *testing.T) {
	eventID := uuid.New()
	lat, lng := 12.9, 77.6

	repo := &fakeEventRepo{
		getEventFn: func(_ context.Context, id uuid.UUID) (*Event, error) {
			return &Event{ID: id, Lat: &lat, Lng: &lng}, nil
		},
	}
	svc := NewService(repo, "secret")

	viewerLat, viewerLng := 13.0, 77.7
	resp, err := svc.GetEvent(context.Background(), eventID, &viewerLat, &viewerLng)
	require.NoError(t, err)
	assert.Greater(t, resp.DistanceKm, 0.0)
}

func TestGetEvent_NoLatLng_DistanceKmZero(t *testing.T) {
	eventID := uuid.New()
	lat, lng := 12.9, 77.6

	repo := &fakeEventRepo{
		getEventFn: func(_ context.Context, id uuid.UUID) (*Event, error) {
			return &Event{ID: id, Lat: &lat, Lng: &lng}, nil
		},
	}
	svc := NewService(repo, "secret")

	resp, err := svc.GetEvent(context.Background(), eventID, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, 0.0, resp.DistanceKm)
}

func TestGetEvent_NotFound_ReturnsErrEventNotFound(t *testing.T) {
	repo := &fakeEventRepo{
		getEventFn: func(_ context.Context, _ uuid.UUID) (*Event, error) {
			return nil, nil
		},
	}
	svc := NewService(repo, "secret")

	_, err := svc.GetEvent(context.Background(), uuid.New(), nil, nil)
	require.ErrorIs(t, err, ErrEventNotFound)
}

// --- ListParticipants tests --------------------------------------------------

func TestListParticipants_Host_SeesAllStatuses(t *testing.T) {
	eventID := uuid.New()
	hostID := uuid.New()

	var capturedStatuses []string
	repo := &fakeEventRepo{
		getEventFn: func(_ context.Context, id uuid.UUID) (*Event, error) {
			return &Event{ID: id, HostID: hostID}, nil
		},
		listParticipantsFn: func(_ context.Context, _ uuid.UUID, statuses []string) ([]ParticipantRow, error) {
			capturedStatuses = statuses
			return nil, nil
		},
	}
	svc := NewService(repo, "secret")

	_, err := svc.ListParticipants(context.Background(), eventID, hostID)
	require.NoError(t, err)
	assert.Empty(t, capturedStatuses, "host view passes no status filter (all statuses)")
}

func TestListParticipants_NonHost_SeesOnlyAccepted(t *testing.T) {
	eventID := uuid.New()
	hostID := uuid.New()
	viewer := uuid.New()

	var capturedStatuses []string
	repo := &fakeEventRepo{
		getEventFn: func(_ context.Context, id uuid.UUID) (*Event, error) {
			return &Event{ID: id, HostID: hostID}, nil
		},
		listParticipantsFn: func(_ context.Context, _ uuid.UUID, statuses []string) ([]ParticipantRow, error) {
			capturedStatuses = statuses
			return nil, nil
		},
	}
	svc := NewService(repo, "secret")

	_, err := svc.ListParticipants(context.Background(), eventID, viewer)
	require.NoError(t, err)
	assert.Equal(t, []string{string(domain.ParticipantAccepted)}, capturedStatuses)
}

func TestListParticipants_NoRows_ReturnsEmptySliceNotNil(t *testing.T) {
	repo := &fakeEventRepo{
		getEventFn: func(_ context.Context, id uuid.UUID) (*Event, error) {
			return &Event{ID: id, HostID: uuid.New()}, nil
		},
		listParticipantsFn: func(_ context.Context, _ uuid.UUID, _ []string) ([]ParticipantRow, error) {
			return nil, nil
		},
	}
	svc := NewService(repo, "secret")

	resp, err := svc.ListParticipants(context.Background(), uuid.New(), uuid.New())
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Len(t, resp, 0)
}

func TestListParticipants_EventNotFound_ReturnsErrEventNotFound(t *testing.T) {
	repo := &fakeEventRepo{
		getEventFn: func(_ context.Context, _ uuid.UUID) (*Event, error) {
			return nil, nil
		},
	}
	svc := NewService(repo, "secret")

	_, err := svc.ListParticipants(context.Background(), uuid.New(), uuid.New())
	require.ErrorIs(t, err, ErrEventNotFound)
}

func TestListParticipants_MapsDisplayNameNilToEmptyString(t *testing.T) {
	hostID := uuid.New()
	photoURL := "https://example.com/p.jpg"
	repo := &fakeEventRepo{
		getEventFn: func(_ context.Context, id uuid.UUID) (*Event, error) {
			return &Event{ID: id, HostID: hostID}, nil
		},
		listParticipantsFn: func(_ context.Context, _ uuid.UUID, _ []string) ([]ParticipantRow, error) {
			return []ParticipantRow{
				{UserID: uuid.New(), Status: "accepted", DisplayName: nil, PhotoURL: &photoURL},
			}, nil
		},
	}
	svc := NewService(repo, "secret")

	resp, err := svc.ListParticipants(context.Background(), uuid.New(), hostID)
	require.NoError(t, err)
	require.Len(t, resp, 1)
	assert.Equal(t, "", resp[0].DisplayName)
	require.NotNil(t, resp[0].PhotoURL)
	assert.Equal(t, photoURL, *resp[0].PhotoURL)
}

// --- GetMyMeetup tests -------------------------------------------------------

func TestGetMyMeetup_Found(t *testing.T) {
	expiresAt, err := time.Parse(time.RFC3339, "2026-08-01T00:00:00Z")
	require.NoError(t, err)
	m := &Meetup{
		ID:          uuid.New(),
		EventID:     uuid.New(),
		HostID:      uuid.New(),
		AttendeeID:  uuid.New(),
		QRToken:     "tok",
		QRExpiresAt: expiresAt,
	}
	repo := &fakeEventRepo{
		getMeetupByEventAndAttendeeFn: func(_ context.Context, _, _ uuid.UUID) (*Meetup, error) {
			return m, nil
		},
	}
	svc := NewService(repo, "secret")

	resp, err := svc.GetMyMeetup(context.Background(), m.EventID, m.AttendeeID)
	require.NoError(t, err)
	assert.Equal(t, m.ID, resp.ID)
	assert.Equal(t, m.EventID, resp.EventID)
	assert.Equal(t, m.HostID, resp.HostID)
	assert.Equal(t, m.AttendeeID, resp.AttendeeID)
	assert.Equal(t, m.QRToken, resp.QRToken)

	data, err := json.Marshal(resp)
	require.NoError(t, err)
	assert.False(t, strings.Contains(string(data), "created_at"), "MeetupResponse must not leak created_at")
}

func TestGetMyMeetup_NotFound_ReturnsErrMeetupNotFound(t *testing.T) {
	repo := &fakeEventRepo{
		getMeetupByEventAndAttendeeFn: func(_ context.Context, _, _ uuid.UUID) (*Meetup, error) {
			return nil, nil
		},
	}
	svc := NewService(repo, "secret")

	_, err := svc.GetMyMeetup(context.Background(), uuid.New(), uuid.New())
	require.ErrorIs(t, err, ErrMeetupNotFound)
}

// --- ListEvents tests --------------------------------------------------------

func TestListEvents_SetsIsJoined_OneBatchedCall(t *testing.T) {
	e1, e2, e3 := uuid.New(), uuid.New(), uuid.New()
	viewer := uuid.New()

	repo := &fakeEventRepo{
		listEventsFn: func(_ context.Context, _ ListEventsParams) ([]Event, error) {
			return []Event{{ID: e1}, {ID: e2}, {ID: e3}}, nil
		},
		joinedEventIDsFn: func(_ context.Context, _ []uuid.UUID, _ uuid.UUID) ([]uuid.UUID, error) {
			return []uuid.UUID{e1, e3}, nil
		},
	}
	svc := NewService(repo, "secret")

	resp, err := svc.ListEvents(context.Background(), viewer, ListEventsParams{})
	require.NoError(t, err)
	require.Len(t, resp, 3)
	assert.Equal(t, 1, repo.joinedEventIDsCalls, "IsJoined must be populated via one batched call")

	joined := map[uuid.UUID]bool{}
	for _, r := range resp {
		joined[r.ID] = r.IsJoined
	}
	assert.True(t, joined[e1])
	assert.False(t, joined[e2])
	assert.True(t, joined[e3])
}

func TestListEvents_EmptyList_SkipsJoinedLookup(t *testing.T) {
	repo := &fakeEventRepo{
		listEventsFn: func(_ context.Context, _ ListEventsParams) ([]Event, error) {
			return []Event{}, nil
		},
	}
	svc := NewService(repo, "secret")

	resp, err := svc.ListEvents(context.Background(), uuid.New(), ListEventsParams{})
	require.NoError(t, err)
	assert.Len(t, resp, 0)
	assert.Equal(t, 0, repo.joinedEventIDsCalls)
}

// --- CreateEvent tests -------------------------------------------------------

func TestCreateEvent_ReturnsEventResponseWithParsedFields(t *testing.T) {
	hostID := uuid.New()
	var captured *Event
	repo := &fakeEventRepo{
		createEventFn: func(_ context.Context, e *Event) error {
			captured = e
			return nil
		},
	}
	svc := NewService(repo, "secret")

	req := CreateEventRequest{
		Kind:     string(domain.EventKindEvent),
		Sport:    "running",
		Title:    "Morning run",
		StartsAt: "2026-08-01T06:00:00Z",
	}
	resp, err := svc.CreateEvent(context.Background(), hostID, req)
	require.NoError(t, err)
	require.NotNil(t, captured)

	assert.Equal(t, req.Kind, resp.Kind)
	assert.Equal(t, req.Sport, resp.Sport)
	assert.Equal(t, req.Title, resp.Title)
	assert.Equal(t, "2026-08-01T06:00:00Z", resp.StartsAt.Format("2006-01-02T15:04:05Z"))
	assert.Equal(t, "open", resp.Status)
}
