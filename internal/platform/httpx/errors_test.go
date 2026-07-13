package httpx

import (
	"encoding/json"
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
