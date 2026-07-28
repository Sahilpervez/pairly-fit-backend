package httpx_test

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/pairly/fit-backend/internal/event"
	"github.com/pairly/fit-backend/internal/platform/httpx"
	"github.com/pairly/fit-backend/internal/qr"
)

// TestEventQRSentinelParity asserts that event and qr's independently
// declared sentinels for the same logical error (meetup not found, QR
// expired, already verified, not host) produce identical status + code
// through httpx.WriteError. The two packages cannot share these sentinels
// (rule #1 forbids internal/event <-> internal/qr imports) — this test is
// the contract that keeps the duplication honest.
func TestEventQRSentinelParity(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cases := []struct {
		name     string
		eventErr error
		qrErr    error
	}{
		{"meetup not found", event.ErrMeetupNotFound, qr.ErrMeetupNotFound},
		{"qr expired", event.ErrQRExpired, qr.ErrQRExpired},
		{"already verified", event.ErrAlreadyVerified, qr.ErrAlreadyVerified},
		{"not host", event.ErrNotHost, qr.ErrNotHost},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eventStatus, eventCode := writeAndDecode(t, tc.eventErr)
			qrStatus, qrCode := writeAndDecode(t, tc.qrErr)
			require.Equal(t, eventStatus, qrStatus, "status must agree")
			require.Equal(t, eventCode, qrCode, "code must agree")
		})
	}
}

func writeAndDecode(t *testing.T, err error) (int, string) {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	httpx.WriteError(c, err)

	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	return w.Code, body.Error.Code
}
