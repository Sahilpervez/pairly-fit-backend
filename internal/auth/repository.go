package auth

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// ErrNotFound is returned when a user or token is not found.
var ErrNotFound = errors.New("not found")

// AuthRepository defines the data access interface for auth operations.
type AuthRepository interface {
	CreateUser(ctx context.Context, user *User) error
	FindUserByEmail(ctx context.Context, email string) (*User, error)
	FindUserByID(ctx context.Context, id uuid.UUID) (*User, error)
	FindUserByOAuth(ctx context.Context, provider, subject string) (*User, error)
	UpdateUser(ctx context.Context, user *User) error
	// TouchLastSeen updates only users.last_seen_at. Login used to mutate one
	// field on a User read moments earlier and Save() the whole row back, which
	// clobbers any concurrent change (an admin ban landing between the read and
	// the write, for instance) — GAPS #16.
	TouchLastSeen(ctx context.Context, userID uuid.UUID) error

	CreateRefreshToken(ctx context.Context, token *RefreshToken) error
	FindRefreshTokenByHash(ctx context.Context, hash string) (*RefreshToken, error)
	RevokeRefreshToken(ctx context.Context, id uuid.UUID, replacedBy *uuid.UUID) error
	RevokeAllUserTokens(ctx context.Context, userID uuid.UUID) error

	SetVerifiedGender(ctx context.Context, userID uuid.UUID, gender string) error

	FindUserByPhone(ctx context.Context, phone string) (*User, error)
	MarkEmailVerified(ctx context.Context, userID uuid.UUID) error
	SetPhoneVerified(ctx context.Context, userID uuid.UUID, phone string) error

	CreateEmailOTP(ctx context.Context, otp *EmailOTP) error
	FindActiveEmailOTP(ctx context.Context, userID uuid.UUID) (*EmailOTP, error)
	FindActiveEmailOTPByToken(ctx context.Context, tokenHash string) (*EmailOTP, error)
	IncrementEmailOTPAttempts(ctx context.Context, id uuid.UUID) error
	ConsumeEmailOTP(ctx context.Context, id uuid.UUID) error
	ConsumeAllUserEmailOTPs(ctx context.Context, userID uuid.UUID) error

	UpdateUserPhoneFields(ctx context.Context, userID uuid.UUID, e164, countryCode, national string) error

	// FindUserWithOnboarding returns the user and whether their profile has
	// onboarding_completed = true. Returns (user, false, nil) when no profile row exists.
	FindUserWithOnboarding(ctx context.Context, userID uuid.UUID) (*User, bool, error)
}

// PGRepository is the PostgreSQL implementation of AuthRepository using GORM.
type PGRepository struct {
	db *gorm.DB
}

// NewPGRepository creates a new PGRepository.
func NewPGRepository(db *gorm.DB) *PGRepository {
	return &PGRepository{db: db}
}

// Compile-time interface check.
var _ AuthRepository = (*PGRepository)(nil)

// CreateUser inserts a new user into the database.
func (r *PGRepository) CreateUser(ctx context.Context, user *User) error {
	if err := r.db.WithContext(ctx).Create(user).Error; err != nil {
		return fmt.Errorf("creating user: %w", err)
	}
	return nil
}

// FindUserByEmail looks up a user by email address.
func (r *PGRepository) FindUserByEmail(ctx context.Context, email string) (*User, error) {
	var user User
	if err := r.db.WithContext(ctx).
		Where("email = ? AND deleted_at IS NULL", email).
		First(&user).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("finding user by email: %w", err)
	}
	return &user, nil
}

// FindUserByID looks up a user by ID.
func (r *PGRepository) FindUserByID(ctx context.Context, id uuid.UUID) (*User, error) {
	var user User
	if err := r.db.WithContext(ctx).
		Where("id = ? AND deleted_at IS NULL", id).
		First(&user).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("finding user by id: %w", err)
	}
	return &user, nil
}

// FindUserByOAuth looks up a user by OAuth provider and subject.
func (r *PGRepository) FindUserByOAuth(ctx context.Context, provider, subject string) (*User, error) {
	var user User
	if err := r.db.WithContext(ctx).
		Where("oauth_provider = ? AND oauth_subject = ? AND deleted_at IS NULL", provider, subject).
		First(&user).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("finding user by oauth: %w", err)
	}
	return &user, nil
}

// UpdateUser updates an existing user.
func (r *PGRepository) UpdateUser(ctx context.Context, user *User) error {
	if err := r.db.WithContext(ctx).Save(user).Error; err != nil {
		return fmt.Errorf("updating user: %w", err)
	}
	return nil
}

