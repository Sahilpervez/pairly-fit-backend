package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

func corsRequest(t *testing.T, allowed []string, method, origin string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)

	r := gin.New()
	r.Use(CORS(allowed))
	r.GET("/test", func(c *gin.Context) { c.Status(http.StatusOK) })

	req := httptest.NewRequest(method, "/test", nil)
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestCORS_WildcardAllowsAnyOrigin(t *testing.T) {
	w := corsRequest(t, []string{"*"}, http.MethodGet, "https://evil.example")
	assert.Equal(t, "*", w.Header().Get("Access-Control-Allow-Origin"))
}

// GAPS #9: with an explicit allowlist, an unlisted origin must get no
// Allow-Origin header — that absence is what makes the browser block it.
func TestCORS_UnlistedOriginGetsNoAllowOriginHeader(t *testing.T) {
	w := corsRequest(t, []string{"https://admin.pairly.fit"}, http.MethodGet, "https://evil.example")
	assert.Empty(t, w.Header().Get("Access-Control-Allow-Origin"))
}

func TestCORS_ListedOriginIsEchoedWithVary(t *testing.T) {
	w := corsRequest(t, []string{"https://admin.pairly.fit", "https://pairly.fit"}, http.MethodGet, "https://pairly.fit")
	assert.Equal(t, "https://pairly.fit", w.Header().Get("Access-Control-Allow-Origin"))
	assert.Equal(t, "Origin", w.Header().Get("Vary"), "responses vary by Origin and must not be cross-cached")
}

// A wildcard must never be echoed back for a request whose origin was rejected.
func TestCORS_NoOriginHeaderWithAllowlist(t *testing.T) {
	w := corsRequest(t, []string{"https://pairly.fit"}, http.MethodGet, "")
	assert.Empty(t, w.Header().Get("Access-Control-Allow-Origin"))
}

func TestCORS_PreflightShortCircuits(t *testing.T) {
	w := corsRequest(t, []string{"https://pairly.fit"}, http.MethodOptions, "https://pairly.fit")
	assert.Equal(t, http.StatusNoContent, w.Code)
	assert.Equal(t, "https://pairly.fit", w.Header().Get("Access-Control-Allow-Origin"))
}

// An all-blank list is a misconfiguration; falling back to the wildcard beats
// silently blocking every browser client.
func TestCORS_EmptyListFallsBackToWildcard(t *testing.T) {
	w := corsRequest(t, []string{"", "   "}, http.MethodGet, "https://anything.example")
	assert.Equal(t, "*", w.Header().Get("Access-Control-Allow-Origin"))
}
