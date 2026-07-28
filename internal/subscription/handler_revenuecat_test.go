package subscription

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/config"
	"github.com/pairly/fit-backend/internal/platform/cache/cachetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func revenueCatCfg(productTiers map[string]string) *config.Config {
	cfg := minimalSubConfig("")
	cfg.Subscription.RevenueCatProductTiers = productTiers
	return cfg
}

func newRevenueCatRouter(h *Handler) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	rg := r.Group("/api/v1")
	h.RegisterPublic(rg)
	return r
}

func doRevenueCatRequest(r *gin.Engine, body, authHeader string, setHeader bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/subscriptions/webhook/revenuecat", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if setHeader {
		req.Header.Set("Authorization", authHeader)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestRevenueCatWebhook_Unconfigured_503(t *testing.T) {
	repo := &countingSubRepo{}
	svc := NewService(repo, revenueCatCfg(nil), slog.Default(), cachetest.NewFakeCache())
	h := NewHandler(svc, "test-secret", "") // revenueCatAuthHeader unconfigured
	r := newRevenueCatRouter(h)

	body := `{"event":{"type":"INITIAL_PURCHASE","app_user_id":"` + uuid.New().String() + `","product_id":"plus_m"}}`
	w := doRevenueCatRequest(r, body, "anything", true)

	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.False(t, repo.upsertCalled)
}

func TestRevenueCatWebhook_BadAuth_Rejected(t *testing.T) {
	repo := &countingSubRepo{}
	svc := NewService(repo, revenueCatCfg(map[string]string{"plus_m": "plus"}), slog.Default(), cachetest.NewFakeCache())
	h := NewHandler(svc, "test-secret", "correct-header-value")
	r := newRevenueCatRouter(h)

	body := `{"event":{"type":"INITIAL_PURCHASE","app_user_id":"` + uuid.New().String() + `","product_id":"plus_m"}}`
	w := doRevenueCatRequest(r, body, "wrong-header-value", true)

	require.Equal(t, http.StatusUnauthorized, w.Code)
	assert.False(t, repo.upsertCalled)
}

func TestRevenueCatWebhook_MissingAuthHeader_Rejected(t *testing.T) {
	repo := &countingSubRepo{}
	svc := NewService(repo, revenueCatCfg(map[string]string{"plus_m": "plus"}), slog.Default(), cachetest.NewFakeCache())
	h := NewHandler(svc, "test-secret", "correct-header-value")
	r := newRevenueCatRouter(h)

	body := `{"event":{"type":"INITIAL_PURCHASE","app_user_id":"` + uuid.New().String() + `","product_id":"plus_m"}}`
	w := doRevenueCatRequest(r, body, "", false)

	require.Equal(t, http.StatusUnauthorized, w.Code)
	assert.False(t, repo.upsertCalled)
}

func TestRevenueCatWebhook_UnparseableAppUserID_400(t *testing.T) {
	repo := &countingSubRepo{}
	svc := NewService(repo, revenueCatCfg(map[string]string{"plus_m": "plus"}), slog.Default(), cachetest.NewFakeCache())
	h := NewHandler(svc, "test-secret", "correct-header-value")
	r := newRevenueCatRouter(h)

	body := `{"event":{"type":"INITIAL_PURCHASE","app_user_id":"not-a-uuid","product_id":"plus_m"}}`
	w := doRevenueCatRequest(r, body, "correct-header-value", true)

	require.Equal(t, http.StatusBadRequest, w.Code)
	assert.False(t, repo.upsertCalled)
}

func TestRevenueCatWebhook_UnmappedProduct_200Ignored(t *testing.T) {
	repo := &countingSubRepo{}
	svc := NewService(repo, revenueCatCfg(map[string]string{}), slog.Default(), cachetest.NewFakeCache()) // empty map — shipped default
	h := NewHandler(svc, "test-secret", "correct-header-value")
	r := newRevenueCatRouter(h)

	body := `{"event":{"type":"INITIAL_PURCHASE","app_user_id":"` + uuid.New().String() + `","product_id":"unknown_product"}}`
	w := doRevenueCatRequest(r, body, "correct-header-value", true)

	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "ignored")
	assert.False(t, repo.upsertCalled, "unmapped product must never mutate")
}

func TestRevenueCatWebhook_UnrecognizedEventType_200Ignored(t *testing.T) {
	repo := &countingSubRepo{}
	svc := NewService(repo, revenueCatCfg(map[string]string{"plus_m": "plus"}), slog.Default(), cachetest.NewFakeCache())
	h := NewHandler(svc, "test-secret", "correct-header-value")
	r := newRevenueCatRouter(h)

	body := `{"event":{"type":"BILLING_ISSUE","app_user_id":"` + uuid.New().String() + `","product_id":"plus_m"}}`
	w := doRevenueCatRequest(r, body, "correct-header-value", true)

	require.Equal(t, http.StatusOK, w.Code)
	assert.False(t, repo.upsertCalled)
}

// TestRevenueCatWebhook_EventStatusMapping is a direct unit test of
// revenueCatEventStatus, independent of HTTP — the design's event→status
// contract table (docs/phase9-design.md §9.D/D1) verbatim.
func TestRevenueCatWebhook_EventStatusMapping(t *testing.T) {
	cases := []struct {
		eventType  string
		wantStatus string
		wantKnown  bool
	}{
		{"INITIAL_PURCHASE", "active", true},
		{"RENEWAL", "active", true},
		{"UNCANCELLATION", "active", true},
		{"PRODUCT_CHANGE", "active", true},
		{"CANCELLATION", "cancelled", true},
		{"EXPIRATION", "expired", true},
		{"BILLING_ISSUE", "", false},
		{"TRANSFER", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.eventType, func(t *testing.T) {
			status, known := revenueCatEventStatus(tc.eventType)
			assert.Equal(t, tc.wantKnown, known)
			assert.Equal(t, tc.wantStatus, status)
		})
	}
}

func TestRevenueCatWebhook_MappedProduct_Applies(t *testing.T) {
	repo := &countingSubRepo{}
	svc := NewService(repo, revenueCatCfg(map[string]string{"gold_annual": "gold"}), slog.Default(), cachetest.NewFakeCache())
	h := NewHandler(svc, "test-secret", "correct-header-value")
	r := newRevenueCatRouter(h)

	body := `{"event":{"type":"INITIAL_PURCHASE","app_user_id":"` + uuid.New().String() + `","product_id":"gold_annual","id":"evt_123"}}`
	w := doRevenueCatRequest(r, body, "correct-header-value", true)

	require.Equal(t, http.StatusOK, w.Code)
	assert.True(t, repo.upsertCalled)
}

func TestRevenueCatWebhook_Cancellation_TierUnchanged(t *testing.T) {
	userID := uuid.New()
	repo := &countingSubRepo{getNewestResult: &Subscription{UserID: userID, Tier: "gold", Status: "active"}}
	svc := NewService(repo, revenueCatCfg(map[string]string{}), slog.Default(), cachetest.NewFakeCache())
	h := NewHandler(svc, "test-secret", "correct-header-value")
	r := newRevenueCatRouter(h)

	body := `{"event":{"type":"CANCELLATION","app_user_id":"` + userID.String() + `","id":"evt_cancel_1"}}`
	w := doRevenueCatRequest(r, body, "correct-header-value", true)

	require.Equal(t, http.StatusOK, w.Code)
	assert.True(t, repo.upsertCalled, "cancellation must still write status=cancelled")
	assert.Equal(t, 1, repo.getNewestCalls, "must look up current tier before upserting")
}
