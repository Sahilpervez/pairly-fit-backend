package auth

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/config"
	"github.com/pairly/fit-backend/internal/domain"
	"github.com/pairly/fit-backend/internal/email"
	"github.com/pairly/fit-backend/internal/platform/cache"
	"github.com/pairly/fit-backend/internal/platform/httpx"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

var (
	ErrUnauthorized    = errors.New("unauthorized")
	ErrBadRequest      = errors.New("bad request")
	ErrConflict        = errors.New("conflict")
	ErrTooManyRequests = errors.New("too many requests")
)

// UnverifiedLoginError is returned when a login attempt is made by a user
// whose email is not yet verified. It carries the verification token so the
// handler can surface it in the 403 response body.
type UnverifiedLoginError struct {
	VerificationToken string
	ExpiresIn         int
}

func (e *UnverifiedLoginError) Error() string { return "email_not_verified" }

// OutboxEnqueuer is the consumer-local interface for auth.Service.
// Satisfied structurally by *outbox.StubEnqueuer (B1) and *outbox.Service (B2+).
// Declared here (not imported from internal/outbox) per design §B.6.1.
type OutboxEnqueuer interface {
	Enqueue(ctx context.Context, tx *gorm.DB, eventType string, aggregateID uuid.UUID, payload any) error
}

// Service handles authentication business logic.
type Service struct {
	repo        AuthRepository
	jwt         *JWTService
	supabaseJWT *SupabaseJWTService // nil-safe; see soft-fail rule below
	cfg         *config.Config
	faceVerif   Verifier
	emailer     email.Emailer
	fbVerif     FirebaseVerifier
	outbox      OutboxEnqueuer // nil-safe; when nil, enqueue is skipped
	db          *gorm.DB       // needed to pass tx to Enqueue inside issueTokens
	cache       cache.Cache    // nil-safe; when nil, per-email rate limit is skipped
}

// NewService creates a new auth Service.
func NewService(
	repo AuthRepository,
	jwt *JWTService,
	supabase *SupabaseJWTService, // pass nil if the ES256 signing key is not configured
	cfg *config.Config,
	faceVerif Verifier,
	emailer email.Emailer,
	fbVerif FirebaseVerifier,
	outbox OutboxEnqueuer, // pass *outbox.Service from cmd/api/main.go
	db *gorm.DB,           // used for outbox enqueue transaction
	cache cache.Cache,     // used for per-email OTP rate limiting; nil = skip
) *Service {
	return &Service{
		repo:        repo,
		jwt:         jwt,
		supabaseJWT: supabase,
		cfg:         cfg,
		faceVerif:   faceVerif,
		emailer:     emailer,
		fbVerif:     fbVerif,
		outbox:      outbox,
		db:          db,
		cache:       cache,
	}
}

// SignUp registers a new unverified user, fires an OTP email in the background,
// and returns a verification token (no app tokens).
func (s *Service) SignUp(ctx context.Context, req SignUpRequest) (*SignUpResponse, error) {
	emailVal := NormalizeEmail(req.Email)

	existing, err := s.repo.FindUserByEmail(ctx, emailVal)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, fmt.Errorf("checking existing user: %w", err)
	}

	var user *User
	if existing != nil {
		if existing.IsEmailVerified {
			return nil, ErrConflict
		}
		// Unverified existing user — resend path.
		user = existing
	} else {
		hashed, err := bcrypt.GenerateFromPassword([]byte(req.Password), 12)
		if err != nil {
			return nil, fmt.Errorf("hashing password: %w", err)
		}
		user = &User{
			ID:              uuid.New(),
			Email:           &emailVal,
			PasswordHash:    stringPtr(string(hashed)),
			Role:            string(domain.RoleUser),
			VerifiedGender:  string(domain.GenderUnverified),
			IsEmailVerified: false,
		}
		if err := s.repo.CreateUser(ctx, user); err != nil {
			return nil, fmt.Errorf("creating user: %w", err)
		}
	}

	verifyToken, expiresIn, err := s.issueOTPAndToken(ctx, user)
	if err != nil {
		return nil, fmt.Errorf("issuing otp: %w", err)
	}

	emailOut := ""
	if user.Email != nil {
		emailOut = *user.Email
	}
	return &SignUpResponse{
		VerificationToken: verifyToken,
		ExpiresIn:         expiresIn,
		Email:             emailOut,
	}, nil
}

