package user

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// ErrNotFound is returned when a profile or resource is not found.
var ErrNotFound = errors.New("not found")

// UserRepository defines the data access interface for user operations.
type UserRepository interface {
	GetProfile(ctx context.Context, userID uuid.UUID) (*Profile, error)
	UpsertProfile(ctx context.Context, p *Profile) error
	SetLocation(ctx context.Context, userID uuid.UUID, lat, lng float64, geohash string) error
	SetWomenOnlyMode(ctx context.Context, userID uuid.UUID, enabled bool) error
	GetVerifiedGender(ctx context.Context, userID uuid.UUID) (string, error)
	GetPhotos(ctx context.Context, userID uuid.UUID) ([]Photo, error)
	AddPhoto(ctx context.Context, photo *Photo) error
	DeletePhoto(ctx context.Context, photoID, userID uuid.UUID) error
	ReorderPhotos(ctx context.Context, userID uuid.UUID, positions map[uuid.UUID]int) error
	SetInterests(ctx context.Context, userID uuid.UUID, interestIDs []uuid.UUID) error
	GetInterests(ctx context.Context, userID uuid.UUID) ([]string, error)
	SetWorkoutTimings(ctx context.Context, userID uuid.UUID, slots []string) error
	GetWorkoutTimings(ctx context.Context, userID uuid.UUID) ([]string, error)
	SetFitnessGoals(ctx context.Context, userID uuid.UUID, goals []string) error
	GetFitnessGoals(ctx context.Context, userID uuid.UUID) ([]string, error)
	CompleteOnboarding(ctx context.Context, userID uuid.UUID) error
	GetPublicProfile(ctx context.Context, viewerID, targetID uuid.UUID) (*PublicProfileResponse, error)
	GetInterestsAll(ctx context.Context) ([]Interest, error)
	DeleteAccount(ctx context.Context, userID uuid.UUID, outbox OutboxEnqueuer) error
}

// PGRepository is the PostgreSQL implementation of UserRepository using GORM.
type PGRepository struct {
	db *gorm.DB
}

// NewPGRepository creates a new PGRepository.
func NewPGRepository(db *gorm.DB) *PGRepository {
	return &PGRepository{db: db}
}

// Compile-time interface check.
var _ UserRepository = (*PGRepository)(nil)

// GetProfile returns the profile for a user.
func (r *PGRepository) GetProfile(ctx context.Context, userID uuid.UUID) (*Profile, error) {
	var p Profile
	if err := r.db.WithContext(ctx).
		Where("user_id = ?", userID).
		First(&p).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("getting profile: %w", err)
	}
	return &p, nil
}

// UpsertProfile inserts or updates a profile.
func (r *PGRepository) UpsertProfile(ctx context.Context, p *Profile) error {
	if err := r.db.WithContext(ctx).
		Where("user_id = ?", p.UserID).
		Assign(Profile{
			DisplayName:  p.DisplayName,
			Birthdate:    p.Birthdate,
			Bio:          p.Bio,
			FitnessLevel: p.FitnessLevel,
			UpdatedAt:    p.UpdatedAt,
		}).
		FirstOrCreate(p).Error; err != nil {
		return fmt.Errorf("upserting profile: %w", err)
	}
	return nil
}

// SetLocation updates the location fields for a user.
func (r *PGRepository) SetLocation(ctx context.Context, userID uuid.UUID, lat, lng float64, geohash string) error {
	updates := map[string]any{
		"lat":              lat,
		"lng":              lng,
		"location_geohash": geohash,
	}
	if err := r.db.WithContext(ctx).
		Model(&Profile{}).
		Where("user_id = ?", userID).
		Updates(updates).Error; err != nil {
		return fmt.Errorf("setting location: %w", err)
	}
	return nil
}

// SetWomenOnlyMode updates the women_only_mode flag for a user.
func (r *PGRepository) SetWomenOnlyMode(ctx context.Context, userID uuid.UUID, enabled bool) error {
	if err := r.db.WithContext(ctx).
		Model(&Profile{}).
		Where("user_id = ?", userID).
		Update("women_only_mode", enabled).Error; err != nil {
		return fmt.Errorf("setting women_only_mode: %w", err)
	}
	return nil
}

