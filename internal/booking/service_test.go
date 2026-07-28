package booking

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/pairly/fit-backend/internal/domain"
)

// --- fakes -------------------------------------------------------------------

// fakeBookingRepo implements Repository. Each method can be overridden via a
// function field; defaults return safe zero values.
type fakeBookingRepo struct {
	getByIDFn        func(ctx context.Context, id uuid.UUID) (*Booking, error)
	updateStatusFn   func(ctx context.Context, id uuid.UUID, from, to domain.BookingStatus) error
	confirmTxFn      func(ctx context.Context, id, convID, clientID, providerID uuid.UUID, enqueuer OutboxEnqueuer, db *gorm.DB) error
	cancelTxFn       func(ctx context.Context, id uuid.UUID, from domain.BookingStatus, conversationID *uuid.UUID, enqueuer OutboxEnqueuer, db *gorm.DB) error
	createFeedbackFn func(ctx context.Context, f *SessionFeedback) error
}

func (r *fakeBookingRepo) Create(_ context.Context, _ *Booking) error { return nil }

func (r *fakeBookingRepo) GetByID(ctx context.Context, id uuid.UUID) (*Booking, error) {
	if r.getByIDFn != nil {
		return r.getByIDFn(ctx, id)
	}
	return &Booking{ID: id}, nil
}

func (r *fakeBookingRepo) ListByClient(_ context.Context, _ uuid.UUID) ([]Booking, error) {
	return []Booking{}, nil
}

func (r *fakeBookingRepo) ListByProvider(_ context.Context, _ uuid.UUID) ([]Booking, error) {
	return []Booking{}, nil
}

func (r *fakeBookingRepo) UpdateStatus(ctx context.Context, id uuid.UUID, from, to domain.BookingStatus) error {
	if r.updateStatusFn != nil {
		return r.updateStatusFn(ctx, id, from, to)
	}
	return nil
}

func (r *fakeBookingRepo) ConfirmTx(
	ctx context.Context,
	id, convID, clientID, providerID uuid.UUID,
	enqueuer OutboxEnqueuer,
	db *gorm.DB,
) error {
	if r.confirmTxFn != nil {
		return r.confirmTxFn(ctx, id, convID, clientID, providerID, enqueuer, db)
	}
	return nil
}

func (r *fakeBookingRepo) CancelTx(
	ctx context.Context,
	id uuid.UUID,
	from domain.BookingStatus,
	conversationID *uuid.UUID,
	enqueuer OutboxEnqueuer,
	db *gorm.DB,
) error {
	if r.cancelTxFn != nil {
		return r.cancelTxFn(ctx, id, from, conversationID, enqueuer, db)
	}
	return nil
}

func (r *fakeBookingRepo) HasConfirmedDietPlanAccess(_ context.Context, _, _ uuid.UUID) (bool, error) {
	return false, nil
}

func (r *fakeBookingRepo) CoachExists(_ context.Context, _ uuid.UUID) (bool, error) {
	return false, nil
}

func (r *fakeBookingRepo) GetDietPlan(_ context.Context, _ uuid.UUID) (*DietPlanRef, error) {
	return nil, ErrPlanNotFound
}

func (r *fakeBookingRepo) CreateFeedback(ctx context.Context, f *SessionFeedback) error {
	if r.createFeedbackFn != nil {
		return r.createFeedbackFn(ctx, f)
	}
	return nil
}

func (r *fakeBookingRepo) RatingsForCoaches(_ context.Context, _ []uuid.UUID) (map[uuid.UUID]RatingAgg, error) {
	return map[uuid.UUID]RatingAgg{}, nil
}

// fakeOutboxEnqueuer records Enqueue calls for booking service tests.
type fakeOutboxEnqueuer struct {
	calls []bookingEnqueueCall
	err   error
}

type bookingEnqueueCall struct {
	eventType   string
	aggregateID uuid.UUID
	payload     any
}

