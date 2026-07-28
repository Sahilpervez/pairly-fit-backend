package auth

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/pairly/fit-backend/internal/config"
)

// JWKSCache caches JWKS keys fetched from OAuth providers.
type JWKSCache struct {
	mu        sync.RWMutex
	keys      map[string]any
	fetchedAt time.Time
	ttl       time.Duration
}

func NewJWKSCache(ttl time.Duration) *JWKSCache {
	return &JWKSCache{keys: make(map[string]any), ttl: ttl}
}

func (c *JWKSCache) Get(kid string) (any, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.keys != nil && time.Since(c.fetchedAt) < c.ttl {
		k, ok := c.keys[kid]
		return k, ok
	}
	return nil, false
}

func (c *JWKSCache) Set(keys map[string]any) {
	c.mu.Lock()
	c.keys = keys
	c.fetchedAt = time.Now()
	c.mu.Unlock()
}

var googleJWKSCache = NewJWKSCache(1 * time.Hour)
var appleJWKSCache = NewJWKSCache(1 * time.Hour)

// VerifyGoogleToken verifies a Google ID token and returns the embedded claims.
func VerifyGoogleToken(ctx context.Context, idToken string, clientIDs []string) (*OAuthClaims, error) {
	claims, err := verifyOIDCToken(ctx, idToken, clientIDs,
		"https://accounts.google.com",
		"https://www.googleapis.com/oauth2/v3/certs")
	if err != nil {
		return nil, err
	}
	return &OAuthClaims{
		Subject: claims.Subject,
		Email:   claims.Email,
		Name:    claims.Name,
	}, nil
}

// VerifyAppleToken verifies an Apple Sign In token and returns the embedded claims.
// Apple verification is JWKS-only — the team ID, key ID and private key are
// used for server-to-server calls (token revocation), which this API does not
// make. They used to be threaded in here and ignored (GAPS #15); re-add them
// as real parameters if a revocation path is ever implemented.
func VerifyAppleToken(ctx context.Context, idToken string, clientIDs []string) (*OAuthClaims, error) {
	claims, err := verifyOIDCToken(ctx, idToken, clientIDs,
		"https://appleid.apple.com",
		"https://appleid.apple.com/auth/keys")
	if err != nil {
		return nil, err
	}
	return &OAuthClaims{
		Subject: claims.Subject,
		Email:   claims.Email,
		Name:    claims.Name,
	}, nil
}

// OIDCClaims implements jwt.Claims from golang-jwt/v5.
type OIDCClaims struct {
	Subject        string
	Email          string           `json:"email,omitempty"`
	Name           string           `json:"name,omitempty"`
	Issuer         string           `json:"iss"`
	Audience       jwt.ClaimStrings `json:"aud"`
	ExpirationTime *jwt.NumericDate `json:"exp"`
	IssuedAt       *jwt.NumericDate `json:"iat"`
}

func (c *OIDCClaims) GetExpirationTime() (*jwt.NumericDate, error) { return c.ExpirationTime, nil }
func (c *OIDCClaims) GetIssuedAt() (*jwt.NumericDate, error)       { return c.IssuedAt, nil }
func (c *OIDCClaims) GetNotBefore() (*jwt.NumericDate, error)      { return nil, nil }
func (c *OIDCClaims) GetIssuer() (string, error)                   { return c.Issuer, nil }
func (c *OIDCClaims) GetSubject() (string, error)                  { return c.Subject, nil }
func (c *OIDCClaims) GetAudience() (jwt.ClaimStrings, error)       { return c.Audience, nil }

