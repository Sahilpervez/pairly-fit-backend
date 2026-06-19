package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"strings"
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

// issueOTPAndToken consumes all existing active OTPs for the user,
// generates a new code + verify_token, stores the OTP row,
// fires sendOTPEmail in a goroutine (soft-fail), and returns the raw verify_token.
func (s *Service) issueOTPAndToken(ctx context.Context, user *User) (verifyToken string, expiresIn int, err error) {
	// Per-email OTP rate limit (Valkey distributed, fail-open on Valkey-down).
	if s.cache != nil && user.Email != nil {
		key := "pf:rl:otp:email:" + sha256Prefix(*user.Email)
		allowed, ok, _ := s.cache.RateLimitAllow(ctx, key,
			s.cfg.RateLimit.OTPEmailLimit,
			s.cfg.RateLimit.OTPEmailWindow,
		)
		if ok && !allowed {
			return "", 0, ErrTooManyRequests
		}
		// ok=false (Valkey down) → proceed without per-email limit;
		// the existing per-OTP MaxAttempts guard remains active.
	}

	if err := s.repo.ConsumeAllUserEmailOTPs(ctx, user.ID); err != nil {
		return "", 0, fmt.Errorf("invalidating prior otps: %w", err)
	}

	code, err := generateOTPCode(s.cfg.OTP.Length)
	if err != nil {
		return "", 0, fmt.Errorf("generating otp code: %w", err)
	}

	// Generate 32 random bytes, encode as base64url (no padding).
	rawToken := make([]byte, 32)
	if _, err := rand.Read(rawToken); err != nil {
		return "", 0, fmt.Errorf("generating verify token: %w", err)
	}
	verifyToken = base64.RawURLEncoding.EncodeToString(rawToken)
	verifyTokenHash := sha256Hash(verifyToken)

	otp := &EmailOTP{
		ID:              uuid.New(),
		UserID:          user.ID,
		CodeHash:        sha256Hash(code),
		VerifyTokenHash: verifyTokenHash,
		ExpiresAt:       time.Now().Add(s.cfg.OTP.TTL),
		Attempts:        0,
	}
	if err := s.repo.CreateEmailOTP(ctx, otp); err != nil {
		return "", 0, fmt.Errorf("storing email otp: %w", err)
	}

	// Fire OTP email asynchronously — use context.Background() so the goroutine
	// outlives the request context. Soft-fail: a send error is logged but does not
	// block signup/login.
	if user.Email != nil {
		to := *user.Email
		uid := user.ID
		go func() {
			if sendErr := s.emailer.SendOTP(context.Background(), to, code); sendErr != nil {
				// Soft-fail: caller already got the verification token and can
				// tap "Resend". Log so a misconfigured/broken SMTP is visible.
				slog.WarnContext(context.Background(), "otp email send failed (soft-fail)",
					"user_id", uid, "error", sendErr)
			}
		}()
	}

	return verifyToken, int(s.cfg.OTP.TTL.Seconds()), nil
}

// VerifyEmail exchanges a verification token + OTP code for full auth tokens.
// Marks the account as email-verified on success.
func (s *Service) VerifyEmail(ctx context.Context, req VerifyEmailRequest) (*AuthResponse, error) {
	tokenHash := sha256Hash(req.VerificationToken)

	otp, err := s.repo.FindActiveEmailOTPByToken(ctx, tokenHash)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrBadRequest
		}
		return nil, fmt.Errorf("finding otp by token: %w", err)
	}

	if otp.ExpiresAt.Before(time.Now()) {
		return nil, ErrBadRequest
	}

	if otp.Attempts >= s.cfg.OTP.MaxAttempts {
		return nil, ErrBadRequest
	}

	if subtle.ConstantTimeCompare([]byte(sha256Hash(req.Code)), []byte(otp.CodeHash)) != 1 {
		if err := s.repo.IncrementEmailOTPAttempts(ctx, otp.ID); err != nil {
			return nil, fmt.Errorf("incrementing otp attempts: %w", err)
		}
		return nil, ErrBadRequest
	}

	if err := s.repo.ConsumeEmailOTP(ctx, otp.ID); err != nil {
		return nil, fmt.Errorf("consuming otp: %w", err)
	}
	if err := s.repo.MarkEmailVerified(ctx, otp.UserID); err != nil {
		return nil, fmt.Errorf("marking email verified: %w", err)
	}

	user, _, err := s.repo.FindUserWithOnboarding(ctx, otp.UserID)
	if err != nil {
		return nil, fmt.Errorf("finding user: %w", err)
	}
	user.IsEmailVerified = true

	return s.issueTokens(ctx, user, "signup")
}

