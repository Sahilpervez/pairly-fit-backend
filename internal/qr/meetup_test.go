package qr

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ---------------------------------------------------------------------------
// CreateMeetup — the host/status checks that moved here from internal/event
// when this package became the sole owner of the meetups table (GAPS #10).
// ---------------------------------------------------------------------------

func TestCreateMeetup_Success(t *testing.T) {
	hostID, attendeeID, eventID := uuid.New(), uuid.New(), uuid.New()
	startsAt := time.Now().Add(24 * time.Hour).Truncate(time.Second)

	var created *Meetup
	repo := &fakeQRRepo{
		getEventFn: func(_ context.Context, id uuid.UUID) (*Event, error) {
			return &Event{ID: id, HostID: hostID, Status: string(domain.EventStatusOpen), StartsAt: startsAt}, nil
		},
		createMeetupFn: func(_ context.Context, m *Meetup) error {
			created = m
			return nil
		},
	}
	svc := NewService(repo, "secret")

	m, err := svc.CreateMeetup(context.Background(), eventID, hostID, attendeeID)
	require.NoError(t, err)
	require.NotNil(t, created)

	assert.Equal(t, eventID, m.EventID)
	assert.Equal(t, hostID, m.HostID)
	assert.Equal(t, attendeeID, m.AttendeeID)
	assert.True(t, startsAt.Add(meetupQRWindow).Equal(m.QRExpiresAt))
	assert.True(t, verifyQRToken("secret", m.QRToken, eventID, attendeeID, m.QRExpiresAt),
		"an issued token must verify against the facts it was issued for")
}

func TestCreateMeetup_NotHost(t *testing.T) {
	repo := &fakeQRRepo{
		getEventFn: func(_ context.Context, id uuid.UUID) (*Event, error) {
			return &Event{ID: id, HostID: uuid.New(), Status: string(domain.EventStatusOpen), StartsAt: time.Now()}, nil
		},
		createMeetupFn: func(_ context.Context, _ *Meetup) error {
			t.Fatal("a non-host must not be able to issue a meetup QR")
			return nil
		},
	}
	svc := NewService(repo, "secret")

	_, err := svc.CreateMeetup(context.Background(), uuid.New(), uuid.New(), uuid.New())
	require.ErrorIs(t, err, ErrNotHost)
}

func TestCreateMeetup_CancelledEvent(t *testing.T) {
	hostID := uuid.New()
	repo := &fakeQRRepo{
		getEventFn: func(_ context.Context, id uuid.UUID) (*Event, error) {
			return &Event{ID: id, HostID: hostID, Status: string(domain.EventStatusCancelled), StartsAt: time.Now()}, nil
		},
		createMeetupFn: func(_ context.Context, _ *Meetup) error {
			t.Fatal("a cancelled event must not issue meetup QRs")
			return nil
		},
	}
	svc := NewService(repo, "secret")

	_, err := svc.CreateMeetup(context.Background(), uuid.New(), hostID, uuid.New())
	require.ErrorIs(t, err, ErrEventCancelled)
}

func TestCreateMeetup_EventNotFound(t *testing.T) {
	repo := &fakeQRRepo{
		getEventFn: func(_ context.Context, _ uuid.UUID) (*Event, error) { return nil, nil },
	}
	svc := NewService(repo, "secret")

	_, err := svc.CreateMeetup(context.Background(), uuid.New(), uuid.New(), uuid.New())
	require.ErrorIs(t, err, ErrEventNotFound)
}

// TestCreateMeetup_TokensAreUnique pins the nonce: the pre-GAPS-#10 derivation
// was HMAC(secret, event:attendee:expiry) with no nonce, so re-issuing the same
// meetup produced a byte-identical token and collided with the unique index on
// meetups.qr_token.
func TestCreateMeetup_TokensAreUnique(t *testing.T) {
	hostID, attendeeID, eventID := uuid.New(), uuid.New(), uuid.New()
	startsAt := time.Now().Add(time.Hour)
	repo := &fakeQRRepo{
		getEventFn: func(_ context.Context, id uuid.UUID) (*Event, error) {
			return &Event{ID: id, HostID: hostID, Status: string(domain.EventStatusOpen), StartsAt: startsAt}, nil
		},
	}
	svc := NewService(repo, "secret")

	first, err := svc.CreateMeetup(context.Background(), eventID, hostID, attendeeID)
	require.NoError(t, err)
	second, err := svc.CreateMeetup(context.Background(), eventID, hostID, attendeeID)
	require.NoError(t, err)

	assert.NotEqual(t, first.QRToken, second.QRToken)
}

