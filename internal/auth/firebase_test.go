package auth

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStubFirebaseVerifier_NotDevelopment(t *testing.T) {
	t.Setenv("APP_ENV", "production")
	v := &StubFirebaseVerifier{}
	_, err := v.Verify(context.Background(), `{"uid":"u1","phone_number":"+1555"}`)
	assert.Error(t, err, "stub must error when APP_ENV is not development")
}

func TestStubFirebaseVerifier_ValidJSON(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	v := &StubFirebaseVerifier{}
	claims, err := v.Verify(context.Background(), `{"uid":"abc123","phone_number":"+15551234567"}`)
	require.NoError(t, err)
	require.NotNil(t, claims)
	assert.Equal(t, "abc123", claims.UID)
	assert.Equal(t, "+15551234567", claims.Phone)
}

func TestStubFirebaseVerifier_MalformedJSON(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	v := &StubFirebaseVerifier{}
	_, err := v.Verify(context.Background(), "not-json")
	assert.Error(t, err, "malformed JSON must return an error")
}

func TestNewFirebaseVerifier_EmptyPath(t *testing.T) {
	verifier, err := NewFirebaseVerifier("")
	require.NoError(t, err)
	_, ok := verifier.(*StubFirebaseVerifier)
	assert.True(t, ok, "empty credentials path must return *StubFirebaseVerifier")
}

func TestStubFirebaseVerifier_EmptyEnv(t *testing.T) {
	t.Setenv("APP_ENV", "")
	v := &StubFirebaseVerifier{}
	_, err := v.Verify(context.Background(), `{"uid":"u1","phone_number":"+1555"}`)
	assert.Error(t, err, "stub must error when APP_ENV is empty")
}
