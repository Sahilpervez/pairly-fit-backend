package booking

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/pairly/fit-backend/internal/domain"
)

// BookingNotifier is satisfied structurally by *notification.Service.
// Defined here (consumer package) so booking does NOT import notification.
type BookingNotifier interface {
	Notify(ctx context.Context, userID uuid.UUID, kind string, payload any) error
}

// OutboxEnqueuer is the consumer-local interface for enqueueing outbox events
// atomically within an existing database transaction.
// *outbox.Service satisfies this interface structurally.
type OutboxEnqueuer interface {
	Enqueue(ctx context.Context, tx *gorm.DB, eventType string, aggregateID uuid.UUID, payload any) error
}

// DisplayNameLookup is the consumer-local interface for resolving a user's
// display name for C2 push-copy interpolation. Unlike BookingNotifier (which
// matches notification.Service.Notify's signature verbatim and needs no
// adapter), user.PGRepository.GetProfile returns *user.Profile, not
// (string, error) — so this needs bookingUserAdapter in main.go. See
// docs/phase9-c-spec.md §2 D3.
type DisplayNameLookup interface {
	// DisplayName returns userID's display name, or "" if unset, not found,
	// or the lookup itself failed. Best-effort — callers must never let a
	// name-lookup failure block or fail the notify path.
	DisplayName(ctx context.Context, userID uuid.UUID) (string, error)
}

// Service handles booking business logic.
type Service struct {
	repo     Repository
	notifier BookingNotifier
	log      *slog.Logger
	enqueuer OutboxEnqueuer    // may be nil (test-only guard; production always injects)
	db       *gorm.DB          // may be nil (test-only guard; production always injects)
	names    DisplayNameLookup // may be nil (test-only guard; production always injects)
}

// NewService creates a new booking Service.
func NewService(
	repo Repository,
	notifier BookingNotifier,
	log *slog.Logger,
	enqueuer OutboxEnqueuer,
	db *gorm.DB,
	names DisplayNameLookup,
) *Service {
	return &Service{
		repo:     repo,
		notifier: notifier,
		log:      log,
		enqueuer: enqueuer,
		db:       db,
		names:    names,
	}
}

// authorize loads the booking and verifies the caller is a participant.
// Non-participant gets ErrBookingNotFound (404 hides existence).
func (s *Service) authorize(ctx context.Context, id, userID uuid.UUID) (*Booking, error) {
	b, err := s.repo.GetByID(ctx, id)
	if err != nil {
		return nil, err // ErrBookingNotFound bubbles
	}
	if userID != b.ClientID && userID != b.ProviderID {
		return nil, ErrBookingNotFound // hide existence from non-participants
	}
	return b, nil
}

// ptrString returns a pointer to s.
func ptrString(s string) *string { return &s }

