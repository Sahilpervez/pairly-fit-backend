package auth

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

// ---------------------------------------------------------------------------
// TestLogin — last_seen_at write (GAPS #16)
// ---------------------------------------------------------------------------

// TestLogin_TouchesLastSeenWithoutFullRowWrite pins the GAPS #16 fix: Login
// must not read a User, mutate LastSeenAt, and Save() the whole row back —
// that clobbers any column changed concurrently (e.g. an admin ban landing
// between the read and the write).
func TestLogin_TouchesLastSeenWithoutFullRowWrite(t *testing.T) {
	repo := newFakeRepo()
	svc := testService(repo, &fakeEmailer{}, &fakeFirebaseVerifier{})

	email := "login@example.com"
	pw, err := bcrypt.GenerateFromPassword([]byte("correct-horse-battery"), bcrypt.MinCost)
	require.NoError(t, err)
	pwStr := string(pw)
	u := &User{
		ID:              uuid.New(),
		Email:           &email,
		PasswordHash:    &pwStr,
		Role:            "user",
		VerifiedGender:  "unverified",
		IsEmailVerified: true,
	}
	repo.addUser(u)

	_, err = svc.Login(context.Background(), LoginRequest{Email: email, Password: "correct-horse-battery"})
	require.NoError(t, err)

	assert.Equal(t, []uuid.UUID{u.ID}, repo.touchedLastSeen)
	assert.Zero(t, repo.updateUserCalls, "login must not write the whole user row back")
}

// ---------------------------------------------------------------------------
// TestRefreshToken — reuse-detection branch (C3)
// ---------------------------------------------------------------------------

// TestRefreshToken_ReuseDetected_RevokesAllNotJustOne verifies that replaying
// an already-rotated (revoked) refresh token triggers the forced-revocation
// path (RevokeAllUserTokens, which also purges push_tokens — see
// repository.go), not the normal single-token rotation path.
func TestRefreshToken_ReuseDetected_RevokesAllNotJustOne(t *testing.T) {
	repo := newFakeRepo()
	svc := testService(repo, &fakeEmailer{}, &fakeFirebaseVerifier{})

	userID := uuid.New()
	rawToken := "reused-refresh-token-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	past := time.Now().Add(-time.Hour)
	repo.addRefreshToken(&RefreshToken{
		ID:        uuid.New(),
		UserID:    userID,
		TokenHash: HashRefreshToken(rawToken, testRefreshPepper),
		ExpiresAt: time.Now().Add(time.Hour),
		RevokedAt: &past, // already rotated once — this is a replay
	})

	_, err := svc.RefreshToken(context.Background(), rawToken, "127.0.0.1", "test-agent")
	require.ErrorIs(t, err, ErrUnauthorized)
	assert.Equal(t, []uuid.UUID{userID}, repo.revokeAllUserTokensCalls)
	assert.Empty(t, repo.revokeRefreshTokenCalls, "reuse-detection branch must return before the normal-rotation RevokeRefreshToken call")
}

// TestRefreshToken_NormalRotation_RevokesOneNotAll verifies that a normal
// (non-revoked, non-expired) refresh does the single-token rotation, not the
// forced-revocation reap.
func TestRefreshToken_NormalRotation_RevokesOneNotAll(t *testing.T) {
	repo := newFakeRepo()
	svc := testService(repo, &fakeEmailer{}, &fakeFirebaseVerifier{})

	email := "refresh@example.com"
	u := &User{
		ID:             uuid.New(),
		Email:          &email,
		Role:           "user",
		VerifiedGender: "unverified",
	}
	repo.addUser(u)

	tokenID := uuid.New()
	rawToken := "fresh-refresh-token-bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	repo.addRefreshToken(&RefreshToken{
		ID:        tokenID,
		UserID:    u.ID,
		TokenHash: HashRefreshToken(rawToken, testRefreshPepper),
		ExpiresAt: time.Now().Add(time.Hour),
		RevokedAt: nil,
	})

	resp, err := svc.RefreshToken(context.Background(), rawToken, "127.0.0.1", "test-agent")
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, []uuid.UUID{tokenID}, repo.revokeRefreshTokenCalls)
	assert.Empty(t, repo.revokeAllUserTokensCalls)
}