// GetVerifiedGender returns users.verified_gender ("female" | "male" | "unverified").
func (r *PGRepository) GetVerifiedGender(ctx context.Context, userID uuid.UUID) (string, error) {
	var gender string
	if err := r.db.WithContext(ctx).Raw(
		`SELECT verified_gender FROM users WHERE id = ?`, userID,
	).Scan(&gender).Error; err != nil {
		return "", fmt.Errorf("getting verified gender: %w", err)
	}
	return gender, nil
}

// GetPhotos returns all photos for a user ordered by position.
func (r *PGRepository) GetPhotos(ctx context.Context, userID uuid.UUID) ([]Photo, error) {
	var photos []Photo
	if err := r.db.WithContext(ctx).
		Where("user_id = ?", userID).
		Order("position ASC").
		Find(&photos).Error; err != nil {
		return nil, fmt.Errorf("getting photos: %w", err)
	}
	return photos, nil
}

// AddPhoto inserts a new photo for a user.
func (r *PGRepository) AddPhoto(ctx context.Context, photo *Photo) error {
	if err := r.db.WithContext(ctx).Create(photo).Error; err != nil {
		return fmt.Errorf("adding photo: %w", err)
	}
	return nil
}

// DeletePhoto removes a photo.
func (r *PGRepository) DeletePhoto(ctx context.Context, photoID, userID uuid.UUID) error {
	if err := r.db.WithContext(ctx).
		Where("id = ? AND user_id = ?", photoID, userID).
		Delete(&Photo{}).Error; err != nil {
		return fmt.Errorf("deleting photo: %w", err)
	}
	return nil
}

// ReorderPhotos updates the position of photos.
func (r *PGRepository) ReorderPhotos(ctx context.Context, userID uuid.UUID, positions map[uuid.UUID]int) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for photoID, pos := range positions {
			if err := tx.Model(&Photo{}).
				Where("id = ? AND user_id = ?", photoID, userID).
				Update("position", pos).Error; err != nil {
				return fmt.Errorf("reordering photo %s: %w", photoID, err)
			}
		}
		return nil
	})
}

// SetInterests replaces all interests for a user.
func (r *PGRepository) SetInterests(ctx context.Context, userID uuid.UUID, interestIDs []uuid.UUID) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("user_id = ?", userID).Delete(&UserInterest{}).Error; err != nil {
			return fmt.Errorf("clearing interests: %w", err)
		}
		for _, iid := range interestIDs {
			if err := tx.Create(&UserInterest{UserID: userID, InterestID: iid}).Error; err != nil {
				return fmt.Errorf("setting interest %s: %w", iid, err)
			}
		}
		return nil
	})
}

// GetInterests returns interest slugs for a user.
func (r *PGRepository) GetInterests(ctx context.Context, userID uuid.UUID) ([]string, error) {
	var slugs []string
	if err := r.db.WithContext(ctx).
		Table("user_interests").
		Select("interests.slug").
		Joins("JOIN interests ON interests.id = user_interests.interest_id").
		Where("user_interests.user_id = ?", userID).
		Pluck("interests.slug", &slugs).Error; err != nil {
		return nil, fmt.Errorf("getting interests: %w", err)
	}
	return slugs, nil
}

// SetWorkoutTimings replaces all workout timings for a user.
func (r *PGRepository) SetWorkoutTimings(ctx context.Context, userID uuid.UUID, slots []string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("user_id = ?", userID).Delete(&WorkoutTiming{}).Error; err != nil {
			return fmt.Errorf("clearing workout timings: %w", err)
		}
		for _, slot := range slots {
			if err := tx.Create(&WorkoutTiming{UserID: userID, Slot: slot}).Error; err != nil {
				return fmt.Errorf("setting workout timing %s: %w", slot, err)
			}
		}
		return nil
	})
}