// CreateBooking creates a new booking for clientID.
func (s *Service) CreateBooking(ctx context.Context, clientID uuid.UUID, req CreateBookingRequest) (BookingResponse, error) {
	var providerID uuid.UUID
	var dietPlanID *uuid.UUID
	priceCents := 0

	switch req.Kind {
	case string(domain.BookingCoachOnline), string(domain.BookingCoachOffline):
		if req.ProviderID == "" {
			return BookingResponse{}, ErrInvalidProvider
		}
		// diet_plan_id must be empty for coach kinds
		if req.DietPlanID != "" {
			return BookingResponse{}, ErrInvalidProvider
		}
		parsed, err := uuid.Parse(req.ProviderID)
		if err != nil {
			return BookingResponse{}, ErrInvalidProvider
		}
		providerID = parsed

		ok, err := s.repo.CoachExists(ctx, providerID)
		if err != nil {
			return BookingResponse{}, fmt.Errorf("checking coach: %w", err)
		}
		if !ok {
			return BookingResponse{}, ErrInvalidProvider
		}

		if req.PriceCents != nil {
			priceCents = *req.PriceCents
		}

	case string(domain.BookingDietPlan):
		if req.DietPlanID == "" {
			return BookingResponse{}, ErrPlanNotFound
		}
		planID, err := uuid.Parse(req.DietPlanID)
		if err != nil {
			return BookingResponse{}, ErrPlanNotFound
		}

		plan, err := s.repo.GetDietPlan(ctx, planID)
		if err != nil {
			return BookingResponse{}, err // ErrPlanNotFound bubbles
		}
		if !plan.IsPublished {
			return BookingResponse{}, ErrPlanNotFound
		}

		// provider is server-derived from the plan; ignore client-supplied provider_id
		providerID = plan.NutritionistID
		dietPlanID = &planID

		priceCents = plan.PriceCents
		if req.PriceCents != nil {
			priceCents = *req.PriceCents
		}

	default:
		return BookingResponse{}, ErrInvalidProvider
	}

	// Self-booking check after provider derivation
	if clientID == providerID {
		return BookingResponse{}, ErrInvalidProvider
	}

	id := uuid.New()

	// Jitsi meeting URL — only for online coach sessions
	var meetingURL *string
	if req.Kind == string(domain.BookingCoachOnline) {
		meetingURL = ptrString("https://meet.jit.si/pairlyfit-" + id.String())
	}

	// Parse optional scheduled_at (RFC3339). Present-but-unparseable → 422.
	var scheduledAt *time.Time
	if req.ScheduledAt != nil {
		t, err := time.Parse(time.RFC3339, *req.ScheduledAt)
		if err != nil {
			return BookingResponse{}, ErrInvalidScheduledAt
		}
		scheduledAt = &t
	}

	// Parse optional location_address
	var locationAddress *string
	if req.LocationAddress != "" {
		locationAddress = ptrString(req.LocationAddress)
	}

	now := time.Now()
	b := &Booking{
		ID:              id,
		ClientID:        clientID,
		ProviderID:      providerID,
		Kind:            req.Kind,
		DietPlanID:      dietPlanID,
		ScheduledAt:     scheduledAt,
		DurationMinutes: req.DurationMinutes,
		LocationAddress: locationAddress,
		MeetingURL:      meetingURL,
		Status:          string(domain.BookingPending),
		PriceCents:      priceCents,
		Currency:        "USD",
		CreatedAt:       now,
		UpdatedAt:       now,
	}

	if err := s.repo.Create(ctx, b); err != nil {
		return BookingResponse{}, fmt.Errorf("creating booking: %w", err)
	}

	resp := toResponse(b)

	// Detached non-blocking notify provider of new booking.
	go func() {
		defer func() {
			if r := recover(); r != nil {
				s.log.Error("booking notify goroutine panic", "recover", r, "booking_id", b.ID)
			}
		}()
		nctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		payload := map[string]any{
			"booking_id":   b.ID,
			"client_id":    clientID,
			"booking_kind": b.Kind, // C2: renamed from "kind" — collides with the reserved notification-kind Data key
		}
		if s.names != nil {
			if name, err := s.names.DisplayName(nctx, clientID); err == nil && name != "" {
				payload["display_name"] = name
			}
		}
		if err := s.notifier.Notify(nctx, providerID, string(domain.NotifBookingNew), payload); err != nil {
			s.log.Error("booking new notify failed", "booking_id", b.ID, "recipient", providerID, "error", err)
		}
	}()

	return resp, nil
}

// Confirm transitions a booking from pending to confirmed. Provider only.
// B6: atomically enqueues conversation.create.coach_dm in the same transaction
// as the status update and conversation_id write.
func (s *Service) Confirm(ctx context.Context, userID, id uuid.UUID) (BookingResponse, error) {
	b, err := s.authorize(ctx, id, userID)
	if err != nil {
		return BookingResponse{}, err
	}
	if userID != b.ProviderID {
		return BookingResponse{}, ErrForbidden
	}

	convID := uuid.New() // allocate before the txn — consistent with B5 pattern

	if err := s.repo.ConfirmTx(ctx, id, convID, b.ClientID, b.ProviderID, s.enqueuer, s.db); err != nil {
		return BookingResponse{}, err // ErrInvalidTransition or txn error bubbles
	}

	fresh, err := s.repo.GetByID(ctx, id)
	if err != nil {
		return BookingResponse{}, fmt.Errorf("refreshing booking: %w", err)
	}

	resp := toResponse(fresh)

	clientID := b.ClientID
	providerID := b.ProviderID
	// Detached non-blocking notify client of confirmation.
	go func() {
		defer func() {
			if r := recover(); r != nil {
				s.log.Error("booking confirm notify goroutine panic", "recover", r, "booking_id", id)
			}
		}()
		nctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		payload := map[string]any{
			"booking_id":   id,
			"booking_kind": b.Kind, // C2: renamed from "kind" — see CreateBooking above
		}
		if s.names != nil {
			if name, err := s.names.DisplayName(nctx, providerID); err == nil && name != "" {
				payload["display_name"] = name
			}
		}
		if err := s.notifier.Notify(nctx, clientID, string(domain.NotifBookingConfirmed), payload); err != nil {
			s.log.Error("booking confirmed notify failed", "booking_id", id, "recipient", clientID, "error", err)
		}
	}()

	return resp, nil
}

