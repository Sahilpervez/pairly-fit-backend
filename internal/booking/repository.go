package booking

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/lib/pq"
	"gorm.io/gorm"

	"github.com/pairly/fit-backend/internal/domain"
	"github.com/pairly/fit-backend/internal/outbox"
)

// RatingAgg is one coach's aggregate rating.
type RatingAgg struct {
	Avg   float64
	Count int
}

// Repository defines all data access operations owned by the booking package.
type Repository interface {
	// Create inserts a new booking row.
	Create(ctx context.Context, b *Booking) error

	// GetByID returns a booking by ID, or ErrBookingNotFound when not found.
	GetByID(ctx context.Context, id uuid.UUID) (*Booking, error)

	// ListByClient returns all bookings for clientID, newest first.
	// Returns an empty slice (never nil) when no rows exist.
	ListByClient(ctx context.Context, clientID uuid.UUID) ([]Booking, error)

	// ListByProvider returns all bookings for providerID, newest first.
	// Returns an empty slice (never nil) when no rows exist.
	ListByProvider(ctx context.Context, providerID uuid.UUID) ([]Booking, error)

	// UpdateStatus performs a conditional UPDATE SET status=to WHERE id=id AND status=from
	// inside a transaction. Returns ErrInvalidTransition when RowsAffected != 1.
	UpdateStatus(ctx context.Context, id uuid.UUID, from, to domain.BookingStatus) error

	// ConfirmTx transitions a booking from pending to confirmed, sets conversation_id,
	// and enqueues conversation.create.coach_dm — all in a single transaction.
	// When db or enqueuer is nil, falls back to non-transactional UpdateStatus only
	// (test-only path — production always provides both).
	ConfirmTx(ctx context.Context, id, convID, clientID, providerID uuid.UUID, enqueuer OutboxEnqueuer, db *gorm.DB) error

	// CancelTx transitions a booking from its current status to cancelled and,
	// if conversationID is non-nil, enqueues conversation.archive — all in a single
	// transaction. When db or enqueuer is nil, falls back to non-transactional
	// UpdateStatus only (test-only path — production always provides both).
	CancelTx(ctx context.Context, id uuid.UUID, from domain.BookingStatus, conversationID *uuid.UUID, enqueuer OutboxEnqueuer, db *gorm.DB) error

	// HasConfirmedDietPlanAccess returns true if clientID has a confirmed or completed
	// diet_plan booking with nutritionistID as the provider.
	HasConfirmedDietPlanAccess(ctx context.Context, clientID, nutritionistID uuid.UUID) (bool, error)

	// CoachExists returns true if a user with the given ID has the coach role.
	CoachExists(ctx context.Context, userID uuid.UUID) (bool, error)

	// GetDietPlan returns a minimal diet plan ref for planID, or ErrPlanNotFound when missing.
	GetDietPlan(ctx context.Context, planID uuid.UUID) (*DietPlanRef, error)

	// CreateFeedback inserts a session_feedback row. A duplicate booking_id
	// (unique/PK violation, pg code 23505) is returned as ErrAlreadyRated.
	CreateFeedback(ctx context.Context, f *SessionFeedback) error

	// RatingsForCoaches returns avg (rounded to 1dp) and count of non-cancelled-booking
	// feedback per coach, for the given coach IDs. Coaches with no feedback are absent
	// from the map.
	RatingsForCoaches(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]RatingAgg, error)
}

// PGRepository is the PostgreSQL implementation of Repository using GORM.
type PGRepository struct{ db *gorm.DB }

// NewPGRepository creates a new PGRepository.
func NewPGRepository(db *gorm.DB) *PGRepository { return &PGRepository{db: db} }

// Compile-time interface check.
var _ Repository = (*PGRepository)(nil)

// Create inserts a new booking row.
func (r *PGRepository) Create(ctx context.Context, b *Booking) error {
	if err := r.db.WithContext(ctx).Create(b).Error; err != nil {
		return fmt.Errorf("creating booking: %w", err)
	}
	return nil
}

