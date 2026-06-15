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
// Mirrors testService in email_otp_test.go but is kept separate to avoid coupling.
func buildTestSvc(repo AuthRepository, emailer *fakeEmailer, fbVerif FirebaseVerifier) *Service {
	cfg := &config.Config{}
	cfg.JWT.AccessSecret = "test-secret-32-characters-long!!"
	cfg.JWT.RefreshTTL = time.Hour
	cfg.JWT.AccessTTL = 15 * time.Minute
	cfg.OTP.Length = 6
	cfg.OTP.TTL = 3 * time.Minute
	cfg.OTP.MaxAttempts = 5
	cfg.OTP.ResendCooldown = 30 * time.Second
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

// ---------------------------------------------------------------------------
// POST /auth/signup
// ---------------------------------------------------------------------------

func TestSignUpHandler_BadBody(t *testing.T) {
	svc := buildTestSvc(newFakeRepo(), &fakeEmailer{}, &fakeFirebaseVerifier{})
	engine := buildEngine(svc)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/signup", bytes.NewBufferString("not-json"))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)

	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestSignUpHandler_ValidationError(t *testing.T) {
	svc := buildTestSvc(newFakeRepo(), &fakeEmailer{}, &fakeFirebaseVerifier{})
	engine := buildEngine(svc)

	// Missing password (min=8).
	w := postJSON(engine, "/api/v1/auth/signup", map[string]string{
		"email":    "valid@example.com",
		"password": "short",
	})
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
}

func TestSignUpHandler_Success(t *testing.T) {
	svc := buildTestSvc(newFakeRepo(), &fakeEmailer{}, &fakeFirebaseVerifier{})
	engine := buildEngine(svc)

	w := postJSON(engine, "/api/v1/auth/signup", map[string]string{
		"email":    "new@example.com",
		"password": "password1",
	})
	require.Equal(t, http.StatusCreated, w.Code)

	var envelope struct {
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&envelope))
	assert.NotEmpty(t, envelope.Data["verification_token"])
	assert.NotEmpty(t, envelope.Data["expires_in"])
}

// ---------------------------------------------------------------------------
// POST /auth/email/verify
// ---------------------------------------------------------------------------

func TestVerifyEmailHandler_MissingFields(t *testing.T) {
	svc := buildTestSvc(newFakeRepo(), &fakeEmailer{}, &fakeFirebaseVerifier{})
	engine := buildEngine(svc)

	// Missing code field.
	w := postJSON(engine, "/api/v1/auth/email/verify", map[string]string{
		"verification_token": "some-token",
	})
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
}

func TestVerifyEmailHandler_WrongToken(t *testing.T) {
	svc := buildTestSvc(newFakeRepo(), &fakeEmailer{}, &fakeFirebaseVerifier{})
	engine := buildEngine(svc)

	w := postJSON(engine, "/api/v1/auth/email/verify", map[string]string{
		"verification_token": "unknown-token",
		"code":               "123456",
	})
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestVerifyEmailHandler_CorrectCode(t *testing.T) {
	repo := newFakeRepo()
	_, _, rawToken := makeUserWithOTP(t, repo, "correct@example.com", false, 0,
		time.Now().Add(3*time.Minute), time.Now())

	svc := buildTestSvc(repo, &fakeEmailer{}, &fakeFirebaseVerifier{})
	engine := buildEngine(svc)

	w := postJSON(engine, "/api/v1/auth/email/verify", map[string]string{
		"verification_token": rawToken,
		"code":               "123456",
	})
	require.Equal(t, http.StatusOK, w.Code)

	var envelope struct {
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&envelope))
	assert.NotEmpty(t, envelope.Data["access_token"])
	assert.NotEmpty(t, envelope.Data["refresh_token"])
	assert.Equal(t, "signup", envelope.Data["auth_mode"])
}

// ---------------------------------------------------------------------------
// POST /auth/email/otp/resend
// ---------------------------------------------------------------------------

func TestResendOTPHandler_MissingToken(t *testing.T) {
	svc := buildTestSvc(newFakeRepo(), &fakeEmailer{}, &fakeFirebaseVerifier{})
	engine := buildEngine(svc)

	w := postJSON(engine, "/api/v1/auth/email/otp/resend", map[string]string{})
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
}

func TestResendOTPHandler_TooSoon(t *testing.T) {
	repo := newFakeRepo()
	// createdAt = just now → within cooldown.
	_, _, rawToken := makeUserWithOTP(t, repo, "resend@example.com", false, 0,
		time.Now().Add(3*time.Minute), time.Now())

	svc := buildTestSvc(repo, &fakeEmailer{}, &fakeFirebaseVerifier{})
	engine := buildEngine(svc)

	w := postJSON(engine, "/api/v1/auth/email/otp/resend", map[string]string{
		"verification_token": rawToken,
	})
	assert.Equal(t, http.StatusTooManyRequests, w.Code)
}

func TestResendOTPHandler_Success(t *testing.T) {
	repo := newFakeRepo()
	// createdAt = 31s ago → past cooldown.
	_, _, rawToken := makeUserWithOTP(t, repo, "resend-ok@example.com", false, 0,
		time.Now().Add(3*time.Minute), time.Now().Add(-31*time.Second))

	svc := buildTestSvc(repo, &fakeEmailer{}, &fakeFirebaseVerifier{})
	engine := buildEngine(svc)

	w := postJSON(engine, "/api/v1/auth/email/otp/resend", map[string]string{
		"verification_token": rawToken,
	})
	require.Equal(t, http.StatusOK, w.Code)

	var envelope struct {
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&envelope))
	assert.NotEmpty(t, envelope.Data["verification_token"])
}

