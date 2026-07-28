package auth

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

// ---------------------------------------------------------------------------
// fakeRepo — in-memory AuthRepository for unit tests
// ---------------------------------------------------------------------------

type fakeRepo struct {
	usersByID       map[uuid.UUID]*User
	usersByEmail    map[string]*User // keyed by NormalizeEmail
	usersByPhone    map[string]*User // keyed by e.164
	usersByOAuth    map[string]*User // keyed by "provider:subject"
	otpsByID        map[uuid.UUID]*EmailOTP
	otpsByTokenHash map[string]*EmailOTP
	refreshTokens   map[string]*RefreshToken // keyed by token_hash

	// Side-effect trackers (tests inspect these after calls).
	createdOTPs    []*EmailOTP
	consumedOTPIDs []uuid.UUID
	consumedAllFor []uuid.UUID
	incrementedIDs []uuid.UUID
	verifiedEmails []uuid.UUID

	// GAPS #16: which user IDs went through the single-column last_seen_at
	// update instead of a full-row UpdateUser.
	touchedLastSeen []uuid.UUID
	updateUserCalls int

	// C3: reuse-detection call tracking (which revoke path fired).
	revokeAllUserTokensCalls []uuid.UUID
	revokeRefreshTokenCalls  []uuid.UUID
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{
		usersByID:       make(map[uuid.UUID]*User),
		usersByEmail:    make(map[string]*User),
		usersByPhone:    make(map[string]*User),
		usersByOAuth:    make(map[string]*User),
		otpsByID:        make(map[uuid.UUID]*EmailOTP),
		otpsByTokenHash: make(map[string]*EmailOTP),
		refreshTokens:   make(map[string]*RefreshToken),
	}
}

// addUser registers a user in all relevant indexes.
func (r *fakeRepo) addUser(u *User) {
	r.usersByID[u.ID] = u
	if u.Email != nil {
		r.usersByEmail[NormalizeEmail(*u.Email)] = u
	}
	if u.Phone != nil {
		r.usersByPhone[*u.Phone] = u
	}
	if u.OAuthProvider != nil && u.OAuthSubject != nil {
		r.usersByOAuth[*u.OAuthProvider+":"+*u.OAuthSubject] = u
	}
}

// addOTP registers an OTP in all relevant indexes.
func (r *fakeRepo) addOTP(otp *EmailOTP) {
	r.otpsByID[otp.ID] = otp
	if otp.VerifyTokenHash != "" {
		r.otpsByTokenHash[otp.VerifyTokenHash] = otp
	}
}

// --- AuthRepository interface ---

func (r *fakeRepo) CreateUser(_ context.Context, u *User) error {
	r.addUser(u)
	return nil
}