// GetByID returns a booking by ID.
func (r *PGRepository) GetByID(ctx context.Context, id uuid.UUID) (*Booking, error) {
	var b Booking
	err := r.db.WithContext(ctx).Where("id = ?", id).First(&b).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrBookingNotFound
		}
		return nil, fmt.Errorf("getting booking: %w", err)
	}
	return &b, nil
}

// ListByClient returns all bookings for clientID ordered by created_at DESC.
func (r *PGRepository) ListByClient(ctx context.Context, clientID uuid.UUID) ([]Booking, error) {
	rows := make([]Booking, 0)
	err := r.db.WithContext(ctx).
		Where("client_id = ?", clientID).
		Order("created_at DESC").
		Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("listing client bookings: %w", err)
	}
	return rows, nil
}

// ListByProvider returns all bookings for providerID ordered by created_at DESC.
func (r *PGRepository) ListByProvider(ctx context.Context, providerID uuid.UUID) ([]Booking, error) {
	rows := make([]Booking, 0)
	err := r.db.WithContext(ctx).
		Where("provider_id = ?", providerID).
		Order("created_at DESC").
		Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("listing provider bookings: %w", err)
	}
	return rows, nil
}

// UpdateStatus performs a conditional UPDATE inside a transaction.
// Returns ErrInvalidTransition when RowsAffected != 1.
func (r *PGRepository) UpdateStatus(ctx context.Context, id uuid.UUID, from, to domain.BookingStatus) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		res := tx.Exec(
			`UPDATE bookings SET status = ?, updated_at = now() WHERE id = ? AND status = ?`,
			string(to), id, string(from),
		)
		if res.Error != nil {
			return fmt.Errorf("updating booking status: %w", res.Error)
		}
		if res.RowsAffected != 1 {
			return ErrInvalidTransition
		}
		return nil
	})
}

// HasConfirmedDietPlanAccess returns true if clientID has a confirmed or completed
// diet_plan booking where nutritionistID is the provider.
func (r *PGRepository) HasConfirmedDietPlanAccess(ctx context.Context, clientID, nutritionistID uuid.UUID) (bool, error) {
	var exists bool
	err := r.db.WithContext(ctx).Raw(
		`SELECT EXISTS (
			SELECT 1 FROM bookings
			WHERE client_id = ? AND provider_id = ?
			  AND kind = ?
			  AND status IN (?, ?)
		)`,
		clientID, nutritionistID,
		string(domain.BookingDietPlan),
		string(domain.BookingConfirmed), string(domain.BookingCompleted),
	).Scan(&exists).Error
	if err != nil {
		return false, fmt.Errorf("checking diet plan access: %w", err)
	}
	return exists, nil
}

// CoachExists returns true if a user with the given ID has the coach role.
func (r *PGRepository) CoachExists(ctx context.Context, userID uuid.UUID) (bool, error) {
	var exists bool
	err := r.db.WithContext(ctx).Raw(
		`SELECT EXISTS (SELECT 1 FROM users WHERE id = ? AND role = ?)`,
		userID, string(domain.RoleCoach),
	).Scan(&exists).Error
	if err != nil {
		return false, fmt.Errorf("checking coach exists: %w", err)
	}
	return exists, nil
}

// ConfirmTx transitions a booking from pending to confirmed, sets conversation_id,
// and enqueues conversation.create.coach_dm — all in one transaction.
// Nil-db guard: when db or enqueuer is nil (test-only path), falls back to the
// non-transactional UpdateStatus.
func (r *PGRepository) ConfirmTx(
	ctx context.Context,
	id, convID, clientID, providerID uuid.UUID,
	enqueuer OutboxEnqueuer,
	db *gorm.DB,
) error {
	if db == nil || enqueuer == nil {
		return r.UpdateStatus(ctx, id, domain.BookingPending, domain.BookingConfirmed)
	}

	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 1. CAS status update + set conversation_id.
		res := tx.Exec(
			`UPDATE bookings
			 SET status = ?, conversation_id = ?, updated_at = now()
			 WHERE id = ? AND status = ?`,
			string(domain.BookingConfirmed), convID, id, string(domain.BookingPending),
		)
		if res.Error != nil {
			return fmt.Errorf("confirming booking: %w", res.Error)
		}
		if res.RowsAffected != 1 {
			return ErrInvalidTransition
		}

		// 2. Enqueue conversation.create.coach_dm atomically.
		return enqueuer.Enqueue(ctx, tx, "conversation.create.coach_dm", id,
			outbox.ConversationCreateCoachDMPayload{
				ConversationID: convID,
				BookingID:      id,
				ClientID:       clientID,
				ProviderID:     providerID,
				CreatedAt:      time.Now().UTC(),
			})
	})
}

