package event

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/pairly/fit-backend/internal/platform/httpx"
)

// TestSentinels_StatusAndCode is a table test over every event sentinel,
// asserting the HTTP status and machine-readable code httpx.WriteError
// produces for each — the error-code contract mobile binds to (B1).
func TestSentinels_StatusAndCode(t *testing.T) {
	gin.SetMode(gin.TestMode)

	cases := []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"ErrEventNotFound", ErrEventNotFound, 404, "event_not_found"},
		{"ErrAlreadyJoined", ErrAlreadyJoined, 409, "already_joined"},
		{"ErrNotHost", ErrNotHost, 403, "not_event_host"},
		{"ErrEventCancelled", ErrEventCancelled, 409, "event_cancelled"},
		{"ErrMeetupNotFound", ErrMeetupNotFound, 404, "meetup_not_found"},
		{"ErrQRExpired", ErrQRExpired, 410, "qr_expired"},
		{"ErrAlreadyVerified", ErrAlreadyVerified, 409, "meetup_already_verified"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			httpx.WriteError(c, tc.err)

			require.Equal(t, tc.status, w.Code)

			var body struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
			require.Equal(t, tc.code, body.Error.Code)
		})
	}
}
