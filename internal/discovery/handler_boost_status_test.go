package discovery

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/platform/cache/cachetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newBoostStatusRouter(svc *Service, userID uuid.UUID) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	rg := r.Group("/api/v1")
	rg.Use(func(c *gin.Context) {
		c.Set("userID", userID.String())
		c.Next()
	})
	NewHandler(svc).Register(rg)
	return r
}

func TestGetBoostStatus_Active_ReturnsPayload(t *testing.T) {
	userID := uuid.New()
	boostID := uuid.New()
	expiresAt := time.Now().Add(10 * time.Minute).UTC().Truncate(time.Second)

	repo := &fakeDiscoveryRepo{
		getBoost: func(_ context.Context, uid uuid.UUID) (*Boost, error) {
			require.Equal(t, userID, uid)
			return &Boost{ID: boostID, UserID: userID, Kind: "boost", ExpiresAt: expiresAt}, nil
		},
	}
	svc := NewService(repo, &fakeUserRepository{}, nil, nil, minimalConfig(), cachetest.NewFakeCache())
	r := newBoostStatusRouter(svc, userID)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/discovery/boost", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)

	var envelope struct {
		Data BoostStatusResponse `json:"data"`
	}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&envelope))
	assert.Equal(t, boostID, envelope.Data.ID)
	assert.Equal(t, "boost", envelope.Data.Kind)
	assert.True(t, expiresAt.Equal(envelope.Data.ExpiresAt))
}

func TestGetBoostStatus_None_404(t *testing.T) {
	userID := uuid.New()
	repo := &fakeDiscoveryRepo{
		getBoost: func(_ context.Context, _ uuid.UUID) (*Boost, error) {
			return nil, nil
		},
	}
	svc := NewService(repo, &fakeUserRepository{}, nil, nil, minimalConfig(), cachetest.NewFakeCache())
	r := newBoostStatusRouter(svc, userID)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/discovery/boost", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusNotFound, w.Code)
}
