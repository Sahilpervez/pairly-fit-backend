package event

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pairly/fit-backend/internal/platform/httpx"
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

func TestListEvents_MineTrue_FiltersToHost(t *testing.T) {
	userID := uuid.New()

	var captured ListEventsParams
	repo := &fakeEventRepo{
		listEventsFn: func(_ context.Context, params ListEventsParams) ([]Event, error) {
			captured = params
			return nil, nil
		},
	}
	svc := NewService(repo, &fakeMeetups{})
	r := newTestRouter(userID, svc)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/events?mine=true", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	require.NotNil(t, captured.HostID)
	assert.Equal(t, userID, *captured.HostID)
}

func TestListEvents_LimitCappedAt50(t *testing.T) {
	userID := uuid.New()

	var captured ListEventsParams
	repo := &fakeEventRepo{
		listEventsFn: func(_ context.Context, params ListEventsParams) ([]Event, error) {
			captured = params
			return nil, nil
		},
	}
	svc := NewService(repo, &fakeMeetups{})
	r := newTestRouter(userID, svc)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/events?limit=500", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, 50, captured.Limit)

	var body struct {
		Meta struct {
			Limit int `json:"limit"`
		} `json:"meta"`
	}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&body))
	assert.Equal(t, 50, body.Meta.Limit)
}

func TestListParticipants_EmptyReturns200NotNull(t *testing.T) {
	userID := uuid.New()

	repo := &fakeEventRepo{
		getEventFn: func(_ context.Context, id uuid.UUID) (*Event, error) {
			return &Event{ID: id, HostID: userID}, nil
		},
		listParticipantsFn: func(_ context.Context, _ uuid.UUID, _ []string) ([]ParticipantRow, error) {
			return nil, nil
		},
	}
	svc := NewService(repo, &fakeMeetups{})
	r := newTestRouter(userID, svc)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/events/"+uuid.New().String()+"/participants", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"data":[]}`, w.Body.String())
}

// TestGetMyMeetup_RouteDoesNotShadowCreateMeetup is a routing smoke test:
// GET /events/:id/meetups/me and POST /events/:id/meetups must both resolve
// to their intended handlers (guards against a future route-tree refactor).
func TestGetMyMeetup_RouteDoesNotShadowCreateMeetup(t *testing.T) {
	userID := uuid.New()
	eventID := uuid.New()

	getMyMeetupCalled := false
	createMeetupCalled := false
	repo := &fakeEventRepo{
		getEventFn: func(_ context.Context, id uuid.UUID) (*Event, error) {
			return &Event{ID: id, HostID: userID, Status: "open"}, nil
		},
	}
	meetups := &fakeMeetups{
		getFn: func(_ context.Context, _, _ uuid.UUID) (MeetupResponse, error) {
			getMyMeetupCalled = true
			return MeetupResponse{}, httpx.Coded("meetup_not_found", fmt.Errorf("%w: meetup not found", httpx.ErrNotFound))
		},
		createFn: func(_ context.Context, _, _, _ uuid.UUID) (MeetupResponse, error) {
			createMeetupCalled = true
			return MeetupResponse{ID: uuid.New()}, nil
		},
	}
	svc := NewService(repo, meetups)
	r := newTestRouter(userID, svc)

	getReq := httptest.NewRequest(http.MethodGet, "/api/v1/events/"+eventID.String()+"/meetups/me", nil)
	getW := httptest.NewRecorder()
	r.ServeHTTP(getW, getReq)
	assert.Equal(t, http.StatusNotFound, getW.Code, "no meetup exists yet; must be meetup_not_found, not a route miss")
	assert.True(t, getMyMeetupCalled)

	body := `{"attendee_id":"` + uuid.New().String() + `"}`
	postReq := httptest.NewRequest(http.MethodPost, "/api/v1/events/"+eventID.String()+"/meetups", strings.NewReader(body))
	postReq.Header.Set("Content-Type", "application/json")
	postW := httptest.NewRecorder()
	r.ServeHTTP(postW, postReq)
	assert.Equal(t, http.StatusCreated, postW.Code)
	assert.True(t, createMeetupCalled)
}
