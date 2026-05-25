package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/domain"
)

// generateOTPCode returns an n-digit numeric code using crypto/rand.
func generateOTPCode(n int) (string, error) {
	const digits = "0123456789"
	b := make([]byte, n)
	for i := range b {
		idx, err := rand.Int(rand.Reader, big.NewInt(int64(len(digits))))
		if err != nil {
			return "", err
		}
		b[i] = digits[idx.Int64()]
	}
	return string(b), nil
}

// RequestEmailOTP generates a new OTP and sends it to the user's email.
// Returns nil for unknown emails (anti-enumeration) and for already-verified users.
func (s *Service) RequestEmailOTP(ctx context.Context, email string) error {
	email = NormalizeEmail(email)

	user, err := s.repo.FindUserByEmail(ctx, email)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil // anti-enumeration: do not reveal whether the email exists
		}
		return fmt.Errorf("finding user by email: %w", err)
	}

	if user.IsEmailVerified {
		return nil // no-op: already verified
	}

	if err := s.repo.ConsumeAllUserEmailOTPs(ctx, user.ID); err != nil {
		return fmt.Errorf("invalidating prior otps: %w", err)
	}

	code, err := generateOTPCode(s.cfg.OTP.Length)
	if err != nil {
		return fmt.Errorf("generating otp code: %w", err)
	}

	otp := &EmailOTP{
		ID:        uuid.New(),
		UserID:    user.ID,
		CodeHash:  sha256Hash(code),
		ExpiresAt: time.Now().Add(s.cfg.OTP.TTL),
		Attempts:  0,
	}
	if err := s.repo.CreateEmailOTP(ctx, otp); err != nil {
		return fmt.Errorf("storing email otp: %w", err)
	}

	to := email
	if user.Email != nil {
		to = *user.Email
	}
	if err := s.emailer.SendOTP(ctx, to, code); err != nil {
		return fmt.Errorf("sending otp email: %w", err)
	}

	return nil
}

// VerifyEmailOTP validates the submitted code against the active OTP.
// On success it marks the user's email as verified and issues tokens.
func (s *Service) VerifyEmailOTP(ctx context.Context, email, code string) (*AuthResponse, error) {
	email = NormalizeEmail(email)

	user, err := s.repo.FindUserByEmail(ctx, email)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrBadRequest
		}
		return nil, fmt.Errorf("finding user by email: %w", err)
	}

	otp, err := s.repo.FindActiveEmailOTP(ctx, user.ID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrBadRequest
		}
		return nil, fmt.Errorf("finding active otp: %w", err)
	}

	if otp.ExpiresAt.Before(time.Now()) {
		return nil, ErrBadRequest
	}

	if otp.Attempts >= s.cfg.OTP.MaxAttempts {
		return nil, ErrBadRequest
	}

	if subtle.ConstantTimeCompare([]byte(sha256Hash(code)), []byte(otp.CodeHash)) != 1 {
		if err := s.repo.IncrementEmailOTPAttempts(ctx, otp.ID); err != nil {
			return nil, fmt.Errorf("incrementing otp attempts: %w", err)
		}
		return nil, ErrBadRequest
	}

	if err := s.repo.ConsumeEmailOTP(ctx, otp.ID); err != nil {
		return nil, fmt.Errorf("consuming otp: %w", err)
	}
	if err := s.repo.MarkEmailVerified(ctx, user.ID); err != nil {
		return nil, fmt.Errorf("marking email verified: %w", err)
	}

	user.IsEmailVerified = true
	return s.issueTokens(ctx, user)
}

// PhoneFirebaseLogin verifies a Firebase phone ID token and issues tokens,
// creating a phone-only account if this is the first login.
func (s *Service) PhoneFirebaseLogin(ctx context.Context, idToken string) (*AuthResponse, error) {
	claims, err := s.fbVerif.Verify(ctx, idToken)
	if err != nil {
		return nil, ErrUnauthorized
	}

	if claims.Phone == "" {
		return nil, ErrBadRequest
	}

	user, err := s.repo.FindUserByPhone(ctx, claims.Phone)
	if err != nil {
		if !errors.Is(err, ErrNotFound) {
			return nil, fmt.Errorf("finding user by phone: %w", err)
		}

		// First login for this phone number: create a phone-only account.
		now := time.Now()
		phone := claims.Phone
		user = &User{
			ID:              uuid.New(),
			Email:           nil, // phone-only: NULL email (requires migration 000012)
			Phone:           &phone,
			PhoneVerified:   true,
			PhoneVerifiedAt: &now,
			Role:            string(domain.RoleUser),
			VerifiedGender:  string(domain.GenderUnverified),
		}
		if err := s.repo.CreateUser(ctx, user); err != nil {
			return nil, fmt.Errorf("creating phone user: %w", err)
		}
	}

	return s.issueTokens(ctx, user)
}
