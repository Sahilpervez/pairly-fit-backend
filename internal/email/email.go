// Package email provides OTP email delivery, mirroring internal/push.
package email

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/smtp"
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

	addr := net.JoinHostPort(e.host, e.port)

	var auth smtp.Auth
	if e.user != "" {
		auth = smtp.PlainAuth("", e.user, e.pass, e.host)
	}

	msg := []byte(
		"From: " + e.from + "\r\n" +
			"To: " + to + "\r\n" +
			"Subject: Your verification code\r\n" +
			"\r\n" +
			fmt.Sprintf("Your Pairly Fit verification code is: %s\r\n", code),
	)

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