func (e *fakeOutboxEnqueuer) Enqueue(
	_ context.Context,
	_ *gorm.DB,
	eventType string,
	aggregateID uuid.UUID,
	payload any,
) error {
	e.calls = append(e.calls, bookingEnqueueCall{
		eventType:   eventType,
		aggregateID: aggregateID,
		payload:     payload,
	})
	return e.err
}

// fakeBookingNotifier satisfies BookingNotifier and captures the last payload
// it was called with. Zero-value stays a silent no-op, so its use as an
// unconfigured field in every existing NewService(...) call is unchanged.
// Notify is called from the service's detached notify goroutine, so access
// to lastPayload is mutex-guarded for -race safety.
type fakeBookingNotifier struct {
	mu          sync.Mutex
	lastPayload any
}

func (n *fakeBookingNotifier) Notify(_ context.Context, _ uuid.UUID, _ string, payload any) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.lastPayload = payload
	return nil
}

func (n *fakeBookingNotifier) getLastPayload() any {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.lastPayload
}

// fakeDisplayNameLookup satisfies DisplayNameLookup, returning a configured
// name or a configured error.
type fakeDisplayNameLookup struct {
	name string
	err  error
}

func (f *fakeDisplayNameLookup) DisplayName(_ context.Context, _ uuid.UUID) (string, error) {
	return f.name, f.err
}

// noopSlogHandler discards all log records.
type noopSlogHandler struct{}

func (noopSlogHandler) Enabled(_ context.Context, _ slog.Level) bool  { return false }
func (noopSlogHandler) Handle(_ context.Context, _ slog.Record) error { return nil }
func (h noopSlogHandler) WithAttrs(_ []slog.Attr) slog.Handler        { return h }
func (h noopSlogHandler) WithGroup(_ string) slog.Handler             { return h }

// newTestSlogger returns a *slog.Logger backed by a discard handler for tests.
func newTestSlogger() *slog.Logger { return slog.New(noopSlogHandler{}) }

// buildBooking is a test helper that constructs a Booking.
func buildBooking(id, clientID, providerID uuid.UUID, status domain.BookingStatus, convID *uuid.UUID) *Booking {
	return &Booking{
		ID:             id,
		ClientID:       clientID,
		ProviderID:     providerID,
		Kind:           string(domain.BookingCoachOnline),
		Status:         string(status),
		ConversationID: convID,
		CreatedAt:      time.Now(),
		UpdatedAt:      time.Now(),
	}
}

// --- Confirm tests -----------------------------------------------------------

// TestConfirm_HappyPath_EnqueuesCreateCoachDM verifies that:
//   - ConfirmTx is called exactly once
//   - The fake enqueuer records a conversation.create.coach_dm event
//   - BookingResponse.ConversationID is non-nil
//
// Note: ConfirmTx is the DB-txn-bound repo method. In this unit test the fake
// ConfirmTx records calls and invokes enqueuer.Enqueue directly (no actual
// gorm.DB). This mirrors B5's CreateMatchWithOutbox unit-test approach — the
// fake enqueuer captures the call without a real transaction.
func TestConfirm_HappyPath_EnqueuesCreateCoachDM(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)

	bookingID := uuid.New()
	alice := uuid.New() // client
	bob := uuid.New()   // provider

	enqueuer := &fakeOutboxEnqueuer{}

	var capturedConvID uuid.UUID
	callCount := 0

	repo := &fakeBookingRepo{
		getByIDFn: func(_ context.Context, id uuid.UUID) (*Booking, error) {
			callCount++
			if callCount == 1 {
				// First call in authorize — return pending booking.
				return buildBooking(id, alice, bob, domain.BookingPending, nil), nil
			}
			// Second call in refresh after ConfirmTx.
			return buildBooking(id, alice, bob, domain.BookingConfirmed, &capturedConvID), nil
		},
		confirmTxFn: func(ctx context.Context, id, convID, clientID, providerID uuid.UUID, eq OutboxEnqueuer, _ *gorm.DB) error {
			capturedConvID = convID
			// Simulate the enqueue that the real ConfirmTx does inside the transaction.
			return eq.Enqueue(ctx, nil, "conversation.create.coach_dm", id, map[string]any{
				"conversation_id": convID,
				"booking_id":      id,
				"client_id":       clientID,
				"provider_id":     providerID,
			})
		},
	}

	svc := NewService(repo, &fakeBookingNotifier{}, newTestSlogger(), enqueuer, nil, nil)

	resp, err := svc.Confirm(context.Background(), bob, bookingID)
	must.NoError(err)

	// Enqueuer called once with the correct event type.
	must.Len(enqueuer.calls, 1, "enqueuer must be called exactly once")
	is.Equal("conversation.create.coach_dm", enqueuer.calls[0].eventType)
	is.Equal(bookingID, enqueuer.calls[0].aggregateID)

	payload, ok := enqueuer.calls[0].payload.(map[string]any)
	must.True(ok)
	is.Equal(alice, payload["client_id"])
	is.Equal(bob, payload["provider_id"])
	is.Equal(bookingID, payload["booking_id"])

	// BookingResponse.ConversationID must be set.
	is.NotNil(resp.ConversationID, "ConversationID must be set in response after Confirm")
}

