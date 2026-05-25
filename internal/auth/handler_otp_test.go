package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func init() {
	gin.SetMode(gin.TestMode)
}

// buildEngine wires a test Gin engine with registered public auth routes.
func buildEngine(svc *Service) *gin.Engine {
	r := gin.New()
	h := NewHandler(svc)
	rg := r.Group("/api/v1")
	h.RegisterPublic(rg)
	return r
}

// buildTestSvc creates a *Service with the given repo, emailer and firebase verifier.
func buildTestSvc(repo AuthRepository, emailer *fakeEmailer, fbVerif FirebaseVerifier) *Service {
	cfg := &config.Config{}
	cfg.JWT.AccessSecret = "test-secret-32-characters-long!!"
	cfg.JWT.RefreshTTL = time.Hour
	cfg.JWT.AccessTTL = 15 * time.Minute
	cfg.OTP.Length = 6
	cfg.OTP.TTL = 10 * time.Minute
	cfg.OTP.MaxAttempts = 5
	jwtSvc := &JWTService{secret: []byte(cfg.JWT.AccessSecret)}
	return &Service{
		repo:    repo,
		jwt:     jwtSvc,
		cfg:     cfg,
		emailer: emailer,
		fbVerif: fbVerif,
	}
}

func postJSON(engine *gin.Engine, path string, body any) *httptest.ResponseRecorder {
	data, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(data))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	return w
}

// Tests for requestEmailOTP handler.

func TestRequestEmailOTPHandler_BadBody(t *testing.T) {
	svc := buildTestSvc(newFakeRepo(), &fakeEmailer{}, &fakeFirebaseVerifier{})
	engine := buildEngine(svc)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/email/otp/request", bytes.NewBufferString("not-json"))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestRequestEmailOTPHandler_ValidationError(t *testing.T) {
	svc := buildTestSvc(newFakeRepo(), &fakeEmailer{}, &fakeFirebaseVerifier{})
	engine := buildEngine(svc)

	w := postJSON(engine, "/api/v1/auth/email/otp/request", map[string]string{"email": "not-an-email"})
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
}

func TestRequestEmailOTPHandler_UnknownEmail(t *testing.T) {
	svc := buildTestSvc(newFakeRepo(), &fakeEmailer{}, &fakeFirebaseVerifier{})
	engine := buildEngine(svc)

	w := postJSON(engine, "/api/v1/auth/email/otp/request", map[string]string{"email": "unknown@example.com"})
	assert.Equal(t, http.StatusOK, w.Code)

	var body map[string]any
	require.NoError(t, json.NewDecoder(w.Body).Decode(&body))
}

func TestRequestEmailOTPHandler_ValidEmail(t *testing.T) {
	repo := newFakeRepo()
	emailAddr := "valid@example.com"
	u := &User{
		ID:             uuid.New(),
		Email:          &emailAddr,
		Role:           "user",
		VerifiedGender: "unverified",
	}
	repo.addUser(u)

	emailer := &fakeEmailer{}
	svc := buildTestSvc(repo, emailer, &fakeFirebaseVerifier{})
	engine := buildEngine(svc)

	w := postJSON(engine, "/api/v1/auth/email/otp/request", map[string]string{"email": emailAddr})
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Len(t, emailer.calls, 1)
}

// Tests for verifyEmailOTP handler.

func TestVerifyEmailOTPHandler_MissingCode(t *testing.T) {
	svc := buildTestSvc(newFakeRepo(), &fakeEmailer{}, &fakeFirebaseVerifier{})
	engine := buildEngine(svc)

	w := postJSON(engine, "/api/v1/auth/email/otp/verify", map[string]string{"email": "a@b.com"})
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
}

