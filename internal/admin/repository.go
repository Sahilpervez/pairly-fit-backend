package admin

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

type PGRepository struct {
	db *gorm.DB
}

func NewPGRepository(db *gorm.DB) *PGRepository {
	return &PGRepository{db: db}
}

type UserListItemRow struct {
	ID             uuid.UUID
	Email          string
	DisplayName    *string
	Role           string
	VerifiedGender string
	IsBanned       bool
	CreatedAt      time.Time
}

func (r *PGRepository) ListUsers(ctx context.Context, q string, limit, offset int) ([]UserListItem, int64, error) {
	var total int64
	if err := r.db.WithContext(ctx).
		Model(&User{}).
		Where("deleted_at IS NULL").
		Count(&total).Error; err != nil {
		return nil, 0, fmt.Errorf("counting users: %w", err)
	}

	var rows []UserListItemRow
	query := r.db.WithContext(ctx).
		Table("users").
		Select("users.id, users.email, profiles.display_name, users.role, users.verified_gender, users.is_banned, users.created_at").
		Joins("LEFT JOIN profiles ON profiles.user_id = users.id").
		Where("users.deleted_at IS NULL").
		Order("users.created_at DESC").
		Limit(limit).
		Offset(offset)

	if q != "" {
		query = query.Where("users.email ILIKE ?", "%"+q+"%")
	}

	if err := query.Scan(&rows).Error; err != nil {
		return nil, 0, fmt.Errorf("listing users: %w", err)
	}

	users := make([]UserListItem, len(rows))
	for i, row := range rows {
		var dn string
		if row.DisplayName != nil {
			dn = *row.DisplayName
		}
		users[i] = UserListItem{
			ID:             row.ID,
			Email:          row.Email,
			DisplayName:    dn,
			Role:           row.Role,
			VerifiedGender: row.VerifiedGender,
			IsBanned:       row.IsBanned,
			CreatedAt:      row.CreatedAt.Format("2006-01-02T15:04:05Z"),
		}
	}

	return users, total, nil
}