// TestConfirm_NotProvider_ReturnsForbidden verifies that the client role
// cannot confirm — only the provider may.
func TestConfirm_NotProvider_ReturnsForbidden(t *testing.T) {
	bookingID := uuid.New()
	alice := uuid.New() // client
	bob := uuid.New()   // provider

	repo := &fakeBookingRepo{
		getByIDFn: func(_ context.Context, id uuid.UUID) (*Booking, error) {
			return buildBooking(id, alice, bob, domain.BookingPending, nil), nil
		},
	}
	enqueuer := &fakeOutboxEnqueuer{}

	svc := NewService(repo, &fakeBookingNotifier{}, newTestSlogger(), enqueuer, nil, nil)

	_, err := svc.Confirm(context.Background(), alice /* caller = client, not provider */, bookingID)
	require.ErrorIs(t, err, ErrForbidden)
	assert.Empty(t, enqueuer.calls, "enqueuer must not be called on forbidden")
}

// TestConfirm_AlreadyConfirmed_ReturnsInvalidTransition verifies CAS: when
// ConfirmTx returns ErrInvalidTransition, the service propagates it.
func TestConfirm_AlreadyConfirmed_ReturnsInvalidTransition(t *testing.T) {
	bookingID := uuid.New()
	alice := uuid.New()
	bob := uuid.New()

	repo := &fakeBookingRepo{
		getByIDFn: func(_ context.Context, id uuid.UUID) (*Booking, error) {
			return buildBooking(id, alice, bob, domain.BookingPending, nil), nil
		},
		confirmTxFn: func(_ context.Context, _, _, _, _ uuid.UUID, _ OutboxEnqueuer, _ *gorm.DB) error {
			return ErrInvalidTransition
		},
	}

	svc := NewService(repo, &fakeBookingNotifier{}, newTestSlogger(), &fakeOutboxEnqueuer{}, nil, nil)
	_, err := svc.Confirm(context.Background(), bob, bookingID)
	require.ErrorIs(t, err, ErrInvalidTransition)
}

// TestConfirm_NilEnqueuer_FallbackSucceeds verifies the nil-db/nil-enqueuer
// guard: NewService(…, nil, nil) must not panic and ConfirmTx returns nil
// (fake repo simulates the nil-guard fallback). Mirrors B5's match.Service guard.
func TestConfirm_NilEnqueuer_FallbackSucceeds(t *testing.T) {
	bookingID := uuid.New()
	alice := uuid.New()
	bob := uuid.New()

	callCount := 0
	repo := &fakeBookingRepo{
		getByIDFn: func(_ context.Context, id uuid.UUID) (*Booking, error) {
			callCount++
			if callCount == 1 {
				return buildBooking(id, alice, bob, domain.BookingPending, nil), nil
			}
			return buildBooking(id, alice, bob, domain.BookingConfirmed, nil), nil
		},
		confirmTxFn: func(_ context.Context, _, _, _, _ uuid.UUID, _ OutboxEnqueuer, _ *gorm.DB) error {
			// Simulate nil-db guard: just succeed without enqueuing.
			return nil
		},
	}

	// Pass nil enqueuer and nil db — service must not panic.
	svc := NewService(repo, &fakeBookingNotifier{}, newTestSlogger(), nil, nil, nil)

	_, err := svc.Confirm(context.Background(), bob, bookingID)
	require.NoError(t, err, "nil enqueuer/db guard must not panic and must succeed")
}