// ---------------------------------------------------------------------------
// GetMeetupForAttendee
// ---------------------------------------------------------------------------

func TestGetMeetupForAttendee_Found(t *testing.T) {
	want := &Meetup{ID: uuid.New(), EventID: uuid.New(), AttendeeID: uuid.New()}
	repo := &fakeQRRepo{
		getByEventAttendeeFn: func(_ context.Context, _, _ uuid.UUID) (*Meetup, error) { return want, nil },
	}
	svc := NewService(repo, "secret")

	got, err := svc.GetMeetupForAttendee(context.Background(), want.EventID, want.AttendeeID)
	require.NoError(t, err)
	assert.Equal(t, want.ID, got.ID)
}

func TestGetMeetupForAttendee_NotFound(t *testing.T) {
	repo := &fakeQRRepo{
		getByEventAttendeeFn: func(_ context.Context, _, _ uuid.UUID) (*Meetup, error) { return nil, nil },
	}
	svc := NewService(repo, "secret")

	_, err := svc.GetMeetupForAttendee(context.Background(), uuid.New(), uuid.New())
	require.ErrorIs(t, err, ErrMeetupNotFound)
}

// ---------------------------------------------------------------------------
// Token MAC — the part that used to be theater
// ---------------------------------------------------------------------------

func TestVerifyQRToken_RejectsForeignSecretAndTamperedFacts(t *testing.T) {
	eventID, attendeeID := uuid.New(), uuid.New()
	exp := time.Now().Add(time.Hour).Truncate(time.Second)

	token, err := generateQRToken("real-secret", eventID, attendeeID, exp)
	require.NoError(t, err)

	assert.True(t, verifyQRToken("real-secret", token, eventID, attendeeID, exp))
	assert.False(t, verifyQRToken("other-secret", token, eventID, attendeeID, exp), "wrong secret")
	assert.False(t, verifyQRToken("real-secret", token, uuid.New(), attendeeID, exp), "repointed to another event")
	assert.False(t, verifyQRToken("real-secret", token, eventID, uuid.New(), exp), "repointed to another attendee")
	assert.False(t, verifyQRToken("real-secret", token, eventID, attendeeID, exp.Add(time.Hour)), "expiry extended")
	assert.False(t, verifyQRToken("real-secret", "not-a-token", eventID, attendeeID, exp), "malformed")
	assert.False(t, verifyQRToken("real-secret", "", eventID, attendeeID, exp), "empty")
}

// TestVerifyQR_TamperedStoredToken_ReadsAsNotFound covers the scan path: a row
// whose qr_token no longer matches its own (event, attendee, expiry) is not
// redeemable, even though the lookup by token string succeeds.
func TestVerifyQR_TamperedStoredToken_ReadsAsNotFound(t *testing.T) {
	hostID := uuid.New()
	m := issuedMeetup(t, "secret", hostID, time.Now().Add(time.Hour))
	m.AttendeeID = uuid.New() // repointed after issuance

	repo := &fakeQRRepo{
		getMeetupByQRTokenFn: func(_ context.Context, _ string) (*Meetup, error) { return m, nil },
		verifyMeetupFn: func(_ context.Context, _ uuid.UUID) error {
			t.Fatal("a token that fails MAC re-derivation must never be redeemed")
			return nil
		},
	}
	svc := NewService(repo, "secret")

	_, err := svc.VerifyQR(context.Background(), hostID, m.QRToken)
	require.ErrorIs(t, err, ErrMeetupNotFound)
}