// TouchLastSeen sets users.last_seen_at to NOW() for a single user, touching
// no other column.
func (r *PGRepository) TouchLastSeen(ctx context.Context, userID uuid.UUID) error {
	if err := r.db.WithContext(ctx).
		Model(&User{}).
		Where("id = ?", userID).
		Update("last_seen_at", gorm.Expr("NOW()")).Error; err != nil {
		return fmt.Errorf("touching last_seen_at: %w", err)
	}
	return nil
}

// CreateRefreshToken inserts a new refresh token record.
func (r *PGRepository) CreateRefreshToken(ctx context.Context, token *RefreshToken) error {
	if err := r.db.WithContext(ctx).Create(token).Error; err != nil {
		return fmt.Errorf("creating refresh token: %w", err)
	}
	return nil
}

// FindRefreshTokenByHash looks up a refresh token by its hash.
func (r *PGRepository) FindRefreshTokenByHash(ctx context.Context, hash string) (*RefreshToken, error) {
	var token RefreshToken
	if err := r.db.WithContext(ctx).
		Where("token_hash = ?", hash).
		First(&token).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("finding refresh token: %w", err)
	}
	return &token, nil
}

// RevokeRefreshToken marks a refresh token as revoked, optionally linking it to its replacement.
func (r *PGRepository) RevokeRefreshToken(ctx context.Context, id uuid.UUID, replacedBy *uuid.UUID) error {
	updates := map[string]any{
		"revoked_at": gorm.Expr("NOW()"),
	}
	if replacedBy != nil {
		updates["replaced_by"] = *replacedBy
	}
	if err := r.db.WithContext(ctx).
		Model(&RefreshToken{}).
		Where("id = ?", id).
		Updates(updates).Error; err != nil {
		return fmt.Errorf("revoking refresh token: %w", err)
	}
	return nil
}

// RevokeAllUserTokens marks all active refresh tokens for a user as revoked
// and purges their push tokens in the same transaction (C3). This is the
// "session compromised or force-revoked" signal — fired on refresh-token-
// reuse detection in Service.RefreshToken (service.go:189). Do NOT call this
// reap from RevokeRefreshToken: that fires on every normal token rotation
// and would unregister push on every refresh (docs/phase9-design.md
// §"Handoff to Quill" item 4).
//
// Raw SQL against push_tokens (not the notification.PushToken GORM model) —
// auth cannot import internal/notification (rule #1). Same precedent as
// user.PGRepository.DeleteAccount's raw DELETEs against tables it doesn't own.
func (r *PGRepository) RevokeAllUserTokens(ctx context.Context, userID uuid.UUID) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&RefreshToken{}).
			Where("user_id = ? AND revoked_at IS NULL", userID).
			Updates(map[string]any{"revoked_at": gorm.Expr("NOW()")}).Error; err != nil {
			return fmt.Errorf("revoking all user tokens: %w", err)
		}
		if err := tx.Exec(`DELETE FROM push_tokens WHERE user_id = ?`, userID).Error; err != nil {
			return fmt.Errorf("purging push tokens on forced revocation: %w", err)
		}
		return nil
	})
}

// SetVerifiedGender updates the user's verified gender and sets the verification timestamp.
func (r *PGRepository) SetVerifiedGender(ctx context.Context, userID uuid.UUID, gender string) error {
	now := gorm.Expr("NOW()")
	if err := r.db.WithContext(ctx).
		Model(&User{}).
		Where("id = ?", userID).
		Updates(map[string]any{
			"verified_gender":    gender,
			"gender_verified_at": now,
		}).Error; err != nil {
		return fmt.Errorf("setting verified gender: %w", err)
	}
	return nil
}

// FindUserByPhone looks up an active user by phone number.
func (r *PGRepository) FindUserByPhone(ctx context.Context, phone string) (*User, error) {
	var user User
	if err := r.db.WithContext(ctx).
		Where("phone = ? AND deleted_at IS NULL", phone).
		First(&user).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("finding user by phone: %w", err)
	}
	return &user, nil
}

// MarkEmailVerified sets is_email_verified = true for the given user.
func (r *PGRepository) MarkEmailVerified(ctx context.Context, userID uuid.UUID) error {
	if err := r.db.WithContext(ctx).
		Model(&User{}).
		Where("id = ?", userID).
		Updates(map[string]any{"is_email_verified": true}).Error; err != nil {
		return fmt.Errorf("marking email verified: %w", err)
	}
	return nil
}

// SetPhoneVerified stores the phone number and marks it verified.
func (r *PGRepository) SetPhoneVerified(ctx context.Context, userID uuid.UUID, phone string) error {
	if err := r.db.WithContext(ctx).
		Model(&User{}).
		Where("id = ?", userID).
		Updates(map[string]any{
			"phone":             phone,
			"phone_verified":    true,
			"phone_verified_at": gorm.Expr("NOW()"),
		}).Error; err != nil {
		return fmt.Errorf("setting phone verified: %w", err)
	}
	return nil
}