// --- Cancel tests ------------------------------------------------------------

// TestCancel_WasConfirmed_EnqueuesArchive verifies that when a confirmed booking
// (with ConversationID set) is cancelled, CancelTx enqueues conversation.archive
// with reason "booking_cancelled".
func TestCancel_WasConfirmed_EnqueuesArchive(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)

	bookingID := uuid.New()
	convID := uuid.New()
	alice := uuid.New()
	bob := uuid.New()

	enqueuer := &fakeOutboxEnqueuer{}

	repo := &fakeBookingRepo{
		getByIDFn: func(_ context.Context, id uuid.UUID) (*Booking, error) {
			return buildBooking(id, alice, bob, domain.BookingConfirmed, &convID), nil
		},
		cancelTxFn: func(ctx context.Context, id uuid.UUID, _ domain.BookingStatus, cID *uuid.UUID, eq OutboxEnqueuer, _ *gorm.DB) error {
			if cID != nil {
				return eq.Enqueue(ctx, nil, "conversation.archive", *cID, map[string]any{
					"conversation_id": *cID,
					"reason":          "booking_cancelled",
				})
			}
			return nil
		},
	}

	svc := NewService(repo, &fakeBookingNotifier{}, newTestSlogger(), enqueuer, nil, nil)

	_, err := svc.Cancel(context.Background(), alice, bookingID)
	must.NoError(err)

	must.Len(enqueuer.calls, 1, "enqueuer must be called once for archive")
	is.Equal("conversation.archive", enqueuer.calls[0].eventType)
	is.Equal(convID, enqueuer.calls[0].aggregateID)

	payload, ok := enqueuer.calls[0].payload.(map[string]any)
	must.True(ok)
	is.Equal("booking_cancelled", payload["reason"])
}

// TestCancel_WasPending_SkipsArchive verifies that cancelling a booking that
// was never confirmed (ConversationID = nil) does NOT enqueue conversation.archive.
func TestCancel_WasPending_SkipsArchive(t *testing.T) {
	bookingID := uuid.New()
	alice := uuid.New()
	bob := uuid.New()

	enqueuer := &fakeOutboxEnqueuer{}

	repo := &fakeBookingRepo{
		getByIDFn: func(_ context.Context, id uuid.UUID) (*Booking, error) {
			return buildBooking(id, alice, bob, domain.BookingPending, nil /* no convID */), nil
		},
		cancelTxFn: func(_ context.Context, _ uuid.UUID, _ domain.BookingStatus, cID *uuid.UUID, _ OutboxEnqueuer, _ *gorm.DB) error {
			// cID is nil — no enqueue is expected.
			return nil
		},
	}

	svc := NewService(repo, &fakeBookingNotifier{}, newTestSlogger(), enqueuer, nil, nil)

	_, err := svc.Cancel(context.Background(), alice, bookingID)
	require.NoError(t, err)
	assert.Empty(t, enqueuer.calls, "enqueuer must NOT be called when booking was never confirmed")
}

