package qr

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestRouter(userID uuid.UUID, svc *Service) *gin.Engine {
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

func TestGetQRImage_ReturnsJSONBodyAndXQRTokenHeader(t *testing.T) {
	attendeeID := uuid.New()
	meetupID := uuid.New()
	expiresAt := time.Now().Add(time.Hour).Truncate(time.Second)
	m := &Meetup{ID: meetupID, AttendeeID: attendeeID, QRToken: "tok123", QRExpiresAt: expiresAt}

	repo := &fakeQRRepo{
		getMeetupFn: func(_ context.Context, _ uuid.UUID) (*Meetup, error) {
			return m, nil
		},
	}
	svc := NewService(repo, "secret")
	r := newTestRouter(attendeeID, svc)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/meetups/"+meetupID.String()+"/qr", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Header().Get("Content-Type"), "application/json")
	assert.Equal(t, "tok123", w.Header().Get("X-QR-Token"))

	var body struct {
		Data QRTokenResponse `json:"data"`
	}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&body))
	assert.Equal(t, "tok123", body.Data.QRToken)
}

func TestGetQRImage_NotAttendee_Returns403WithCode(t *testing.T) {
	meetupID := uuid.New()
	m := &Meetup{ID: meetupID, AttendeeID: uuid.New()}

	repo := &fakeQRRepo{
		getMeetupFn: func(_ context.Context, _ uuid.UUID) (*Meetup, error) {
			return m, nil
		},
	}
	svc := NewService(repo, "secret")
	r := newTestRouter(uuid.New() /* not attendee */, svc)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/meetups/"+meetupID.String()+"/qr", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusForbidden, w.Code)

	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&body))
	assert.Equal(t, "not_meetup_attendee", body.Error.Code)
}
