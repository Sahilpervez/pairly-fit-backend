package subscription

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Repository defines all data access operations owned by the subscription package.
type Repository interface {
	// GetNewestByUser returns the newest subscriptions row (started_at DESC LIMIT 1)
	// for userID, or ErrNotFound when the user has no row.
	GetNewestByUser(ctx context.Context, userID uuid.UUID) (*Subscription, error)

	// UpsertFromWebhook performs the read-modify-write inside a single transaction:
	// look up newest row; none → INSERT; exists → UPDATE tier/status/provider/
	// provider_ref/current_period_end/updated_at. Returns the resulting row.
	UpsertFromWebhook(ctx context.Context, userID uuid.UUID, tier, status, providerRef string, periodEnd *time.Time) (*Subscription, error)

	// GetQuota returns the daily_quotas row for (userID, day) or a zero-value
	// snapshot (NOT an error) when no row exists. day is a UTC calendar date.
	GetQuota(ctx context.Context, userID uuid.UUID, day time.Time) (*DailyQuota, error)

	// IncrementQuota performs the single idempotent ON CONFLICT upsert.
	IncrementQuota(ctx context.Context, userID uuid.UUID, day time.Time, isSuperlike bool) error
}

// PGRepository is the PostgreSQL implementation of Repository using GORM.
type PGRepository struct{ db *gorm.DB }

// NewPGRepository creates a new PGRepository.
func NewPGRepository(db *gorm.DB) *PGRepository { return &PGRepository{db: db} }

// Compile-time interface check.
var _ Repository = (*PGRepository)(nil)

// GetNewestByUser returns the newest subscriptions row for userID.
func (r *PGRepository) GetNewestByUser(ctx context.Context, userID uuid.UUID) (*Subscription, error) {
	var sub Subscription
	err := r.db.WithContext(ctx).
		Where("user_id = ?", userID).
		Order("started_at DESC").
		First(&sub).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("getting newest subscription: %w", err)
	}
	return &sub, nil
}

// UpsertFromWebhook atomically inserts or updates the subscription row for userID.
func (r *PGRepository) UpsertFromWebhook(ctx context.Context, userID uuid.UUID, tier, status, providerRef string, periodEnd *time.Time) (*Subscription, error) {
	var result Subscription
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var existing Subscription
		err := tx.Where("user_id = ?", userID).Order("started_at DESC").First(&existing).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				// No existing row — insert a new one.
				now := time.Now()
				sub := Subscription{
					ID:               uuid.New(),
					UserID:           userID,
					Tier:             tier,
					Status:           status,
					StartedAt:        now,
					CurrentPeriodEnd: periodEnd,
					Provider:         ptr("mock"),
					ProviderRef:      ptrOrNil(providerRef),
					CreatedAt:        now,
					UpdatedAt:        now,
				}
				if err := tx.Create(&sub).Error; err != nil {
					return fmt.Errorf("inserting subscription: %w", err)
				}
				result = sub
				return nil
			}
			return fmt.Errorf("looking up subscription: %w", err)
		}

		// Row exists — update it convergently.
		if err := tx.Model(&existing).Updates(map[string]any{
			"tier":                tier,
			"status":              status,
			"provider":            "mock",
			"provider_ref":        ptrOrNil(providerRef),
			"current_period_end":  periodEnd,
			"updated_at":          time.Now(),
		}).Error; err != nil {
			return fmt.Errorf("updating subscription: %w", err)
		}
		existing.Tier = tier
		existing.Status = status
		existing.CurrentPeriodEnd = periodEnd
		result = existing
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &result, nil
}

// GetQuota returns the daily_quotas row for (userID, day).
// Returns a zero-value DailyQuota (not an error) when no row exists for the day.
func (r *PGRepository) GetQuota(ctx context.Context, userID uuid.UUID, day time.Time) (*DailyQuota, error) {
	d := utcDay(day)
	var dq DailyQuota
	err := r.db.WithContext(ctx).
		Where("user_id = ? AND day = ?", userID, d).
		First(&dq).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// No row yet for today — return zeros, not an error (implicit fresh day).
			return &DailyQuota{UserID: userID, Day: d, SwipesUsed: 0, SuperlikesUsed: 0}, nil
		}
		return nil, fmt.Errorf("getting quota: %w", err)
	}
	return &dq, nil
}

// IncrementQuota performs an idempotent ON CONFLICT upsert on daily_quotas.
// Mirrors chat repository.go MarkRead idiom: raw Exec, NOT clause.OnConflict.
func (r *PGRepository) IncrementQuota(ctx context.Context, userID uuid.UUID, day time.Time, isSuperlike bool) error {
	d := utcDay(day)
	superFlag := 0
	if isSuperlike {
		superFlag = 1
	}

	sql := `
INSERT INTO daily_quotas (user_id, day, swipes_used, superlikes_used)
VALUES (?, ?, 1, ?)
ON CONFLICT (user_id, day) DO UPDATE
  SET swipes_used = daily_quotas.swipes_used + 1,
      superlikes_used = daily_quotas.superlikes_used + ?`

	if err := r.db.WithContext(ctx).Exec(sql, userID, d, superFlag, superFlag).Error; err != nil {
		return fmt.Errorf("incrementing quota: %w", err)
	}
	return nil
}

// utcDay truncates t to the UTC calendar date (midnight UTC).
// Matches discovery's existing UTC window logic at internal/discovery/repository.go:80.
func utcDay(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

// ptr returns a pointer to s.
func ptr(s string) *string { return &s }

// ptrOrNil returns a pointer to s, or nil if s is empty.
func ptrOrNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
