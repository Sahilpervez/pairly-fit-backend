// Package email provides OTP email delivery, mirroring internal/push.
package email

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log/slog"
	"net"
	"net/smtp"
	"strings"
	"time"
)

// Emailer is the interface for sending OTP emails.
type Emailer interface {
	SendOTP(ctx context.Context, to, code string) error
}

// StubEmailer logs OTP codes and does nothing else. Use in development.
type StubEmailer struct{}

// SendOTP logs the OTP code to the default slog logger and returns nil.
// Logging the code is intentional — it is the dev delivery channel.
func (e *StubEmailer) SendOTP(ctx context.Context, to, code string) error {
	slog.Default().Info("email otp (stub)", "to", to, "code", code)
	return nil
}

// SMTPEmailer sends OTP emails via an SMTP relay.
type SMTPEmailer struct {
	host string
	port string
	user string
	pass string
	from string
}

// NewSMTPEmailer constructs an SMTPEmailer. Both host and from are required.
func NewSMTPEmailer(host, port, user, pass, from string) (*SMTPEmailer, error) {
	if host == "" {
		return nil, errors.New("email: smtp host is required")
	}
	if from == "" {
		return nil, errors.New("email: from address is required")
	}
	return &SMTPEmailer{
		host: host,
		port: port,
		user: user,
		pass: pass,
		from: from,
	}, nil
}

// SendOTP sends a 6-digit OTP to `to` via SMTP. A 10-second context timeout is
// enforced because net/smtp.SendMail is not context-aware; the send runs in a
// goroutine and the call returns ctx.Err() if the deadline fires first.
//
// Known leak (verified 2026-05-24, accepted per design §risks):
//   The dispatched goroutine continues running smtp.SendMail until the
//   stdlib's internal net.Dial resolves -- bounded by the OS TCP connect
//   timeout (~75s on Linux defaults, up to a few minutes under retries) or
//   by the SMTP server eventually responding. Worst-case lifetime is on the
//   order of minutes, not unbounded.
//   Volume context: OTP requests are anti-enumerated and rate-limited to
//   10/min per IP, and most callers hit StubEmailer in dev. A correctly-
//   sized prod SMTP path will resolve in <1s in the vast majority of cases.
//   Mitigation rejected: a context-aware fix requires reimplementing
//   smtp.SendMail step-by-step over net.DialContext (Hello/StartTLS/Auth/
//   Mail/Rcpt/Data/Quit) -- not a one-liner. Revisit if traffic grows or a
//   pathological SMTP host appears in operations.
func (e *SMTPEmailer) SendOTP(ctx context.Context, to, code string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	msg, err := buildOTPMessage(e.from, to, code, time.Now())
	if err != nil {
		return err
	}

	addr := net.JoinHostPort(e.host, e.port)

	var auth smtp.Auth
	if e.user != "" {
		auth = smtp.PlainAuth("", e.user, e.pass, e.host)
	}

	done := make(chan error, 1)
	go func() {
		done <- smtp.SendMail(addr, auth, e.from, []string{to}, msg)
	}()

	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// buildOTPMessage assembles an RFC 5322 / MIME multipart/alternative message
// carrying both a text/plain and a text/html rendering of the OTP. Both parts
// are base64-encoded with 76-column wrapping so no SMTP line-length limit
// (RFC 5321 §4.5.3.1, 1000 octets incl. CRLF) can ever be exceeded, regardless
// of how long the inline-styled HTML lines are. `now` is injected for tests.
func buildOTPMessage(from, to, code string, now time.Time) ([]byte, error) {
	htmlBody, err := RenderOTPHTML(code)
	if err != nil {
		return nil, err
	}
	textBody := RenderOTPText(code)

	boundary, err := randomToken(24)
	if err != nil {
		return nil, err
	}
	midToken, err := randomToken(16)
	if err != nil {
		return nil, err
	}

	domain := "pairly.fit"
	if at := strings.LastIndex(from, "@"); at >= 0 && at < len(from)-1 {
		domain = from[at+1:]
	}

	var b strings.Builder
	b.WriteString("From: " + from + "\r\n")
	b.WriteString("To: " + to + "\r\n")
	b.WriteString("Subject: Your Pairly Fit verification code\r\n")
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Date: " + now.Format(time.RFC1123Z) + "\r\n")
	b.WriteString("Message-ID: <" + midToken + "@" + domain + ">\r\n")
	b.WriteString("Content-Type: multipart/alternative; boundary=\"" + boundary + "\"\r\n")
	b.WriteString("\r\n")

	writePart := func(contentType, body string) {
		b.WriteString("--" + boundary + "\r\n")
		b.WriteString("Content-Type: " + contentType + "; charset=\"UTF-8\"\r\n")
		b.WriteString("Content-Transfer-Encoding: base64\r\n")
		b.WriteString("\r\n")
		b.WriteString(wrap76(base64.StdEncoding.EncodeToString([]byte(body))))
		b.WriteString("\r\n")
	}
	// Lowest-fidelity alternative first, highest last (RFC 2046 §5.1.4):
	// clients render the last part they can display.
	writePart("text/plain", textBody)
	writePart("text/html", htmlBody)

	b.WriteString("--" + boundary + "--\r\n")
	return []byte(b.String()), nil
}

// wrap76 inserts a CRLF every 76 characters, the MIME base64 line limit
// (RFC 2045 §6.8).
func wrap76(s string) string {
	const limit = 76
	if len(s) <= limit {
		return s
	}
	var b strings.Builder
	for len(s) > limit {
		b.WriteString(s[:limit])
		b.WriteString("\r\n")
		s = s[limit:]
	}
	b.WriteString(s)
	return b.String()
}

// randomToken returns nBytes of crypto-random data as a hex string, used for
// the MIME boundary and Message-ID (both must be unguessable/unique).
func randomToken(nBytes int) (string, error) {
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

// New returns a StubEmailer when host is empty, otherwise an SMTPEmailer.
// Mirrors push.New.
func New(host, port, user, pass, from string) (Emailer, error) {
	if host == "" {
		return &StubEmailer{}, nil
	}
	return NewSMTPEmailer(host, port, user, pass, from)
}

var _ Emailer = (*StubEmailer)(nil)
var _ Emailer = (*SMTPEmailer)(nil)
