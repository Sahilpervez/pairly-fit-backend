package discovery

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/platform/cache/cachetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHandler_Swipe_QuotaExceededReturns429(t *testing.T) {
	gin.SetMode(gin.TestMode)

	userID := uuid.New()
	targetID := uuid.New()
	repo := &fakeDiscoveryRepo{
		tryConsumeQuota: func(_ context.Context, _ uuid.UUID, _ bool) (bool, *DailyQuota, error) {
			return false, &DailyQuota{}, nil
		},
	}
	svc := NewService(repo, &fakeUserRepository{}, nil, nil, minimalConfig(), cachetest.NewFakeCache())

	r := gin.New()
	rg := r.Group("/api/v1")
	rg.Use(func(c *gin.Context) {
		c.Set("userID", userID.String())
		c.Next()
	})
	NewHandler(svc).Register(rg)

	body := `{"target_id":"` + targetID.String() + `","action":"like"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/discovery/swipe", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusTooManyRequests, w.Code)

	var envelope struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&envelope))
	assert.Equal(t, "quota_exceeded", envelope.Error.Code)
	assert.Equal(t, "quota_exceeded", envelope.Error.Message)
}
