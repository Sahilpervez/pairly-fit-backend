package auth

import (
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/config"
	"github.com/pairly/fit-backend/internal/domain"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func jwtSvcWithTTL(ttl time.Duration) *JWTService {
	cfg := &config.Config{}
	cfg.JWT.AccessSecret = "test-secret-32-characters-long!!"
	cfg.JWT.AccessTTL = ttl
	return NewJWTService(cfg)
}

// GAPS #4: SignAccessToken hardcoded 15m while AuthResponse.ExpiresIn reported
// cfg.JWT.AccessTTL, so clients told 1800s held tokens that died at 900s.
func TestSignAccessToken_UsesConfiguredTTL(t *testing.T) {
	svc := jwtSvcWithTTL(time.Hour)

	signed, jti, err := svc.SignAccessToken(uuid.New(), domain.RoleUser, true)
	require.NoError(t, err)
	assert.NotEmpty(t, jti)

	var claims Claims
	_, _, err = jwt.NewParser().ParseUnverified(signed, &claims)
	require.NoError(t, err)

	exp := claims.ExpiresAt.Unix()
	iat := claims.IssuedAt.Unix()
	assert.Equal(t, int64(3600), exp-iat, "token lifetime must equal cfg.JWT.AccessTTL")
}

func TestSignAccessToken_ZeroTTLFallsBackToDefault(t *testing.T) {
	svc := jwtSvcWithTTL(0)

	signed, _, err := svc.SignAccessToken(uuid.New(), domain.RoleUser, false)
	require.NoError(t, err)

	var claims Claims
	_, _, err = jwt.NewParser().ParseUnverified(signed, &claims)
	require.NoError(t, err)
	assert.Equal(t, int64(defaultAccessTTL.Seconds()), claims.ExpiresAt.Unix()-claims.IssuedAt.Unix())
}

// GAPS #5: the tier claim was always "free". It is gone, and VerifyToken no
// longer reports one — nothing can accidentally trust it.
func TestVerifyToken_NoTierClaimEmitted(t *testing.T) {
	svc := jwtSvcWithTTL(time.Hour)
	userID := uuid.New()

	signed, _, err := svc.SignAccessToken(userID, domain.RoleCoach, true)
	require.NoError(t, err)

	gotID, gotRole, gotGV, err := svc.VerifyToken(signed)
	require.NoError(t, err)
	assert.Equal(t, userID.String(), gotID)
	assert.Equal(t, domain.RoleCoach, gotRole)
	assert.True(t, gotGV)

	// The raw claim set must not carry a tier key at all.
	var raw jwt.MapClaims
	_, _, err = jwt.NewParser().ParseUnverified(signed, &raw)
	require.NoError(t, err)
	_, present := raw["tier"]
	assert.False(t, present, "tier claim must not be signed into access tokens")
}

// GAPS #3: JWT_REFRESH_PEPPER was required config that nothing read.
func TestHashRefreshToken_PepperChangesDigest(t *testing.T) {
	const raw = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	withPepper := HashRefreshToken(raw, "pepper-a")
	otherPepper := HashRefreshToken(raw, "pepper-b")

	assert.NotEqual(t, withPepper, otherPepper, "rotating the pepper must change every stored hash")
	assert.Equal(t, withPepper, HashRefreshToken(raw, "pepper-a"), "hashing must be deterministic")
	assert.Len(t, withPepper, 64)
}

func TestGenerateRefreshToken_HashMatchesPepperedDerivation(t *testing.T) {
	raw, hash, err := GenerateRefreshToken(testRefreshPepper)
	require.NoError(t, err)

	assert.Len(t, raw, 64, "raw token is 32 random bytes hex-encoded")
	assert.Equal(t, HashRefreshToken(raw, testRefreshPepper), hash)

	// The old (unpeppered) derivation must no longer produce the stored hash,
	// otherwise the pepper is decorative.
	assert.NotEqual(t, sha256Hash(raw), hash)
}