// TestCancel_AlreadyCancelled_ReturnsInvalidTransition verifies that the
// service rejects Cancel on a booking already in cancelled state, before
// calling CancelTx.
func TestCancel_AlreadyCancelled_ReturnsInvalidTransition(t *testing.T) {
	bookingID := uuid.New()
	alice := uuid.New()
	bob := uuid.New()

	calledCancelTx := false
	repo := &fakeBookingRepo{
		getByIDFn: func(_ context.Context, id uuid.UUID) (*Booking, error) {
			return buildBooking(id, alice, bob, domain.BookingCancelled, nil), nil
		},
		cancelTxFn: func(_ context.Context, _ uuid.UUID, _ domain.BookingStatus, _ *uuid.UUID, _ OutboxEnqueuer, _ *gorm.DB) error {
			calledCancelTx = true
			return nil
		},
	}

	svc := NewService(repo, &fakeBookingNotifier{}, newTestSlogger(), &fakeOutboxEnqueuer{}, nil, nil)

	_, err := svc.Cancel(context.Background(), alice, bookingID)
	require.ErrorIs(t, err, ErrInvalidTransition)
	assert.False(t, calledCancelTx, "CancelTx must not be called when transition is invalid")
}

// --- CreateFeedback tests ----------------------------------------------------

// TestCreateFeedback_HappyPath verifies the client of a completed booking can
// leave feedback and the response carries the persisted fields.
func TestCreateFeedback_HappyPath(t *testing.T) {
	is := assert.New(t)
	must := require.New(t)

	bookingID := uuid.New()
	alice := uuid.New() // client
	bob := uuid.New()   // provider

	var captured *SessionFeedback
	repo := &fakeBookingRepo{
		getByIDFn: func(_ context.Context, id uuid.UUID) (*Booking, error) {
			return buildBooking(id, alice, bob, domain.BookingCompleted, nil), nil
		},
		createFeedbackFn: func(_ context.Context, f *SessionFeedback) error {
			captured = f
			return nil
		},
	}

	svc := NewService(repo, &fakeBookingNotifier{}, newTestSlogger(), &fakeOutboxEnqueuer{}, nil, nil)

	resp, err := svc.CreateFeedback(context.Background(), alice, bookingID, CreateFeedbackRequest{Rating: 5, Comment: "great"})
	must.NoError(err)
	must.NotNil(captured)
	is.Equal(bob, captured.CoachID)
	is.Equal(alice, captured.ClientID)
	is.Equal(int16(5), captured.Rating)
	is.Equal(bookingID.String(), resp.BookingID)
	is.Equal(5, resp.Rating)
	must.NotNil(resp.Comment)
	is.Equal("great", *resp.Comment)
}

// TestCreateFeedback_NonParticipant returns ErrBookingNotFound (404 hides existence).
func TestCreateFeedback_NonParticipant(t *testing.T) {
	bookingID := uuid.New()
	alice := uuid.New()
	bob := uuid.New()
	stranger := uuid.New()

	repo := &fakeBookingRepo{
		getByIDFn: func(_ context.Context, id uuid.UUID) (*Booking, error) {
			return buildBooking(id, alice, bob, domain.BookingCompleted, nil), nil
		},
	}
	svc := NewService(repo, &fakeBookingNotifier{}, newTestSlogger(), &fakeOutboxEnqueuer{}, nil, nil)

	_, err := svc.CreateFeedback(context.Background(), stranger, bookingID, CreateFeedbackRequest{Rating: 5})
	require.ErrorIs(t, err, ErrBookingNotFound)
}

// TestCreateFeedback_ProviderNotClient returns ErrNotClient (403).
func TestCreateFeedback_ProviderNotClient(t *testing.T) {
	bookingID := uuid.New()
	alice := uuid.New()
	bob := uuid.New()

	repo := &fakeBookingRepo{
		getByIDFn: func(_ context.Context, id uuid.UUID) (*Booking, error) {
			return buildBooking(id, alice, bob, domain.BookingCompleted, nil), nil
		},
	}
	svc := NewService(repo, &fakeBookingNotifier{}, newTestSlogger(), &fakeOutboxEnqueuer{}, nil, nil)

	_, err := svc.CreateFeedback(context.Background(), bob /* provider */, bookingID, CreateFeedbackRequest{Rating: 4})
	require.ErrorIs(t, err, ErrNotClient)
}

