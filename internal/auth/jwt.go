package auth

import (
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

// TokenVerifier is the interface used by the auth middleware.
type TokenVerifier interface {
	VerifyToken(token string) (userID string, role domain.Role, genderVerified bool, tier string, err error)
}

// JWTService signs and verifies JWT access tokens.
type JWTService struct {
	secret []byte
}

// NewJWTService creates a JWTService with the configured secret.
func NewJWTService(cfg *config.Config) *JWTService {
	return &JWTService{secret: []byte(cfg.JWT.AccessSecret)}
}

// Claims are the custom JWT claims.
type Claims struct {
	jwt.RegisteredClaims
	Role            string `json:"role"`
	GenderVerified  bool   `json:"gv"`
	Tier            string `json:"tier"`
}

// SignAccessToken creates a new signed JWT access token.
func (s *JWTService) SignAccessToken(userID uuid.UUID, role domain.Role, genderVerified bool, tier string) (string, string, error) {
	jti := uuid.New().String()
	now := time.Now()
	expiresAt := now.Add(15 * time.Minute)

	claims := Claims{
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   userID.String(),
			ExpiresAt: jwt.NewNumericDate(expiresAt),
			IssuedAt:  jwt.NewNumericDate(now),
			ID:        jti,
		},
		Role:           string(role),
		GenderVerified: genderVerified,
		Tier:           tier,
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	signed, err := token.SignedString(s.secret)
	if err != nil {
		return "", "", fmt.Errorf("signing token: %w", err)
	}
	return signed, jti, nil
}

// VerifyToken validates a JWT access token and returns the embedded claims.
func (s *JWTService) VerifyToken(tokenStr string) (userID string, role domain.Role, genderVerified bool, tier string, err error) {
	token, err := jwt.ParseWithClaims(tokenStr, &Claims{}, func(token *jwt.Token) (any, error) {
		if _, ok := token.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", token.Header["alg"])
		}
		return s.secret, nil
	})
	if err != nil {
		return "", "", false, "", fmt.Errorf("parsing token: %w", err)
	}

	claims, ok := token.Claims.(*Claims)
	if !ok || !token.Valid {
		return "", "", false, "", fmt.Errorf("invalid token claims")
	}

	return claims.Subject, domain.Role(claims.Role), claims.GenderVerified, claims.Tier, nil
}

// GenerateRefreshToken creates a cryptographically random 256-bit refresh token.
// Returns the raw token (to return to the client) and the SHA-256 hash (to store).
func GenerateRefreshToken() (raw string, hash string, err error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", "", fmt.Errorf("reading random bytes: %w", err)
	}
	raw = hex.EncodeToString(buf)
	h := sha256.Sum256([]byte(raw))
	hash = hex.EncodeToString(h[:])
	return raw, hash, nil
}
