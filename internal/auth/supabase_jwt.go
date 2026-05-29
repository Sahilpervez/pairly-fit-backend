package auth

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/config"
)

// supabaseClaims are the JWT claims sent to Supabase PostgREST / Realtime / Storage.
// The "role" claim routes the request to the row-level-secured "authenticated" role
// inside Supabase. "iss" identifies our minter for Supabase's third-party auth issuer.
type supabaseClaims struct {
	jwt.RegisteredClaims
	Role string `json:"role"`
}

// SupabaseJWTService mints ES256 (ECDSA P-256) tokens for Supabase.
// Separated from JWTService so the two keys and TTLs never get confused.
type SupabaseJWTService struct {
	privateKey *ecdsa.PrivateKey
	kid        string
	issuer     string        // SUPABASE_JWKS_ISSUER, e.g. "https://api.pairly.fit"
	ttl        time.Duration // 1h per §J.2 #5
	jwk        JWK           // pre-computed at construction; served by PublicJWKs()
}

// JWK is the JSON shape of a single JWKS entry per RFC 7517 / 7518.
type JWK struct {
	Kty string `json:"kty"`
	Alg string `json:"alg"`
	Crv string `json:"crv"`
	Use string `json:"use"`
	Kid string `json:"kid"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

// LoadECPrivateKey parses a PEM block containing an EC private key.
// Accepts PKCS#8 ("BEGIN PRIVATE KEY") and SEC1 ("BEGIN EC PRIVATE KEY").
// Rejects RSA and any non-P-256 EC curve.
func LoadECPrivateKey(pemBytes []byte) (*ecdsa.PrivateKey, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, fmt.Errorf("decoding PEM block: no PEM data found")
	}
	var (
		key any
		err error
	)
	switch block.Type {
	case "PRIVATE KEY":
		key, err = x509.ParsePKCS8PrivateKey(block.Bytes)
	case "EC PRIVATE KEY":
		key, err = x509.ParseECPrivateKey(block.Bytes)
	default:
		return nil, fmt.Errorf("unsupported PEM type %q (want PRIVATE KEY or EC PRIVATE KEY)", block.Type)
	}
	if err != nil {
		return nil, fmt.Errorf("parsing key bytes: %w", err)
	}
	ec, ok := key.(*ecdsa.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("parsed key is not ECDSA (got %T)", key)
	}
	if ec.Curve != elliptic.P256() {
		return nil, fmt.Errorf("unsupported curve %s (want P-256 for ES256)", ec.Curve.Params().Name)
	}
	return ec, nil
}

// buildJWK encodes an ECDSA P-256 public key as a JWK per RFC 7517 / 7518.
//
// Uses x509.MarshalPKIXPublicKey (the encode-side replacement for the Go 1.24
// deprecation of direct PublicKey.X / .Y access). For an EC P-256 key the
// SubjectPublicKeyInfo DER always ends with the SEC1 uncompressed point:
// 0x04 || X(32) || Y(32) = 65 bytes. The total DER length is 91 bytes; the
// last 65 bytes are the point. This layout is fixed by the X.509 / SEC1
// encoding rules so the slice indexing is safe.
func buildJWK(pub *ecdsa.PublicKey, kid string) (JWK, error) {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return JWK{}, fmt.Errorf("marshaling ec public key: %w", err)
	}
	if len(der) < 65 {
		return JWK{}, fmt.Errorf("unexpected DER length %d (want >= 65)", len(der))
	}
	point := der[len(der)-65:]
	if point[0] != 0x04 {
		return JWK{}, fmt.Errorf("unexpected EC point format 0x%02x (want 0x04 uncompressed)", point[0])
	}
	return JWK{
		Kty: "EC",
		Alg: "ES256",
		Crv: "P-256",
		Use: "sig",
		Kid: kid,
		X:   base64.RawURLEncoding.EncodeToString(point[1:33]),
		Y:   base64.RawURLEncoding.EncodeToString(point[33:65]),
	}, nil
}

// NewSupabaseJWTService creates a SupabaseJWTService from configuration.
// Hard cutover: no HS256 fallback. If the ES256 private key is missing or
// unloadable, returns a non-nil error. Callers should log a warning and
// treat mint failures as soft-errors (§J.2 #4) — chat UX recovers via
// /auth/supabase-token.
func NewSupabaseJWTService(cfg *config.Config) (*SupabaseJWTService, error) {
	// Step 1: resolve private key bytes.
	var pemBytes []byte
	if cfg.Supabase.JWTPrivateKeyPEM != "" {
		pemBytes = []byte(cfg.Supabase.JWTPrivateKeyPEM)
	} else {
		path := cfg.Supabase.JWTPrivateKeyPath
		if path == "" {
			path = "secrets/supabase-jwt-private.pem"
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, fmt.Errorf("supabase ES256 private key not found at %s — run make gen-supabase-jwt-key", path)
			}
			return nil, fmt.Errorf("reading supabase ES256 private key at %s: %w", path, err)
		}
		pemBytes = raw
	}

	// Step 2: parse the EC private key.
	privateKey, err := LoadECPrivateKey(pemBytes)
	if err != nil {
		return nil, fmt.Errorf("loading supabase ES256 private key: %w", err)
	}

	// Step 3: resolve kid.
	var kid string
	if cfg.Supabase.JWTKid != "" {
		kid = cfg.Supabase.JWTKid
	} else {
		kidPath := cfg.Supabase.JWTKidPath
		if kidPath == "" {
			kidPath = "secrets/supabase-jwt-kid"
		}
		kidBytes, err := os.ReadFile(kidPath)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, fmt.Errorf("supabase JWT kid file not found at %s — run make gen-supabase-jwt-key", kidPath)
			}
			return nil, fmt.Errorf("reading supabase JWT kid at %s: %w", kidPath, err)
		}
		kid = strings.TrimSpace(string(kidBytes))
		if kid == "" {
			return nil, fmt.Errorf("supabase JWT kid is empty — check %s", kidPath)
		}
	}

	// Step 4: validate issuer.
	if cfg.Supabase.JWKSIssuer == "" {
		return nil, fmt.Errorf("SUPABASE_JWKS_ISSUER is required when ES256 private key is configured")
	}

	// Step 5: resolve TTL.
	ttl := cfg.Supabase.JWTTokenTTL
	if ttl == 0 {
		ttl = time.Hour // default per §J.2 #5
	}

	// Step 6: precompute the JWK so any encoding error surfaces at boot rather
	// than on the first /.well-known/jwks.json request.
	jwk, err := buildJWK(&privateKey.PublicKey, kid)
	if err != nil {
		return nil, fmt.Errorf("building supabase JWK: %w", err)
	}

	return &SupabaseJWTService{
		privateKey: privateKey,
		kid:        kid,
		issuer:     cfg.Supabase.JWKSIssuer,
		ttl:        ttl,
		jwk:        jwk,
	}, nil
}

// Kid returns the key ID used in minted JWT headers. Exposed for startup logging.
func (s *SupabaseJWTService) Kid() string {
	return s.kid
}

// MintToken returns a signed Supabase JWT (ES256) and the seconds-until-expiry.
// Claims: sub=userID, aud="authenticated", role="authenticated", iss, iat, exp.
// The kid is set in the token header for JWKS lookup by Supabase.
func (s *SupabaseJWTService) MintToken(userID uuid.UUID) (token string, expiresIn int64, err error) {
	now := time.Now()
	exp := now.Add(s.ttl)

	claims := supabaseClaims{
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   userID.String(),
			Audience:  jwt.ClaimStrings{"authenticated"},
			Issuer:    s.issuer, // now a URL, not the literal "pairly-fit-api"
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(exp),
		},
		Role: "authenticated",
	}

	t := jwt.NewWithClaims(jwt.SigningMethodES256, claims) // ES256
	t.Header["kid"] = s.kid                                // kid in header

	signed, err := t.SignedString(s.privateKey)
	if err != nil {
		return "", 0, fmt.Errorf("signing supabase token: %w", err)
	}
	return signed, int64(s.ttl.Seconds()), nil
}

// PublicJWKs returns the JWKS entries for this service.
// Returns a single-element slice in v1 (multi-key rotation is deferred).
// The JWK is precomputed at construction in NewSupabaseJWTService.
func (s *SupabaseJWTService) PublicJWKs() []JWK {
	return []JWK{s.jwk}
}
