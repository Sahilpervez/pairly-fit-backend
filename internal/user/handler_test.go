package user

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/platform/cache/cachetest"
	"github.com/pairly/fit-backend/internal/storage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func init() {
	gin.SetMode(gin.TestMode)
}

type fakeBlobStore struct {
	uploadErr       error
	lastKey         string
	lastContentType string
	lastTTL         time.Duration
}

func (s *fakeBlobStore) PresignedUpload(
	_ context.Context,
	key string,
	contentType string,
	ttl time.Duration,
) (storage.UploadResult, error) {
	s.lastKey = key
	s.lastContentType = contentType
	s.lastTTL = ttl
	if s.uploadErr != nil {
		return storage.UploadResult{}, s.uploadErr
	}
	return storage.UploadResult{
		URL:    "https://upload.example.com/" + key,
		Key:    key,
		Fields: map[string]string{},
	}, nil
}

func (s *fakeBlobStore) PublicURL(key string) string {
	return "https://cdn.example.com/" + key
}

func (s *fakeBlobStore) Delete(_ context.Context, _ string) error {
	return nil
}

// buildHandlerEngine creates a test Gin engine with user routes mounted under
// /api/v1. The fake auth middleware injects both context values user handlers
// expect from the production auth middleware.
func buildHandlerEngine(svc *Service, seedUserID uuid.UUID) *gin.Engine {
	r := gin.New()
	rg := r.Group("/api/v1")
	rg.Use(func(c *gin.Context) {
		c.Set("userID", seedUserID.String())
		c.Set("genderVerified", true)
		c.Next()
	})

	h := NewHandler(svc)
	h.Register(rg)
	return r
}

func buildUserTestService(repo UserRepository) *Service {
	return NewService(
		repo,
		&fakeBlobStore{},
		minimalUserConfig(),
		&stubOutbox{},
		cachetest.NewFakeCache(),
		nil)
}

