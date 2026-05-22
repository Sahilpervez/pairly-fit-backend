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

	CreateRefreshToken(ctx context.Context, token *RefreshToken) error
	FindRefreshTokenByHash(ctx context.Context, hash string) (*RefreshToken, error)
	RevokeRefreshToken(ctx context.Context, id uuid.UUID, replacedBy *uuid.UUID) error
	RevokeAllUserTokens(ctx context.Context, userID uuid.UUID) error

	SetVerifiedGender(ctx context.Context, userID uuid.UUID, gender string) error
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

// RevokeAllUserTokens marks all active refresh tokens for a user as revoked.
func (r *PGRepository) RevokeAllUserTokens(ctx context.Context, userID uuid.UUID) error {
	if err := r.db.WithContext(ctx).
		Model(&RefreshToken{}).
		Where("user_id = ? AND revoked_at IS NULL", userID).
		Updates(map[string]any{"revoked_at": gorm.Expr("NOW()")}).Error; err != nil {
		return fmt.Errorf("revoking all user tokens: %w", err)
	}
	return nil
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
