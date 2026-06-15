package email

import (
	"context"
	"encoding/base64"
	"io"
	"mime"
	"mime/multipart"
	"net/mail"
	"strings"
	"testing"
	"time"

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

// refTime is a fixed timestamp for deterministic message construction in tests.
func refTime() time.Time {
	return time.Date(2026, 6, 16, 10, 30, 0, 0, time.UTC)
}

// parseAltParts parses a multipart/alternative message and returns the decoded
// body of each part keyed by its base media type (e.g. "text/plain").
func parseAltParts(t *testing.T, raw []byte) (map[string]string, *mail.Message) {
	t.Helper()
	msg, err := mail.ReadMessage(strings.NewReader(string(raw)))
	require.NoError(t, err, "message must be a valid RFC 5322 message")

	mediaType, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	require.NoError(t, err)
	require.Equal(t, "multipart/alternative", mediaType)
	require.NotEmpty(t, params["boundary"])

	parts := map[string]string{}
	mr := multipart.NewReader(msg.Body, params["boundary"])
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		require.NoError(t, err)

		ct, _, err := mime.ParseMediaType(p.Header.Get("Content-Type"))
		require.NoError(t, err)

		encoded, err := io.ReadAll(p)
		require.NoError(t, err)

		require.Equal(t, "base64", p.Header.Get("Content-Transfer-Encoding"))
		decoded, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(strings.ReplaceAll(string(encoded), "\r\n", ""), "\n", ""))
		require.NoError(t, err, "part %s must be valid base64", ct)
		parts[ct] = string(decoded)
	}
	return parts, msg
}

func TestBuildOTPMessage_WellFormedMultipart(t *testing.T) {
	raw, err := buildOTPMessage("no-reply@pairly.fit", "user@example.com", "428913", refTime())
	require.NoError(t, err)

	parts, msg := parseAltParts(t, raw)

	// Required deliverability headers.
	assert.Equal(t, "no-reply@pairly.fit", msg.Header.Get("From"))
	assert.Equal(t, "user@example.com", msg.Header.Get("To"))
	assert.Equal(t, "1.0", msg.Header.Get("MIME-Version"))
	assert.NotEmpty(t, msg.Header.Get("Date"))
	assert.Regexp(t, `^<[0-9a-f]+@pairly\.fit>$`, msg.Header.Get("Message-ID"))

	// Both alternatives present and carrying the code.
	require.Contains(t, parts, "text/plain")
	require.Contains(t, parts, "text/html")
	assert.Contains(t, parts["text/plain"], "428913")
	assert.Contains(t, parts["text/html"], "428913")
	assert.Contains(t, parts["text/html"], "Verify your email")
	assert.Contains(t, parts["text/html"], "<!DOCTYPE html>")
	// HTML comments (Outlook conditionals / preheader) must survive — proving we
	// did not run the body through html/template, which strips comments.
	assert.Contains(t, parts["text/html"], "<!--[if mso]>")
}

func TestBuildOTPMessage_NoLineExceedsSMTPLimit(t *testing.T) {
	// RFC 5321 caps a line at 1000 octets including CRLF; base64 wrapping must
	// keep every line well under that even though the HTML has very long lines.
	raw, err := buildOTPMessage("no-reply@pairly.fit", "user@example.com", "000000", refTime())
	require.NoError(t, err)
	for _, line := range strings.Split(string(raw), "\r\n") {
		assert.LessOrEqual(t, len(line), 998, "line too long for SMTP: %q", line)
	}
}

func TestBuildOTPMessage_MessageIDUnique(t *testing.T) {
	a, err := buildOTPMessage("no-reply@pairly.fit", "u@example.com", "111111", refTime())
	require.NoError(t, err)
	b, err := buildOTPMessage("no-reply@pairly.fit", "u@example.com", "111111", refTime())
	require.NoError(t, err)
	_, ma := parseAltParts(t, a)
	_, mb := parseAltParts(t, b)
	assert.NotEqual(t, ma.Header.Get("Message-ID"), mb.Header.Get("Message-ID"))
}

func TestRenderOTPText_ContainsCode(t *testing.T) {
	assert.Contains(t, RenderOTPText("654321"), "654321")
}

func TestRenderOTPHTML_EscapesNothingButRendersCode(t *testing.T) {
	html, err := RenderOTPHTML("654321")
	require.NoError(t, err)
	assert.Contains(t, html, "654321")
}
