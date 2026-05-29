package auth

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// buildES256Cfg creates a test *ecdsa.PrivateKey, writes it to a temp file,
// and returns a *config.Config pointing at it, plus the key for direct use.
func buildES256Cfg(t *testing.T, ttl time.Duration) (*config.Config, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)

	// Write PKCS#8 PEM to a temp file.
	pkcs8Bytes, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	pemBlock := &pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8Bytes}
	tmpFile := filepath.Join(t.TempDir(), "test-private.pem")
	require.NoError(t, os.WriteFile(tmpFile, pem.EncodeToMemory(pemBlock), 0600))

	// Write kid to a separate temp file.
	kid := "test-kid-" + uuid.New().String()
	kidFile := filepath.Join(t.TempDir(), "test-kid")
	require.NoError(t, os.WriteFile(kidFile, []byte(kid), 0600))

	cfg := &config.Config{}
	cfg.Supabase.JWTPrivateKeyPath = tmpFile
	cfg.Supabase.JWTKidPath = kidFile
	cfg.Supabase.JWKSIssuer = "https://test.pairly.fit"
	cfg.Supabase.JWTTokenTTL = ttl
	return cfg, key
}

// TestNewSupabaseJWTService_RequiresPrivateKey verifies that a config pointing
// to a nonexistent private key file causes NewSupabaseJWTService to return an error.
func TestNewSupabaseJWTService_RequiresPrivateKey(t *testing.T) {
	cfg := &config.Config{}
	cfg.Supabase.JWTPrivateKeyPath = "/nonexistent/path/to/private.pem"
	cfg.Supabase.JWTKidPath = "/nonexistent/kid"
	cfg.Supabase.JWKSIssuer = "https://test.pairly.fit"

	svc, err := NewSupabaseJWTService(cfg)
	assert.Error(t, err, "missing private key must return an error")
	assert.Nil(t, svc, "returned service must be nil on error")
}

// TestNewSupabaseJWTService_DefaultsTTL verifies that a zero TTL in config
// defaults to exactly 1 hour (§J.2 #5).
func TestNewSupabaseJWTService_DefaultsTTL(t *testing.T) {
	cfg, _ := buildES256Cfg(t, 0)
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
//   - iss  == cfg.Supabase.JWKSIssuer (URL, not literal "pairly-fit-api")
//   - kid header matches configured kid
//   - alg  == ES256
//   - iat and exp are within ±2s of expected
func TestSupabaseJWTService_MintToken_Claims(t *testing.T) {
	const ttl = 2 * time.Hour

	cfg, ecKey := buildES256Cfg(t, ttl)
	svc, err := NewSupabaseJWTService(cfg)
	require.NoError(t, err)

	userID := uuid.New()
	before := time.Now()
	tokenStr, expiresIn, err := svc.MintToken(userID)
	after := time.Now()

	require.NoError(t, err)
	assert.NotEmpty(t, tokenStr)

	// Parse the token with ES256 + correct public key.
	var claims supabaseClaims
	parsed, parseErr := jwt.ParseWithClaims(tokenStr, &claims, func(tok *jwt.Token) (any, error) {
		assert.Equal(t, "ES256", tok.Method.Alg(), "signing method must be ES256")
		// Verify kid header is present and non-empty.
		kid, ok := tok.Header["kid"]
		assert.True(t, ok, "kid header must be present")
		assert.NotEmpty(t, kid, "kid header must be non-empty")
		assert.Equal(t, svc.Kid(), kid, "kid header must match configured kid")
		return &ecKey.PublicKey, nil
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

	// iss — now a URL, not the literal string
	assert.Equal(t, cfg.Supabase.JWKSIssuer, claims.Issuer, "iss must match SUPABASE_JWKS_ISSUER")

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

// TestSupabaseJWTService_MintToken_ES256Signature verifies that the token
// is signed with ES256 and that tampered tokens or wrong keys fail verification.
func TestSupabaseJWTService_MintToken_ES256Signature(t *testing.T) {
	cfg, ecKey := buildES256Cfg(t, time.Hour)
	svc, err := NewSupabaseJWTService(cfg)
	require.NoError(t, err)

	tokenStr, _, err := svc.MintToken(uuid.New())
	require.NoError(t, err)

	// Parse with correct public key — must succeed.
	var claims supabaseClaims
	parsed, parseErr := jwt.ParseWithClaims(tokenStr, &claims, func(tok *jwt.Token) (any, error) {
		assert.Equal(t, "ES256", tok.Method.Alg(), "signing method must be ES256")
		return &ecKey.PublicKey, nil
	})
	require.NoError(t, parseErr)
	assert.True(t, parsed.Valid)

	// Tamper: append a character to the signature segment.
	tampered := tokenStr + "X"
	_, tamperedErr := jwt.ParseWithClaims(tampered, &supabaseClaims{}, func(tok *jwt.Token) (any, error) {
		return &ecKey.PublicKey, nil
	})
	assert.Error(t, tamperedErr, "tampered token must fail verification")

	// Tamper: use a different (wrong) EC key.
	wrongKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	_, wrongKeyErr := jwt.ParseWithClaims(tokenStr, &supabaseClaims{}, func(tok *jwt.Token) (any, error) {
		return &wrongKey.PublicKey, nil
	})
	assert.Error(t, wrongKeyErr, "wrong EC key must fail verification")
}

// TestSupabaseJWTService_MintToken_ExpiresInSeconds verifies that the
// returned expiresIn value matches the configured TTL in seconds.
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
			cfg, _ := buildES256Cfg(t, tt.ttl)
			svc, err := NewSupabaseJWTService(cfg)
			require.NoError(t, err)

			_, expiresIn, err := svc.MintToken(uuid.New())
			require.NoError(t, err)

			assert.Equal(t, int64(tt.ttl.Seconds()), expiresIn,
				"expiresIn must equal TTL seconds for TTL=%v", tt.ttl)
		})
	}
}