// CreateEmailOTP inserts a new email OTP record.
func (r *PGRepository) CreateEmailOTP(ctx context.Context, otp *EmailOTP) error {
	if err := r.db.WithContext(ctx).Create(otp).Error; err != nil {
		return fmt.Errorf("creating email otp: %w", err)
	}
	return nil
}

// FindActiveEmailOTP returns the latest unconsumed OTP for the given user.
// Expiry and attempt-limit checks are the service's responsibility.
func (r *PGRepository) FindActiveEmailOTP(ctx context.Context, userID uuid.UUID) (*EmailOTP, error) {
	var otp EmailOTP
	if err := r.db.WithContext(ctx).
		Where("user_id = ? AND consumed_at IS NULL", userID).
		Order("created_at DESC").
		First(&otp).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("finding active email otp: %w", err)
	}
	return &otp, nil
}

// IncrementEmailOTPAttempts increments the attempts counter atomically.
func (r *PGRepository) IncrementEmailOTPAttempts(ctx context.Context, id uuid.UUID) error {
	if err := r.db.WithContext(ctx).
		Model(&EmailOTP{}).
		Where("id = ?", id).
		UpdateColumn("attempts", gorm.Expr("attempts + 1")).Error; err != nil {
		return fmt.Errorf("incrementing email otp attempts: %w", err)
	}
	return nil
}

// ConsumeEmailOTP marks a single OTP as consumed.
func (r *PGRepository) ConsumeEmailOTP(ctx context.Context, id uuid.UUID) error {
	if err := r.db.WithContext(ctx).
		Model(&EmailOTP{}).
		Where("id = ?", id).
		Updates(map[string]any{"consumed_at": gorm.Expr("NOW()")}).Error; err != nil {
		return fmt.Errorf("consuming email otp: %w", err)
	}
	return nil
}

// ConsumeAllUserEmailOTPs marks all unconsumed OTPs for a user as consumed.
func (r *PGRepository) ConsumeAllUserEmailOTPs(ctx context.Context, userID uuid.UUID) error {
	if err := r.db.WithContext(ctx).
		Model(&EmailOTP{}).
		Where("user_id = ? AND consumed_at IS NULL", userID).
		Updates(map[string]any{"consumed_at": gorm.Expr("NOW()")}).Error; err != nil {
		return fmt.Errorf("consuming all user email otps: %w", err)
	}
	return nil
}

// FindActiveEmailOTPByToken returns the active (unconsumed) OTP whose
// verify_token_hash matches the given hash.
func (r *PGRepository) FindActiveEmailOTPByToken(ctx context.Context, tokenHash string) (*EmailOTP, error) {
	var otp EmailOTP
	if err := r.db.WithContext(ctx).
		Where("verify_token_hash = ? AND consumed_at IS NULL", tokenHash).
		Order("created_at DESC").
		First(&otp).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("finding otp by token: %w", err)
	}
	return &otp, nil
}

// UpdateUserPhoneFields writes phone, phone_country_code, and phone_national atomically.
func (r *PGRepository) UpdateUserPhoneFields(ctx context.Context, userID uuid.UUID, e164, countryCode, national string) error {
	if err := r.db.WithContext(ctx).
		Model(&User{}).
		Where("id = ?", userID).
		Updates(map[string]any{
			"phone":              e164,
			"phone_country_code": countryCode,
			"phone_national":     national,
			"phone_verified":     true,
			"phone_verified_at":  gorm.Expr("NOW()"),
		}).Error; err != nil {
		return fmt.Errorf("updating phone fields: %w", err)
	}
	return nil
}

// FindUserWithOnboarding returns the user and whether their profile has
// onboarding_completed = true. Returns (user, false, nil) when no profile row exists.
func (r *PGRepository) FindUserWithOnboarding(ctx context.Context, userID uuid.UUID) (*User, bool, error) {
	type result struct {
		User
		OnboardingCompleted bool `gorm:"column:onboarding_completed"`
	}
	var row result
	if err := r.db.WithContext(ctx).
		Raw(`SELECT u.*, COALESCE(p.onboarding_completed, false) AS onboarding_completed
             FROM users u
             LEFT JOIN profiles p ON p.user_id = u.id
             WHERE u.id = ? AND u.deleted_at IS NULL
             LIMIT 1`, userID).
		Scan(&row).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, false, ErrNotFound
		}
		return nil, false, fmt.Errorf("finding user with onboarding: %w", err)
	}
	if row.ID == uuid.Nil {
		return nil, false, ErrNotFound
	}
	return &row.User, row.OnboardingCompleted, nil
}
