package auth

import (
	"time"

	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/domain"
)

// SignUpRequest is the payload for user registration.
type SignUpRequest struct {
	Email    string `json:"email" validate:"required,email"`
	Password string `json:"password" validate:"required,min=8"`
}

// LoginRequest is the payload for user login.
type LoginRequest struct {
	Email    string `json:"email" validate:"required,email"`
	Password string `json:"password" validate:"required"`
}

// OAuthRequest is the payload for OAuth-based login.
type OAuthRequest struct {
	IDToken string `json:"id_token" validate:"required"`
	Name    string `json:"name,omitempty"`
}

// FaceScanRequest is the payload for face scan verification.
type FaceScanRequest struct {
	Provider string `json:"provider" validate:"required"`
	Proof    string `json:"proof" validate:"required"`
}

// RefreshRequest is the payload for refreshing access tokens.
type RefreshRequest struct {
	RefreshToken string `json:"refresh_token" validate:"required"`
}

// AuthResponse is returned after successful authentication.
type AuthResponse struct {
	AccessToken            string        `json:"access_token"`
	RefreshToken           string        `json:"refresh_token"`
	ExpiresIn              int64         `json:"expires_in"`
	SupabaseToken          string        `json:"supabase_token"`            // empty on soft-fail
	SupabaseTokenExpiresIn int64         `json:"supabase_token_expires_in"` // 0 on soft-fail
	User                   *UserResponse `json:"user"`
}

// SupabaseTokenResponse is returned by POST /auth/supabase-token.
type SupabaseTokenResponse struct {
	SupabaseToken          string `json:"supabase_token"`
	SupabaseTokenExpiresIn int64  `json:"supabase_token_expires_in"`
}

// UserResponse is the public view of a user.
type UserResponse struct {
	ID             uuid.UUID `json:"id"`
	Email          string    `json:"email"`
	Role           string    `json:"role"`
	VerifiedGender string    `json:"verified_gender"`
	IsPremium      bool      `json:"is_premium"`
	CreatedAt      time.Time `json:"created_at"`
}

// TokenClaims are the JWT claims embedded in access tokens.
type TokenClaims struct {
	Sub  string `json:"sub"`
	Role string `json:"role"`
	GV   bool   `json:"gv"`
	Tier string `json:"tier"`
	JTI  string `json:"jti"`
}

// OAuthClaims are extracted from OAuth provider tokens.
type OAuthClaims struct {
	Subject string
	Email   string
	Name    string
}

// User maps to the users table.
type User struct {
	ID               uuid.UUID  `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
	Email            *string    `gorm:"column:email"`
	Phone            *string    `gorm:"column:phone"`
	PhoneVerified    bool       `gorm:"column:phone_verified;not null;default:false"`
	PhoneVerifiedAt  *time.Time `gorm:"column:phone_verified_at"`
	PasswordHash     *string    `gorm:"column:password_hash"`
	OAuthProvider    *string    `gorm:"column:oauth_provider"`
	OAuthSubject     *string    `gorm:"column:oauth_subject"`
	VerifiedGender   string     `gorm:"column:verified_gender;not null;default:'unverified'"`
	GenderVerifiedAt *time.Time `gorm:"column:gender_verified_at"`
	Role             string     `gorm:"not null;default:'user'"`
	IsEmailVerified  bool       `gorm:"column:is_email_verified;not null;default:false"`
	IsBanned         bool       `gorm:"column:is_banned;not null;default:false"`
	LastSeenAt       *time.Time `gorm:"column:last_seen_at"`
	CreatedAt        time.Time  `gorm:"not null;default:now()"`
	UpdatedAt        time.Time  `gorm:"not null;default:now()"`
	DeletedAt        *time.Time `gorm:"index"`
}

func (u *User) ToResponse() *UserResponse {
	email := ""
	if u.Email != nil {
		email = *u.Email
	}
	return &UserResponse{
		ID:             u.ID,
		Email:          email,
		Role:           u.Role,
		VerifiedGender: u.VerifiedGender,
		IsPremium:      u.Role == string(domain.RoleAdmin) || u.Role == string(domain.RoleCoach) || u.Role == string(domain.RoleNutritionist),
		CreatedAt:      u.CreatedAt,
	}
}

// EmailOTP maps to the email_otps table.
type EmailOTP struct {
	ID         uuid.UUID  `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
	UserID     uuid.UUID  `gorm:"column:user_id;not null"`
	CodeHash   string     `gorm:"column:code_hash;not null"`
	ExpiresAt  time.Time  `gorm:"column:expires_at;not null"`
	ConsumedAt *time.Time `gorm:"column:consumed_at"`
	Attempts   int        `gorm:"column:attempts;not null;default:0"`
	CreatedAt  time.Time  `gorm:"column:created_at;not null;default:now()"`
}

// TableName returns the explicit table name for GORM.
func (EmailOTP) TableName() string { return "email_otps" }

// RequestEmailOTPRequest is the payload for requesting an email OTP.
type RequestEmailOTPRequest struct {
	Email string `json:"email" validate:"required,email"`
}

// VerifyEmailOTPRequest is the payload for verifying an email OTP.
type VerifyEmailOTPRequest struct {
	Email string `json:"email" validate:"required,email"`
	Code  string `json:"code"  validate:"required"`
}

// PhoneFirebaseRequest is the payload for phone login via Firebase.
type PhoneFirebaseRequest struct {
	IDToken string `json:"id_token" validate:"required"`
}

// RefreshToken maps to the refresh_tokens table.
type RefreshToken struct {
	ID         uuid.UUID  `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
	UserID     uuid.UUID  `gorm:"column:user_id;not null"`
	TokenHash  string    `gorm:"column:token_hash;uniqueIndex;not null"`
	ExpiresAt  time.Time `gorm:"column:expires_at;not null"`
	RevokedAt  *time.Time `gorm:"column:revoked_at"`
	ReplacedBy *uuid.UUID `gorm:"column:replaced_by"`
	UserAgent  *string    `gorm:"column:user_agent"`
	IP         *string    `gorm:"column:ip"`
	CreatedAt  time.Time `gorm:"not null;default:now()"`
}
