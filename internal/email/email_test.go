package email

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNew_EmptyHost_ReturnsStub(t *testing.T) {
	e, err := New("", "587", "", "", "no-reply@example.com")
	require.NoError(t, err)
	_, ok := e.(*StubEmailer)
	assert.True(t, ok, "empty host must return *StubEmailer")
}

func TestNew_NonEmptyHost_ReturnsSMTP(t *testing.T) {
	e, err := New("smtp.example.com", "587", "user", "pass", "no-reply@example.com")
	require.NoError(t, err)
	_, ok := e.(*SMTPEmailer)
	assert.True(t, ok, "non-empty host must return *SMTPEmailer")
}

func TestStubEmailer_SendOTP_ReturnsNil(t *testing.T) {
	e := &StubEmailer{}
	err := e.SendOTP(context.Background(), "recipient@example.com", "123456")
	assert.NoError(t, err)
}

func TestNewSMTPEmailer_EmptyHost_ReturnsError(t *testing.T) {
	_, err := NewSMTPEmailer("", "587", "", "", "no-reply@example.com")
	assert.Error(t, err, "empty host must return an error")
}

func TestNewSMTPEmailer_EmptyFrom_ReturnsError(t *testing.T) {
	_, err := NewSMTPEmailer("smtp.example.com", "587", "", "", "")
	assert.Error(t, err, "empty from address must return an error")
}

func TestNewSMTPEmailer_ValidArgs_ReturnsEmailer(t *testing.T) {
	e, err := NewSMTPEmailer("smtp.example.com", "587", "user", "pass", "no-reply@example.com")
	require.NoError(t, err)
	assert.NotNil(t, e)
}