func (r *fakeRepo) FindUserByEmail(_ context.Context, email string) (*User, error) {
	u, ok := r.usersByEmail[NormalizeEmail(email)]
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

func (r *fakeRepo) FindUserByOAuth(_ context.Context, provider, subject string) (*User, error) {
	u, ok := r.usersByOAuth[provider+":"+subject]
	if !ok {
		return nil, ErrNotFound
	}
	return u, nil
}

func (r *fakeRepo) UpdateUser(_ context.Context, u *User) error {
	r.updateUserCalls++
	r.addUser(u)
	return nil
}

func (r *fakeRepo) TouchLastSeen(_ context.Context, userID uuid.UUID) error {
	r.touchedLastSeen = append(r.touchedLastSeen, userID)
	u, ok := r.usersByID[userID]
	if !ok {
		return ErrNotFound
	}
	now := time.Now()
	u.LastSeenAt = &now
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

func (r *fakeRepo) RevokeRefreshToken(_ context.Context, id uuid.UUID, _ *uuid.UUID) error {
	r.revokeRefreshTokenCalls = append(r.revokeRefreshTokenCalls, id)
	return nil
}

func (r *fakeRepo) RevokeAllUserTokens(_ context.Context, userID uuid.UUID) error {
	r.revokeAllUserTokensCalls = append(r.revokeAllUserTokensCalls, userID)
	return nil
}

// addRefreshToken registers a RefreshToken in the fake repo's token index.
func (r *fakeRepo) addRefreshToken(t *RefreshToken) {
	r.refreshTokens[t.TokenHash] = t
}

func (r *fakeRepo) SetVerifiedGender(_ context.Context, _ uuid.UUID, _ string) error {
	return nil
}

func (r *fakeRepo) FindUserByPhone(_ context.Context, phone string) (*User, error) {
	u, ok := r.usersByPhone[phone]
	if !ok {
		return nil, ErrNotFound
	}
	return u, nil
}

func (r *fakeRepo) MarkEmailVerified(_ context.Context, userID uuid.UUID) error {
	r.verifiedEmails = append(r.verifiedEmails, userID)
	if u, ok := r.usersByID[userID]; ok {
		u.IsEmailVerified = true
	}
	return nil
}

func (r *fakeRepo) SetPhoneVerified(_ context.Context, _ uuid.UUID, _ string) error {
	return nil
}

func (r *fakeRepo) CreateEmailOTP(_ context.Context, otp *EmailOTP) error {
	r.addOTP(otp)
	r.createdOTPs = append(r.createdOTPs, otp)
	return nil
}

func (r *fakeRepo) FindActiveEmailOTP(_ context.Context, userID uuid.UUID) (*EmailOTP, error) {
	var latest *EmailOTP
	for _, otp := range r.otpsByID {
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

func (r *fakeRepo) FindActiveEmailOTPByToken(_ context.Context, tokenHash string) (*EmailOTP, error) {
	otp, ok := r.otpsByTokenHash[tokenHash]
	if !ok || otp.ConsumedAt != nil {
		return nil, ErrNotFound
	}
	return otp, nil
}

func (r *fakeRepo) IncrementEmailOTPAttempts(_ context.Context, id uuid.UUID) error {
	r.incrementedIDs = append(r.incrementedIDs, id)
	if otp, ok := r.otpsByID[id]; ok {
		otp.Attempts++
	}
	return nil
}

func (r *fakeRepo) ConsumeEmailOTP(_ context.Context, id uuid.UUID) error {
	r.consumedOTPIDs = append(r.consumedOTPIDs, id)
	if otp, ok := r.otpsByID[id]; ok {
		now := time.Now()
		otp.ConsumedAt = &now
	}
	return nil
}

func (r *fakeRepo) ConsumeAllUserEmailOTPs(_ context.Context, userID uuid.UUID) error {
	r.consumedAllFor = append(r.consumedAllFor, userID)
	now := time.Now()
	for _, otp := range r.otpsByID {
		if otp.UserID == userID && otp.ConsumedAt == nil {
			otp.ConsumedAt = &now
		}
	}
	return nil
}

func (r *fakeRepo) UpdateUserPhoneFields(_ context.Context, userID uuid.UUID, e164, countryCode, national string) error {
	if u, ok := r.usersByID[userID]; ok {
		u.Phone = &e164
		u.PhoneCountryCode = &countryCode
		u.PhoneNational = &national
	}
	return nil
}

// FindUserWithOnboarding returns the user with onboardingDone=false.
// Unit tests don't have a profiles table.
func (r *fakeRepo) FindUserWithOnboarding(_ context.Context, userID uuid.UUID) (*User, bool, error) {
	u, ok := r.usersByID[userID]
	if !ok {
		return nil, false, ErrNotFound
	}
	return u, false, nil
}

// ---------------------------------------------------------------------------
// fakeEmailer — records SendOTP calls
// ---------------------------------------------------------------------------

type fakeEmailer struct {
	mu    sync.Mutex
	calls []struct{ to, code string }
	err   error
}

func (e *fakeEmailer) SendOTP(_ context.Context, to, code string) error {
	e.mu.Lock()
	e.calls = append(e.calls, struct{ to, code string }{to, code})
	e.mu.Unlock()
	return e.err
}

// ---------------------------------------------------------------------------
// fakeFirebaseVerifier — injects test results
// ---------------------------------------------------------------------------

type fakeFirebaseVerifier struct {
	claims *FirebaseClaims
	err    error
}

func (v *fakeFirebaseVerifier) Verify(_ context.Context, _ string) (*FirebaseClaims, error) {
	return v.claims, v.err
}

// ---------------------------------------------------------------------------
// testService — builds a *Service wired with in-memory fakes
// ---------------------------------------------------------------------------

// testRefreshPepper is the JWT_REFRESH_PEPPER stand-in for tests; refresh-token
// hashes in fixtures must be built with HashRefreshToken(raw, testRefreshPepper).
const testRefreshPepper = "test-refresh-pepper-32-chars-long!!"

func testService(repo AuthRepository, emailer *fakeEmailer, fbVerif FirebaseVerifier) *Service {
	cfg := &config.Config{}
	cfg.JWT.AccessSecret = "test-secret-32-characters-long!!"
	cfg.JWT.RefreshTTL = time.Hour
	cfg.JWT.AccessTTL = 15 * time.Minute
	cfg.JWT.RefreshPepper = testRefreshPepper
	cfg.OTP.Length = 6
	cfg.OTP.TTL = 3 * time.Minute
	cfg.OTP.MaxAttempts = 5
	cfg.OTP.ResendCooldown = 30 * time.Second
	jwtSvc := NewJWTService(cfg)
	return &Service{
		repo:    repo,
		jwt:     jwtSvc,
		cfg:     cfg,
		emailer: emailer,
		fbVerif: fbVerif,
	}
}

// ---------------------------------------------------------------------------
// Test helpers
// ---------------------------------------------------------------------------

// makeUserWithOTP adds a user + OTP to the repo and returns the raw
// verification token (pre-hash) that the service would have given the client.
func makeUserWithOTP(
	t *testing.T,
	repo *fakeRepo,
	email string,
	verified bool,
	attempts int,
	expiresAt time.Time,
	createdAt time.Time,
) (user *User, otp *EmailOTP, rawToken string) {
	t.Helper()

	user = &User{
		ID:              uuid.New(),
		Email:           &email,
		PasswordHash:    stringPtr(hashpw(t, "password")),
		Role:            "user",
		VerifiedGender:  "unverified",
		IsEmailVerified: verified,
	}
	repo.addUser(user)

	// Use a fixed code and token so tests can assert on known values.
	const code = "123456"
	rawToken = "test-verify-token-aaaaaaaaaaaaaaaaaaaaaaaa"
	otp = &EmailOTP{
		ID:              uuid.New(),
		UserID:          user.ID,
		CodeHash:        sha256Hash(code),
		VerifyTokenHash: sha256Hash(rawToken),
		ExpiresAt:       expiresAt,
		Attempts:        attempts,
		CreatedAt:       createdAt,
	}
	repo.addOTP(otp)
	return user, otp, rawToken
}

// hashpw uses the minimum bcrypt cost so tests run quickly.
func hashpw(t *testing.T, pw string) string {
	t.Helper()
	h, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.MinCost)
	require.NoError(t, err)
	return string(h)
}

// ---------------------------------------------------------------------------
// TestSignUp — 3 cases
// ---------------------------------------------------------------------------

func TestSignUp_NewEmail(t *testing.T) {
	repo := newFakeRepo()
	svc := testService(repo, &fakeEmailer{}, &fakeFirebaseVerifier{})

	resp, err := svc.SignUp(context.Background(), SignUpRequest{
		Email:    "new@example.com",
		Password: "password1",
	})
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.NotEmpty(t, resp.VerificationToken)
	assert.Equal(t, 180, resp.ExpiresIn, "expires_in must equal OTP TTL (3m) in seconds")
	assert.Equal(t, "new@example.com", resp.Email)
	require.Len(t, repo.createdOTPs, 1, "one OTP must be persisted")
}

func TestSignUp_UnverifiedResend(t *testing.T) {
	repo := newFakeRepo()
	svc := testService(repo, &fakeEmailer{}, &fakeFirebaseVerifier{})

	existing, _, _ := makeUserWithOTP(t, repo, "resend@example.com", false, 0,
		time.Now().Add(3*time.Minute), time.Now().Add(-1*time.Minute))
	prevCount := len(repo.usersByID)

	resp, err := svc.SignUp(context.Background(), SignUpRequest{
		Email:    "resend@example.com",
		Password: "any",
	})
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.NotEmpty(t, resp.VerificationToken)
	assert.Equal(t, prevCount, len(repo.usersByID), "must not create a new user on resend path")
	assert.Contains(t, repo.consumedAllFor, existing.ID, "old OTPs must be consumed before issuing new")
}

func TestSignUp_VerifiedEmailConflict(t *testing.T) {
	repo := newFakeRepo()
	svc := testService(repo, &fakeEmailer{}, &fakeFirebaseVerifier{})

	makeUserWithOTP(t, repo, "taken@example.com", true /* verified */, 0,
		time.Now().Add(3*time.Minute), time.Now())

	_, err := svc.SignUp(context.Background(), SignUpRequest{
		Email:    "taken@example.com",
		Password: "password1",
	})
	assert.ErrorIs(t, err, ErrConflict)
}

// ---------------------------------------------------------------------------
// TestVerifyEmail — 5 cases
// ---------------------------------------------------------------------------

func TestVerifyEmail_HappyPath(t *testing.T) {
	repo := newFakeRepo()
	svc := testService(repo, &fakeEmailer{}, &fakeFirebaseVerifier{})

	_, _, rawToken := makeUserWithOTP(t, repo, "verify@example.com", false, 0,
		time.Now().Add(3*time.Minute), time.Now())

	resp, err := svc.VerifyEmail(context.Background(), VerifyEmailRequest{
		VerificationToken: rawToken,
		Code:              "123456",
	})
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, "signup", resp.AuthMode)
	assert.NotEmpty(t, resp.AccessToken)
	assert.NotEmpty(t, resp.RefreshToken)
}

func TestVerifyEmail_WrongToken(t *testing.T) {
	repo := newFakeRepo()
	svc := testService(repo, &fakeEmailer{}, &fakeFirebaseVerifier{})

	_, err := svc.VerifyEmail(context.Background(), VerifyEmailRequest{
		VerificationToken: "completely-wrong-token",
		Code:              "123456",
	})
	assert.ErrorIs(t, err, ErrBadRequest)
}

func TestVerifyEmail_ExpiredOTP(t *testing.T) {
	repo := newFakeRepo()
	svc := testService(repo, &fakeEmailer{}, &fakeFirebaseVerifier{})

	_, _, rawToken := makeUserWithOTP(t, repo, "expired@example.com", false, 0,
		time.Now().Add(-1*time.Minute) /* already expired */, time.Now())

	_, err := svc.VerifyEmail(context.Background(), VerifyEmailRequest{
		VerificationToken: rawToken,
		Code:              "123456",
	})
	assert.ErrorIs(t, err, ErrBadRequest)
}

func TestVerifyEmail_WrongCode_IncrementsAttempts(t *testing.T) {
	repo := newFakeRepo()
	svc := testService(repo, &fakeEmailer{}, &fakeFirebaseVerifier{})

	_, otp, rawToken := makeUserWithOTP(t, repo, "wrongcode@example.com", false, 0,
		time.Now().Add(3*time.Minute), time.Now())

	_, err := svc.VerifyEmail(context.Background(), VerifyEmailRequest{
		VerificationToken: rawToken,
		Code:              "000000", // wrong
	})
	assert.ErrorIs(t, err, ErrBadRequest)
	assert.Contains(t, repo.incrementedIDs, otp.ID, "attempts must be incremented on wrong code")
}

func TestVerifyEmail_MaxAttempts_Locked(t *testing.T) {
	repo := newFakeRepo()
	svc := testService(repo, &fakeEmailer{}, &fakeFirebaseVerifier{})

	_, _, rawToken := makeUserWithOTP(t, repo, "locked@example.com", false, 5, /* == MaxAttempts */
		time.Now().Add(3*time.Minute), time.Now())

	_, err := svc.VerifyEmail(context.Background(), VerifyEmailRequest{
		VerificationToken: rawToken,
		Code:              "123456", // correct but locked
	})
	assert.ErrorIs(t, err, ErrBadRequest)
}

// ---------------------------------------------------------------------------
// TestResendOTP — 3 cases
// ---------------------------------------------------------------------------

func TestResendOTP_WithinCooldown(t *testing.T) {
	repo := newFakeRepo()
	svc := testService(repo, &fakeEmailer{}, &fakeFirebaseVerifier{})

	// createdAt = now (0s elapsed < 30s cooldown).
	_, _, rawToken := makeUserWithOTP(t, repo, "cooldown@example.com", false, 0,
		time.Now().Add(3*time.Minute), time.Now())

	_, err := svc.ResendOTP(context.Background(), ResendOTPRequest{VerificationToken: rawToken})
	assert.ErrorIs(t, err, ErrTooManyRequests)
}

func TestResendOTP_AfterCooldown(t *testing.T) {
	repo := newFakeRepo()
	svc := testService(repo, &fakeEmailer{}, &fakeFirebaseVerifier{})

	// createdAt = 31s ago (> 30s cooldown).
	_, _, rawToken := makeUserWithOTP(t, repo, "cooldownok@example.com", false, 0,
		time.Now().Add(3*time.Minute), time.Now().Add(-31*time.Second))

	resp, err := svc.ResendOTP(context.Background(), ResendOTPRequest{VerificationToken: rawToken})
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.NotEmpty(t, resp.VerificationToken)
	assert.Len(t, repo.consumedAllFor, 1, "old OTPs must be consumed before issuing new one")
}

func TestResendOTP_StaleToken(t *testing.T) {
	repo := newFakeRepo()
	svc := testService(repo, &fakeEmailer{}, &fakeFirebaseVerifier{})

	_, err := svc.ResendOTP(context.Background(), ResendOTPRequest{
		VerificationToken: "totally-unknown-stale-token",
	})
	assert.ErrorIs(t, err, ErrBadRequest)
}

// ---------------------------------------------------------------------------
// TestLogin — 4 cases
// ---------------------------------------------------------------------------

func TestLogin_VerifiedUser(t *testing.T) {
	repo := newFakeRepo()
	svc := testService(repo, &fakeEmailer{}, &fakeFirebaseVerifier{})

	email := "verified@example.com"
	u := &User{
		ID:              uuid.New(),
		Email:           &email,
		PasswordHash:    stringPtr(hashpw(t, "correct")),
		Role:            "user",
		VerifiedGender:  "unverified",
		IsEmailVerified: true,
	}
	repo.addUser(u)

	resp, err := svc.Login(context.Background(), LoginRequest{Email: email, Password: "correct"})
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, "signin", resp.AuthMode)
	assert.NotEmpty(t, resp.AccessToken)
	assert.NotEmpty(t, resp.RefreshToken)
}

// caseSensitiveRepo wraps fakeRepo but does an EXACT (case-sensitive) email
// match, mirroring the real PG `WHERE email = ?`. It proves the service
// normalizes the email BEFORE the lookup; without that, a user who signed up
// with "User@Example.com" (stored lowercased) could not log in with mixed case.
type caseSensitiveRepo struct {
	*fakeRepo
	byExactEmail map[string]*User
}

func (r *caseSensitiveRepo) FindUserByEmail(_ context.Context, email string) (*User, error) {
	u, ok := r.byExactEmail[email] // exact match, no normalization
	if !ok {
		return nil, ErrNotFound
	}
	return u, nil
}

func TestLogin_MixedCaseEmail_Normalized(t *testing.T) {
	base := newFakeRepo()
	repo := &caseSensitiveRepo{fakeRepo: base, byExactEmail: map[string]*User{}}
	svc := testService(repo, &fakeEmailer{}, &fakeFirebaseVerifier{})

	stored := "user@example.com" // as SignUp would persist it (normalized)
	u := &User{
		ID:              uuid.New(),
		Email:           &stored,
		PasswordHash:    stringPtr(hashpw(t, "correct")),
		Role:            "user",
		VerifiedGender:  "unverified",
		IsEmailVerified: true,
	}
	base.addUser(u)
	repo.byExactEmail[stored] = u

	// Client logs in with mixed-case + surrounding space.
	resp, err := svc.Login(context.Background(), LoginRequest{Email: "  User@Example.com ", Password: "correct"})
	require.NoError(t, err, "login must normalize email before lookup")
	require.NotNil(t, resp)
	assert.Equal(t, "signin", resp.AuthMode)
}

func TestLogin_UnverifiedUser_Returns403Data(t *testing.T) {
	repo := newFakeRepo()
	svc := testService(repo, &fakeEmailer{}, &fakeFirebaseVerifier{})

	email := "unverified@example.com"
	u := &User{
		ID:              uuid.New(),
		Email:           &email,
		PasswordHash:    stringPtr(hashpw(t, "correct")),
		Role:            "user",
		VerifiedGender:  "unverified",
		IsEmailVerified: false,
	}
	repo.addUser(u)

	_, err := svc.Login(context.Background(), LoginRequest{Email: email, Password: "correct"})
	require.Error(t, err)

	var unverifiedErr *UnverifiedLoginError
	require.ErrorAs(t, err, &unverifiedErr, "error must be *UnverifiedLoginError")
	assert.NotEmpty(t, unverifiedErr.VerificationToken)
	assert.Greater(t, unverifiedErr.ExpiresIn, 0)
}

func TestLogin_WrongPassword(t *testing.T) {
	repo := newFakeRepo()
	svc := testService(repo, &fakeEmailer{}, &fakeFirebaseVerifier{})

	email := "pw@example.com"
	u := &User{
		ID:              uuid.New(),
		Email:           &email,
		PasswordHash:    stringPtr(hashpw(t, "correct")),
		Role:            "user",
		VerifiedGender:  "unverified",
		IsEmailVerified: true,
	}
	repo.addUser(u)

	_, err := svc.Login(context.Background(), LoginRequest{Email: email, Password: "wrong"})
	assert.ErrorIs(t, err, ErrUnauthorized)
}

func TestLogin_UnknownEmail(t *testing.T) {
	repo := newFakeRepo()
	svc := testService(repo, &fakeEmailer{}, &fakeFirebaseVerifier{})

	_, err := svc.Login(context.Background(), LoginRequest{
		Email:    "nobody@example.com",
		Password: "anything",
	})
	assert.ErrorIs(t, err, ErrUnauthorized)
}

// ---------------------------------------------------------------------------
// TestPhoneFirebaseLogin — 3 cases
// ---------------------------------------------------------------------------

func TestPhoneFirebaseLogin_NewPhone_IsSignup(t *testing.T) {
	repo := newFakeRepo()
	phone := "+14155552671"
	cc := "+1"
	pn := "4155552671"
	fbVerif := &fakeFirebaseVerifier{claims: &FirebaseClaims{UID: "uid1", Phone: phone}}
	svc := testService(repo, &fakeEmailer{}, fbVerif)

	resp, err := svc.PhoneFirebaseLogin(context.Background(), PhoneFirebaseRequest{
		IDToken:     "tok",
		CountryCode: cc,
		PhoneNumber: pn,
	})
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, "signup", resp.AuthMode)
	assert.NotEmpty(t, resp.AccessToken)
	require.Len(t, repo.usersByID, 1)
	var created *User
	for _, u := range repo.usersByID {
		created = u
	}
	require.NotNil(t, created)
	assert.Equal(t, phone, *created.Phone)
	assert.Equal(t, cc, *created.PhoneCountryCode)
	assert.Equal(t, pn, *created.PhoneNational)
}

