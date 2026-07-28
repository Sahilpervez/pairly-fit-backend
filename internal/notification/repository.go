package notification

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ErrNotFound is returned when a requested resource is not found.
var ErrNotFound = errors.New("not found")

// Repository defines the data access interface for notification operations.
type Repository interface {
	ListByUser(ctx context.Context, userID uuid.UUID, limit, offset int) ([]Notification, int64, error)
	MarkRead(ctx context.Context, userID, notificationID uuid.UUID) (int64, error)
	MarkAllRead(ctx context.Context, userID uuid.UUID) error
	Create(ctx context.Context, n *Notification) error
	UpsertToken(ctx context.Context, t *PushToken) error
	DeleteToken(ctx context.Context, userID, tokenID uuid.UUID) (int64, error)
	// DeleteTokensByValue removes push token rows by their token string,
	// with no owner scoping — an FCM-dead token is dead for every owner
	// (unlike DeleteToken, which is user-scoped for the authed
	// self-service DELETE /push-tokens/:id path). Used by the C3
	// FCM-feedback reap in Service.SendToTokens.
	DeleteTokensByValue(ctx context.Context, tokens []string) error
	TokensForUser(ctx context.Context, userID uuid.UUID) ([]string, error)
	// GetLastSeenAt returns the last_seen_at timestamp for a user.
	// Returns (zero time, nil) if the user exists but has never been seen.
	// Returns (zero time, ErrNotFound) if the user does not exist.
	GetLastSeenAt(ctx context.Context, userID uuid.UUID) (time.Time, error)
}

// PGRepository is the PostgreSQL implementation of Repository using GORM.
type PGRepository struct{ db *gorm.DB }

// NewPGRepository creates a new PGRepository.
func NewPGRepository(db *gorm.DB) *PGRepository { return &PGRepository{db: db} }

// Compile-time interface check.
var _ Repository = (*PGRepository)(nil)

// ListByUser returns paginated notifications for a user, ordered by newest first.
func (r *PGRepository) ListByUser(ctx context.Context, userID uuid.UUID, limit, offset int) ([]Notification, int64, error) {
	var total int64
	if err := r.db.WithContext(ctx).Model(&Notification{}).Where("user_id = ?", userID).Count(&total).Error; err != nil {
		return nil, 0, fmt.Errorf("counting notifications: %w", err)
	}

	var rows []Notification
	if err := r.db.WithContext(ctx).
		Where("user_id = ?", userID).
		Order("created_at DESC").
		Limit(limit).
		Offset(offset).
		Find(&rows).Error; err != nil {
		return nil, 0, fmt.Errorf("listing notifications: %w", err)
	}

	return rows, total, nil
}

// MarkRead marks a single notification as read for the owning user.
// Returns the number of rows affected (0 = already read or not owned by user).
func (r *PGRepository) MarkRead(ctx context.Context, userID, notificationID uuid.UUID) (int64, error) {
	res := r.db.WithContext(ctx).Model(&Notification{}).
		Where("id = ? AND user_id = ? AND read_at IS NULL", notificationID, userID).
		Update("read_at", time.Now())
	if res.Error != nil {
		return 0, fmt.Errorf("marking notification read: %w", res.Error)
	}
	return res.RowsAffected, nil
}

// MarkAllRead marks all unread notifications for a user as read.
func (r *PGRepository) MarkAllRead(ctx context.Context, userID uuid.UUID) error {
	err := r.db.WithContext(ctx).Model(&Notification{}).
		Where("user_id = ? AND read_at IS NULL", userID).
		Update("read_at", time.Now()).Error
	if err != nil {
		return fmt.Errorf("marking all read: %w", err)
	}
	return nil
}

// Create inserts a new notification record.
func (r *PGRepository) Create(ctx context.Context, n *Notification) error {
	if err := r.db.WithContext(ctx).Create(n).Error; err != nil {
		return fmt.Errorf("creating notification: %w", err)
	}
	return nil
}

// UpsertToken inserts or updates a push token on conflict by token value.
func (r *PGRepository) UpsertToken(ctx context.Context, t *PushToken) error {
	err := r.db.WithContext(ctx).
		Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "token"}},
			DoUpdates: clause.AssignmentColumns([]string{"user_id", "platform", "last_used_at"}),
		}).
		Create(t).Error
	if err != nil {
		return fmt.Errorf("upserting push token: %w", err)
	}
	return nil
}

// DeleteToken removes a push token scoped to the owning user.
// Returns the number of rows affected (0 = not found or not owned).
func (r *PGRepository) DeleteToken(ctx context.Context, userID, tokenID uuid.UUID) (int64, error) {
	res := r.db.WithContext(ctx).
		Where("id = ? AND user_id = ?", tokenID, userID).
		Delete(&PushToken{})
	if res.Error != nil {
		return 0, fmt.Errorf("deleting push token: %w", res.Error)
	}
	return res.RowsAffected, nil
}

// DeleteTokensByValue removes push_tokens rows whose token value is in
// tokens. Not user-scoped — see the Repository interface doc comment.
func (r *PGRepository) DeleteTokensByValue(ctx context.Context, tokens []string) error {
	if len(tokens) == 0 {
		return nil
	}
	if err := r.db.WithContext(ctx).Where("token IN ?", tokens).Delete(&PushToken{}).Error; err != nil {
		return fmt.Errorf("deleting dead push tokens: %w", err)
	}
	return nil
}

// TokensForUser returns all FCM token strings for a given user.
func (r *PGRepository) TokensForUser(ctx context.Context, userID uuid.UUID) ([]string, error) {
	var tokens []string
	err := r.db.WithContext(ctx).Table("push_tokens").
		Where("user_id = ?", userID).Pluck("token", &tokens).Error
	if err != nil {
		return nil, fmt.Errorf("getting tokens for user: %w", err)
	}
	return tokens, nil
}

// GetLastSeenAt returns the last_seen_at timestamp for a user from the users table.
// Returns (zero time, nil) if the user exists but last_seen_at is NULL.
// Returns (zero time, ErrNotFound) if the user does not exist.
func (r *PGRepository) GetLastSeenAt(ctx context.Context, userID uuid.UUID) (time.Time, error) {
	var lastSeen *time.Time
	err := r.db.WithContext(ctx).
		Table("users").
		Select("last_seen_at").
		Where("id = ?", userID).
		Scan(&lastSeen).Error
	if err != nil {
		return time.Time{}, fmt.Errorf("get last_seen_at: %w", err)
	}
	if lastSeen == nil {
		return time.Time{}, nil
	}
	return *lastSeen, nil
}
