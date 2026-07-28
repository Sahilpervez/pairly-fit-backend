package coach

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Repository defines data access for coach profiles.
type Repository interface {
	GetProfile(ctx context.Context, userID uuid.UUID) (*CoachProfile, error)
	UpsertProfile(ctx context.Context, p *CoachProfile) error
	SetAvailability(ctx context.Context, coachID uuid.UUID, slots []CoachAvailability) error
	GetAvailability(ctx context.Context, coachID uuid.UUID) ([]CoachAvailability, error)
	ListCoaches(ctx context.Context, specialty, sessionMode string, maxPrice *int, limit, offset int) ([]CoachProfileWithUser, error)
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

// GetProfile retrieves a coach profile by user ID. Returns (nil, nil) if the
// coach is soft-deleted (deleted_at IS NOT NULL) — same not-found shape as a
// genuinely missing row, so callers need no new branch.
func (r *PGRepository) GetProfile(ctx context.Context, userID uuid.UUID) (*CoachProfile, error) {
	var p CoachProfile
	if err := r.db.WithContext(ctx).
		Where("user_id = ?", userID).
		Where("EXISTS (SELECT 1 FROM users u WHERE u.id = coach_profiles.user_id AND u.deleted_at IS NULL)").
		First(&p).Error; err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, fmt.Errorf("getting coach profile: %w", err)
	}
	return &p, nil
}

// UpsertProfile creates or updates a coach profile.
func (r *PGRepository) UpsertProfile(ctx context.Context, p *CoachProfile) error {
	if err := r.db.WithContext(ctx).
		Where("user_id = ?", p.UserID).
		Assign(p).
		FirstOrCreate(p).Error; err != nil {
		return fmt.Errorf("upserting coach profile: %w", err)
	}
	return nil
}

// SetAvailability replaces all availability slots for a coach.
func (r *PGRepository) SetAvailability(ctx context.Context, coachID uuid.UUID, slots []CoachAvailability) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Delete existing slots
		if err := tx.Where("coach_id = ?", coachID).Delete(&CoachAvailability{}).Error; err != nil {
			return fmt.Errorf("deleting availability slots: %w", err)
		}
		// Insert new slots
		if len(slots) > 0 {
			for i := range slots {
				slots[i].CoachID = coachID
			}
			if err := tx.Create(&slots).Error; err != nil {
				return fmt.Errorf("creating availability slots: %w", err)
			}
		}
		return nil
	})
}

// GetAvailability retrieves all availability slots for a coach.
func (r *PGRepository) GetAvailability(ctx context.Context, coachID uuid.UUID) ([]CoachAvailability, error) {
	var slots []CoachAvailability
	if err := r.db.WithContext(ctx).
		Where("coach_id = ?", coachID).
		Order("weekday ASC, start_time ASC").
		Find(&slots).Error; err != nil {
		return nil, fmt.Errorf("getting availability slots: %w", err)
	}
	return slots, nil
}

// ListCoaches retrieves active coaches matching filters.
func (r *PGRepository) ListCoaches(ctx context.Context, specialty, sessionMode string, maxPrice *int, limit, offset int) ([]CoachProfileWithUser, error) {
	// For now, list all active coaches - filtering would require joining with users table
	var profiles []CoachProfile
	query := r.db.WithContext(ctx).
		Where("is_active = ?", true).
		Where("EXISTS (SELECT 1 FROM users u WHERE u.id = coach_profiles.user_id AND u.deleted_at IS NULL)")

	if specialty != "" {
		query = query.Where("specialties LIKE ?", "%"+specialty+"%")
	}
	if sessionMode != "" {
		query = query.Where("session_modes LIKE ?", "%"+sessionMode+"%")
	}
	if maxPrice != nil {
		query = query.Where("hourly_rate_cents <= ?", *maxPrice)
	}

	query = query.Order("created_at DESC, user_id ASC").Limit(limit).Offset(offset)

	if err := query.Find(&profiles).Error; err != nil {
		return nil, fmt.Errorf("listing coaches: %w", err)
	}

	result := make([]CoachProfileWithUser, len(profiles))
	for i, p := range profiles {
		result[i] = CoachProfileWithUser{CoachProfile: p}
	}
	return result, nil
}