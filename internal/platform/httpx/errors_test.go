package httpx

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWriteError_QuotaExceeded(t *testing.T) {
	gin.SetMode(gin.TestMode)

	r := gin.New()
	r.GET("/quota", func(c *gin.Context) {
		WriteError(c, ErrQuotaExceeded)
	})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/quota", nil)
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusTooManyRequests, w.Code)

	var envelope errorEnvelope
	require.NoError(t, json.NewDecoder(w.Body).Decode(&envelope))
	assert.Equal(t, "quota_exceeded", envelope.Error.Code)
	assert.Equal(t, "quota_exceeded", envelope.Error.Message)
}

func TestWriteError_Gone(t *testing.T) {
	gin.SetMode(gin.TestMode)

	r := gin.New()
	r.GET("/gone", func(c *gin.Context) {
		WriteError(c, ErrGone)
	})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/gone", nil)
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusGone, w.Code)

	var envelope errorEnvelope
	require.NoError(t, json.NewDecoder(w.Body).Decode(&envelope))
	assert.Equal(t, "gone", envelope.Error.Code)
}

func TestCoded_OverridesCodeKeepsStatus(t *testing.T) {
	gin.SetMode(gin.TestMode)

	r := gin.New()
	r.GET("/x", func(c *gin.Context) {
		WriteError(c, Coded("custom_code", fmt.Errorf("%w: x", ErrConflict)))
	})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusConflict, w.Code, "bucket status must be unchanged")

	var envelope errorEnvelope
	require.NoError(t, json.NewDecoder(w.Body).Decode(&envelope))
	assert.Equal(t, "custom_code", envelope.Error.Code)
}

func TestCoded_UnwrapsForErrorsIs(t *testing.T) {
	err := Coded("x", fmt.Errorf("%w: y", ErrNotFound))
	assert.True(t, errors.Is(err, ErrNotFound))
}

// TestWriteError_PlainSentinel_Unaffected is a regression guard: an unwrapped
// bucket sentinel (no Coded wrapper) must still produce the bucket's
// hardcoded fallback code, exactly as before B1.
func TestWriteError_PlainSentinel_Unaffected(t *testing.T) {
	gin.SetMode(gin.TestMode)

	r := gin.New()
	r.GET("/x", func(c *gin.Context) {
		WriteError(c, ErrConflict)
	})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusConflict, w.Code)

	var envelope errorEnvelope
	require.NoError(t, json.NewDecoder(w.Body).Decode(&envelope))
	assert.Equal(t, "conflict", envelope.Error.Code)
}

func TestServiceUnavailable(t *testing.T) {
	gin.SetMode(gin.TestMode)

	r := gin.New()
	r.GET("/x", func(c *gin.Context) {
		ServiceUnavailable(c, "x")
	})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusServiceUnavailable, w.Code)

	var envelope errorEnvelope
	require.NoError(t, json.NewDecoder(w.Body).Decode(&envelope))
	assert.Equal(t, "service_unavailable", envelope.Error.Code)
}

func TestUnauthorizedCoded(t *testing.T) {
	gin.SetMode(gin.TestMode)

	r := gin.New()
	r.GET("/x", func(c *gin.Context) {
		UnauthorizedCoded(c, "account_deleted", "x")
	})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusUnauthorized, w.Code)

	var envelope errorEnvelope
	require.NoError(t, json.NewDecoder(w.Body).Decode(&envelope))
	assert.Equal(t, "account_deleted", envelope.Error.Code,
		"UnauthorizedCoded must not use the hardcoded \"unauthorized\" code Unauthorized() produces")
}
