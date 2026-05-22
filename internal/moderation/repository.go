package moderation

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// ErrNotFound is returned when a report is not found.
var ErrNotFound = errors.New("not found")

// ModerationRepository defines the data access interface for moderation operations.
type ModerationRepository interface {
	CreateReport(ctx context.Context, r *Report) error
	IsBlocked(ctx context.Context, blockerID, blockedID uuid.UUID) (bool, error)
	Block(ctx context.Context, blockerID, blockedID uuid.UUID) error
	Unblock(ctx context.Context, blockerID, blockedID uuid.UUID) error
	GetBlocks(ctx context.Context, userID uuid.UUID) ([]uuid.UUID, error)
	RemoveMatchesBetween(ctx context.Context, userA, userB uuid.UUID) error
}

// PGRepository is the PostgreSQL implementation of ModerationRepository using GORM.
type PGRepository struct {
	db *gorm.DB
}

// NewPGRepository creates a new PGRepository.
func NewPGRepository(db *gorm.DB) *PGRepository {
	return &PGRepository{db: db}
}

// Compile-time interface check.
var _ ModerationRepository = (*PGRepository)(nil)

// CreateReport inserts a new report.
func (r *PGRepository) CreateReport(ctx context.Context, rep *Report) error {
	if err := r.db.WithContext(ctx).Create(rep).Error; err != nil {
		return fmt.Errorf("creating report: %w", err)
	}
	return nil
}

// IsBlocked checks if a blocker has blocked a blocked user.
func (r *PGRepository) IsBlocked(ctx context.Context, blockerID, blockedID uuid.UUID) (bool, error) {
	var count int64
	if err := r.db.WithContext(ctx).
		Model(&Block{}).
		Where("blocker_id = ? AND blocked_id = ?", blockerID, blockedID).
		Count(&count).Error; err != nil {
		return false, fmt.Errorf("checking block: %w", err)
	}
	return count > 0, nil
}

// Block creates a block relationship.
func (r *PGRepository) Block(ctx context.Context, blockerID, blockedID uuid.UUID) error {
	block := &Block{
		BlockerID: blockerID,
		BlockedID: blockedID,
	}
	if err := r.db.WithContext(ctx).
		Where("blocker_id = ? AND blocked_id = ?", blockerID, blockedID).
		FirstOrCreate(block).Error; err != nil {
		return fmt.Errorf("creating block: %w", err)
	}
	return nil
}

// Unblock removes a block relationship.
func (r *PGRepository) Unblock(ctx context.Context, blockerID, blockedID uuid.UUID) error {
	if err := r.db.WithContext(ctx).
		Where("blocker_id = ? AND blocked_id = ?", blockerID, blockedID).
		Delete(&Block{}).Error; err != nil {
		return fmt.Errorf("removing block: %w", err)
	}
	return nil
}

// GetBlocks returns all blocked user IDs for a user.
func (r *PGRepository) GetBlocks(ctx context.Context, userID uuid.UUID) ([]uuid.UUID, error) {
	var blockedIDs []uuid.UUID
	if err := r.db.WithContext(ctx).
		Table("blocks").
		Where("blocker_id = ?", userID).
		Pluck("blocked_id", &blockedIDs).Error; err != nil {
		return nil, fmt.Errorf("getting blocks: %w", err)
	}
	return blockedIDs, nil
}

// RemoveMatchesBetween removes active matches between two users (both directions).
func (r *PGRepository) RemoveMatchesBetween(ctx context.Context, userA, userB uuid.UUID) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Remove matches where userA liked userB
		if err := tx.Where("liker_id = ? AND liked_id = ?", userA, userB).Delete(&Match{}).Error; err != nil {
			return fmt.Errorf("removing match a->b: %w", err)
		}
		// Remove matches where userB liked userA
		if err := tx.Where("liker_id = ? AND liked_id = ?", userB, userA).Delete(&Match{}).Error; err != nil {
			return fmt.Errorf("removing match b->a: %w", err)
		}
		return nil
	})
}

// Match is a stub model for the match removal operation.
// In a real implementation this would be defined in the match package.
type Match struct {
	LikerID uuid.UUID `gorm:"column:liker_id;not null"`
	LikedID uuid.UUID `gorm:"column:liked_id;not null"`
}

// TableName returns the table name for Match.
func (Match) TableName() string {
	return "matches"
}