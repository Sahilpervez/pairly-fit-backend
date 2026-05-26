package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// OutboxRepository is the data-access interface for the supabase_outbox table.
// PGRepository is the sole implementation. Kept as an interface for test injection.
type OutboxRepository interface {
	// Insert writes a new pending outbox row inside the provided *gorm.DB
	// (which must be an active transaction). Callers are responsible for
	// marshalling payload before calling Insert.
	Insert(ctx context.Context, tx *gorm.DB, row *Outbox) error

	// ClaimBatch locks up to `limit` pending rows whose next_retry_at <= now()
	// using FOR UPDATE SKIP LOCKED. Must be called inside an existing transaction.
	ClaimBatch(ctx context.Context, tx *gorm.DB, limit int) ([]Outbox, error)

	// MarkSent sets status='sent', sent_at=now(), increments attempts.
	MarkSent(ctx context.Context, tx *gorm.DB, id uuid.UUID) error

	// MarkRetry increments attempts, sets last_error, schedules next_retry_at.
	MarkRetry(ctx context.Context, tx *gorm.DB, id uuid.UUID, nextRetryAt time.Time, lastErr string) error

	// MarkDead sets status='dead', increments attempts, sets last_error.
	MarkDead(ctx context.Context, tx *gorm.DB, id uuid.UUID, lastErr string) error

	// CountByStatus returns the row count for a given status string.
	// Used by the worker's /healthz handler.
	CountByStatus(ctx context.Context, status string) (int64, error)
}

// PGRepository is the GORM-backed implementation of OutboxRepository.
type PGRepository struct {
	db *gorm.DB
}

// NewPGRepository constructs a PGRepository backed by the application DB.
func NewPGRepository(db *gorm.DB) *PGRepository {
	return &PGRepository{db: db}
}

func (r *PGRepository) Insert(ctx context.Context, tx *gorm.DB, row *Outbox) error {
	if row.ID == uuid.Nil {
		row.ID = uuid.New()
	}
	if row.NextRetryAt.IsZero() {
		row.NextRetryAt = time.Now()
	}
	if row.CreatedAt.IsZero() {
		row.CreatedAt = time.Now()
	}
	if err := tx.WithContext(ctx).Create(row).Error; err != nil {
		return fmt.Errorf("outbox insert: %w", err)
	}
	return nil
}

func (r *PGRepository) ClaimBatch(ctx context.Context, tx *gorm.DB, limit int) ([]Outbox, error) {
	var rows []Outbox
	err := tx.WithContext(ctx).
		Where("status = ? AND next_retry_at <= ?", StatusPending, time.Now()).
		Order("created_at ASC").
		Limit(limit).
		Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).
		Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("outbox claim batch: %w", err)
	}
	return rows, nil
}

func (r *PGRepository) MarkSent(ctx context.Context, tx *gorm.DB, id uuid.UUID) error {
	now := time.Now()
	err := tx.WithContext(ctx).Model(&Outbox{}).
		Where("id = ?", id).
		Updates(map[string]any{
			"status":     StatusSent,
			"sent_at":    now,
			"last_error": nil,
			"attempts":   gorm.Expr("attempts + 1"),
		}).Error
	if err != nil {
		return fmt.Errorf("outbox mark sent: %w", err)
	}
	return nil
}

func (r *PGRepository) MarkRetry(ctx context.Context, tx *gorm.DB, id uuid.UUID, nextRetryAt time.Time, lastErr string) error {
	err := tx.WithContext(ctx).Model(&Outbox{}).
		Where("id = ?", id).
		Updates(map[string]any{
			"attempts":      gorm.Expr("attempts + 1"),
			"last_error":    lastErr,
			"next_retry_at": nextRetryAt,
		}).Error
	if err != nil {
		return fmt.Errorf("outbox mark retry: %w", err)
	}
	return nil
}

func (r *PGRepository) MarkDead(ctx context.Context, tx *gorm.DB, id uuid.UUID, lastErr string) error {
	err := tx.WithContext(ctx).Model(&Outbox{}).
		Where("id = ?", id).
		Updates(map[string]any{
			"status":     StatusDead,
			"attempts":   gorm.Expr("attempts + 1"),
			"last_error": lastErr,
		}).Error
	if err != nil {
		return fmt.Errorf("outbox mark dead: %w", err)
	}
	return nil
}

func (r *PGRepository) CountByStatus(ctx context.Context, status string) (int64, error) {
	var count int64
	err := r.db.WithContext(ctx).Model(&Outbox{}).
		Where("status = ?", status).
		Count(&count).Error
	if err != nil {
		return 0, fmt.Errorf("outbox count by status: %w", err)
	}
	return count, nil
}

// MarshalPayload is a package-level helper used by Enqueue call sites
// to serialize arbitrary payload structs to []byte before writing to the DB.
func MarshalPayload(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("marshal outbox payload: %w", err)
	}
	return b, nil
}