func TestPhoneFirebaseLogin_ExistingPhone_IsSignin(t *testing.T) {
	repo := newFakeRepo()
	phone := "+14155559999"
	u := &User{
		ID:             uuid.New(),
		Phone:          &phone,
		PhoneVerified:  true,
		Role:           "user",
		VerifiedGender: "unverified",
	}
	repo.addUser(u)

	fbVerif := &fakeFirebaseVerifier{claims: &FirebaseClaims{UID: "uid2", Phone: phone}}
	svc := testService(repo, &fakeEmailer{}, fbVerif)

	resp, err := svc.PhoneFirebaseLogin(context.Background(), PhoneFirebaseRequest{
		IDToken:     "tok",
		CountryCode: "+1",
		PhoneNumber: "4155559999",
	})
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, "signin", resp.AuthMode)
	assert.Len(t, repo.usersByID, 1)
}

func TestPhoneFirebaseLogin_E164Mismatch_BadRequest(t *testing.T) {
	repo := newFakeRepo()
	fbVerif := &fakeFirebaseVerifier{claims: &FirebaseClaims{UID: "uid3", Phone: "+14155552671"}}
	svc := testService(repo, &fakeEmailer{}, fbVerif)

	_, err := svc.PhoneFirebaseLogin(context.Background(), PhoneFirebaseRequest{
		IDToken:     "tok",
		CountryCode: "+1",
		PhoneNumber: "9999999999", // mismatch with Firebase claim
	})
	assert.ErrorIs(t, err, ErrBadRequest)
}

