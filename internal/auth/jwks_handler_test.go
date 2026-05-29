package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func init() {
	gin.SetMode(gin.TestMode)
}

// newTestEngine creates a minimal gin engine with the JWKS handler registered.
func newTestEngine(svc *SupabaseJWTService) *gin.Engine {
	r := gin.New()
	h := NewJWKSHandler(svc)
	h.Register(r.Group(""))
	return r
}

// TestJWKSHandler_KeyLoaded verifies the response shape when a key is loaded.
func TestJWKSHandler_KeyLoaded(t *testing.T) {
	cfg, _ := buildES256Cfg(t, time.Hour)
	svc, err := NewSupabaseJWTService(cfg)
	require.NoError(t, err)

	r := newTestEngine(svc)
	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodGet, "/.well-known/jwks.json", nil)
	r.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)

	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))

	keys, ok := body["keys"].([]any)
	require.True(t, ok, "keys must be a JSON array")
	require.Len(t, keys, 1, "must have exactly one key entry")

	jwk, ok := keys[0].(map[string]any)
	require.True(t, ok)

	assert.Equal(t, "EC", jwk["kty"])
	assert.Equal(t, "ES256", jwk["alg"])
	assert.Equal(t, "P-256", jwk["crv"])
	assert.Equal(t, "sig", jwk["use"])
	assert.NotEmpty(t, jwk["kid"])
	assert.NotEmpty(t, jwk["x"])
	assert.NotEmpty(t, jwk["y"])
}

// TestJWKSHandler_SoftFail verifies that a nil service returns {"keys":[]}.
func TestJWKSHandler_SoftFail(t *testing.T) {
	r := newTestEngine(nil)
	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodGet, "/.well-known/jwks.json", nil)
	r.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)

	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))

	keys, ok := body["keys"].([]any)
	require.True(t, ok, "keys must be a JSON array (not null)")
	assert.Empty(t, keys, "keys array must be empty in soft-fail mode")
}

// TestJWKSHandler_CacheControlHeader verifies Cache-Control when a key is loaded.
func TestJWKSHandler_CacheControlHeader(t *testing.T) {
	cfg, _ := buildES256Cfg(t, time.Hour)
	svc, err := NewSupabaseJWTService(cfg)
	require.NoError(t, err)

	r := newTestEngine(svc)
	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodGet, "/.well-known/jwks.json", nil)
	r.ServeHTTP(w, req)

	assert.Equal(t, "public, max-age=3600", w.Header().Get("Cache-Control"))
}

// TestJWKSHandler_CacheControlHeader_SoftFail verifies Cache-Control in soft-fail mode.
func TestJWKSHandler_CacheControlHeader_SoftFail(t *testing.T) {
	r := newTestEngine(nil)
	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodGet, "/.well-known/jwks.json", nil)
	r.ServeHTTP(w, req)

	assert.Equal(t, "public, max-age=3600", w.Header().Get("Cache-Control"))
}

// TestJWKSHandler_ContentType verifies the Content-Type header.
func TestJWKSHandler_ContentType(t *testing.T) {
	r := newTestEngine(nil)
	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodGet, "/.well-known/jwks.json", nil)
	r.ServeHTTP(w, req)

	assert.Contains(t, w.Header().Get("Content-Type"), "application/json")
}

// TestJWKSHandler_OpenIDConfig verifies the OIDC discovery doc when a key is
// loaded: issuer + jwks_uri are derived from the service issuer, and the
// algorithm declaration is ES256. Supabase's Third-Party Auth registration
// fetches this document before it ever touches the JWKS URL.
func TestJWKSHandler_OpenIDConfig(t *testing.T) {
	cfg, _ := buildES256Cfg(t, time.Hour)
	svc, err := NewSupabaseJWTService(cfg)
	require.NoError(t, err)

	r := newTestEngine(svc)
	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodGet, "/.well-known/openid-configuration", nil)
	r.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "public, max-age=3600", w.Header().Get("Cache-Control"))
	assert.Contains(t, w.Header().Get("Content-Type"), "application/json")

	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))

	assert.Equal(t, cfg.Supabase.JWKSIssuer, body["issuer"])
	assert.Equal(t, cfg.Supabase.JWKSIssuer+"/.well-known/jwks.json", body["jwks_uri"])

	algs, ok := body["id_token_signing_alg_values_supported"].([]any)
	require.True(t, ok, "id_token_signing_alg_values_supported must be a JSON array")
	require.Len(t, algs, 1)
	assert.Equal(t, "ES256", algs[0])
}

// TestJWKSHandler_OpenIDConfig_SoftFail verifies the discovery doc still
// returns HTTP 200 with empty issuer/jwks_uri when the service is nil, so
// Supabase does not mark the issuer permanently unhealthy.
func TestJWKSHandler_OpenIDConfig_SoftFail(t *testing.T) {
	r := newTestEngine(nil)
	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodGet, "/.well-known/openid-configuration", nil)
	r.ServeHTTP(w, req)

	assert.Equal(t, http.StatusOK, w.Code)

	var body map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))

	assert.Equal(t, "", body["issuer"])
	assert.Equal(t, "", body["jwks_uri"])
}
