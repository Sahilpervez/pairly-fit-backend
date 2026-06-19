package auth

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/config"
	"github.com/pairly/fit-backend/internal/platform/cache/cachetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// buildRLSvcFake returns a *Service and its *FakeCache for rate-limit assertions.
func buildRLSvcFake(repo AuthRepository) (*Service, *cachetest.FakeCache) {
	fc := cachetest.NewFakeCache()
	cfg := &config.Config{}
	cfg.JWT.AccessSecret = "test-secret-32-characters-long!!"
	cfg.JWT.RefreshTTL = time.Hour
	cfg.JWT.AccessTTL = 15 * time.Minute
	cfg.OTP.Length = 6
	cfg.OTP.TTL = 3 * time.Minute
	cfg.OTP.MaxAttempts = 5
	cfg.OTP.ResendCooldown = 30 * time.Second
	cfg.RateLimit.OTPEmailLimit = 5
	cfg.RateLimit.OTPEmailWindow = 10 * time.Minute
	jwtSvc := &JWTService{secret: []byte(cfg.JWT.AccessSecret)}
	svc := &Service{
		repo:    repo,
		jwt:     jwtSvc,
		cfg:     cfg,
		emailer: &fakeEmailer{},
		fbVerif: &fakeFirebaseVerifier{},
		cache:   fc,
	}
	return svc, fc
}

// buildRLSvcErr returns a *Service backed by ErrCache (always ok=false).
func buildRLSvcErr(repo AuthRepository) *Service {
	ec := &cachetest.ErrCache{}
	cfg := &config.Config{}
	cfg.JWT.AccessSecret = "test-secret-32-characters-long!!"
	cfg.JWT.RefreshTTL = time.Hour
	cfg.JWT.AccessTTL = 15 * time.Minute
	cfg.OTP.Length = 6
	cfg.OTP.TTL = 3 * time.Minute
	cfg.OTP.MaxAttempts = 5
	cfg.OTP.ResendCooldown = 30 * time.Second
	cfg.RateLimit.OTPEmailLimit = 5
	cfg.RateLimit.OTPEmailWindow = 10 * time.Minute
	jwtSvc := &JWTService{secret: []byte(cfg.JWT.AccessSecret)}
	return &Service{
		repo:    repo,
		jwt:     jwtSvc,
		cfg:     cfg,
		emailer: &fakeEmailer{},
		fbVerif: &fakeFirebaseVerifier{},
		cache:   ec,
	}
}

func makeUserWithEmail(emailAddr string) *User {
	return &User{
		ID:    uuid.New(),
		Email: &emailAddr,
		Role:  "user",
	}
}

func TestIssueOTPAndToken_EmailRateLimit_AllowUnderLimit(t *testing.T) {
	repo := newFakeRepo()
	svc, _ := buildRLSvcFake(repo)
	svc.cfg.RateLimit.OTPEmailLimit = 5

	user := makeUserWithEmail("test@example.com")
	repo.addUser(user)

	for i := 0; i < 5; i++ {
		_, _, err := svc.issueOTPAndToken(context.Background(), user)
		require.NoError(t, err, "call %d should succeed (within limit=5)", i+1)
	}
}

func TestIssueOTPAndToken_EmailRateLimit_DenyOnSixth(t *testing.T) {
	repo := newFakeRepo()
	svc, _ := buildRLSvcFake(repo)
	svc.cfg.RateLimit.OTPEmailLimit = 5

	user := makeUserWithEmail("test@example.com")
	repo.addUser(user)

	for i := 0; i < 5; i++ {
		_, _, err := svc.issueOTPAndToken(context.Background(), user)
		require.NoError(t, err, "call %d should succeed", i+1)
	}

	_, _, err := svc.issueOTPAndToken(context.Background(), user)
	assert.ErrorIs(t, err, ErrTooManyRequests, "6th call must return ErrTooManyRequests")
}

func TestIssueOTPAndToken_EmailRateLimit_KeyUsesSHA256Prefix(t *testing.T) {
	repo := newFakeRepo()
	svc, fc := buildRLSvcFake(repo)
	svc.cfg.RateLimit.OTPEmailLimit = 10

	const testEmail = "test@example.com"
	user := makeUserWithEmail(testEmail)
	repo.addUser(user)

	_, _, err := svc.issueOTPAndToken(context.Background(), user)
	require.NoError(t, err)

	expectedSuffix := sha256Prefix(testEmail)

	rlCounters := fc.RLCounters()
	var found bool
	for key := range rlCounters {
		assert.True(t, strings.HasPrefix(key, "pf:rl:otp:email:"),
			"key must start with pf:rl:otp:email:, got: %s", key)
		assert.NotContains(t, key, testEmail, "key must not contain raw email")
		suffix := strings.TrimPrefix(key, "pf:rl:otp:email:")
		assert.Equal(t, 16, len(suffix), "key suffix must be 16 hex chars")
		assert.Equal(t, expectedSuffix, suffix, "key suffix must match sha256Prefix(email)")
		found = true
	}
	assert.True(t, found, "at least one rate-limit key should have been recorded")
}

func TestIssueOTPAndToken_ErrCache_FailOpen(t *testing.T) {
	repo := newFakeRepo()
	svc := buildRLSvcErr(repo)

	user := makeUserWithEmail("test@example.com")
	repo.addUser(user)

	// ErrCache returns ok=false → no rate limit applied → no ErrTooManyRequests.
	_, _, err := svc.issueOTPAndToken(context.Background(), user)
	assert.NoError(t, err, "ErrCache (ok=false) must not cause rate-limit rejection")
}

func TestIssueOTPAndToken_NilEmail_SkipsRateLimit(t *testing.T) {
	repo := newFakeRepo()
	svc, _ := buildRLSvcFake(repo)

	user := &User{
		ID:    uuid.New(),
		Email: nil, // phone-only user
		Role:  "user",
	}
	repo.addUser(user)

	// No email → rate-limit block is skipped entirely.
	_, _, err := svc.issueOTPAndToken(context.Background(), user)
	assert.NoError(t, err)
}
