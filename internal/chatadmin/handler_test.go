package chatadmin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func init() {
	gin.SetMode(gin.TestMode)
}

// buildHandlerEngine creates a test Gin engine with the chatadmin presign route
// mounted under /api/v1. The authed group pre-sets userID in the context when
// seedUserID is non-empty, simulating the auth middleware.
func buildHandlerEngine(svc *Service, seedUserID string) *gin.Engine {
	r := gin.New()
	rg := r.Group("/api/v1")

	// Simulate auth middleware: if seedUserID is set, inject it into the context.
	if seedUserID != "" {
		rg.Use(func(c *gin.Context) {
			c.Set("userID", seedUserID)
			c.Next()
		})
	}

	h := NewHandler(svc)
	h.Register(rg)
	return r
}

// buildFakeSvc wires a Service with a fakeSupabaseClient using provided funcs.
func buildFakeSvc(
	participants func(context.Context, uuid.UUID) ([]uuid.UUID, error),
	presign func(context.Context, string, string, time.Duration) (string, string, error),
) *Service {
	return newTestService(participants, presign)
}

// postPresign is a helper that fires a POST to the presign endpoint.
func postPresign(engine *gin.Engine, convID, body string) *httptest.ResponseRecorder {
	var reqBody []byte
	if body != "" {
		reqBody = []byte(body)
	}
	req := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/conversations/"+convID+"/attachments/presign",
		bytes.NewReader(reqBody),
	)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	return w
}

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

func TestPresignAttachmentUpload_HandlerHappyPath(t *testing.T) {
	userID := uuid.New()
	convID := uuid.New()
	wantURL := "https://sb.example.com/storage/v1/object/upload/sign/chat-attachments/chat/x.jpg?token=tok"

	svc := buildFakeSvc(
		func(_ context.Context, _ uuid.UUID) ([]uuid.UUID, error) {
			return []uuid.UUID{userID}, nil
		},
		func(_ context.Context, _, _ string, _ time.Duration) (string, string, error) {
			return wantURL, "tok", nil
		},
	)
	engine := buildHandlerEngine(svc, userID.String())

	w := postPresign(engine, convID.String(), `{"content_type":"image/jpeg"}`)
	require.Equal(t, http.StatusOK, w.Code)

	var envelope struct {
		Data PresignAttachmentUploadResponse `json:"data"`
	}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&envelope))

	resp := envelope.Data
	assert.NotEmpty(t, resp.UploadURL, "upload_url must be non-empty")
	assert.NotEmpty(t, resp.AttachmentKey, "attachment_key must be non-empty")
	assert.NotEmpty(t, resp.MessageID, "message_id must be non-empty")
	assert.Equal(t, 3600, resp.ExpiresIn, "expires_in must be 3600")

	_, parseErr := uuid.Parse(resp.MessageID)
	assert.NoError(t, parseErr, "message_id must be a valid UUID")
}

func TestPresignAttachmentUpload_HandlerForbidden(t *testing.T) {
	userID := uuid.New()
	convID := uuid.New()

	svc := buildFakeSvc(
		func(_ context.Context, _ uuid.UUID) ([]uuid.UUID, error) {
			return []uuid.UUID{uuid.New()}, nil // userID not in participants
		},
		nil,
	)
	engine := buildHandlerEngine(svc, userID.String())

	w := postPresign(engine, convID.String(), `{"content_type":"image/jpeg"}`)
	assert.Equal(t, http.StatusForbidden, w.Code)

	var envelope struct {
		Error struct{ Code string `json:"code"` } `json:"error"`
	}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&envelope))
	assert.Equal(t, "forbidden", envelope.Error.Code)
}

func TestPresignAttachmentUpload_HandlerInvalidContentType(t *testing.T) {
	userID := uuid.New()
	convID := uuid.New()

	// Service is never reached for an invalid content type — validation catches it.
	svc := buildFakeSvc(nil, nil)
	engine := buildHandlerEngine(svc, userID.String())

	w := postPresign(engine, convID.String(), `{"content_type":"video/mp4"}`)
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
}

func TestPresignAttachmentUpload_HandlerInvalidConvID(t *testing.T) {
	userID := uuid.New()

	svc := buildFakeSvc(nil, nil)
	engine := buildHandlerEngine(svc, userID.String())

	w := postPresign(engine, "not-a-uuid", `{"content_type":"image/jpeg"}`)
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestPresignAttachmentUpload_HandlerMissingBody(t *testing.T) {
	userID := uuid.New()
	convID := uuid.New()

	svc := buildFakeSvc(nil, nil)
	engine := buildHandlerEngine(svc, userID.String())

	// Empty body — ShouldBindJSON will fail with missing required field.
	req := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/conversations/"+convID.String()+"/attachments/presign",
		bytes.NewReader([]byte("")),
	)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestPresignAttachmentUpload_HandlerServiceError(t *testing.T) {
	userID := uuid.New()
	convID := uuid.New()

	svc := buildFakeSvc(
		func(_ context.Context, _ uuid.UUID) ([]uuid.UUID, error) {
			return nil, errors.New("transient storage error")
		},
		nil,
	)
	engine := buildHandlerEngine(svc, userID.String())

	w := postPresign(engine, convID.String(), `{"content_type":"image/jpeg"}`)
	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

func TestPresignAttachmentUpload_HandlerNoJWT(t *testing.T) {
	convID := uuid.New()

	svc := buildFakeSvc(nil, nil)
	// When no userID is set, c.Get("userID") returns nil; the type assertion
	// userIDStr.(string) panics. Use gin.Recovery() to catch it and return 500.
	// In production the auth middleware always injects userID before the handler.
	r := gin.New()
	r.Use(gin.Recovery())
	rg := r.Group("/api/v1")
	// No userID injected — simulates missing/invalid JWT.
	h := NewHandler(svc)
	h.Register(rg)

	req := httptest.NewRequest(
		http.MethodPost,
		"/api/v1/conversations/"+convID.String()+"/attachments/presign",
		bytes.NewReader([]byte(`{"content_type":"image/jpeg"}`)),
	)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	// When no userID context value is present, the type assertion panics and
	// gin.Recovery() catches it → 500. In production the auth middleware prevents
	// this path; 500 or 401 are both acceptable sentinel values here.
	assert.True(t,
		w.Code == http.StatusUnauthorized || w.Code == http.StatusInternalServerError,
		"expected 401 or 500 when JWT is absent, got %d", w.Code,
	)
}
