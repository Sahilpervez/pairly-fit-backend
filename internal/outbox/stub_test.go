package outbox

import (
	"bytes"
	"context"
	"log/slog"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStubEnqueuer_Enqueue_AlwaysNil verifies that StubEnqueuer.Enqueue
// returns nil for any combination of inputs.
func TestStubEnqueuer_Enqueue_AlwaysNil(t *testing.T) {
	s := NewStubEnqueuer()

	tests := []struct {
		name        string
		eventType   string
		aggregateID uuid.UUID
		payload     any
	}{
		{"standard", "user.delete", uuid.New(), map[string]string{"key": "val"}},
		{"empty event type", "", uuid.New(), nil},
		{"zero uuid", "some.event", uuid.UUID{}, "string payload"},
		{"nil payload", "user.delete", uuid.New(), nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// tx is nil — StubEnqueuer ignores it.
			err := s.Enqueue(context.Background(), nil, tt.eventType, tt.aggregateID, tt.payload)
			assert.NoError(t, err, "StubEnqueuer.Enqueue must always return nil")
		})
	}
}

// TestStubEnqueuer_Enqueue_LogsCallSite verifies that Enqueue emits a log
// line containing both event_type and aggregate_id. This test is load-bearing:
// the log line is the primary B1 observability signal used in the docker smoke.
func TestStubEnqueuer_Enqueue_LogsCallSite(t *testing.T) {
	var buf bytes.Buffer
	handler := slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})
	origLogger := slog.Default()
	slog.SetDefault(slog.New(handler))
	t.Cleanup(func() { slog.SetDefault(origLogger) })

	s := NewStubEnqueuer()
	eventType := "user.delete"
	aggregateID := uuid.New()

	err := s.Enqueue(context.Background(), nil, eventType, aggregateID, nil)
	require.NoError(t, err)

	logged := buf.String()
	assert.Contains(t, logged, "event_type="+eventType,
		"log line must contain event_type key+value")
	assert.Contains(t, logged, "aggregate_id="+aggregateID.String(),
		"log line must contain aggregate_id key+value")
}

// TestStubEnqueuer_Enqueue_NilPayloadOK verifies that passing nil as the
// payload argument does not panic.
func TestStubEnqueuer_Enqueue_NilPayloadOK(t *testing.T) {
	s := NewStubEnqueuer()
	assert.NotPanics(t, func() {
		_ = s.Enqueue(context.Background(), nil, "user.delete", uuid.New(), nil)
	}, "nil payload must not panic")
}