// ResendOTP rotates the OTP and verification token for an unverified user.
// Subject to OTP_RESEND_COOLDOWN.
func (s *Service) ResendOTP(ctx context.Context, req ResendOTPRequest) (*SignUpResponse, error) {
	tokenHash := sha256Hash(req.VerificationToken)

	otp, err := s.repo.FindActiveEmailOTPByToken(ctx, tokenHash)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrBadRequest // stale or unknown token
		}
		return nil, fmt.Errorf("finding otp by token: %w", err)
	}

	// Enforce cooldown since the last send.
	if time.Since(otp.CreatedAt) < s.cfg.OTP.ResendCooldown {
		return nil, ErrTooManyRequests
	}

	user, err := s.repo.FindUserByID(ctx, otp.UserID)
	if err != nil {
		return nil, fmt.Errorf("finding user: %w", err)
	}

	newToken, expiresIn, err := s.issueOTPAndToken(ctx, user)
	if err != nil {
		return nil, fmt.Errorf("issuing new otp: %w", err)
	}

	emailOut := ""
	if user.Email != nil {
		emailOut = *user.Email
	}
	return &SignUpResponse{
		VerificationToken: newToken,
		ExpiresIn:         expiresIn,
		Email:             emailOut,
	}, nil
}

// PhoneFirebaseLogin verifies a Firebase phone ID token and issues tokens,
// creating a phone-only account if this is the first login.
func (s *Service) PhoneFirebaseLogin(ctx context.Context, req PhoneFirebaseRequest) (*AuthResponse, error) {
	claims, err := s.fbVerif.Verify(ctx, req.IDToken)
	if err != nil {
		return nil, ErrUnauthorized
	}

	if claims.Phone == "" {
		return nil, ErrBadRequest
	}

	// Assert that the client-supplied parts compose the Firebase-verified E.164.
	composed := strings.TrimSpace(req.CountryCode) + strings.TrimSpace(req.PhoneNumber)
	if composed != claims.Phone {
		return nil, ErrBadRequest
	}

	authMode := "signin"
	user, err := s.repo.FindUserByPhone(ctx, claims.Phone)
	if err != nil {
		if !errors.Is(err, ErrNotFound) {
			return nil, fmt.Errorf("finding user by phone: %w", err)
		}

		// First login for this phone number: create a phone-only account.
		authMode = "signup"
		now := time.Now()
		phone := claims.Phone
		cc := strings.TrimSpace(req.CountryCode)
		pn := strings.TrimSpace(req.PhoneNumber)
		user = &User{
			ID:               uuid.New(),
			Email:            nil,
			Phone:            &phone,
			PhoneVerified:    true,
			PhoneVerifiedAt:  &now,
			PhoneCountryCode: &cc,
			PhoneNational:    &pn,
			Role:             string(domain.RoleUser),
			VerifiedGender:   string(domain.GenderUnverified),
		}
		if err := s.repo.CreateUser(ctx, user); err != nil {
			return nil, fmt.Errorf("creating phone user: %w", err)
		}
	} else {
		// Existing user — update phone breakdown columns for legacy rows that predate migration 000018.
		if err := s.repo.UpdateUserPhoneFields(ctx, user.ID, claims.Phone, strings.TrimSpace(req.CountryCode), strings.TrimSpace(req.PhoneNumber)); err != nil {
			// Soft-fail: backfill failure must not block signin.
			_ = err
		}
	}

	return s.issueTokens(ctx, user, authMode)
}
