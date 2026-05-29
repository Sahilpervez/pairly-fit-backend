package auth

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// JWKSHandler serves the public JWKS document at GET /.well-known/jwks.json
// and the OIDC discovery document at GET /.well-known/openid-configuration.
//
// It is nil-safe: when svc is nil (soft-fail startup), JWKS returns {"keys":[]}
// and openid-configuration returns empty strings, both with HTTP 200 so Supabase
// does not mark the issuer as permanently unhealthy.
//
// The OIDC discovery document is required by Supabase's Third-Party Auth
// integration: when registering an issuer via the Management API, Supabase
// validates the issuer by fetching <issuer>/.well-known/openid-configuration
// before it ever touches the JWKS URL.
type JWKSHandler struct {
	svc *SupabaseJWTService
}

// NewJWKSHandler creates a JWKSHandler. svc may be nil.
func NewJWKSHandler(svc *SupabaseJWTService) *JWKSHandler {
	return &JWKSHandler{svc: svc}
}

// Register mounts the JWKS + OIDC discovery routes on rg (expected to be the
// root group, served without auth middleware).
func (h *JWKSHandler) Register(rg *gin.RouterGroup) {
	rg.GET("/.well-known/jwks.json", h.jwks)
	rg.GET("/.well-known/openid-configuration", h.openidConfig)
}

func (h *JWKSHandler) jwks(c *gin.Context) {
	c.Header("Cache-Control", "public, max-age=3600")

	var keys []JWK
	if h.svc != nil {
		keys = h.svc.PublicJWKs()
	} else {
		keys = []JWK{}
	}

	// Use encoding/json directly to guarantee the exact shape.
	// gin.JSON also works, but being explicit here makes the handler self-contained.
	body, _ := json.Marshal(map[string]any{"keys": keys})
	c.Data(http.StatusOK, "application/json; charset=utf-8", body)
}

// openidConfig serves the minimal OIDC discovery document Supabase needs to
// register this issuer. The fields included are the ones OIDC Discovery 1.0
// §3 marks REQUIRED plus the algorithm declaration so Supabase knows to use
// ES256 verification.
func (h *JWKSHandler) openidConfig(c *gin.Context) {
	c.Header("Cache-Control", "public, max-age=3600")

	var issuer, jwksURI string
	if h.svc != nil {
		issuer = h.svc.issuer
		jwksURI = strings.TrimRight(issuer, "/") + "/.well-known/jwks.json"
	}

	body, _ := json.Marshal(map[string]any{
		"issuer":                                issuer,
		"jwks_uri":                              jwksURI,
		"response_types_supported":              []string{"id_token"},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{"ES256"},
	})
	c.Data(http.StatusOK, "application/json; charset=utf-8", body)
}