// GetWorkoutTimings returns workout timing slots for a user.
func (r *PGRepository) GetWorkoutTimings(ctx context.Context, userID uuid.UUID) ([]string, error) {
	var slots []string
	if err := r.db.WithContext(ctx).
		Table("user_workout_timings").
		Where("user_id = ?", userID).
		Pluck("slot", &slots).Error; err != nil {
		return nil, fmt.Errorf("getting workout timings: %w", err)
	}
	return slots, nil
}

// SetFitnessGoals replaces all fitness goals for a user.
func (r *PGRepository) SetFitnessGoals(ctx context.Context, userID uuid.UUID, goals []string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("user_id = ?", userID).Delete(&FitnessGoal{}).Error; err != nil {
			return fmt.Errorf("clearing fitness goals: %w", err)
		}
		for _, goal := range goals {
			if err := tx.Create(&FitnessGoal{UserID: userID, GoalSlug: goal}).Error; err != nil {
				return fmt.Errorf("setting fitness goal %s: %w", goal, err)
			}
		}
		return nil
	})
}

// GetFitnessGoals returns fitness goal slugs for a user.
func (r *PGRepository) GetFitnessGoals(ctx context.Context, userID uuid.UUID) ([]string, error) {
	var goals []string
	if err := r.db.WithContext(ctx).
		Table("user_fitness_goals").
		Where("user_id = ?", userID).
		Pluck("goal_slug", &goals).Error; err != nil {
		return nil, fmt.Errorf("getting fitness goals: %w", err)
	}
	return goals, nil
}

// CompleteOnboarding marks the onboarding as done for a user.
func (r *PGRepository) CompleteOnboarding(ctx context.Context, userID uuid.UUID) error {
	if err := r.db.WithContext(ctx).
		Model(&Profile{}).
		Where("user_id = ?", userID).
		Update("onboarding_completed", true).Error; err != nil {
		return fmt.Errorf("completing onboarding: %w", err)
	}
	return nil
}

// GetPublicProfile returns the public view of a user's profile.
func (r *PGRepository) GetPublicProfile(ctx context.Context, viewerID, targetID uuid.UUID) (*PublicProfileResponse, error) {
	// A3: gate on a single existence check before the four repo queries below —
	// a deleted user's profile row is purged by DeleteAccount, but a
	// soft-deleted-only (not yet purged) user must also 404 here. EXISTS
	// guarantees exactly one row even for a forged/garbage targetID — see
	// docs/phase9-a-spec.md §2 D5.
	var exists bool
	if err := r.db.WithContext(ctx).Raw(
		`SELECT EXISTS(SELECT 1 FROM users WHERE id = ? AND deleted_at IS NULL)`, targetID,
	).Scan(&exists).Error; err != nil {
		return nil, fmt.Errorf("checking target user existence: %w", err)
	}
	if !exists {
		return nil, ErrNotFound
	}

	var p Profile
	if err := r.db.WithContext(ctx).
		Where("user_id = ?", targetID).
		First(&p).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("getting public profile: %w", err)
	}

	var photos []Photo
	if err := r.db.WithContext(ctx).
		Where("user_id = ?", targetID).
		Order("position ASC").
		Find(&photos).Error; err != nil {
		return nil, fmt.Errorf("getting photos: %w", err)
	}

	var interests []string
	if err := r.db.WithContext(ctx).
		Table("user_interests").
		Select("interests.slug").
		Joins("JOIN interests ON interests.id = user_interests.interest_id").
		Where("user_interests.user_id = ?", targetID).
		Pluck("interests.slug", &interests).Error; err != nil {
		return nil, fmt.Errorf("getting interests: %w", err)
	}

	var timings []string
	if err := r.db.WithContext(ctx).
		Table("user_workout_timings").
		Where("user_id = ?", targetID).
		Pluck("slot", &timings).Error; err != nil {
		return nil, fmt.Errorf("getting workout timings: %w", err)
	}

	photoURLs := make([]string, len(photos))
	for i, ph := range photos {
		photoURLs[i] = ph.URL
	}

	var displayName string
	if p.DisplayName != nil {
		displayName = *p.DisplayName
	}
	var bio string
	if p.Bio != nil {
		bio = *p.Bio
	}
	var city string
	if p.City != nil {
		city = *p.City
	}

	var age *int
	if p.Birthdate != nil {
		now := time.Now()
		ageYears := now.Year() - p.Birthdate.Year()
		if now.YearDay() < p.Birthdate.YearDay() {
			ageYears--
		}
		age = &ageYears
	}

	return &PublicProfileResponse{
		ID:             targetID,
		DisplayName:    displayName,
		Age:            age,
		Bio:            bio,
		Photos:         photoURLs,
		City:           city,
		FitnessLevel:   p.FitnessLevel,
		Interests:      interests,
		WorkoutTimings: timings,
	}, nil
}

