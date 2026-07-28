package push

import (
	"context"
	"errors"
	"testing"

	"firebase.google.com/go/v4/messaging"
	"github.com/stretchr/testify/assert"
)

// Note on coverage: messaging.IsUnregistered / messaging.IsInvalidArgument type-assert
// the response error against *internal.FirebaseError, an unexported type from
// firebase.google.com/go/v4/internal that this module cannot construct (Go's internal
// package visibility rules only allow that package to be imported from within
// firebase.google.com/go/v4/...). There is no SDK-exported constructor either. So a
// genuine UNREGISTERED/INVALID_ARGUMENT SendResponse.Error cannot be fabricated from
// outside the firebase-admin-go module — these tests instead cover the parts of
// invalidTokensFromResponses that are reachable: all-success, and a non-FirebaseError
// failure (which must NOT be misclassified as invalid).

func TestInvalidTokensFromResponses_AllSuccess(t *testing.T) {
	batch := []string{"tok1", "tok2", "tok3"}
	resp := &messaging.BatchResponse{
		Responses: []*messaging.SendResponse{
			{Success: true, MessageID: "m1"},
			{Success: true, MessageID: "m2"},
			{Success: true, MessageID: "m3"},
		},
	}

	got := invalidTokensFromResponses(batch, resp)
	assert.Nil(t, got)
}

func TestInvalidTokensFromResponses_NonFirebaseErrorNotReaped(t *testing.T) {
	// A failure whose Error is not a *internal.FirebaseError (e.g. a network
	// error) must not be classified as invalid — IsUnregistered/IsInvalidArgument
	// only recognize the SDK's own error type.
	batch := []string{"tok1", "tok2"}
	resp := &messaging.BatchResponse{
		Responses: []*messaging.SendResponse{
			{Success: true, MessageID: "m1"},
			{Success: false, Error: errors.New("connection reset")},
		},
	}

	got := invalidTokensFromResponses(batch, resp)
	assert.Empty(t, got, "a non-FirebaseError failure must not be reaped as invalid")
}

func TestInvalidTokensFromResponses_EmptyResponses(t *testing.T) {
	got := invalidTokensFromResponses(nil, &messaging.BatchResponse{})
	assert.Nil(t, got)
}

func TestStubPusher_ReturnsNoInvalid(t *testing.T) {
	p := &StubPusher{}
	invalid, err := p.SendToTokens(context.Background(), []string{"tok1"}, PushPayload{Title: "t", Body: "b"})
	assert.NoError(t, err)
	assert.Nil(t, invalid)
}
