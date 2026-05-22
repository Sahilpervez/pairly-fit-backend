package upgrade

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

var ErrNotFound = errors.New("upgrade request not found")

// Repository defines data access for upgrade requests.
type Repository interface {
	Create(ctx context.Context, req *UpgradeRequest) error
	FindByUser(ctx context.Context, userID uuid.UUID) (*UpgradeRequest, error)
	FindByID(ctx context.Context, id uuid.UUID) (*UpgradeRequest, error)
	ListPending(ctx context.Context, limit, offset int) ([]UpgradeRequest, error)
	UpdateStatus(ctx context.Context, id uuid.UUID, status string, reviewedBy *uuid.UUID, reason *string) error
}

// PGRepository is the PostgreSQL implementation.
type PGRepository struct {
	db *gorm.DB
}

// NewPGRepository creates a new PGRepository.
func NewPGRepository(db *gorm.DB) *PGRepository {
	return &PGRepository{db: db}
}

var _ Repository = (*PGRepository)(nil)

// Create inserts a new upgrade request.
func (r *PGRepository) Create(ctx context.Context, req *UpgradeRequest) error {
	if err := r.db.WithContext(ctx).Create(req).Error; err != nil {
		return fmt.Errorf("creating upgrade request: %w", err)
	}
	return nil
}

// FindByUser retrieves the most recent upgrade request for a user.
func (r *PGRepository) FindByUser(ctx context.Context, userID uuid.UUID) (*UpgradeRequest, error) {
	var req UpgradeRequest
	if err := r.db.WithContext(ctx).
		Where("user_id = ?", userID).
		Order("created_at DESC").
		First(&req).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("finding upgrade request by user: %w", err)
	}
	return &req, nil
}

// FindByID retrieves an upgrade request by ID.
func (r *PGRepository) FindByID(ctx context.Context, id uuid.UUID) (*UpgradeRequest, error) {
	var req UpgradeRequest
	if err := r.db.WithContext(ctx).
		Where("id = ?", id).
		First(&req).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("finding upgrade request: %w", err)
	}
	return &req, nil
}

// ListPending retrieves pending upgrade requests ordered by creation time.
func (r *PGRepository) ListPending(ctx context.Context, limit, offset int) ([]UpgradeRequest, error) {
	var reqs []UpgradeRequest
	if err := r.db.WithContext(ctx).
		Where("status = ?", "pending").
		Order("created_at ASC").
		Limit(limit).
		Offset(offset).
		Find(&reqs).Error; err != nil {
		return nil, fmt.Errorf("listing pending upgrade requests: %w", err)
	}
	return reqs, nil
}

// UpdateStatus updates the status of an upgrade request.
func (r *PGRepository) UpdateStatus(ctx context.Context, id uuid.UUID, status string, reviewedBy *uuid.UUID, reason *string) error {
	updates := map[string]interface{}{
		"status": status,
	}
	if reviewedBy != nil {
		updates["reviewed_by"] = *reviewedBy
		updates["reviewed_at"] = gorm.Expr("NOW()")
	}
	if reason != nil {
		updates["rejection_reason"] = *reason
	}
	if err := r.db.WithContext(ctx).
		Model(&UpgradeRequest{}).
		Where("id = ?", id).
		Updates(updates).Error; err != nil {
		return fmt.Errorf("updating upgrade request status: %w", err)
	}
	return nil
}