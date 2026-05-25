package auth

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeRepo is an in-memory implementation of AuthRepository for unit tests.
type fakeRepo struct {
	users            map[string]*User  // keyed by email (normalized)
	usersByPhone     map[string]*User  // keyed by phone
	usersByID        map[uuid.UUID]*User
	otps             map[uuid.UUID]*EmailOTP
	refreshTokens    map[string]*RefreshToken // keyed by hash
	emailVerifiedIDs []uuid.UUID
	phoneVerifiedIDs []uuid.UUID
	createdOTPs      []*EmailOTP
	consumedOTPIDs   []uuid.UUID
	consumedAllFor   []uuid.UUID
	incrementedIDs   []uuid.UUID
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{
		users:         make(map[string]*User),
		usersByPhone:  make(map[string]*User),
		usersByID:     make(map[uuid.UUID]*User),
		otps:          make(map[uuid.UUID]*EmailOTP),
		refreshTokens: make(map[string]*RefreshToken),
	}
}

func (r *fakeRepo) addUser(u *User) {
	r.usersByID[u.ID] = u
	if u.Email != nil {
		r.users[NormalizeEmail(*u.Email)] = u
	}
	if u.Phone != nil {
		r.usersByPhone[*u.Phone] = u
	}
}

func (r *fakeRepo) addOTP(otp *EmailOTP) {
	r.otps[otp.ID] = otp
}

// AuthRepository interface implementations.

func (r *fakeRepo) CreateUser(_ context.Context, u *User) error {
	r.usersByID[u.ID] = u
	if u.Email != nil {
		r.users[NormalizeEmail(*u.Email)] = u
	}
	if u.Phone != nil {
		r.usersByPhone[*u.Phone] = u
	}
	return nil
}

func (r *fakeRepo) FindUserByEmail(_ context.Context, email string) (*User, error) {
	u, ok := r.users[NormalizeEmail(email)]
	if !ok {
		return nil, ErrNotFound
	}
	return u, nil
}

func (r *fakeRepo) FindUserByID(_ context.Context, id uuid.UUID) (*User, error) {
	u, ok := r.usersByID[id]
	if !ok {
		return nil, ErrNotFound
	}
	return u, nil
}

func (r *fakeRepo) FindUserByOAuth(_ context.Context, _, _ string) (*User, error) {
	return nil, ErrNotFound
}

func (r *fakeRepo) UpdateUser(_ context.Context, u *User) error {
	r.usersByID[u.ID] = u
	return nil
}

func (r *fakeRepo) CreateRefreshToken(_ context.Context, token *RefreshToken) error {
	r.refreshTokens[token.TokenHash] = token
	return nil
}

func (r *fakeRepo) FindRefreshTokenByHash(_ context.Context, hash string) (*RefreshToken, error) {
	t, ok := r.refreshTokens[hash]
	if !ok {
		return nil, ErrNotFound
	}
	return t, nil
}

func (r *fakeRepo) RevokeRefreshToken(_ context.Context, _ uuid.UUID, _ *uuid.UUID) error { return nil }
func (r *fakeRepo) RevokeAllUserTokens(_ context.Context, _ uuid.UUID) error               { return nil }
func (r *fakeRepo) SetVerifiedGender(_ context.Context, _ uuid.UUID, _ string) error       { return nil }

func (r *fakeRepo) FindUserByPhone(_ context.Context, phone string) (*User, error) {
	u, ok := r.usersByPhone[phone]
	if !ok {
		return nil, ErrNotFound
	}
	return u, nil
}

func (r *fakeRepo) MarkEmailVerified(_ context.Context, userID uuid.UUID) error {
	r.emailVerifiedIDs = append(r.emailVerifiedIDs, userID)
	if u, ok := r.usersByID[userID]; ok {
		u.IsEmailVerified = true
	}
	return nil
}

func (r *fakeRepo) SetPhoneVerified(_ context.Context, userID uuid.UUID, phone string) error {
	r.phoneVerifiedIDs = append(r.phoneVerifiedIDs, userID)
	return nil
}

func (r *fakeRepo) CreateEmailOTP(_ context.Context, otp *EmailOTP) error {
	r.otps[otp.ID] = otp
	r.createdOTPs = append(r.createdOTPs, otp)
	return nil
}

