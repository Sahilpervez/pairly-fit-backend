package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Service is the real implementation of the consumer-local OutboxEnqueuer interface
// in each domain package (auth, user, admin). It writes to supabase_outbox inside
// the caller's transaction (Enqueue) and drains the table via Run (cmd/worker).
//
// Consumers declare their own local OutboxEnqueuer interface; *Service satisfies
// all of them structurally. See design §B.6.1 for the canonical pattern.
type Service struct {
	repo     OutboxRepository
	dispatch Dispatcher
	db       *gorm.DB // used to open batch transactions inside Run
	log      *slog.Logger

	// tunables — set via NewService options or defaults from config
	pollInterval time.Duration // sleep between empty-batch polls
	batchSize    int           // rows per ClaimBatch call
	maxAttempts  int           // dead-letter threshold
}

// NewService constructs an outbox Service.
// pollInterval: how long to sleep when the batch is empty (default 2s).
// batchSize: max rows per drain loop iteration (default 50).
// maxAttempts: dead-letter after this many total attempts (default 10).
func NewService(
	repo OutboxRepository,
	db *gorm.DB,
	dispatch Dispatcher,
	log *slog.Logger,
	pollInterval time.Duration,
	batchSize int,
	maxAttempts int,
) *Service {
	if pollInterval == 0 {
		pollInterval = 2 * time.Second
	}
	if batchSize == 0 {
		batchSize = 50
	}
	if maxAttempts == 0 {
		maxAttempts = MaxAttempts
	}
	return &Service{
		repo:         repo,
		dispatch:     dispatch,
		db:           db,
		log:          log,
		pollInterval: pollInterval,
		batchSize:    batchSize,
		maxAttempts:  maxAttempts,
	}
}

// Enqueue serializes payload and inserts a pending outbox row.
// MUST be called with a *gorm.DB that is already inside an active transaction —
// the outbox row commits atomically with the domain write.
//
// Example:
//
//	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
//	    if err := tx.Create(&user).Error; err != nil { return err }
//	    return svc.Enqueue(ctx, tx, "user.upsert", user.ID, payload)
//	})
//
// Note: this method satisfies the consumer-local OutboxEnqueuer interfaces in
// internal/auth, internal/user, and internal/admin without any import of those
// packages — structural satisfaction only.
func (s *Service) Enqueue(
	ctx context.Context,
	tx *gorm.DB,
	eventType string,
	aggregateID uuid.UUID,
	payload any,
) error {
	b, err := MarshalPayload(payload)
	if err != nil {
		return fmt.Errorf("enqueue: %w", err)
	}
	row := &Outbox{
		EventType:   eventType,
		AggregateID: aggregateID,
		Payload:     b,
	}
	return s.repo.Insert(ctx, tx, row)
}

// Run is the drain loop. It is a blocking call; return is driven by ctx cancellation.
// Intended call site: cmd/worker/main.go after all dependencies are initialised.
// Honors graceful shutdown: the current batch finishes before Run returns.
//
//	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
//	defer cancel()
//	if err := outboxSvc.Run(ctx); err != nil { log.Fatal(err) }
func (s *Service) Run(ctx context.Context) error {
	s.log.Info("outbox worker started",
		"poll_interval", s.pollInterval,
		"batch_size", s.batchSize,
		"max_attempts", s.maxAttempts,
	)

	for {
		if err := ctx.Err(); err != nil {
			s.log.Info("outbox worker shutting down")
			return nil
		}

		drained, err := s.drainOnce(ctx)
		if err != nil {
			// drainOnce logs individual row errors. A transaction-level error is
			// unusual and warrants a brief backoff before retrying.
			s.log.Error("outbox drain error", "error", err)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(s.pollInterval):
			}
			continue
		}

		if drained == 0 {
			// Empty batch — sleep before polling again.
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(s.pollInterval):
			}
		}
		// Non-empty batch — loop immediately to drain the backlog.
	}
}

// drainOnce claims up to batchSize rows, dispatches each, and commits status
// updates all in one transaction. Returns the number of rows processed.
// Per design §B.4: a single bad event rolling back the row update does not
// affect other rows in the batch because each row's status update is inside
// the same transaction and SKIP LOCKED means no concurrent worker sees it.
//
// Design note on per-batch transaction: the entire batch's status updates
// (mark sent/retry/dead) commit together. If the process crashes between
// dispatching a row to Supabase and committing the batch, the row will be
// retried — UPSERT idempotency in Supabase makes re-application a no-op.
func (s *Service) drainOnce(ctx context.Context) (int, error) {
	var processed int
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		rows, err := s.repo.ClaimBatch(ctx, tx, s.batchSize)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}

		for _, row := range rows {
			dispatchErr := s.dispatch.Dispatch(ctx, row)
			if dispatchErr == nil {
				if merr := s.repo.MarkSent(ctx, tx, row.ID); merr != nil {
					return merr
				}
			} else if row.Attempts+1 >= s.maxAttempts {
				errStr := truncate(dispatchErr.Error(), 1024)
				s.log.Error("outbox dead-letter",
					"event_type", row.EventType,
					"aggregate_id", row.AggregateID,
					"attempts", row.Attempts+1,
					"error", errStr,
				)
				if merr := s.repo.MarkDead(ctx, tx, row.ID, errStr); merr != nil {
					return merr
				}
			} else {
				errStr := truncate(dispatchErr.Error(), 1024)
				next := backoffWithJitter(row.Attempts + 1)
				s.log.Warn("outbox retry",
					"event_type", row.EventType,
					"aggregate_id", row.AggregateID,
					"attempt", row.Attempts+1,
					"next_retry_at", next,
					"error", errStr,
				)
				if merr := s.repo.MarkRetry(ctx, tx, row.ID, next, errStr); merr != nil {
					return merr
				}
			}
			processed++
		}
		return nil
	})
	return processed, err
}

// backoffWithJitter implements min(30s * 2^attempts, 30m) ± 20% jitter.
// attempt is 1-indexed (the number of attempts including the one just failed).
func backoffWithJitter(attempt int) time.Time {
	base := 30 * time.Second
	max := 30 * time.Minute
	backoff := time.Duration(float64(base) * math.Pow(2, float64(attempt-1)))
	if backoff > max {
		backoff = max
	}
	// ±20% jitter: multiply by uniform [0.8, 1.2)
	jitter := 0.8 + rand.Float64()*0.4
	backoff = time.Duration(float64(backoff) * jitter)
	return time.Now().Add(backoff)
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max]
}

// UnmarshalPayload is a helper for dispatcher implementations to decode
// the stored JSONB payload into a typed struct.
func UnmarshalPayload(data []byte, v any) error {
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("unmarshal outbox payload: %w", err)
	}
	return nil
}