// ---------------------------------------------------------------------------
// POST /auth/phone/firebase
// ---------------------------------------------------------------------------

func TestPhoneFirebaseHandler_MissingIDToken(t *testing.T) {
	svc := buildTestSvc(newFakeRepo(), &fakeEmailer{}, &fakeFirebaseVerifier{})
	engine := buildEngine(svc)

	// All three fields are required; an empty body must 422.
	w := postJSON(engine, "/api/v1/auth/phone/firebase", map[string]string{})
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
}

func TestPhoneFirebaseHandler_VerifierFail(t *testing.T) {
	fbVerif := &fakeFirebaseVerifier{err: context.DeadlineExceeded}
	svc := buildTestSvc(newFakeRepo(), &fakeEmailer{}, fbVerif)
	engine := buildEngine(svc)

	w := postJSON(engine, "/api/v1/auth/phone/firebase", map[string]string{
		"id_token":     "bad-token",
		"country_code": "+1",
		"phone_number": "4155550000",
	})
	// ErrUnauthorized maps to 401.
	assert.Equal(t, http.StatusUnauthorized, w.Code)
}

func TestPhoneFirebaseHandler_EmptyPhone(t *testing.T) {
	// Firebase returns empty phone — service must reject with 400.
	fbVerif := &fakeFirebaseVerifier{claims: &FirebaseClaims{UID: "u1", Phone: ""}}
	svc := buildTestSvc(newFakeRepo(), &fakeEmailer{}, fbVerif)
	engine := buildEngine(svc)

	// country_code + phone_number compose to "" which won't match Firebase "".
	// But more importantly claims.Phone == "" triggers ErrBadRequest in the service.
	w := postJSON(engine, "/api/v1/auth/phone/firebase", map[string]string{
		"id_token":     "tok",
		"country_code": "+1",
		"phone_number": "4155550000",
	})
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestPhoneFirebaseHandler_Success(t *testing.T) {
	phone := "+15550001234"
	fbVerif := &fakeFirebaseVerifier{claims: &FirebaseClaims{UID: "uid99", Phone: phone}}
	svc := buildTestSvc(newFakeRepo(), &fakeEmailer{}, fbVerif)
	engine := buildEngine(svc)

	w := postJSON(engine, "/api/v1/auth/phone/firebase", map[string]string{
		"id_token":     "valid-token",
		"country_code": "+1",
		"phone_number": "5550001234",
	})
	require.Equal(t, http.StatusOK, w.Code)

	var envelope struct {
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.NewDecoder(w.Body).Decode(&envelope))
	assert.NotEmpty(t, envelope.Data["access_token"])
	assert.NotEmpty(t, envelope.Data["refresh_token"])
}

// ---------------------------------------------------------------------------
// Ensure removed routes no longer exist
// ---------------------------------------------------------------------------

func TestRemovedRoute_EmailOTPRequest(t *testing.T) {
	svc := buildTestSvc(newFakeRepo(), &fakeEmailer{}, &fakeFirebaseVerifier{})
	engine := buildEngine(svc)

	w := postJSON(engine, "/api/v1/auth/email/otp/request", map[string]string{"email": "a@b.com"})
	// Gin returns 404 for unregistered routes.
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestRemovedRoute_EmailOTPVerify(t *testing.T) {
	svc := buildTestSvc(newFakeRepo(), &fakeEmailer{}, &fakeFirebaseVerifier{})
	engine := buildEngine(svc)

	w := postJSON(engine, "/api/v1/auth/email/otp/verify", map[string]string{
		"email": "a@b.com",
		"code":  "123456",
	})
	assert.Equal(t, http.StatusNotFound, w.Code)
}

// ---------------------------------------------------------------------------
// Helper only used in this file
// ---------------------------------------------------------------------------

// makeUserWithOTPForHandler is a local alias so handler_otp_test.go can call
// makeUserWithOTP (defined in email_otp_test.go) without confusion.
// Both files are in the same package so no alias is needed — the function
// is already accessible. This comment is left as a reminder.
// (No additional code needed here.)

var _ = uuid.Nil // suppress unused import if uuid is not referenced elsewhere in this file
