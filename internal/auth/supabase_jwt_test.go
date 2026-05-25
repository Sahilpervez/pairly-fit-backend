package auth

import (
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// buildSupabaseCfg returns a minimal *config.Config suitable for
// NewSupabaseJWTService. Zero-value fields outside of Supabase are fine —
// we never call config.Load() in unit tests.
func buildSupabaseCfg(secret string, ttl time.Duration) *config.Config {
	cfg := &config.Config{}
	cfg.Supabase.JWTSecret = secret
	cfg.Supabase.JWTTokenTTL = ttl
	return cfg
}

// TestNewSupabaseJWTService_RequiresSecret verifies that an empty
// SUPABASE_JWT_SECRET causes NewSupabaseJWTService to return a non-nil error.
func TestNewSupabaseJWTService_RequiresSecret(t *testing.T) {
	cfg := buildSupabaseCfg("", time.Hour)
	svc, err := NewSupabaseJWTService(cfg)
	assert.Error(t, err, "empty SUPABASE_JWT_SECRET must return an error")
	assert.Nil(t, svc, "returned service must be nil on error")
}

// TestNewSupabaseJWTService_DefaultsTTL verifies that a zero TTL in config
// defaults to exactly 1 hour (§J.2 #5).
func TestNewSupabaseJWTService_DefaultsTTL(t *testing.T) {
	cfg := buildSupabaseCfg("supersecretkey", 0)
	svc, err := NewSupabaseJWTService(cfg)
	require.NoError(t, err)
	require.NotNil(t, svc)
	assert.Equal(t, time.Hour, svc.ttl, "zero TTL must default to 1h")
}

// TestSupabaseJWTService_MintToken_Claims verifies that the minted token
// decodes to the expected claim set:
//   - sub  == userID
//   - aud  == ["authenticated"]
//   - role == "authenticated"
//   - iss  == "pairly-fit-api"
//   - iat and exp are within ±2s of expected
//   - exp - iat == TTL seconds
func TestSupabaseJWTService_MintToken_Claims(t *testing.T) {
	const secret = "unit-test-secret-that-is-long-enough"
	const ttl = 2 * time.Hour

	cfg := buildSupabaseCfg(secret, ttl)
	svc, err := NewSupabaseJWTService(cfg)
	require.NoError(t, err)

	userID := uuid.New()
	before := time.Now()
	tokenStr, expiresIn, err := svc.MintToken(userID)
	after := time.Now()

	require.NoError(t, err)
	assert.NotEmpty(t, tokenStr)

	// Parse the token and verify claims without re-signing.
	var claims supabaseClaims
	parsed, parseErr := jwt.ParseWithClaims(tokenStr, &claims, func(t *jwt.Token) (any, error) {
		return []byte(secret), nil
	})
	require.NoError(t, parseErr)
	assert.True(t, parsed.Valid)

	// sub
	assert.Equal(t, userID.String(), claims.Subject, "sub must equal userID")

	// aud
	require.Len(t, claims.Audience, 1, "aud must have exactly one entry")
	assert.Equal(t, "authenticated", claims.Audience[0], "aud[0] must be 'authenticated'")

	// role
	assert.Equal(t, "authenticated", claims.Role, "role must be 'authenticated'")

	// iss
	assert.Equal(t, "pairly-fit-api", claims.Issuer, "iss must be 'pairly-fit-api'")

	// iat within ±2s of the wall-clock window
	iat := claims.IssuedAt.Time
	assert.WithinDuration(t, before, iat, 2*time.Second, "iat must be close to mint time (lower bound)")
	assert.WithinDuration(t, after, iat, 2*time.Second, "iat must be close to mint time (upper bound)")

	// exp within ±2s of iat + TTL
	exp := claims.ExpiresAt.Time
	expectedExp := iat.Add(ttl)
	assert.WithinDuration(t, expectedExp, exp, 2*time.Second, "exp must be iat + TTL")

	// exp - iat == TTL
	actualTTLSecs := int64(exp.Sub(iat).Seconds())
	assert.InDelta(t, int64(ttl.Seconds()), actualTTLSecs, 1, "exp-iat must equal TTL seconds")

	// expiresIn
	assert.Equal(t, int64(ttl.Seconds()), expiresIn, "returned expiresIn must equal TTL seconds")
}

// TestSupabaseJWTService_MintToken_HS256Signature verifies that the token
// is signed with HS256 and that a tampered token fails verification.
func TestSupabaseJWTService_MintToken_HS256Signature(t *testing.T) {
	const secret = "another-unit-test-secret-32chars!"

	cfg := buildSupabaseCfg(secret, time.Hour)
	svc, err := NewSupabaseJWTService(cfg)
	require.NoError(t, err)

	tokenStr, _, err := svc.MintToken(uuid.New())
	require.NoError(t, err)

	// Parse with correct secret — must succeed.
	var claims supabaseClaims
	parsed, parseErr := jwt.ParseWithClaims(tokenStr, &claims, func(tok *jwt.Token) (any, error) {
		// Also assert algorithm is HS256.
		assert.Equal(t, "HS256", tok.Method.Alg(), "signing method must be HS256")
		return []byte(secret), nil
	})
	require.NoError(t, parseErr)
	assert.True(t, parsed.Valid)

	// Tamper: append a character to the signature segment.
	tampered := tokenStr + "X"
	_, tamperedErr := jwt.ParseWithClaims(tampered, &supabaseClaims{}, func(t *jwt.Token) (any, error) {
		return []byte(secret), nil
	})
	assert.Error(t, tamperedErr, "tampered token must fail verification")

	// Tamper: use wrong secret.
	_, wrongSecretErr := jwt.ParseWithClaims(tokenStr, &supabaseClaims{}, func(t *jwt.Token) (any, error) {
		return []byte("wrong-secret"), nil
	})
	assert.Error(t, wrongSecretErr, "wrong secret must fail verification")
}

// TestSupabaseJWTService_MintToken_ExpiresInSeconds verifies that the
// returned expiresIn value matches the configured TTL in seconds,
// regardless of TTL value.
func TestSupabaseJWTService_MintToken_ExpiresInSeconds(t *testing.T) {
	tests := []struct {
		name string
		ttl  time.Duration
	}{
		{"1h default", time.Hour},
		{"30m", 30 * time.Minute},
		{"24h", 24 * time.Hour},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := buildSupabaseCfg("secret-for-ttl-test-long-enough!!", tt.ttl)
			svc, err := NewSupabaseJWTService(cfg)
			require.NoError(t, err)

			_, expiresIn, err := svc.MintToken(uuid.New())
			require.NoError(t, err)

			assert.Equal(t, int64(tt.ttl.Seconds()), expiresIn,
				"expiresIn must equal TTL seconds for TTL=%v", tt.ttl)
		})
	}
}