// TestSupabaseJWTService_PublicJWKs verifies the JWK output shape and round-trip.
func TestSupabaseJWTService_PublicJWKs(t *testing.T) {
	cfg, ecKey := buildES256Cfg(t, time.Hour)
	svc, err := NewSupabaseJWTService(cfg)
	require.NoError(t, err)

	jwks := svc.PublicJWKs()
	require.Len(t, jwks, 1, "must have exactly one JWK entry")

	jwk := jwks[0]
	assert.Equal(t, "EC", jwk.Kty)
	assert.Equal(t, "ES256", jwk.Alg)
	assert.Equal(t, "P-256", jwk.Crv)
	assert.Equal(t, "sig", jwk.Use)
	assert.Equal(t, svc.Kid(), jwk.Kid)

	// x and y must be exactly 43 chars (32 bytes base64url no-padding).
	assert.Len(t, jwk.X, 43, "x coordinate must be 43 base64url chars")
	assert.Len(t, jwk.Y, 43, "y coordinate must be 43 base64url chars")

	// x and y must decode to exactly 32 bytes.
	xBytes, err := base64.RawURLEncoding.DecodeString(jwk.X)
	require.NoError(t, err)
	assert.Len(t, xBytes, 32, "x must decode to 32 bytes")

	yBytes, err := base64.RawURLEncoding.DecodeString(jwk.Y)
	require.NoError(t, err)
	assert.Len(t, yBytes, 32, "y must decode to 32 bytes")

	// Round-trip: verify a minted token against the public key half of the
	// generated keypair. Using &ecKey.PublicKey directly avoids the Go 1.24
	// deprecation on ecdsa.PublicKey.X / .Y field access.
	tokenStr, _, err := svc.MintToken(uuid.New())
	require.NoError(t, err)

	_, parseErr := jwt.ParseWithClaims(tokenStr, &supabaseClaims{}, func(tok *jwt.Token) (any, error) {
		return &ecKey.PublicKey, nil
	})
	assert.NoError(t, parseErr, "token must verify with the generated public key")
}

// TestLoadECPrivateKey_PKCS8 verifies that a PKCS#8-encoded P-256 key loads correctly.
func TestLoadECPrivateKey_PKCS8(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)

	pkcs8Bytes, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	pemBlock := &pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8Bytes}

	loaded, err := LoadECPrivateKey(pem.EncodeToMemory(pemBlock))
	require.NoError(t, err)
	require.NotNil(t, loaded)
	assert.Equal(t, elliptic.P256(), loaded.Curve)
}

// TestLoadECPrivateKey_SEC1 verifies that a SEC1-encoded P-256 key loads correctly.
func TestLoadECPrivateKey_SEC1(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)

	sec1Bytes, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)
	pemBlock := &pem.Block{Type: "EC PRIVATE KEY", Bytes: sec1Bytes}

	loaded, err := LoadECPrivateKey(pem.EncodeToMemory(pemBlock))
	require.NoError(t, err)
	require.NotNil(t, loaded)
	assert.Equal(t, elliptic.P256(), loaded.Curve)
}

// TestLoadECPrivateKey_RejectsRSA verifies that an RSA key encoded as PKCS#8 is rejected.
func TestLoadECPrivateKey_RejectsRSA(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	pkcs8Bytes, err := x509.MarshalPKCS8PrivateKey(rsaKey)
	require.NoError(t, err)
	pemBlock := &pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8Bytes}

	loaded, err := LoadECPrivateKey(pem.EncodeToMemory(pemBlock))
	assert.Error(t, err, "RSA key must be rejected")
	assert.Nil(t, loaded)
}

