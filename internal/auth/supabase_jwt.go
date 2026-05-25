package auth

import (
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/config"
)

// supabaseClaims are the JWT claims sent to Supabase PostgREST / Realtime / Storage.
// The "role" claim routes the request to the row-level-secured "authenticated" role
// inside Supabase. "iss" identifies our minter for audit logs.
type supabaseClaims struct {
	jwt.RegisteredClaims
	Role string `json:"role"`
}

// SupabaseJWTService mints HS256 tokens for Supabase.
// Separated from JWTService so the two secrets and TTLs never get confused.
type SupabaseJWTService struct {
	secret []byte
	ttl    time.Duration // 1h per §J.2 #5
	issuer string        // "pairly-fit-api"
}

// NewSupabaseJWTService creates a SupabaseJWTService from configuration.
// Returns an error if SUPABASE_JWT_SECRET is empty — callers should log a
// warning and treat mint failures as soft-errors (§J.2 #4).
func NewSupabaseJWTService(cfg *config.Config) (*SupabaseJWTService, error) {
	if cfg.Supabase.JWTSecret == "" {
		return nil, fmt.Errorf("SUPABASE_JWT_SECRET is not configured")
	}
	ttl := cfg.Supabase.JWTTokenTTL
	if ttl == 0 {
		ttl = time.Hour // default per §J.2 #5
	}
	return &SupabaseJWTService{
		secret: []byte(cfg.Supabase.JWTSecret),
		ttl:    ttl,
		issuer: "pairly-fit-api",
	}, nil
}

// MintToken returns a signed Supabase JWT and the seconds-until-expiry.
// Claims: sub=userID, aud="authenticated", role="authenticated", iss, iat, exp.
func (s *SupabaseJWTService) MintToken(userID uuid.UUID) (token string, expiresIn int64, err error) {
	now := time.Now()
	exp := now.Add(s.ttl)

	claims := supabaseClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   userID.String(),
			Audience:  jwt.ClaimStrings{"authenticated"},
			Issuer:    s.issuer,
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(exp),
		},
		Role: "authenticated",
	}

	t := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := t.SignedString(s.secret)
	if err != nil {
		return "", 0, fmt.Errorf("signing supabase token: %w", err)
	}

	return signed, int64(s.ttl.Seconds()), nil
}