func TestVerifyEmailOTPHandler_WrongCode(t *testing.T) {
	repo := newFakeRepo()
	emailAddr := "verify@example.com"
	u := &User{
		ID:             uuid.New(),
		Email:          &emailAddr,
		Role:           "user",
		VerifiedGender: "unverified",
	}
	repo.addUser(u)
	otp := &EmailOTP{
		ID:        uuid.New(),
		UserID:    u.ID,
		CodeHash:  sha256Hash("123456"),
		ExpiresAt: time.Now().Add(10 * time.Minute),
		CreatedAt: time.Now(),
	}
	repo.addOTP(otp)

	svc := buildTestSvc(repo, &fakeEmailer{}, &fakeFirebaseVerifier{})
	engine := buildEngine(svc)

	w := postJSON(engine, "/api/v1/auth/email/otp/verify", map[string]string{
		"email": emailAddr,
		"code":  "000000",
	})
	// ErrBadRequest maps to 400 via writeAuthError.
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestVerifyEmailOTPHandler_CorrectCode(t *testing.T) {
	repo := newFakeRepo()
	emailAddr := "correct@example.com"
	u := &User{
		ID:             uuid.New(),
		Email:          &emailAddr,
		Role:           "user",
		VerifiedGender: "unverified",
	}
	repo.addUser(u)
	otp := &EmailOTP{
		ID:        uuid.New(),
		UserID:    u.ID,
		CodeHash:  sha256Hash("654321"),
		ExpiresAt: time.Now().Add(10 * time.Minute),
		CreatedAt: time.Now(),
	}
	repo.addOTP(otp)

	svc := buildTestSvc(repo, &fakeEmailer{}, &fakeFirebaseVerifier{})
	engine := buildEngine(svc)

	w := postJSON(engine, "/api/v1/auth/email/otp/verify", map[string]string{
		"email": emailAddr,
		"code":  "654321",
	})
	require.Equal(t, http.StatusOK, w.Code)

	// httpx.OK wraps in {"data": {...}}
	var envelope struct {
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&envelope))
	assert.NotEmpty(t, envelope.Data["access_token"])
	assert.NotEmpty(t, envelope.Data["refresh_token"])
}

// Tests for phoneFirebase handler.

func TestPhoneFirebaseHandler_MissingIDToken(t *testing.T) {
	svc := buildTestSvc(newFakeRepo(), &fakeEmailer{}, &fakeFirebaseVerifier{})
	engine := buildEngine(svc)

	w := postJSON(engine, "/api/v1/auth/phone/firebase", map[string]string{})
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
}

func TestPhoneFirebaseHandler_VerifierFail(t *testing.T) {
	fbVerif := &fakeFirebaseVerifier{err: context.DeadlineExceeded}
	svc := buildTestSvc(newFakeRepo(), &fakeEmailer{}, fbVerif)
	engine := buildEngine(svc)

	w := postJSON(engine, "/api/v1/auth/phone/firebase", map[string]string{"id_token": "bad"})
	// ErrUnauthorized maps to 401.
	assert.Equal(t, http.StatusUnauthorized, w.Code)
}

func TestPhoneFirebaseHandler_EmptyPhone(t *testing.T) {
	fbVerif := &fakeFirebaseVerifier{claims: &FirebaseClaims{UID: "u1", Phone: ""}}
	svc := buildTestSvc(newFakeRepo(), &fakeEmailer{}, fbVerif)
	engine := buildEngine(svc)

	w := postJSON(engine, "/api/v1/auth/phone/firebase", map[string]string{"id_token": "tok"})
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestPhoneFirebaseHandler_Success(t *testing.T) {
	phone := "+15550001234"
	fbVerif := &fakeFirebaseVerifier{claims: &FirebaseClaims{UID: "uid99", Phone: phone}}
	svc := buildTestSvc(newFakeRepo(), &fakeEmailer{}, fbVerif)
	engine := buildEngine(svc)

	w := postJSON(engine, "/api/v1/auth/phone/firebase", map[string]string{"id_token": "valid-token"})
	require.Equal(t, http.StatusOK, w.Code)

	// httpx.OK wraps in {"data": {...}}
	var envelope struct {
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&envelope))
	assert.NotEmpty(t, envelope.Data["access_token"])
	assert.NotEmpty(t, envelope.Data["refresh_token"])
}
