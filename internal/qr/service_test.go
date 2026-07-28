package qr

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeQRRepo implements QRRepository. Each method can be overridden via a
// function field; nil falls back to a safe zero-value default.
type fakeQRRepo struct {
	getMeetupByQRTokenFn func(ctx context.Context, token string) (*Meetup, error)
	getMeetupFn          func(ctx context.Context, meetupID uuid.UUID) (*Meetup, error)
	verifyMeetupFn       func(ctx context.Context, meetupID uuid.UUID) error
	getEventFn           func(ctx context.Context, eventID uuid.UUID) (*Event, error)
	createMeetupFn       func(ctx context.Context, m *Meetup) error
	getByEventAttendeeFn func(ctx context.Context, eventID, attendeeID uuid.UUID) (*Meetup, error)
}

func (r *fakeQRRepo) CreateMeetup(ctx context.Context, m *Meetup) error {
	if r.createMeetupFn != nil {
		return r.createMeetupFn(ctx, m)
	}
	return nil
}

func (r *fakeQRRepo) GetMeetupByEventAndAttendee(ctx context.Context, eventID, attendeeID uuid.UUID) (*Meetup, error) {
	if r.getByEventAttendeeFn != nil {
		return r.getByEventAttendeeFn(ctx, eventID, attendeeID)
	}
	return nil, nil
}

func (r *fakeQRRepo) GetMeetupByQRToken(ctx context.Context, token string) (*Meetup, error) {
	if r.getMeetupByQRTokenFn != nil {
		return r.getMeetupByQRTokenFn(ctx, token)
	}
	return nil, nil
}

func (r *fakeQRRepo) GetMeetup(ctx context.Context, meetupID uuid.UUID) (*Meetup, error) {
	if r.getMeetupFn != nil {
		return r.getMeetupFn(ctx, meetupID)
	}
	return nil, nil
}

func (r *fakeQRRepo) VerifyMeetup(ctx context.Context, meetupID uuid.UUID) error {
	if r.verifyMeetupFn != nil {
		return r.verifyMeetupFn(ctx, meetupID)
	}
	return nil
}

func (r *fakeQRRepo) GetEvent(ctx context.Context, eventID uuid.UUID) (*Event, error) {
	if r.getEventFn != nil {
		return r.getEventFn(ctx, eventID)
	}
	return nil, nil
}

var _ QRRepository = (*fakeQRRepo)(nil)

// --- GetQRPayload tests ------------------------------------------------------

func TestGetQRPayload_Success(t *testing.T) {
	attendeeID := uuid.New()
	expiresAt := time.Now().Add(time.Hour)
	m := &Meetup{ID: uuid.New(), AttendeeID: attendeeID, QRToken: "tok123", QRExpiresAt: expiresAt}

	repo := &fakeQRRepo{
		getMeetupFn: func(_ context.Context, _ uuid.UUID) (*Meetup, error) {
			return m, nil
		},
	}
	svc := NewService(repo, "secret")

	resp, err := svc.GetQRPayload(context.Background(), m.ID, attendeeID)
	require.NoError(t, err)
	assert.Equal(t, "tok123", resp.QRToken)
	assert.True(t, expiresAt.Equal(resp.QRExpiresAt))
}

func TestGetQRPayload_NotAttendee_ReturnsErrNotAttendee(t *testing.T) {
	m := &Meetup{ID: uuid.New(), AttendeeID: uuid.New()}
	repo := &fakeQRRepo{
		getMeetupFn: func(_ context.Context, _ uuid.UUID) (*Meetup, error) {
			return m, nil
		},
	}
	svc := NewService(repo, "secret")

	_, err := svc.GetQRPayload(context.Background(), m.ID, uuid.New() /* not attendee */)
	require.ErrorIs(t, err, ErrNotAttendee)
}

func TestGetQRPayload_MeetupNotFound_ReturnsErrMeetupNotFound(t *testing.T) {
	repo := &fakeQRRepo{
		getMeetupFn: func(_ context.Context, _ uuid.UUID) (*Meetup, error) {
			return nil, nil
		},
	}
	svc := NewService(repo, "secret")

	_, err := svc.GetQRPayload(context.Background(), uuid.New(), uuid.New())
	require.ErrorIs(t, err, ErrMeetupNotFound)
}

