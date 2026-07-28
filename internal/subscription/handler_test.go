package subscription

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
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

// sign returns hex(HMAC-SHA256(body, secret)) — the exact value the handler
// expects in X-Pairly-Signature.
func sign(secret, body string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	return hex.EncodeToString(mac.Sum(nil))
}

// newWebhookRouter wires a bare gin.Engine with only the public webhook route,
// mirroring RegisterPublic (no RequireAuth — matches production wiring).
func newWebhookRouter(h *Handler) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	rg := r.Group("/api/v1")
	h.RegisterPublic(rg)
	return r
}

func doWebhookRequest(r *gin.Engine, body, sigHeader string, setHeader bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/subscriptions/webhook", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if setHeader {
		req.Header.Set("X-Pairly-Signature", sigHeader)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestWebhook_EmptySecret_503(t *testing.T) {
	repo := &countingSubRepo{}
	svc := newSubSvc(repo, cachetest.NewFakeCache())
	h := NewHandler(svc, "", "")
	r := newWebhookRouter(h)

	body := `{"user_id":"` + uuid.New().String() + `","tier":"plus","status":"active"}`
	w := doWebhookRequest(r, body, "irrelevant", true)

	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.Contains(t, w.Body.String(), "service_unavailable")
	assert.False(t, repo.upsertCalled, "unconfigured secret must never mutate")
}

func TestWebhook_MissingSignatureHeader_400(t *testing.T) {
	repo := &countingSubRepo{}
	svc := newSubSvc(repo, cachetest.NewFakeCache())
	h := NewHandler(svc, "test-secret", "")
	r := newWebhookRouter(h)

	body := `{"user_id":"` + uuid.New().String() + `","tier":"plus","status":"active"}`
	w := doWebhookRequest(r, body, "", false)

	require.Equal(t, http.StatusBadRequest, w.Code)
	assert.False(t, repo.upsertCalled)
}

func TestWebhook_BadSignature_400(t *testing.T) {
	repo := &countingSubRepo{}
	svc := newSubSvc(repo, cachetest.NewFakeCache())
	h := NewHandler(svc, "test-secret", "")
	r := newWebhookRouter(h)

	body := `{"user_id":"` + uuid.New().String() + `","tier":"plus","status":"active"}`
	w := doWebhookRequest(r, body, "not-the-right-signature", true)

	require.Equal(t, http.StatusBadRequest, w.Code)
	assert.False(t, repo.upsertCalled)
}

// TestWebhook_EmptySecretEmptySignatureHeader_503NotAccepted is the GAPS #1
// regression: the exact original exploit (empty secret + empty signature)
// must be rejected with 503, never accepted with 200.
func TestWebhook_EmptySecretEmptySignatureHeader_503NotAccepted(t *testing.T) {
	repo := &countingSubRepo{}
	svc := newSubSvc(repo, cachetest.NewFakeCache())
	h := NewHandler(svc, "", "")
	r := newWebhookRouter(h)

	body := `{"user_id":"` + uuid.New().String() + `","tier":"plus","status":"active"}`
	w := doWebhookRequest(r, body, "", true)

	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.False(t, repo.upsertCalled, "empty secret + empty signature must never be accepted")
}

func TestWebhook_ValidSignature_200_UpsertsAndInvalidatesCache(t *testing.T) {
	repo := &countingSubRepo{}
	fc := cachetest.NewFakeCache()
	svc := newSubSvc(repo, fc)
	secret := "test-secret"
	h := NewHandler(svc, secret, "")
	r := newWebhookRouter(h)

	userID := uuid.New()
	body := `{"user_id":"` + userID.String() + `","tier":"plus","status":"active","provider_ref":"ref_123"}`
	w := doWebhookRequest(r, body, sign(secret, body), true)

	require.Equal(t, http.StatusOK, w.Code)
	assert.True(t, repo.upsertCalled)
	assert.Contains(t, fc.Dels, entitlementKey(userID))
}

func TestWebhook_ValidSignature_MalformedJSON_400(t *testing.T) {
	repo := &countingSubRepo{}
	svc := newSubSvc(repo, cachetest.NewFakeCache())
	secret := "test-secret"
	h := NewHandler(svc, secret, "")
	r := newWebhookRouter(h)

	body := `not valid json`
	w := doWebhookRequest(r, body, sign(secret, body), true)

	require.Equal(t, http.StatusBadRequest, w.Code)
	assert.False(t, repo.upsertCalled)
}

func TestWebhook_ValidSignature_ValidationFailure_422(t *testing.T) {
	repo := &countingSubRepo{}
	svc := newSubSvc(repo, cachetest.NewFakeCache())
	secret := "test-secret"
	h := NewHandler(svc, secret, "")
	r := newWebhookRouter(h)

	// tier outside the oneof set.
	body := `{"user_id":"` + uuid.New().String() + `","tier":"bogus","status":"active"}`
	w := doWebhookRequest(r, body, sign(secret, body), true)

	require.Equal(t, http.StatusUnprocessableEntity, w.Code)
	assert.False(t, repo.upsertCalled)
}