// CancelTx transitions a booking from its current status to cancelled and,
// if conversationID is non-nil, enqueues conversation.archive — all in one transaction.
// Nil-db guard: when db or enqueuer is nil (test-only path), falls back to UpdateStatus.
func (r *PGRepository) CancelTx(
	ctx context.Context,
	id uuid.UUID,
	from domain.BookingStatus,
	conversationID *uuid.UUID,
	enqueuer OutboxEnqueuer,
	db *gorm.DB,
) error {
	if db == nil || enqueuer == nil {
		return r.UpdateStatus(ctx, id, from, domain.BookingCancelled)
	}

	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 1. CAS status update.
		res := tx.Exec(
			`UPDATE bookings SET status = ?, updated_at = now() WHERE id = ? AND status = ?`,
			string(domain.BookingCancelled), id, string(from),
		)
		if res.Error != nil {
			return fmt.Errorf("cancelling booking: %w", res.Error)
		}
		if res.RowsAffected != 1 {
			return ErrInvalidTransition
		}

		// 2. Enqueue conversation.archive if the booking had been confirmed
		//    (i.e. a coach_dm conversation was provisioned).
		if conversationID == nil {
			// Booking was never confirmed (status was pending) — no conversation exists.
			// Skip the archive event. Cancel still succeeds.
			return nil
		}
		return enqueuer.Enqueue(ctx, tx, "conversation.archive", *conversationID,
			outbox.ConversationArchivePayload{
				ConversationID: *conversationID,
				Reason:         "booking_cancelled",
			})
	})
}

// GetDietPlan returns a minimal diet plan ref for planID.
func (r *PGRepository) GetDietPlan(ctx context.Context, planID uuid.UUID) (*DietPlanRef, error) {
	var ref DietPlanRef
	err := r.db.WithContext(ctx).Raw(
		`SELECT id, nutritionist_id, price_cents, is_published FROM diet_plans WHERE id = ?`,
		planID,
	).Scan(&ref).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrPlanNotFound
		}
		return nil, fmt.Errorf("getting diet plan: %w", err)
	}
	// GORM Raw+Scan returns no error on zero rows; detect by checking zero UUID.
	if ref.ID == uuid.Nil {
		return nil, ErrPlanNotFound
	}
	return &ref, nil
}

// CreateFeedback inserts a session_feedback row. A PK/unique violation
// (pg code 23505) means the booking already has feedback → ErrAlreadyRated.
func (r *PGRepository) CreateFeedback(ctx context.Context, f *SessionFeedback) error {
	err := r.db.WithContext(ctx).Create(f).Error
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return ErrAlreadyRated
		}
		return fmt.Errorf("creating feedback: %w", err)
	}
	return nil
}

// RatingsForCoaches returns the avg (1dp) and count of feedback per coach,
// ignoring feedback whose booking is cancelled. Coaches with no feedback are
// absent from the returned map.
func (r *PGRepository) RatingsForCoaches(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]RatingAgg, error) {
	out := make(map[uuid.UUID]RatingAgg, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	type row struct {
		CoachID uuid.UUID
		Avg     float64
		Count   int
	}
	var rows []row
	err := r.db.WithContext(ctx).Raw(
		`SELECT f.coach_id AS coach_id,
                ROUND(AVG(f.rating)::numeric, 1)::float8 AS avg,
                COUNT(*) AS count
         FROM session_feedback f
         JOIN bookings b ON b.id = f.booking_id AND b.status <> 'cancelled'
         WHERE f.coach_id = ANY(?)
         GROUP BY f.coach_id`,
		pq.Array(ids),
	).Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("aggregating coach ratings: %w", err)
	}
	for _, rw := range rows {
		out[rw.CoachID] = RatingAgg{Avg: rw.Avg, Count: rw.Count}
	}
	return out, nil
}