// ---------------------------------------------------------------------------
// TestOAuthLogin — 2 cases (via issueTokens; no external token verify in unit tests)
// ---------------------------------------------------------------------------

func TestOAuthLogin_NewAccount_IsSignup(t *testing.T) {
	repo := newFakeRepo()
	svc := testService(repo, &fakeEmailer{}, &fakeFirebaseVerifier{})

	email := "oauth-new@example.com"
	u := &User{
		ID:             uuid.New(),
		Email:          &email,
		Role:           "user",
		VerifiedGender: "unverified",
	}
	repo.addUser(u)

	resp, err := svc.issueTokens(context.Background(), u, "signup")
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, "signup", resp.AuthMode)
	assert.NotEmpty(t, resp.AccessToken)
}

func TestOAuthLogin_ExistingAccount_IsSignin(t *testing.T) {
	repo := newFakeRepo()
	svc := testService(repo, &fakeEmailer{}, &fakeFirebaseVerifier{})

	email := "oauth-exist@example.com"
	u := &User{
		ID:             uuid.New(),
		Email:          &email,
		Role:           "user",
		VerifiedGender: "unverified",
	}
	repo.addUser(u)

	resp, err := svc.issueTokens(context.Background(), u, "signin")
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, "signin", resp.AuthMode)
}

// ---------------------------------------------------------------------------
// TestGenerateOTPCode — code shape validation
// ---------------------------------------------------------------------------

func TestGenerateOTPCode_ShapeAndLength(t *testing.T) {
	for _, n := range []int{4, 6, 8} {
		t.Run("length", func(t *testing.T) {
			code, err := generateOTPCode(n)
			require.NoError(t, err)
			require.Len(t, code, n)
			for _, ch := range code {
				assert.True(t, ch >= '0' && ch <= '9',
					"non-digit character %q in code %q", string(ch), code)
			}
		})
	}
}