// Login authenticates a user and returns tokens.
// Returns *UnverifiedLoginError when the user's email is not yet verified.
func (s *Service) Login(ctx context.Context, req LoginRequest) (*AuthResponse, error) {
	user, err := s.repo.FindUserByEmail(ctx, NormalizeEmail(req.Email))
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrUnauthorized
		}
		return nil, fmt.Errorf("finding user: %w", err)
	}

	if user.PasswordHash == nil || *user.PasswordHash == "" {
		return nil, ErrUnauthorized
	}

	if err := bcrypt.CompareHashAndPassword([]byte(*user.PasswordHash), []byte(req.Password)); err != nil {
		return nil, ErrUnauthorized
	}

	// Gate: unverified users cannot receive app tokens.
	if !user.IsEmailVerified {
		verifyToken, expiresIn, err := s.issueOTPAndToken(ctx, user)
		if err != nil {
			return nil, fmt.Errorf("issuing otp for unverified login: %w", err)
		}
		return nil, &UnverifiedLoginError{
			VerificationToken: verifyToken,
			ExpiresIn:         expiresIn,
		}
	}

	now := time.Now()
	user.LastSeenAt = &now
	if err := s.repo.UpdateUser(ctx, user); err != nil {
		return nil, fmt.Errorf("updating last_seen_at: %w", err)
	}

	return s.issueTokens(ctx, user, "signin")
}

// RefreshToken takes a raw refresh token and issues a new pair.
func (s *Service) RefreshToken(ctx context.Context, rawToken string, ip, ua string) (*AuthResponse, error) {
	h := sha256Hash(rawToken)
	tokenRecord, err := s.repo.FindRefreshTokenByHash(ctx, h)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrUnauthorized
		}
		return nil, fmt.Errorf("looking up refresh token: %w", err)
	}

	if tokenRecord.RevokedAt != nil {
		_ = s.repo.RevokeAllUserTokens(ctx, tokenRecord.UserID)
		return nil, ErrUnauthorized
	}

	if tokenRecord.ExpiresAt.Before(time.Now()) {
		return nil, ErrUnauthorized
	}

	user, err := s.repo.FindUserByID(ctx, tokenRecord.UserID)
	if err != nil {
		return nil, fmt.Errorf("finding user: %w", err)
	}

	newRaw, newHash, err := GenerateRefreshToken()
	if err != nil {
		return nil, fmt.Errorf("generating new refresh token: %w", err)
	}

	newToken := &RefreshToken{
		ID:        uuid.New(),
		UserID:    user.ID,
		TokenHash: newHash,
		ExpiresAt: time.Now().Add(s.cfg.JWT.RefreshTTL),
		IP:        &ip,
		UserAgent: &ua,
	}
	if err := s.repo.CreateRefreshToken(ctx, newToken); err != nil {
		return nil, fmt.Errorf("creating new refresh token: %w", err)
	}

	if err := s.repo.RevokeRefreshToken(ctx, tokenRecord.ID, &newToken.ID); err != nil {
		return nil, fmt.Errorf("revoking old refresh token: %w", err)
	}

	accessToken, _, err := s.jwt.SignAccessToken(
		user.ID,
		domain.Role(user.Role),
		user.VerifiedGender == string(domain.GenderMale) || user.VerifiedGender == string(domain.GenderFemale),
		string(domain.TierFree),
	)
	if err != nil {
		return nil, fmt.Errorf("signing access token: %w", err)
	}

	onboardingDone := false
	if _, done, err := s.repo.FindUserWithOnboarding(ctx, user.ID); err == nil {
		onboardingDone = done
	}

	return &AuthResponse{
		AuthMode:     "signin",
		AccessToken:  accessToken,
		RefreshToken: newRaw,
		ExpiresIn:    int64(s.cfg.JWT.AccessTTL.Seconds()),
		User:         user.ToResponse(onboardingDone),
	}, nil
}

// Logout revokes the presented refresh token.
func (s *Service) Logout(ctx context.Context, rawToken string) error {
	h := sha256Hash(rawToken)
	tokenRecord, err := s.repo.FindRefreshTokenByHash(ctx, h)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		return fmt.Errorf("finding refresh token: %w", err)
	}

	if err := s.repo.RevokeRefreshToken(ctx, tokenRecord.ID, nil); err != nil {
		return fmt.Errorf("revoking refresh token: %w", err)
	}
	return nil
}

