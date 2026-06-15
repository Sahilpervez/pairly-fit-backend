package auth

import (
	"time"

	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/domain"
	"github.com/pairly/fit-backend/internal/platform/httpx"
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
	AuthMode               string        `json:"auth_mode"`                 // "signup" | "signin"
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
	ID                  uuid.UUID `json:"id"`
	Role                string    `json:"role"`
	VerifiedGender      string    `json:"verified_gender"`
	IsPremium           bool      `json:"is_premium"`
	CreatedAt           time.Time `json:"created_at"`
	OnboardingCompleted bool      `json:"onboarding_completed"` // from profiles JOIN
	Email               *string   `json:"email"`                // null for phone-only accounts
	Phone               *string   `json:"phone"`                // null for email-only accounts
	CountryCode         *string   `json:"country_code"`         // null for email-only accounts
	PhoneNumber         *string   `json:"phone_number"`         // null for email-only accounts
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
	PhoneCountryCode *string    `gorm:"column:phone_country_code"` // e.g. "+1"
	PhoneNational    *string    `gorm:"column:phone_national"`     // e.g. "4155552671"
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

// ToResponse converts the User to a UserResponse.
// onboardingDone must be supplied by the caller (from the profiles LEFT JOIN).
func (u *User) ToResponse(onboardingDone bool) *UserResponse {
	return &UserResponse{
		ID:                  u.ID,
		Role:                u.Role,
		VerifiedGender:      u.VerifiedGender,
		IsPremium:           u.Role == string(domain.RoleAdmin) || u.Role == string(domain.RoleCoach) || u.Role == string(domain.RoleNutritionist),
		CreatedAt:           u.CreatedAt,
		OnboardingCompleted: onboardingDone,
		Email:               u.Email,
		Phone:               u.Phone,
		CountryCode:         u.PhoneCountryCode,
		PhoneNumber:         u.PhoneNational,
	}
}

// EmailOTP maps to the email_otps table.
type EmailOTP struct {
	ID              uuid.UUID  `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
	UserID          uuid.UUID  `gorm:"column:user_id;not null"`
	CodeHash        string     `gorm:"column:code_hash;not null"`
	VerifyTokenHash string     `gorm:"column:verify_token_hash;not null;default:''"`
	ExpiresAt       time.Time  `gorm:"column:expires_at;not null"`
	ConsumedAt      *time.Time `gorm:"column:consumed_at"`
	Attempts        int        `gorm:"column:attempts;not null;default:0"`
	CreatedAt       time.Time  `gorm:"column:created_at;not null;default:now()"`
}

// TableName returns the explicit table name for GORM.
func (EmailOTP) TableName() string { return "email_otps" }

// SignUpResponse is returned by POST /auth/signup (no app tokens yet).
type SignUpResponse struct {
	VerificationToken string `json:"verification_token"`
	ExpiresIn         int    `json:"expires_in"` // seconds (same as OTP TTL)
	Email             string `json:"email"`
}

// VerifyEmailRequest is the payload for POST /auth/email/verify.
type VerifyEmailRequest struct {
	VerificationToken string `json:"verification_token" validate:"required"`
	Code              string `json:"code"               validate:"required"`
}

// ResendOTPRequest is the payload for POST /auth/email/otp/resend.
type ResendOTPRequest struct {
	VerificationToken string `json:"verification_token" validate:"required"`
}

// PhoneFirebaseRequest is the payload for phone login via Firebase.
type PhoneFirebaseRequest struct {
	IDToken     string `json:"id_token"     validate:"required"`
	CountryCode string `json:"country_code" validate:"required"` // e.g. "+1"
	PhoneNumber string `json:"phone_number" validate:"required"` // e.g. "4155552671"
}

// UnverifiedLoginData is the data payload in a 403 unverified-login response.
type UnverifiedLoginData struct {
	VerificationToken string `json:"verification_token"`
	ExpiresIn         int    `json:"expires_in"`
}

// unverifiedEnvelope is the combined error+data shape for the 403 unverified-login response.
// httpx only provides pure error or pure data envelopes; this bridges the gap.
type unverifiedEnvelope struct {
	Error httpx.AppError       `json:"error"`
	Data  *UnverifiedLoginData `json:"data"`
}

// RefreshToken maps to the refresh_tokens table.
type RefreshToken struct {
	ID         uuid.UUID  `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
	UserID     uuid.UUID  `gorm:"column:user_id;not null"`
	TokenHash  string     `gorm:"column:token_hash;uniqueIndex;not null"`
	ExpiresAt  time.Time  `gorm:"column:expires_at;not null"`
	RevokedAt  *time.Time `gorm:"column:revoked_at"`
	ReplacedBy *uuid.UUID `gorm:"column:replaced_by"`
	UserAgent  *string    `gorm:"column:user_agent"`
	IP         *string    `gorm:"column:ip"`
	CreatedAt  time.Time  `gorm:"not null;default:now()"`
}