// verifyOIDCToken verifies an OIDC ID token using JWKS.
func verifyOIDCToken(ctx context.Context, idToken string, clientIDs []string, issuer, jwksURL string) (*OIDCClaims, error) {
	if idToken == "" {
		return nil, errors.New("missing id token")
	}

	// Parse without verification to get the kid from the header.
	parser := jwt.NewParser()
	token, _, err := parser.ParseUnverified(idToken, &OIDCClaims{})
	if err != nil {
		return nil, fmt.Errorf("parsing token header: %w", err)
	}

	kid, ok := token.Header["kid"].(string)
	if !ok {
		return nil, errors.New("missing kid in token header")
	}

	key, ok := getJWKSKey(ctx, jwksURL, kid)
	if !ok {
		return nil, errors.New("key not found in JWKS")
	}

	rsaKey, ok := key.(jwksKey)
	if !ok {
		return nil, errors.New("key type mismatch")
	}

	pubKey, err := rsaKey.RSAKey()
	if err != nil {
		return nil, fmt.Errorf("parsing RSA key: %w", err)
	}

	if len(clientIDs) == 0 {
		return nil, errors.New("no audience configured")
	}

	verifiedToken, err := jwt.ParseWithClaims(idToken, &OIDCClaims{}, func(t *jwt.Token) (any, error) {
		return pubKey, nil
	}, jwt.WithAudience(clientIDs[0]), jwt.WithIssuer(issuer))
	if err != nil {
		return nil, fmt.Errorf("verifying token: %w", err)
	}

	claims, ok := verifiedToken.Claims.(*OIDCClaims)
	if !ok {
		return nil, errors.New("invalid token claims type")
	}
	_ = verifiedToken.Valid // ensure token is valid (ParseWithClaims validates)

	return claims, nil
}

// jwksKey represents a parsed JWK key from a JWKS endpoint.
type jwksKey struct {
	Kid string `json:"kid"`
	Kty string `json:"kty"`
	Alg string `json:"alg"`
	Use string `json:"use"`
	N   string `json:"n"`
	E   string `json:"e"`
}

// getJWKSKey fetches the JWKS from the given URL and returns the key with the given kid.
func getJWKSKey(ctx context.Context, jwksURL, kid string) (any, bool) {
	var cache *JWKSCache
	switch jwksURL {
	case "https://www.googleapis.com/oauth2/v3/certs":
		cache = googleJWKSCache
	case "https://appleid.apple.com/auth/keys":
		cache = appleJWKSCache
	default:
		return nil, false
	}

	if k, ok := cache.Get(kid); ok {
		return k, true
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, jwksURL, nil)
	if err != nil {
		return nil, false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, false
	}
	defer func() { _ = resp.Body.Close() }()

	var jwks struct {
		Keys []jwksKey `json:"keys"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&jwks); err != nil {
		return nil, false
	}

	keyMap := make(map[string]any)
	for _, k := range jwks.Keys {
		keyMap[k.Kid] = k
	}
	cache.Set(keyMap)

	key, ok := keyMap[kid]
	return key, ok
}

// RSAKey converts a jwksKey into an rsa.PublicKey.
func (k jwksKey) RSAKey() (*rsa.PublicKey, error) {
	nBytes, err := base64.RawURLEncoding.DecodeString(k.N)
	if err != nil {
		return nil, err
	}
	eBytes, err := base64.RawURLEncoding.DecodeString(k.E)
	if err != nil {
		return nil, err
	}

	n := new(big.Int).SetBytes(nBytes)
	e := 0
	for _, b := range eBytes {
		e = e<<8 + int(b)
	}

	return &rsa.PublicKey{N: n, E: e}, nil
}

// OAuthClaims is the internal representation of OAuth claims (defined in dto.go).

// NormalizeEmail normalizes an email address (lowercase, trim spaces).
func NormalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// OAuthProvider identifies a supported OAuth provider.
type OAuthProvider struct {
	Name   string
	Config *config.Config
}

// OAuthProviders returns the supported OAuth providers.
func OAuthProviders(cfg *config.Config) map[string]*OAuthProvider {
	return map[string]*OAuthProvider{
		"google": {Name: "google", Config: cfg},
		"apple":  {Name: "apple", Config: cfg},
	}
}