// OAuthLogin handles login via Google or Apple.
func (s *Service) OAuthLogin(ctx context.Context, provider string, req OAuthRequest) (*AuthResponse, error) {
	var claims *OAuthClaims
	var err error

	switch provider {
	case "google":
		claims, err = VerifyGoogleToken(ctx, req.IDToken, s.cfg.OAuth.GoogleClientIDs)
	case "apple":
		claims, err = VerifyAppleToken(ctx, req.IDToken, s.cfg.OAuth.AppleClientIDs, s.cfg.OAuth.AppleTeamID, s.cfg.OAuth.AppleKeyID, s.cfg.OAuth.ApplePrivateKey)
	default:
		return nil, ErrBadRequest
	}
	if err != nil {
		return nil, fmt.Errorf("verifying %s token: %w", provider, err)
	}

	authMode := "signin"
	user, err := s.repo.FindUserByOAuth(ctx, provider, claims.Subject)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			authMode = "signup"
			oauthEmail := claims.Email
			user = &User{
				ID:             uuid.New(),
				Email:          &oauthEmail,
				OAuthProvider:  &provider,
				OAuthSubject:   &claims.Subject,
				Role:           string(domain.RoleUser),
				VerifiedGender: string(domain.GenderUnverified),
			}
			if err := s.repo.CreateUser(ctx, user); err != nil {
				return nil, fmt.Errorf("creating oauth user: %w", err)
			}
		} else {
			return nil, fmt.Errorf("looking up oauth user: %w", err)
		}
	}

	return s.issueTokens(ctx, user, authMode)
}

// VerifyFaceScan verifies a face scan proof and updates the user's gender.
func (s *Service) VerifyFaceScan(ctx context.Context, userID uuid.UUID, req FaceScanRequest) (*AuthResponse, error) {
	result, err := s.faceVerif.Verify(ctx, req.Proof)
	if err != nil {
		return nil, fmt.Errorf("verifying face scan: %w", err)
	}

	if err := s.repo.SetVerifiedGender(ctx, userID, string(result.Gender)); err != nil {
		return nil, fmt.Errorf("setting verified gender: %w", err)
	}

	user, err := s.repo.FindUserByID(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("finding user: %w", err)
	}

	accessToken, _, err := s.jwt.SignAccessToken(
		user.ID,
		domain.Role(user.Role),
		true,
		string(domain.TierFree),
	)
	if err != nil {
		return nil, fmt.Errorf("signing access token: %w", err)
	}

	onboardingDone := false
	if _, done, err := s.repo.FindUserWithOnboarding(ctx, user.ID); err == nil {
		onboardingDone = done
	}

	resp := &AuthResponse{
		AuthMode:     "signin",
		AccessToken:  accessToken,
		RefreshToken: "",
		ExpiresIn:    int64(s.cfg.JWT.AccessTTL.Seconds()),
		User:         user.ToResponse(onboardingDone),
	}

	if s.supabaseJWT != nil {
		sbToken, sbExp, mintErr := s.supabaseJWT.MintToken(user.ID)
		if mintErr != nil {
			slog.WarnContext(ctx, "supabase jwt mint failed in face-scan (soft-fail)",
				"user_id", user.ID, "error", mintErr)
		} else {
			resp.SupabaseToken = sbToken
			resp.SupabaseTokenExpiresIn = sbExp
		}
	}

	return resp, nil
}

// Me returns the user for the given ID along with the onboarding flag.
func (s *Service) Me(ctx context.Context, userID uuid.UUID) (*User, bool, error) {
	user, onboardingDone, err := s.repo.FindUserWithOnboarding(ctx, userID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, false, httpx.ErrNotFound
		}
		return nil, false, fmt.Errorf("finding user: %w", err)
	}
	return user, onboardingDone, nil
}

