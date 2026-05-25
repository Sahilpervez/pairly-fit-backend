// Package outbox exposes the OutboxEnqueuer interface consumed by domain services.
// In B1, the only implementation is a no-op stub. B2 introduces the real
// supabase_outbox table and replaces this stub with a PGRepository-backed impl.
package outbox

import (
	"context"
	"log/slog"

	"github.com/google/uuid"
)

// OutboxEnqueuer is the consumer-local interface for domain services.
// Declare it in each consumer package (auth, user, admin) and satisfy it
// structurally with *StubEnqueuer (B1) or *Service (B2+).
// See docs/phase5-supabase-chat-design.md §B.6.1 for the canonical pattern.
type OutboxEnqueuer interface {
	Enqueue(ctx context.Context, eventType string, aggregateID uuid.UUID, payload any) error
}

// StubEnqueuer is a no-op implementation of OutboxEnqueuer.
// It logs the enqueue attempt (useful for verifying call sites without the
// real outbox table). B2 replaces this with a *Service that writes to
// supabase_outbox inside the caller's transaction.
type StubEnqueuer struct{}

// NewStubEnqueuer returns a StubEnqueuer. Pass this into user.Service and
// admin.Service constructors in cmd/api/main.go for B1.
func NewStubEnqueuer() *StubEnqueuer {
	return &StubEnqueuer{}
}

func (s *StubEnqueuer) Enqueue(ctx context.Context, eventType string, aggregateID uuid.UUID, payload any) error {
	// B1: no-op stub. Real enqueue lands in B2 when supabase_outbox table exists.
	// Do NOT remove this log line — it confirms the call site is wired.
	slog.InfoContext(ctx, "outbox.Enqueue (stub — B2 will make this real)",
		"event_type", eventType,
		"aggregate_id", aggregateID,
	)
	return nil
}