// Cancel transitions a booking from pending or confirmed to cancelled.
// Either participant may cancel.
// B6: if the booking was confirmed (ConversationID != nil), atomically enqueues
// conversation.archive with reason "booking_cancelled". If the booking was still
// pending (no conversation was ever provisioned), the archive is skipped.
func (s *Service) Cancel(ctx context.Context, userID, id uuid.UUID) (BookingResponse, error) {
	b, err := s.authorize(ctx, id, userID)
	if err != nil {
		return BookingResponse{}, err
	}

	// Only pending or confirmed bookings can be cancelled.
	if b.Status != string(domain.BookingPending) && b.Status != string(domain.BookingConfirmed) {
		return BookingResponse{}, ErrInvalidTransition
	}

	if b.ConversationID == nil {
		// B6: booking was never confirmed — no conversation was provisioned.
		// Log and skip archive (correct per spec §R3).
		s.log.Info("cancel: booking had no conversation_id, skipping archive", "booking_id", id)
	}

	if err := s.repo.CancelTx(ctx, id, domain.BookingStatus(b.Status), b.ConversationID, s.enqueuer, s.db); err != nil {
		return BookingResponse{}, err // ErrInvalidTransition bubbles on concurrent race
	}

	fresh, err := s.repo.GetByID(ctx, id)
	if err != nil {
		return BookingResponse{}, fmt.Errorf("refreshing booking: %w", err)
	}

	return toResponse(fresh), nil
}

// Complete transitions a booking from confirmed to completed. Provider only.
// B6: intentionally emits NO conversation.archive event — the coach_dm conversation
// stays open after a completed booking so participants can follow up. See §J.2 #1.
func (s *Service) Complete(ctx context.Context, userID, id uuid.UUID) (BookingResponse, error) {
	b, err := s.authorize(ctx, id, userID)
	if err != nil {
		return BookingResponse{}, err
	}
	if userID != b.ProviderID {
		return BookingResponse{}, ErrForbidden
	}

	if err := s.repo.UpdateStatus(ctx, id, domain.BookingConfirmed, domain.BookingCompleted); err != nil {
		return BookingResponse{}, err // ErrInvalidTransition bubbles
	}

	fresh, err := s.repo.GetByID(ctx, id)
	if err != nil {
		return BookingResponse{}, fmt.Errorf("refreshing booking: %w", err)
	}

	return toResponse(fresh), nil
}

// CreateFeedback records client feedback for a completed booking.
// Client-only, one per booking, booking must be completed.
func (s *Service) CreateFeedback(ctx context.Context, userID, bookingID uuid.UUID, req CreateFeedbackRequest) (FeedbackResponse, error) {
	b, err := s.authorize(ctx, bookingID, userID) // 404 for non-participants
	if err != nil {
		return FeedbackResponse{}, err
	}
	if userID != b.ClientID {
		return FeedbackResponse{}, ErrNotClient // provider is a participant; only client may rate
	}
	if b.Status != string(domain.BookingCompleted) {
		return FeedbackResponse{}, ErrInvalidTransition // 409
	}

	f := &SessionFeedback{
		BookingID: b.ID,
		CoachID:   b.ProviderID,
		ClientID:  b.ClientID,
		Rating:    int16(req.Rating),
		CreatedAt: time.Now(),
	}
	if req.Comment != "" {
		f.Comment = ptrString(req.Comment)
	}

	if err := s.repo.CreateFeedback(ctx, f); err != nil {
		return FeedbackResponse{}, err // ErrAlreadyRated (409) bubbles
	}
	return toFeedbackResponse(f), nil
}

// MeetingLink returns the Jitsi meeting URL for an online booking.
// Non-online bookings → ErrNotOnlineKind (400).
func (s *Service) MeetingLink(ctx context.Context, userID, id uuid.UUID) (MeetingLinkResponse, error) {
	b, err := s.authorize(ctx, id, userID)
	if err != nil {
		return MeetingLinkResponse{}, err
	}
	if b.Kind != string(domain.BookingCoachOnline) {
		return MeetingLinkResponse{}, ErrNotOnlineKind
	}
	if b.MeetingURL == nil {
		return MeetingLinkResponse{}, ErrNotOnlineKind
	}
	return MeetingLinkResponse{URL: *b.MeetingURL}, nil
}

// ListMine returns all bookings where the caller is the client, newest first.
func (s *Service) ListMine(ctx context.Context, clientID uuid.UUID) ([]BookingResponse, error) {
	rows, err := s.repo.ListByClient(ctx, clientID)
	if err != nil {
		return nil, err
	}
	out := make([]BookingResponse, 0, len(rows))
	for i := range rows {
		out = append(out, toResponse(&rows[i]))
	}
	return out, nil
}

// ListIncoming returns all bookings where the caller is the provider, newest first.
func (s *Service) ListIncoming(ctx context.Context, providerID uuid.UUID) ([]BookingResponse, error) {
	rows, err := s.repo.ListByProvider(ctx, providerID)
	if err != nil {
		return nil, err
	}
	out := make([]BookingResponse, 0, len(rows))
	for i := range rows {
		out = append(out, toResponse(&rows[i]))
	}
	return out, nil
}