// TestCreateFeedback_NotCompleted returns ErrInvalidTransition (409).
func TestCreateFeedback_NotCompleted(t *testing.T) {
	bookingID := uuid.New()
	alice := uuid.New()
	bob := uuid.New()

	repo := &fakeBookingRepo{
		getByIDFn: func(_ context.Context, id uuid.UUID) (*Booking, error) {
			return buildBooking(id, alice, bob, domain.BookingConfirmed, nil), nil
		},
	}
	svc := NewService(repo, &fakeBookingNotifier{}, newTestSlogger(), &fakeOutboxEnqueuer{}, nil, nil)

	_, err := svc.CreateFeedback(context.Background(), alice, bookingID, CreateFeedbackRequest{Rating: 4})
	require.ErrorIs(t, err, ErrInvalidTransition)
}

// TestCreateFeedback_AlreadyRated bubbles the repo's ErrAlreadyRated (409).
func TestCreateFeedback_AlreadyRated(t *testing.T) {
	bookingID := uuid.New()
	alice := uuid.New()
	bob := uuid.New()

	repo := &fakeBookingRepo{
		getByIDFn: func(_ context.Context, id uuid.UUID) (*Booking, error) {
			return buildBooking(id, alice, bob, domain.BookingCompleted, nil), nil
		},
		createFeedbackFn: func(_ context.Context, _ *SessionFeedback) error {
			return ErrAlreadyRated
		},
	}
	svc := NewService(repo, &fakeBookingNotifier{}, newTestSlogger(), &fakeOutboxEnqueuer{}, nil, nil)

	_, err := svc.CreateFeedback(context.Background(), alice, bookingID, CreateFeedbackRequest{Rating: 3})
	require.ErrorIs(t, err, ErrAlreadyRated)
}

// --- CreateBooking scheduled_at (3a) tests -----------------------------------

// TestCreateBooking_ScheduledAt covers unparseable → 422, valid → set, nil → unset.
func TestCreateBooking_ScheduledAt(t *testing.T) {
	alice := uuid.New()
	bob := uuid.New()

	newSvc := func() *Service {
		repo := &fakeBookingRepo{
			getByIDFn: func(_ context.Context, id uuid.UUID) (*Booking, error) {
				return buildBooking(id, alice, bob, domain.BookingPending, nil), nil
			},
		}
		// CoachExists must return true for the coach kind path.
		return NewService(&coachOKRepo{fakeBookingRepo: repo}, &fakeBookingNotifier{}, newTestSlogger(), &fakeOutboxEnqueuer{}, nil, nil)
	}

	base := CreateBookingRequest{Kind: string(domain.BookingCoachOnline), ProviderID: bob.String()}

	// Unparseable → 422 sentinel.
	bad := base
	badTime := "not-a-date"
	bad.ScheduledAt = &badTime
	_, err := newSvc().CreateBooking(context.Background(), alice, bad)
	require.ErrorIs(t, err, ErrInvalidScheduledAt)

	// Valid RFC3339 → success.
	ok := base
	goodTime := "2026-07-16T10:00:00Z"
	ok.ScheduledAt = &goodTime
	resp, err := newSvc().CreateBooking(context.Background(), alice, ok)
	require.NoError(t, err)
	assert.NotNil(t, resp.ScheduledAt)

	// nil → success, unset.
	none := base
	none.ScheduledAt = nil
	resp, err = newSvc().CreateBooking(context.Background(), alice, none)
	require.NoError(t, err)
	assert.Nil(t, resp.ScheduledAt)
}

// coachOKRepo wraps fakeBookingRepo so CoachExists returns true.
type coachOKRepo struct{ *fakeBookingRepo }

func (r *coachOKRepo) CoachExists(_ context.Context, _ uuid.UUID) (bool, error) { return true, nil }

// --- CreateBooking C2 (display_name / booking_kind) tests --------------------