func (r *fakeRepo) FindActiveEmailOTP(_ context.Context, userID uuid.UUID) (*EmailOTP, error) {
	// Return the most recently created unconsumed OTP for the user.
	var latest *EmailOTP
	for _, otp := range r.otps {
		if otp.UserID != userID || otp.ConsumedAt != nil {
			continue
		}
		if latest == nil || otp.CreatedAt.After(latest.CreatedAt) {
			latest = otp
		}
	}
	if latest == nil {
		return nil, ErrNotFound
	}
	return latest, nil
}

func (r *fakeRepo) IncrementEmailOTPAttempts(_ context.Context, id uuid.UUID) error {
	r.incrementedIDs = append(r.incrementedIDs, id)
	if otp, ok := r.otps[id]; ok {
		otp.Attempts++
	}
	return nil
}

func (r *fakeRepo) ConsumeEmailOTP(_ context.Context, id uuid.UUID) error {
	r.consumedOTPIDs = append(r.consumedOTPIDs, id)
	if otp, ok := r.otps[id]; ok {
		now := time.Now()
		otp.ConsumedAt = &now
	}
	return nil
}

func (r *fakeRepo) ConsumeAllUserEmailOTPs(_ context.Context, userID uuid.UUID) error {
	r.consumedAllFor = append(r.consumedAllFor, userID)
	now := time.Now()
	for _, otp := range r.otps {
		if otp.UserID == userID && otp.ConsumedAt == nil {
			otp.ConsumedAt = &now
		}
	}
	return nil
}

// fakeEmailer records calls to SendOTP.
type fakeEmailer struct {
	calls []struct{ to, code string }
	err   error
}

func (e *fakeEmailer) SendOTP(_ context.Context, to, code string) error {
	e.calls = append(e.calls, struct{ to, code string }{to, code})
	return e.err
}

// fakeFirebaseVerifier allows injecting test results.
type fakeFirebaseVerifier struct {
	claims *FirebaseClaims
	err    error
}

func (v *fakeFirebaseVerifier) Verify(_ context.Context, _ string) (*FirebaseClaims, error) {
	return v.claims, v.err
}

// testService builds a *Service wired with in-memory fakes.
func testService(repo AuthRepository, emailer *fakeEmailer, fbVerif FirebaseVerifier) *Service {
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

// Tests for generateOTPCode.

func TestGenerateOTPCode(t *testing.T) {
	tests := []struct {
		name string
		n    int
	}{
		{"4 digits", 4},
		{"6 digits", 6},
		{"8 digits", 8},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			is := assert.New(t)
			code, err := generateOTPCode(tt.n)
			require.NoError(t, err)
			is.Len(code, tt.n, "code length should match n")
			for _, ch := range code {
				is.True(ch >= '0' && ch <= '9', "code must contain only digits, got %q", string(ch))
			}
		})
	}
}

func TestGenerateOTPCode_Uniqueness(t *testing.T) {
	a, err := generateOTPCode(6)
	require.NoError(t, err)
	b, err := generateOTPCode(6)
	require.NoError(t, err)
	// Probability of collision is 1/10^6; treat as a test failure if it happens.
	assert.NotEqual(t, a, b, "two independent codes should differ (probabilistic)")
}

// Tests for RequestEmailOTP.

func TestRequestEmailOTP_UnknownEmail(t *testing.T) {
	repo := newFakeRepo()
	emailer := &fakeEmailer{}
	svc := testService(repo, emailer, &fakeFirebaseVerifier{})

	err := svc.RequestEmailOTP(context.Background(), "unknown@example.com")
	assert.NoError(t, err, "unknown email must return nil (anti-enumeration)")
	assert.Len(t, emailer.calls, 0, "emailer must not be called for unknown email")
	assert.Len(t, repo.createdOTPs, 0, "no OTP must be created for unknown email")
}

func TestRequestEmailOTP_AlreadyVerified(t *testing.T) {
	repo := newFakeRepo()
	email := "verified@example.com"
	u := &User{
		ID:              uuid.New(),
		Email:           &email,
		IsEmailVerified: true,
		Role:            "user",
		VerifiedGender:  "unverified",
	}
	repo.addUser(u)
	emailer := &fakeEmailer{}
	svc := testService(repo, emailer, &fakeFirebaseVerifier{})

	err := svc.RequestEmailOTP(context.Background(), email)
	assert.NoError(t, err, "already-verified must return nil")
	assert.Len(t, emailer.calls, 0, "emailer must not be called for already-verified user")
}