// TestLoadECPrivateKey_RejectsP384 verifies that a P-384 EC key is rejected with a P-256 error.
func TestLoadECPrivateKey_RejectsP384(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	require.NoError(t, err)

	pkcs8Bytes, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	pemBlock := &pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8Bytes}

	loaded, err := LoadECPrivateKey(pem.EncodeToMemory(pemBlock))
	assert.Error(t, err, "P-384 key must be rejected")
	assert.Nil(t, loaded)
	assert.Contains(t, err.Error(), "P-256", "error must mention P-256")
}

// TestLoadECPrivateKey_RejectsEmpty verifies an empty byte slice errors cleanly (no panic).
func TestLoadECPrivateKey_RejectsEmpty(t *testing.T) {
	loaded, err := LoadECPrivateKey([]byte{})
	assert.Error(t, err)
	assert.Nil(t, loaded)
	assert.Contains(t, err.Error(), "no PEM data")
}

// TestLoadECPrivateKey_RejectsUnsupportedPEMType verifies an RSA PKCS#1
// ("RSA PRIVATE KEY") PEM block is rejected via the switch-default branch.
func TestLoadECPrivateKey_RejectsUnsupportedPEMType(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	pkcs1 := x509.MarshalPKCS1PrivateKey(rsaKey)
	pemBlock := &pem.Block{Type: "RSA PRIVATE KEY", Bytes: pkcs1}

	loaded, err := LoadECPrivateKey(pem.EncodeToMemory(pemBlock))
	assert.Error(t, err)
	assert.Nil(t, loaded)
	assert.Contains(t, err.Error(), "unsupported PEM type")
}

// TestLoadECPrivateKey_CorruptDER verifies a "PRIVATE KEY" PEM with junk DER bytes
// is rejected via the parsing-error branch, not the no-PEM-data branch.
func TestLoadECPrivateKey_CorruptDER(t *testing.T) {
	pemBlock := &pem.Block{Type: "PRIVATE KEY", Bytes: []byte("not-a-valid-der-blob")}
	loaded, err := LoadECPrivateKey(pem.EncodeToMemory(pemBlock))
	assert.Error(t, err)
	assert.Nil(t, loaded)
	assert.Contains(t, err.Error(), "parsing key bytes")
}

// TestNewSupabaseJWTService_RequiresIssuer verifies that an empty SUPABASE_JWKS_ISSUER
// causes constructor to fail even when key and kid are both valid.
func TestNewSupabaseJWTService_RequiresIssuer(t *testing.T) {
	cfg, _ := buildES256Cfg(t, time.Hour)
	cfg.Supabase.JWKSIssuer = "" // override after helper sets it
	svc, err := NewSupabaseJWTService(cfg)
	assert.Error(t, err)
	assert.Nil(t, svc)
	assert.Contains(t, err.Error(), "SUPABASE_JWKS_ISSUER")
}

// TestNewSupabaseJWTService_EmptyKidFile verifies that a whitespace-only kid file
// causes constructor to fail with a clear error mentioning the kid path.
func TestNewSupabaseJWTService_EmptyKidFile(t *testing.T) {
	cfg, _ := buildES256Cfg(t, time.Hour)
	// Overwrite kid file with whitespace-only content.
	require.NoError(t, os.WriteFile(cfg.Supabase.JWTKidPath, []byte("   \n\t  "), 0600))
	svc, err := NewSupabaseJWTService(cfg)
	assert.Error(t, err)
	assert.Nil(t, svc)
	assert.Contains(t, err.Error(), "kid is empty")
}

// TestNewSupabaseJWTService_InlinePEM exercises the inline-PEM precedence path
// (cfg.Supabase.JWTPrivateKeyPEM takes precedence over the file path).
func TestNewSupabaseJWTService_InlinePEM(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})

	cfg := &config.Config{}
	cfg.Supabase.JWTPrivateKeyPEM = string(pemBytes)
	// Point file paths at nonexistent locations to prove they are NOT read.
	cfg.Supabase.JWTPrivateKeyPath = "/nonexistent/path"
	cfg.Supabase.JWTKid = "inline-kid-abc"
	cfg.Supabase.JWTKidPath = "/nonexistent/kid"
	cfg.Supabase.JWKSIssuer = "https://test.pairly.fit"

	svc, err := NewSupabaseJWTService(cfg)
	require.NoError(t, err)
	require.NotNil(t, svc)
	assert.Equal(t, "inline-kid-abc", svc.Kid())
}