func (r *PGRepository) BanUser(ctx context.Context, userID uuid.UUID) error {
	res := r.db.WithContext(ctx).
		Model(&User{}).
		Where("id = ?", userID).
		Update("is_banned", true)
	if res.Error != nil {
		return fmt.Errorf("banning user: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

func (r *PGRepository) UnbanUser(ctx context.Context, userID uuid.UUID) error {
	res := r.db.WithContext(ctx).
		Model(&User{}).
		Where("id = ?", userID).
		Update("is_banned", false)
	if res.Error != nil {
		return fmt.Errorf("unbanning user: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteUser soft-deletes the target user, writes an audit log, and enqueues
// the outbox event — all in one transaction. Idempotent: re-deleting an
// already-deleted user is a no-op that still produces an audit entry.
func (r *PGRepository) DeleteUser(
	ctx context.Context,
	adminID, targetID uuid.UUID,
	reason string,
	enqueuer OutboxEnqueuer,
) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 1. Soft-delete + null unique-constrained columns so the email/phone
		//    can be reclaimed by future signups. The migration 000012
		//    partial unique indexes are scoped WHERE deleted_at IS NULL so
		//    the null-out also frees the slot pre-emptively.
		if err := tx.Exec(`
            UPDATE users
            SET deleted_at = NOW(),
                email      = NULL,
                phone      = NULL
            WHERE id = ? AND deleted_at IS NULL
        `, targetID).Error; err != nil {
			return fmt.Errorf("soft-deleting user (admin): %w", err)
		}

		// 2. Purge personal-data child rows (A3) — duplicated from
		// user.PGRepository.DeleteAccount; admin-initiated deletion gets the
		// same data-retention treatment as self-serve deletion. See
		// docs/phase9-a-spec.md §2 D3 for why this isn't shared code (rule #1).
		if err := tx.Exec(`DELETE FROM photos WHERE user_id = ?`, targetID).Error; err != nil {
			return fmt.Errorf("purging photos (admin): %w", err)
		}
		if err := tx.Exec(`DELETE FROM user_interests WHERE user_id = ?`, targetID).Error; err != nil {
			return fmt.Errorf("purging user_interests (admin): %w", err)
		}
		if err := tx.Exec(`DELETE FROM workout_timings WHERE user_id = ?`, targetID).Error; err != nil {
			return fmt.Errorf("purging workout_timings (admin): %w", err)
		}
		if err := tx.Exec(`DELETE FROM push_tokens WHERE user_id = ?`, targetID).Error; err != nil {
			return fmt.Errorf("purging push_tokens (admin): %w", err)
		}
		if err := tx.Exec(`DELETE FROM profiles WHERE user_id = ?`, targetID).Error; err != nil {
			return fmt.Errorf("purging profiles (admin): %w", err)
		}

		// 3. Revoke active refresh tokens.
		if err := tx.Exec(`
            UPDATE refresh_tokens
            SET revoked_at = NOW()
            WHERE user_id = ? AND revoked_at IS NULL
        `, targetID).Error; err != nil {
			return fmt.Errorf("revoking refresh tokens (admin delete): %w", err)
		}

		// 4. Audit log — uses the existing audit_logs table from migration 000011.
		if err := tx.Exec(`
            INSERT INTO audit_logs (actor_id, action, target_type, target_id, meta)
            VALUES (?, 'admin.delete_user', 'user', ?, jsonb_build_object('reason', ?::text))
        `, adminID, targetID, reason).Error; err != nil {
			return fmt.Errorf("writing audit log: %w", err)
		}

		// 5. Outbox event (stub in B1; B2 wires the real dispatcher).
		// Pass tx so the INSERT into supabase_outbox is atomic with this txn.
		if err := enqueuer.Enqueue(ctx, tx, "user.delete", targetID, map[string]any{
			"user_id": targetID,
		}); err != nil {
			return fmt.Errorf("enqueueing user.delete (admin): %w", err)
		}

		return nil
	})
}

func (r *PGRepository) ListReports(ctx context.Context, status string, limit, offset int) ([]ReportListItem, int64, error) {
	var total int64
	if err := r.db.WithContext(ctx).
		Model(&Report{}).
		Count(&total).Error; err != nil {
		return nil, 0, fmt.Errorf("counting reports: %w", err)
	}

	var rows []ReportRow
	query := r.db.WithContext(ctx).
		Table("reports").
		Order("created_at DESC").
		Limit(limit).
		Offset(offset)

	if status != "" {
		query = query.Where("status = ?", status)
	}

	if err := query.Scan(&rows).Error; err != nil {
		return nil, 0, fmt.Errorf("listing reports: %w", err)
	}

	reports := make([]ReportListItem, len(rows))
	for i, rep := range rows {
		reports[i] = ReportListItem{
			ID:           rep.ID,
			ReporterID:   rep.ReporterID,
			TargetUserID: rep.TargetUserID,
			Reason:       rep.Reason,
			Details:      rep.Details,
			Status:       rep.Status,
			CreatedAt:    rep.CreatedAt.Format("2006-01-02T15:04:05Z"),
		}
	}

	return reports, total, nil
}

func (r *PGRepository) ResolveReport(ctx context.Context, reportID uuid.UUID, status string) error {
	res := r.db.WithContext(ctx).
		Model(&Report{}).
		Where("id = ?", reportID).
		Update("status", status)
	if res.Error != nil {
		return fmt.Errorf("resolving report: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		return ErrNotFound
	}
	return nil
}

type User struct {
	ID        uuid.UUID `gorm:"type:uuid;primary_key"`
	Email     string    `gorm:"uniqueIndex;not null"`
	Role      string    `gorm:"not null;default:'user'"`
	IsBanned  bool      `gorm:"not null;default:false"`
	DeletedAt *time.Time
}

func (User) TableName() string { return "users" }

type ReportRow struct {
	ID           uuid.UUID
	ReporterID   uuid.UUID
	TargetUserID uuid.UUID
	Reason       string
	Details      *string
	Status       string
	CreatedAt    time.Time
}

type Report struct {
	ID           uuid.UUID `gorm:"type:uuid;primary_key"`
	ReporterID   uuid.UUID `gorm:"column:reporter_id;not null"`
	TargetUserID uuid.UUID `gorm:"column:target_user_id;not null"`
	Reason       string    `gorm:"not null"`
	Details      *string   `gorm:"column:details"`
	Status       string    `gorm:"not null;default:'open'"`
	CreatedAt    time.Time `gorm:"not null;default:now()"`
}

func (Report) TableName() string { return "reports" }