func TestRequestEmailOTP_HappyPath(t *testing.T) {
	repo := newFakeRepo()
	emailAddr := "test@example.com"
	u := &User{
		ID:              uuid.New(),
		Email:           &emailAddr,
		IsEmailVerified: false,
		Role:            "user",
		VerifiedGender:  "unverified",
	}
	repo.addUser(u)
	// Add a prior OTP that should be consumed.
	prior := &EmailOTP{
		ID:        uuid.New(),
		UserID:    u.ID,
		CodeHash:  sha256Hash("000000"),
		ExpiresAt: time.Now().Add(5 * time.Minute),
		CreatedAt: time.Now().Add(-1 * time.Minute),
	}
	repo.addOTP(prior)

	emailer := &fakeEmailer{}
	svc := testService(repo, emailer, &fakeFirebaseVerifier{})

	err := svc.RequestEmailOTP(context.Background(), emailAddr)
	require.NoError(t, err)

	assert.Contains(t, repo.consumedAllFor, u.ID, "prior OTPs must be consumed")
	require.Len(t, repo.createdOTPs, 1, "one new OTP must be created")
	require.Len(t, emailer.calls, 1, "emailer must be called once")

	sentCode := emailer.calls[0].code
	assert.Len(t, sentCode, 6, "sent code must be 6 digits")
	assert.Equal(t, sha256Hash(sentCode), repo.createdOTPs[0].CodeHash, "stored hash must match sent code")
}

func TestRequestEmailOTP_EmailerError(t *testing.T) {
	repo := newFakeRepo()
	emailAddr := "test@example.com"
	u := &User{
		ID:             uuid.New(),
		Email:          &emailAddr,
		Role:           "user",
		VerifiedGender: "unverified",
	}
	repo.addUser(u)
	emailer := &fakeEmailer{err: errors.New("smtp unreachable")}
	svc := testService(repo, emailer, &fakeFirebaseVerifier{})

	err := svc.RequestEmailOTP(context.Background(), emailAddr)
	assert.Error(t, err, "emailer error must be propagated")
}

// Tests for VerifyEmailOTP.

func setupUserWithOTP(t *testing.T, repo *fakeRepo, attempts int, expiresAt time.Time) (*User, *EmailOTP) {
	t.Helper()
	emailAddr := "otp@example.com"
	u := &User{
		ID:             uuid.New(),
		Email:          &emailAddr,
		Role:           "user",
		VerifiedGender: "unverified",
	}
	repo.addUser(u)

	code := "123456"
	otp := &EmailOTP{
		ID:        uuid.New(),
		UserID:    u.ID,
		CodeHash:  sha256Hash(code),
		ExpiresAt: expiresAt,
		Attempts:  attempts,
		CreatedAt: time.Now(),
	}
	repo.addOTP(otp)
	return u, otp
}

func TestVerifyEmailOTP_UnknownEmail(t *testing.T) {
	repo := newFakeRepo()
	svc := testService(repo, &fakeEmailer{}, &fakeFirebaseVerifier{})

	_, err := svc.VerifyEmailOTP(context.Background(), "nobody@example.com", "123456")
	assert.ErrorIs(t, err, ErrBadRequest)
}

func TestVerifyEmailOTP_NoActiveOTP(t *testing.T) {
	repo := newFakeRepo()
	emailAddr := "noOTP@example.com"
	u := &User{ID: uuid.New(), Email: &emailAddr, Role: "user", VerifiedGender: "unverified"}
	repo.addUser(u)
	svc := testService(repo, &fakeEmailer{}, &fakeFirebaseVerifier{})

	_, err := svc.VerifyEmailOTP(context.Background(), emailAddr, "123456")
	assert.ErrorIs(t, err, ErrBadRequest)
}

func TestVerifyEmailOTP_Expired(t *testing.T) {
	repo := newFakeRepo()
	setupUserWithOTP(t, repo, 0, time.Now().Add(-1*time.Minute))
	svc := testService(repo, &fakeEmailer{}, &fakeFirebaseVerifier{})

	_, err := svc.VerifyEmailOTP(context.Background(), "otp@example.com", "123456")
	assert.ErrorIs(t, err, ErrBadRequest)
}

func TestVerifyEmailOTP_TooManyAttempts(t *testing.T) {
	repo := newFakeRepo()
	setupUserWithOTP(t, repo, 5, time.Now().Add(10*time.Minute))
	svc := testService(repo, &fakeEmailer{}, &fakeFirebaseVerifier{})

	_, err := svc.VerifyEmailOTP(context.Background(), "otp@example.com", "999999")
	assert.ErrorIs(t, err, ErrBadRequest)
}

