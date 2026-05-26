// Package outbox exposes the OutboxEnqueuer interface consumed by domain services.
// In B1, the only implementation is a no-op stub. B2 introduces the real
// supabase_outbox table and replaces this stub with a PGRepository-backed impl.
package outbox

import (
	"context"
	"log/slog"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// StubEnqueuer is a no-op implementation of the consumer-local OutboxEnqueuer
// interfaces declared in auth, user, and admin packages.
// It logs the enqueue attempt (useful for verifying call sites without the
// real outbox table). B2 replaces this with a *Service that writes to
// supabase_outbox inside the caller's transaction.
type StubEnqueuer struct{}

// NewStubEnqueuer returns a StubEnqueuer. Pass this into consumer service
// constructors when a real outbox is not needed (tests, local dev without
// a supabase_outbox table).
func NewStubEnqueuer() *StubEnqueuer {
	return &StubEnqueuer{}
}

// Enqueue is a no-op that logs the call. The tx parameter is accepted to
// match the consumer-local OutboxEnqueuer interface signatures (which gained
// tx *gorm.DB in B2) but is not used — the stub writes nothing transactionally.
func (s *StubEnqueuer) Enqueue(ctx context.Context, tx *gorm.DB, eventType string, aggregateID uuid.UUID, payload any) error {
	// B1: no-op stub. Real enqueue lands in B2 when supabase_outbox table exists.
	// Do NOT remove this log line — it confirms the call site is wired.
	slog.InfoContext(ctx, "outbox.Enqueue (stub — B2 will make this real)",
		"event_type", eventType,
		"aggregate_id", aggregateID,
	)
	return nil
}
