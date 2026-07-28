package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/config"
	"github.com/pairly/fit-backend/internal/domain"
)

var _ TokenVerifier = (*JWTService)(nil)

// defaultAccessTTL is the fallback when cfg.JWT.AccessTTL is zero (only
// reachable from tests that build a JWTService from a zero-valued config).
const defaultAccessTTL = 15 * time.Minute

// TokenVerifier is the interface used by the auth middleware.
//
// The `tier` claim was removed (GAPS #5): it was always signed as "free"
// regardless of the user's real subscription, so anything trusting it was
// silently broken. Premium is resolved live via subscription.Service.IsPremium.
type TokenVerifier interface {
	VerifyToken(token string) (userID string, role domain.Role, genderVerified bool, err error)
}

// JWTService signs and verifies JWT access tokens.
type JWTService struct {
	secret    []byte
	accessTTL time.Duration
}

// NewJWTService creates a JWTService with the configured secret and access TTL.
func NewJWTService(cfg *config.Config) *JWTService {
	ttl := cfg.JWT.AccessTTL
	if ttl <= 0 {
		ttl = defaultAccessTTL
	}
	return &JWTService{secret: []byte(cfg.JWT.AccessSecret), accessTTL: ttl}
}

// Claims are the custom JWT claims.
type Claims struct {
	jwt.RegisteredClaims
	Role           string `json:"role"`
	GenderVerified bool   `json:"gv"`
}

// SignAccessToken creates a new signed JWT access token. The lifetime is
// cfg.JWT.AccessTTL — the same value reported to clients as
// AuthResponse.ExpiresIn (GAPS #4: these used to disagree, 15m vs 30m).
func (s *JWTService) SignAccessToken(userID uuid.UUID, role domain.Role, genderVerified bool) (string, string, error) {
	jti := uuid.New().String()
	now := time.Now()
	expiresAt := now.Add(s.accessTTL)

	claims := Claims{
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   userID.String(),
			ExpiresAt: jwt.NewNumericDate(expiresAt),
			IssuedAt:  jwt.NewNumericDate(now),
			ID:        jti,
		},
		Role:           string(role),
		GenderVerified: genderVerified,
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := token.SignedString(s.secret)
	if err != nil {
		return "", "", fmt.Errorf("signing token: %w", err)
	}
	return signed, jti, nil
}

// VerifyToken validates a JWT access token and returns the embedded claims.
func (s *JWTService) VerifyToken(tokenStr string) (userID string, role domain.Role, genderVerified bool, err error) {
	token, err := jwt.ParseWithClaims(tokenStr, &Claims{}, func(token *jwt.Token) (any, error) {
		if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", token.Header["alg"])
		}
		return s.secret, nil
	})
	if err != nil {
		return "", "", false, fmt.Errorf("parsing token: %w", err)
	}

	claims, ok := token.Claims.(*Claims)
	if !ok || !token.Valid {
		return "", "", false, fmt.Errorf("invalid token claims")
	}

	return claims.Subject, domain.Role(claims.Role), claims.GenderVerified, nil
}

// GenerateRefreshToken creates a cryptographically random 256-bit refresh token.
// Returns the raw token (to hand to the client) and the peppered hash (to store).
func GenerateRefreshToken(pepper string) (raw string, hash string, err error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", "", fmt.Errorf("reading random bytes: %w", err)
	}
	raw = hex.EncodeToString(buf)
	return raw, HashRefreshToken(raw, pepper), nil
}

// HashRefreshToken derives the stored hash of a refresh token as
// HMAC-SHA256(pepper, raw) — GAPS #3.
//
// JWT_REFRESH_PEPPER was a required config value that nothing read; refresh
// tokens were stored as plain unsalted SHA-256, so rotating the "pepper" did
// nothing and the config advertised a security property the code did not have.
// The pepper lives in the environment, not the database, so a database-only
// leak no longer yields hashes an attacker can match against a token they
// obtained elsewhere.
//
// MIGRATION NOTE: changing this derivation invalidates every refresh token
// already in the database — FindRefreshTokenByHash will simply miss and the
// client gets 401, i.e. every existing session must sign in again once. There
// is no dual-read fallback on purpose: keeping one would leave the unpeppered
// path alive indefinitely.
func HashRefreshToken(raw, pepper string) string {
	m := hmac.New(sha256.New, []byte(pepper))
	m.Write([]byte(raw))
	return hex.EncodeToString(m.Sum(nil))
}