func TestVerifyEmailOTP_WrongCode(t *testing.T) {
	repo := newFakeRepo()
	_, otp := setupUserWithOTP(t, repo, 0, time.Now().Add(10*time.Minute))
	svc := testService(repo, &fakeEmailer{}, &fakeFirebaseVerifier{})

	_, err := svc.VerifyEmailOTP(context.Background(), "otp@example.com", "000000")
	assert.ErrorIs(t, err, ErrBadRequest)
	assert.Contains(t, repo.incrementedIDs, otp.ID, "IncrementEmailOTPAttempts must be called on wrong code")
}

func TestVerifyEmailOTP_CorrectCode(t *testing.T) {
	repo := newFakeRepo()
	u, otp := setupUserWithOTP(t, repo, 0, time.Now().Add(10*time.Minute))
	svc := testService(repo, &fakeEmailer{}, &fakeFirebaseVerifier{})

	resp, err := svc.VerifyEmailOTP(context.Background(), "otp@example.com", "123456")
	require.NoError(t, err)
	require.NotNil(t, resp)

	assert.NotEmpty(t, resp.AccessToken, "access token must be present")
	assert.NotEmpty(t, resp.RefreshToken, "refresh token must be present")
	assert.Contains(t, repo.consumedOTPIDs, otp.ID, "ConsumeEmailOTP must be called")
	assert.Contains(t, repo.emailVerifiedIDs, u.ID, "MarkEmailVerified must be called")
}

// Tests for PhoneFirebaseLogin.

func TestPhoneFirebaseLogin_VerifierError(t *testing.T) {
	repo := newFakeRepo()
	fbVerif := &fakeFirebaseVerifier{err: errors.New("firebase error")}
	svc := testService(repo, &fakeEmailer{}, fbVerif)

	_, err := svc.PhoneFirebaseLogin(context.Background(), "bad-token")
	assert.ErrorIs(t, err, ErrUnauthorized)
}

func TestPhoneFirebaseLogin_EmptyPhone(t *testing.T) {
	repo := newFakeRepo()
	fbVerif := &fakeFirebaseVerifier{claims: &FirebaseClaims{UID: "uid1", Phone: ""}}
	svc := testService(repo, &fakeEmailer{}, fbVerif)

	_, err := svc.PhoneFirebaseLogin(context.Background(), "token")
	assert.ErrorIs(t, err, ErrBadRequest)
}

func TestPhoneFirebaseLogin_ExistingPhone(t *testing.T) {
	repo := newFakeRepo()
	phone := "+15551234567"
	u := &User{
		ID:             uuid.New(),
		Phone:          &phone,
		PhoneVerified:  true,
		Role:           "user",
		VerifiedGender: "unverified",
	}
	repo.usersByPhone[phone] = u
	repo.usersByID[u.ID] = u

	fbVerif := &fakeFirebaseVerifier{claims: &FirebaseClaims{UID: "uid1", Phone: phone}}
	svc := testService(repo, &fakeEmailer{}, fbVerif)

	resp, err := svc.PhoneFirebaseLogin(context.Background(), "token")
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.NotEmpty(t, resp.AccessToken)
	// No user was created.
	assert.Len(t, repo.usersByID, 1, "no new user should be created for existing phone")
}

func TestPhoneFirebaseLogin_NewPhone(t *testing.T) {
	repo := newFakeRepo()
	phone := "+15559876543"
	fbVerif := &fakeFirebaseVerifier{claims: &FirebaseClaims{UID: "uid2", Phone: phone}}
	svc := testService(repo, &fakeEmailer{}, fbVerif)

	resp, err := svc.PhoneFirebaseLogin(context.Background(), "token")
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.NotEmpty(t, resp.AccessToken)

	require.Len(t, repo.usersByID, 1, "one user must be created")
	var created *User
	for _, u := range repo.usersByID {
		created = u
	}
	require.NotNil(t, created)
	assert.Equal(t, &phone, created.Phone, "created user must have the phone number set")
	assert.True(t, created.PhoneVerified, "created user must have phone_verified = true")
	assert.Nil(t, created.Email, "created user must have nil email (phone-only)")
	assert.NotNil(t, created.PhoneVerifiedAt, "PhoneVerifiedAt must be set")
}