func TestHandler_GetInterests_ReturnsInterestResponseEnvelope(t *testing.T) {
	tests := []struct {
		name      string
		interests []Interest
	}{
		{
			name: "returns snake case interest DTOs",
			interests: []Interest{
				{ID: uuid.New(), Slug: "gym", Label: "Gym", Category: "sport"},
				{ID: uuid.New(), Slug: "yoga", Label: "Yoga", Category: "wellness"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := buildUserTestService(&fakeUserRepository{interestRows: tt.interests})
			engine := buildHandlerEngine(svc, uuid.New())

			req := httptest.NewRequest(http.MethodGet, "/api/v1/interests", nil)
			w := httptest.NewRecorder()
			engine.ServeHTTP(w, req)

			require.Equal(t, http.StatusOK, w.Code)
			var envelope struct {
				Data []InterestResponse `json:"data"`
			}
			require.NoError(t, json.NewDecoder(w.Body).Decode(&envelope))
			require.Len(t, envelope.Data, 2)
			assert.Equal(t, tt.interests[0].ID, envelope.Data[0].ID)
			assert.Equal(t, "gym", envelope.Data[0].Slug)
			assert.Equal(t, "Gym", envelope.Data[0].Label)
			assert.Equal(t, "sport", envelope.Data[0].Category)
		})
	}
}

func TestHandler_GetMe_ReturnsPhotoObjects(t *testing.T) {
	userID := uuid.New()
	photoA := uuid.New()
	photoB := uuid.New()

	tests := []struct {
		name   string
		photos []Photo
	}{
		{
			name: "returns id url and position for photos",
			photos: []Photo{
				{ID: photoA, UserID: userID, URL: "https://cdn.example.com/0.jpg", Position: 0},
				{ID: photoB, UserID: userID, URL: "https://cdn.example.com/1.jpg", Position: 1},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := buildUserTestService(&fakeUserRepository{photos: tt.photos})
			engine := buildHandlerEngine(svc, userID)

			req := httptest.NewRequest(http.MethodGet, "/api/v1/profile/me", nil)
			w := httptest.NewRecorder()
			engine.ServeHTTP(w, req)

			require.Equal(t, http.StatusOK, w.Code)
			assert.Contains(t, w.Body.String(), `"photos":[{"id":`)

			var envelope struct {
				Data ProfileResponse `json:"data"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &envelope))
			require.Len(t, envelope.Data.Photos, 2)
			assert.Equal(t, photoA, envelope.Data.Photos[0].ID)
			assert.Equal(t, "https://cdn.example.com/0.jpg", envelope.Data.Photos[0].URL)
			assert.Equal(t, 0, envelope.Data.Photos[0].Position)
			assert.Equal(t, photoB, envelope.Data.Photos[1].ID)
			assert.Equal(t, "https://cdn.example.com/1.jpg", envelope.Data.Photos[1].URL)
			assert.Equal(t, 1, envelope.Data.Photos[1].Position)
		})
	}
}

func postPhotoPresign(engine *gin.Engine, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/profile/me/photos/presign",
		strings.NewReader(body),
	)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	return w
}

func TestHandler_PresignPhotoUpload(t *testing.T) {
	userID := uuid.New()

	tests := []struct {
		name       string
		body       string
		repo       UserRepository
		seedUserID *uuid.UUID
		wantStatus int
	}{
		{
			name:       "happy path",
			body:       `{"content_type":"image/jpeg"}`,
			repo:       &fakeUserRepository{},
			seedUserID: &userID,
			wantStatus: http.StatusOK,
		},
		{
			name:       "missing content type",
			body:       `{}`,
			repo:       &fakeUserRepository{},
			seedUserID: &userID,
			wantStatus: http.StatusUnprocessableEntity,
		},
		{
			name:       "invalid content type",
			body:       `{"content_type":"image/gif"}`,
			repo:       &fakeUserRepository{},
			seedUserID: &userID,
			wantStatus: http.StatusUnprocessableEntity,
		},
		{
			name:       "photo limit reached",
			body:       `{"content_type":"image/png"}`,
			repo:       &fakeUserRepository{photos: make([]Photo, 6)},
			seedUserID: &userID,
			wantStatus: http.StatusUnprocessableEntity,
		},
		{
			name:       "no user middleware",
			body:       `{"content_type":"image/jpeg"}`,
			repo:       &fakeUserRepository{},
			seedUserID: nil,
			wantStatus: http.StatusUnauthorized,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := buildUserTestService(tt.repo)

			r := gin.New()
			rg := r.Group("/api/v1")
			if tt.seedUserID != nil {
				rg.Use(func(c *gin.Context) {
					c.Set("userID", tt.seedUserID.String())
					c.Set("genderVerified", true)
					c.Next()
				})
			}
			NewHandler(svc).Register(rg)

			w := postPhotoPresign(r, tt.body)
			require.Equal(t, tt.wantStatus, w.Code)

			if tt.wantStatus != http.StatusOK {
				return
			}

			var envelope struct {
				Data PhotoPresignResponse `json:"data"`
			}
			require.NoError(t, json.NewDecoder(w.Body).Decode(&envelope))

			resp := envelope.Data
			assert.NotEmpty(t, resp.UploadURL)
			assert.NotEmpty(t, resp.PublicURL)
			assert.NotEmpty(t, resp.Key)
			assert.Equal(t, 3600, resp.ExpiresIn)
			assert.True(t, strings.HasPrefix(resp.Key, "profile-photos/"+userID.String()+"/"))
		})
	}
}

func TestHandler_OnboardingPhotos_PhotoLimitReachedReturns422(t *testing.T) {
	userID := uuid.New()
	svc := buildUserTestService(&fakeUserRepository{photos: make([]Photo, 6)})
	engine := buildHandlerEngine(svc, userID)

	req := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/onboarding/photos",
		strings.NewReader(`{"url":"https://cdn.example.com/a.jpg","position":0}`),
	)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)

	assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
}

func TestHandler_PatchWomenOnlyMode(t *testing.T) {
	userID := uuid.New()

	tests := []struct {
		name                   string
		verifiedGender         string
		body                   string
		wantStatus             int
		wantGenderLookupCalls  int
		wantSetWomenOnlyCalls  int
		wantLastWomenOnlyValue bool
	}{
		{
			name:                   "verified female can enable",
			verifiedGender:         "female",
			body:                   `{"enabled":true}`,
			wantStatus:             http.StatusNoContent,
			wantGenderLookupCalls:  1,
			wantSetWomenOnlyCalls:  1,
			wantLastWomenOnlyValue: true,
		},
		{
			name:                  "male cannot enable",
			verifiedGender:        "male",
			body:                  `{"enabled":true}`,
			wantStatus:            http.StatusForbidden,
			wantGenderLookupCalls: 1,
		},
		{
			name:                  "unverified cannot enable",
			verifiedGender:        "unverified",
			body:                  `{"enabled":true}`,
			wantStatus:            http.StatusForbidden,
			wantGenderLookupCalls: 1,
		},
		{
			name:                  "unverified can disable without gender lookup",
			verifiedGender:        "unverified",
			body:                  `{"enabled":false}`,
			wantStatus:            http.StatusNoContent,
			wantSetWomenOnlyCalls: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := &fakeUserRepository{verifiedGender: tt.verifiedGender}
			svc := buildUserTestService(repo)
			engine := buildHandlerEngine(svc, userID)

			req := httptest.NewRequest(
				http.MethodPatch,
				"/api/v1/profile/me/women-only",
				strings.NewReader(tt.body),
			)
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			engine.ServeHTTP(w, req)

			require.Equal(t, tt.wantStatus, w.Code)
			assert.Equal(t, tt.wantGenderLookupCalls, repo.getVerifiedGenderCalls)
			assert.Equal(t, tt.wantSetWomenOnlyCalls, repo.setWomenOnlyCalls)
			assert.Equal(t, tt.wantLastWomenOnlyValue, repo.lastWomenOnlyEnabled)

			if tt.wantStatus != http.StatusForbidden {
				return
			}

			var envelope struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			require.NoError(t, json.NewDecoder(w.Body).Decode(&envelope))
			assert.Equal(t, "forbidden", envelope.Error.Code)
		})
	}
}