// issueTokens creates a new access + refresh token pair for a user,
// enqueues user.upsert in a single transaction (B2+), and sets auth_mode.
func (s *Service) issueTokens(ctx context.Context, user *User, authMode string) (*AuthResponse, error) {
	raw, hash, err := GenerateRefreshToken()
	if err != nil {
		return nil, fmt.Errorf("generating refresh token: %w", err)
	}

	// Always fetch the onboarding flag via profiles JOIN.
	onboardingDone := false
	if _, done, ferr := s.repo.FindUserWithOnboarding(ctx, user.ID); ferr == nil {
		onboardingDone = done
	}

	var accessToken string
	inner := func(tx *gorm.DB) error {
		refreshToken := &RefreshToken{
			ID:        uuid.New(),
			UserID:    user.ID,
			TokenHash: hash,
			ExpiresAt: time.Now().Add(s.cfg.JWT.RefreshTTL),
		}
		if err := s.repo.CreateRefreshToken(ctx, refreshToken); err != nil {
			return fmt.Errorf("storing refresh token: %w", err)
		}

		if s.outbox != nil {
			payload := buildUserUpsertPayload(user)
			if err := s.outbox.Enqueue(ctx, tx, "user.upsert", user.ID, payload); err != nil {
				// Soft-fail: enqueue failure must not break login.
				// Log and continue — the user will get a user.upsert on next login.
				slog.WarnContext(ctx, "outbox enqueue user.upsert failed (soft-fail)",
					"user_id", user.ID, "error", err)
			}
		}

		var signErr error
		genderVerified := user.VerifiedGender == string(domain.GenderMale) || user.VerifiedGender == string(domain.GenderFemale)
		accessToken, _, signErr = s.jwt.SignAccessToken(user.ID, domain.Role(user.Role), genderVerified, string(domain.TierFree))
		return signErr
	}

	// Wrap in a transaction when a real DB is configured; tests may pass nil
	// (no outbox enqueue happens in that case anyway — see s.outbox check above).
	if s.db != nil {
		err = s.db.WithContext(ctx).Transaction(inner)
	} else {
		err = inner(nil)
	}
	if err != nil {
		return nil, fmt.Errorf("issue tokens tx: %w", err)
	}

	resp := &AuthResponse{
		AuthMode:     authMode,
		AccessToken:  accessToken,
		RefreshToken: raw,
		ExpiresIn:    int64(s.cfg.JWT.AccessTTL.Seconds()),
		User:         user.ToResponse(onboardingDone),
	}

	// Mint Supabase JWT — soft-fail per §J.2 #4.
	// A failure (e.g. the ES256 signing key not set in CI) must not break login.
	// Mobile recovers by calling POST /auth/supabase-token on next chat open.
	if s.supabaseJWT != nil {
		sbToken, sbExp, mintErr := s.supabaseJWT.MintToken(user.ID)
		if mintErr != nil {
			slog.WarnContext(ctx, "supabase jwt mint failed (soft-fail)",
				"user_id", user.ID, "error", mintErr)
		} else {
			resp.SupabaseToken = sbToken
			resp.SupabaseTokenExpiresIn = sbExp
		}
	}

	return resp, nil
}

// buildUserUpsertPayload constructs the user.upsert payload from an auth.User.
// The display_name field uses the email prefix as a placeholder since profiles
// live in user.Profile (cross-domain read from auth.Service is not possible
// without import cycle). B5 should extend this with real profile data.
// Empty email (phone-only signup) produces an empty display_name.
func buildUserUpsertPayload(user *User) map[string]any {
	displayName := ""
	if user.Email != nil {
		// Fallback: email prefix as temporary display name.
		// Profiles live in user.Profile; auth.Service cannot read them.
		for i, c := range *user.Email {
			if c == '@' {
				displayName = (*user.Email)[:i]
				break
			}
		}
	}
	return map[string]any{
		"user_id":         user.ID,
		"display_name":    displayName,
		"avatar_url":      nil,
		"verified_gender": user.VerifiedGender,
		"is_banned":       false,
		"deleted_at":      user.DeletedAt,
	}
}

// MintSupabaseToken mints a fresh Supabase JWT for the given user.
// Soft-fail: returns empty string + 0 + nil if supabaseJWT is not configured.
// Hard error only on internal signing failures when supabaseJWT IS configured.
func (s *Service) MintSupabaseToken(ctx context.Context, userID uuid.UUID) (token string, expiresIn int64, err error) {
	if s.supabaseJWT == nil {
		slog.WarnContext(ctx, "supabase jwt not configured; returning empty token", "user_id", userID)
		return "", 0, nil
	}
	t, exp, mintErr := s.supabaseJWT.MintToken(userID)
	if mintErr != nil {
		return "", 0, fmt.Errorf("minting supabase token: %w", mintErr)
	}
	return t, exp, nil
}

func sha256Hash(s string) string {
	h := sha256.Sum256([]byte(s))
	return fmt.Sprintf("%x", h)
}

// sha256Prefix returns the first 16 hex chars (8 bytes) of sha256(s).
// Used for email key hashing in rate-limit keys — never stores raw emails in Valkey.
func sha256Prefix(s string) string {
	return sha256Hash(s)[:16]
}

func stringPtr(s string) *string {
	return &s
}