// TestCreateBooking_NotifyPayloadHasBookingKindAndDisplayName verifies the
// notify payload sent to the provider uses "booking_kind" (not "kind") and
// carries the client's display name.
func TestCreateBooking_NotifyPayloadHasBookingKindAndDisplayName(t *testing.T) {
	alice := uuid.New()
	bob := uuid.New()

	repo := &fakeBookingRepo{
		getByIDFn: func(_ context.Context, id uuid.UUID) (*Booking, error) {
			return buildBooking(id, alice, bob, domain.BookingPending, nil), nil
		},
	}
	notifier := &fakeBookingNotifier{}
	svc := NewService(&coachOKRepo{fakeBookingRepo: repo}, notifier, newTestSlogger(), &fakeOutboxEnqueuer{}, nil, &fakeDisplayNameLookup{name: "Priya"})

	_, err := svc.CreateBooking(context.Background(), alice, CreateBookingRequest{Kind: string(domain.BookingCoachOnline), ProviderID: bob.String()})
	require.NoError(t, err)

	// Allow the detached notify goroutine to settle.
	time.Sleep(50 * time.Millisecond)

	payload, ok := notifier.getLastPayload().(map[string]any)
	require.True(t, ok)
	assert.Contains(t, payload, "booking_kind")
	assert.NotContains(t, payload, "kind", "payload must not use the reserved notification-kind key")
	assert.Equal(t, "Priya", payload["display_name"])
}

// TestCreateBooking_NotifyPayload_NameLookupFails_NoDisplayNameKey verifies a
// display-name lookup failure never fails the request and never adds an
// empty display_name key.
func TestCreateBooking_NotifyPayload_NameLookupFails_NoDisplayNameKey(t *testing.T) {
	alice := uuid.New()
	bob := uuid.New()

	repo := &fakeBookingRepo{
		getByIDFn: func(_ context.Context, id uuid.UUID) (*Booking, error) {
			return buildBooking(id, alice, bob, domain.BookingPending, nil), nil
		},
	}
	notifier := &fakeBookingNotifier{}
	svc := NewService(&coachOKRepo{fakeBookingRepo: repo}, notifier, newTestSlogger(), &fakeOutboxEnqueuer{}, nil, &fakeDisplayNameLookup{err: errors.New("db down")})

	_, err := svc.CreateBooking(context.Background(), alice, CreateBookingRequest{Kind: string(domain.BookingCoachOnline), ProviderID: bob.String()})
	require.NoError(t, err, "name-lookup failure must never fail the booking request")

	time.Sleep(50 * time.Millisecond)

	payload, ok := notifier.getLastPayload().(map[string]any)
	require.True(t, ok)
	_, hasDisplayName := payload["display_name"]
	assert.False(t, hasDisplayName, "a failed name lookup must not add a display_name key")
}

// --- Complete tests ----------------------------------------------------------

// TestComplete_EmitsNoEvent verifies that Complete calls UpdateStatus (the
// existing non-transactional path) and does NOT call the enqueuer at all.
// The coach_dm conversation stays open per §J.2 #1.
func TestComplete_EmitsNoEvent(t *testing.T) {
	bookingID := uuid.New()
	alice := uuid.New() // client
	bob := uuid.New()   // provider

	updateStatusCalled := false
	enqueuer := &fakeOutboxEnqueuer{}

	convID := uuid.New()
	repo := &fakeBookingRepo{
		getByIDFn: func(_ context.Context, id uuid.UUID) (*Booking, error) {
			return buildBooking(id, alice, bob, domain.BookingConfirmed, &convID), nil
		},
		updateStatusFn: func(_ context.Context, _ uuid.UUID, from, to domain.BookingStatus) error {
			updateStatusCalled = true
			assert.Equal(t, domain.BookingConfirmed, from)
			assert.Equal(t, domain.BookingCompleted, to)
			return nil
		},
	}

	svc := NewService(repo, &fakeBookingNotifier{}, newTestSlogger(), enqueuer, nil, nil)

	_, err := svc.Complete(context.Background(), bob, bookingID)
	require.NoError(t, err)
	assert.True(t, updateStatusCalled, "UpdateStatus must be called by Complete")
	assert.Empty(t, enqueuer.calls, "enqueuer must NOT be called by Complete (conversation stays open)")
}