// GetInterestsAll returns all seed interests.
func (r *PGRepository) GetInterestsAll(ctx context.Context) ([]Interest, error) {
	var interests []Interest
	if err := r.db.WithContext(ctx).
		Order("category ASC, label ASC").
		Find(&interests).Error; err != nil {
		return nil, fmt.Errorf("getting all interests: %w", err)
	}
	return interests, nil
}

// DeleteAccount soft-deletes the user: sets deleted_at, nulls email/phone,
// revokes all refresh tokens, and enqueues the outbox event — all in one transaction.
func (r *PGRepository) DeleteAccount(ctx context.Context, userID uuid.UUID, enqueuer OutboxEnqueuer) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 1. Soft-delete and null out unique-constraint columns.
		// The partial unique indexes on email and phone exclude deleted_at IS NOT NULL
		// (see migration 000012), so nulling them is not strictly required for correctness
		// but is defensive: it frees those values for re-signup after deletion.
		if err := tx.Exec(`
			UPDATE users
			SET deleted_at = NOW(),
			    email      = NULL,
			    phone      = NULL
			WHERE id = ? AND deleted_at IS NULL
		`, userID).Error; err != nil {
			return fmt.Errorf("soft-deleting user: %w", err)
		}
		// Already deleted — idempotent, not an error.

		// 2. Purge personal-data child rows (A3). Table names verified against
		// migrations/ — NOT the same as internal/user/model.go's TableName()
		// overrides for Photo/WorkoutTiming/FitnessGoal, which are themselves
		// wrong (see docs/phase9-a-spec.md §2 D2 / GAPS.md). Order is not
		// FK-constrained (all five reference users(id) directly, not each
		// other) but is kept stable for diff-readability.
		if err := tx.Exec(`DELETE FROM photos WHERE user_id = ?`, userID).Error; err != nil {
			return fmt.Errorf("purging photos: %w", err)
		}
		if err := tx.Exec(`DELETE FROM user_interests WHERE user_id = ?`, userID).Error; err != nil {
			return fmt.Errorf("purging user_interests: %w", err)
		}
		if err := tx.Exec(`DELETE FROM workout_timings WHERE user_id = ?`, userID).Error; err != nil {
			return fmt.Errorf("purging workout_timings: %w", err)
		}
		if err := tx.Exec(`DELETE FROM push_tokens WHERE user_id = ?`, userID).Error; err != nil {
			return fmt.Errorf("purging push_tokens: %w", err)
		}
		if err := tx.Exec(`DELETE FROM profiles WHERE user_id = ?`, userID).Error; err != nil {
			return fmt.Errorf("purging profiles: %w", err)
		}

		// 3. Revoke all active refresh tokens (raw SQL to avoid circular import with auth package).
		if err := tx.Exec(`
			UPDATE refresh_tokens
			SET revoked_at = NOW()
			WHERE user_id = ? AND revoked_at IS NULL
		`, userID).Error; err != nil {
			return fmt.Errorf("revoking refresh tokens: %w", err)
		}

		// 4. Enqueue outbox event (stub in B1; real write in B2).
		// Pass tx so the INSERT into supabase_outbox is atomic with this txn.
		if err := enqueuer.Enqueue(ctx, tx, "user.delete", userID, map[string]any{
			"user_id": userID,
		}); err != nil {
			return fmt.Errorf("enqueueing user.delete: %w", err)
		}

		return nil
	})
}
