package middleware

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/pairly/fit-backend/internal/domain"
)

// fakeVerifier implements TokenVerifier with a fixed response or error.
type fakeVerifier struct {
	userID string
	role   domain.Role
	gv     bool
	tier   string
	err    error
}

func (f *fakeVerifier) VerifyToken(_ string) (string, domain.Role, bool, string, error) {
	if f.err != nil {
		return "", "", false, "", f.err
	}
	return f.userID, f.role, f.gv, f.tier, nil
}

// fakeChecker implements AccountChecker with an overridable function field.
type fakeChecker struct {
	isActiveFn func(ctx context.Context, userID uuid.UUID) (bool, error)
}

func (f *fakeChecker) IsActive(ctx context.Context, userID uuid.UUID) (bool, error) {
	return f.isActiveFn(ctx, userID)
}

func buildAuthEngine(verifier TokenVerifier, checker AccountChecker) *gin.Engine {
	r := gin.New()
	r.GET("/test", RequireAuth(verifier, checker), func(c *gin.Context) {
		c.Status(http.StatusOK)
	})
	return r
}

func doAuthedRequest(engine *gin.Engine) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	req.Header.Set("Authorization", "Bearer sometoken")
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	return w
}

func TestRequireAuth_NilChecker_PreservesOldBehavior(t *testing.T) {
	userID := uuid.New()
	verifier := &fakeVerifier{userID: userID.String(), role: domain.RoleUser, gv: true, tier: "free"}
	engine := buildAuthEngine(verifier, nil)

	w := doAuthedRequest(engine)
	assert.Equal(t, http.StatusOK, w.Code)
}

func TestRequireAuth_CheckerActive_Passes(t *testing.T) {
	userID := uuid.New()
	verifier := &fakeVerifier{userID: userID.String(), role: domain.RoleUser, gv: true, tier: "free"}
	checker := &fakeChecker{isActiveFn: func(_ context.Context, _ uuid.UUID) (bool, error) {
		return true, nil
	}}
	engine := buildAuthEngine(verifier, checker)

	w := doAuthedRequest(engine)
	assert.Equal(t, http.StatusOK, w.Code)
}

func TestRequireAuth_CheckerInactive_401AccountDeleted(t *testing.T) {
	userID := uuid.New()
	verifier := &fakeVerifier{userID: userID.String(), role: domain.RoleUser, gv: true, tier: "free"}
	checker := &fakeChecker{isActiveFn: func(_ context.Context, _ uuid.UUID) (bool, error) {
		return false, nil
	}}
	engine := buildAuthEngine(verifier, checker)

	w := doAuthedRequest(engine)
	require.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Contains(t, w.Body.String(), "account_deleted")
}

func TestRequireAuth_CheckerError_503NotUnauthorized(t *testing.T) {
	userID := uuid.New()
	verifier := &fakeVerifier{userID: userID.String(), role: domain.RoleUser, gv: true, tier: "free"}
	checker := &fakeChecker{isActiveFn: func(_ context.Context, _ uuid.UUID) (bool, error) {
		return false, errors.New("db down")
	}}
	engine := buildAuthEngine(verifier, checker)

	w := doAuthedRequest(engine)
	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.Contains(t, w.Body.String(), "service_unavailable")
}

func TestRequireAuth_BadToken_Unauthorized_CheckerNeverCalled(t *testing.T) {
	verifier := &fakeVerifier{err: errors.New("bad token")}
	checker := &fakeChecker{isActiveFn: func(_ context.Context, _ uuid.UUID) (bool, error) {
		panic("checker must not be called when the token itself fails verification")
	}}
	engine := buildAuthEngine(verifier, checker)

	w := doAuthedRequest(engine)
	assert.Equal(t, http.StatusUnauthorized, w.Code)
}