// issuedMeetup builds a meetup carrying a token this secret really issued for
// it, so the VerifyQR MAC re-derivation accepts it.
func issuedMeetup(t *testing.T, secret string, hostID uuid.UUID, expiresAt time.Time) *Meetup {
	t.Helper()
	eventID, attendeeID := uuid.New(), uuid.New()
	token, err := generateQRToken(secret, eventID, attendeeID, expiresAt)
	require.NoError(t, err)
	return &Meetup{
		ID:          uuid.New(),
		EventID:     eventID,
		HostID:      hostID,
		AttendeeID:  attendeeID,
		QRToken:     token,
		QRExpiresAt: expiresAt,
	}
}

// --- VerifyQR tests ----------------------------------------------------------

func TestVerifyQR_Success(t *testing.T) {
	hostID := uuid.New()
	m := issuedMeetup(t, "secret", hostID, time.Now().Add(time.Hour))
	meetupID := m.ID

	var verifiedID uuid.UUID
	repo := &fakeQRRepo{
		getMeetupByQRTokenFn: func(_ context.Context, _ string) (*Meetup, error) {
			return m, nil
		},
		verifyMeetupFn: func(_ context.Context, id uuid.UUID) error {
			verifiedID = id
			return nil
		},
	}
	svc := NewService(repo, "secret")

	resp, err := svc.VerifyQR(context.Background(), hostID, "tok")
	require.NoError(t, err)
	assert.Equal(t, meetupID, verifiedID)
	assert.NotEmpty(t, resp.VerifiedAt)
}

func TestVerifyQR_NotHost_ReturnsErrNotHost(t *testing.T) {
	m := issuedMeetup(t, "secret", uuid.New(), time.Now().Add(time.Hour))
	repo := &fakeQRRepo{
		getMeetupByQRTokenFn: func(_ context.Context, _ string) (*Meetup, error) {
			return m, nil
		},
	}
	svc := NewService(repo, "secret")

	_, err := svc.VerifyQR(context.Background(), uuid.New() /* not host */, "tok")
	require.ErrorIs(t, err, ErrNotHost)
}

func TestVerifyQR_Expired_ReturnsErrQRExpired(t *testing.T) {
	hostID := uuid.New()
	m := issuedMeetup(t, "secret", hostID, time.Now().Add(-time.Hour))
	repo := &fakeQRRepo{
		getMeetupByQRTokenFn: func(_ context.Context, _ string) (*Meetup, error) {
			return m, nil
		},
	}
	svc := NewService(repo, "secret")

	_, err := svc.VerifyQR(context.Background(), hostID, "tok")
	require.ErrorIs(t, err, ErrQRExpired)
}

func TestVerifyQR_AlreadyVerified_ReturnsErrAlreadyVerified(t *testing.T) {
	hostID := uuid.New()
	verifiedAt := time.Now()
	m := issuedMeetup(t, "secret", hostID, time.Now().Add(time.Hour))
	m.VerifiedAt = &verifiedAt
	repo := &fakeQRRepo{
		getMeetupByQRTokenFn: func(_ context.Context, _ string) (*Meetup, error) {
			return m, nil
		},
	}
	svc := NewService(repo, "secret")

	_, err := svc.VerifyQR(context.Background(), hostID, "tok")
	require.ErrorIs(t, err, ErrAlreadyVerified)
}

func TestVerifyQR_TokenNotFound_ReturnsErrMeetupNotFound(t *testing.T) {
	repo := &fakeQRRepo{
		getMeetupByQRTokenFn: func(_ context.Context, _ string) (*Meetup, error) {
			return nil, nil
		},
	}
	svc := NewService(repo, "secret")

	_, err := svc.VerifyQR(context.Background(), uuid.New(), "tok")
	require.ErrorIs(t, err, ErrMeetupNotFound)
}
