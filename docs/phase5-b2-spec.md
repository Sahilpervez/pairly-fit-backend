# Phase 5 — B2 Outbox + cmd/worker: Implementation Spec

**Status:** ready for Forge
**Design source:** `docs/phase5-supabase-chat-design.md` §§A, B, J.1, J.2, K-B2; `docs/phase5-supabase-chat-brief.md` constraints #4, #5, #6
**Author:** Quill
**Date:** 2026-05-26

---

## 1. Purpose and Scope

B2 promotes the no-op `outbox.StubEnqueuer` from B1 into a fully functional, GORM-backed `outbox.Service`. It introduces the `supabase_outbox` table in App PG, the `cmd/worker` binary that drains that table, and wires the first end-to-end event type (`user.upsert`) so that `SignUp` (and every subsequent `issueTokens` call) mirrors the user into Supabase's `chat_users` table via PostgREST.

Deliverable groups:

1. **App PG migration** — `migrations/000013_create_supabase_outbox.{up,down}.sql`.
2. **`internal/outbox/` package** — `model.go`, `repository.go`, `service.go`, `dispatchers.go`. `stub.go` is retained for test use; `StubEnqueuer` and `NewStubEnqueuer` are preserved for the existing B1 unit tests.
3. **`cmd/worker/main.go`** — new binary: config load → logger → DB → Supabase client → drain loop → SIGTERM-safe shutdown.
4. **Wiring** — `Dockerfile` gains a second binary; `docker-compose.yml` gains a `worker` service; `internal/auth/service.go` enqueues `user.upsert`; `cmd/api/main.go` replaces `outboxStub` with the real `*outbox.Service`.

B2 does NOT implement: the Supabase webhook (B3), storage bucket (B4), conversation provisioning (B5/B6), presence (B7), or legacy chat removal (B8). The full event catalogue is listed in §3 (event catalogue) so future dispatcher map entries are additive — Forge does not need to touch that section when implementing B5/B6.

---

## 2. File-by-File Spec

### Group 1: App PG Migration

---

#### `migrations/000013_create_supabase_outbox.up.sql` (new)

Follows the same style as `migrations/000012_add_phone_and_email_otp.up.sql`: plain DDL, no transaction wrapper (golang-migrate wraps each file in a transaction automatically).

```sql
-- migrations/000013_create_supabase_outbox.up.sql
-- Supabase outbox table for at-least-once event delivery to Supabase PostgREST.
-- Worker drains this table using FOR UPDATE SKIP LOCKED.
-- See docs/phase5-supabase-chat-design.md §B for design rationale.

CREATE TABLE supabase_outbox (
    id             UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    event_type     TEXT        NOT NULL,
    aggregate_id   UUID        NOT NULL,
    payload        JSONB       NOT NULL,
    status         TEXT        NOT NULL DEFAULT 'pending',
    attempts       INT         NOT NULL DEFAULT 0,
    last_error     TEXT,
    next_retry_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    sent_at        TIMESTAMPTZ
);

-- Worker hot path: pending rows eligible for dispatch ordered by creation time.
-- Partial index keeps the scan narrow once sent/dead rows accumulate.
CREATE INDEX idx_outbox_drain
    ON supabase_outbox (next_retry_at)
    WHERE status = 'pending';

-- Backfill scripts and ad-hoc queries by entity.
CREATE INDEX idx_outbox_aggregate
    ON supabase_outbox (aggregate_id, event_type);
```

**Acceptance:** `go run ./cmd/migrate up` (or `docker compose run migrate up`) moves schema_migrations to version 13 without error. `\d supabase_outbox` in psql shows all 10 columns. Both indexes are visible via `\di supabase_outbox*`.

---

#### `migrations/000013_create_supabase_outbox.down.sql` (new)

```sql
-- migrations/000013_create_supabase_outbox.down.sql
DROP INDEX IF EXISTS idx_outbox_aggregate;
DROP INDEX IF EXISTS idx_outbox_drain;
DROP TABLE IF EXISTS supabase_outbox;
```

No `-- approved-destructive` comment required: this is an App PG migration, not a Supabase migration; the CI destructive-migration gate in `.github/workflows/supabase-migrate.yml` only scans `supabase/migrations/`. Still include the down file for golang-migrate symmetry with all other numbered migrations.

---

### Group 2: `internal/outbox/` Package

The package gains four new files. `stub.go` is NOT deleted — it stays exactly as written in B1 for test use. The production code path in `cmd/api/main.go` will construct a `*outbox.Service` instead of a `*outbox.StubEnqueuer`, but both satisfy every consumer's local `OutboxEnqueuer` interface structurally.

---

#### `internal/outbox/model.go` (new)

```go
package outbox

import (
    "time"

    "github.com/google/uuid"
)

// Outbox maps to the supabase_outbox table in App PG.
// Use the exported fields for GORM — the table name is set via TableName().
type Outbox struct {
    ID          uuid.UUID  `gorm:"type:uuid;primaryKey"`
    EventType   string     `gorm:"column:event_type;not null"`
    AggregateID uuid.UUID  `gorm:"column:aggregate_id;type:uuid;not null"`
    Payload     []byte     `gorm:"column:payload;type:jsonb;not null"`
    Status      string     `gorm:"column:status;not null;default:pending"`
    Attempts    int        `gorm:"column:attempts;not null;default:0"`
    LastError   *string    `gorm:"column:last_error"`
    NextRetryAt time.Time  `gorm:"column:next_retry_at;not null"`
    CreatedAt   time.Time  `gorm:"column:created_at;not null"`
    SentAt      *time.Time `gorm:"column:sent_at"`
}

func (Outbox) TableName() string { return "supabase_outbox" }

// Status values. Use these constants everywhere — never bare strings.
const (
    StatusPending = "pending"
    StatusSent    = "sent"
    StatusDead    = "dead"
)

// MaxAttempts is the dead-letter threshold per design §B.4/B.5.
// Configurable via OUTBOX_MAX_ATTEMPTS env var (loaded by config).
// Default 10 matches the design.
const MaxAttempts = 10
```

Key design notes:
- `Payload` is `[]byte` (maps to `jsonb`) because GORM's `datatypes.JSON` pulls in an extra dependency not currently in `go.sum`. Forge should marshal the payload to `json.Marshal(payload)` before storing and unmarshal inside dispatchers.
- `*string` for `LastError` and `*time.Time` for `SentAt` are nullable correctly without a third-party null package (consistent with the rest of the repo).

---

#### `internal/outbox/repository.go` (new)

```go
package outbox

import (
    "context"
    "encoding/json"
    "fmt"
    "time"

    "github.com/google/uuid"
    "gorm.io/gorm"
    "gorm.io/gorm/clause"
)

// OutboxRepository is the data-access interface for the supabase_outbox table.
// PGRepository is the sole implementation. Kept as an interface for test injection.
type OutboxRepository interface {
    // Insert writes a new pending outbox row inside the provided *gorm.DB
    // (which must be an active transaction). Callers are responsible for
    // marshalling payload before calling Insert.
    Insert(ctx context.Context, tx *gorm.DB, row *Outbox) error

    // ClaimBatch locks up to `limit` pending rows whose next_retry_at <= now()
    // using FOR UPDATE SKIP LOCKED. Must be called inside an existing transaction.
    ClaimBatch(ctx context.Context, tx *gorm.DB, limit int) ([]Outbox, error)

    // MarkSent sets status='sent', sent_at=now(), increments attempts.
    MarkSent(ctx context.Context, tx *gorm.DB, id uuid.UUID) error

    // MarkRetry increments attempts, sets last_error, schedules next_retry_at.
    MarkRetry(ctx context.Context, tx *gorm.DB, id uuid.UUID, nextRetryAt time.Time, lastErr string) error

    // MarkDead sets status='dead', increments attempts, sets last_error.
    MarkDead(ctx context.Context, tx *gorm.DB, id uuid.UUID, lastErr string) error

    // CountByStatus returns the row count for a given status string.
    // Used by the worker's /healthz handler.
    CountByStatus(ctx context.Context, status string) (int64, error)
}

// PGRepository is the GORM-backed implementation of OutboxRepository.
type PGRepository struct {
    db *gorm.DB
}

// NewPGRepository constructs a PGRepository backed by the application DB.
func NewPGRepository(db *gorm.DB) *PGRepository {
    return &PGRepository{db: db}
}

func (r *PGRepository) Insert(ctx context.Context, tx *gorm.DB, row *Outbox) error {
    if row.ID == uuid.Nil {
        row.ID = uuid.New()
    }
    if row.NextRetryAt.IsZero() {
        row.NextRetryAt = time.Now()
    }
    if row.CreatedAt.IsZero() {
        row.CreatedAt = time.Now()
    }
    if err := tx.WithContext(ctx).Create(row).Error; err != nil {
        return fmt.Errorf("outbox insert: %w", err)
    }
    return nil
}

func (r *PGRepository) ClaimBatch(ctx context.Context, tx *gorm.DB, limit int) ([]Outbox, error) {
    var rows []Outbox
    err := tx.WithContext(ctx).
        Where("status = ? AND next_retry_at <= ?", StatusPending, time.Now()).
        Order("created_at ASC").
        Limit(limit).
        Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).
        Find(&rows).Error
    if err != nil {
        return nil, fmt.Errorf("outbox claim batch: %w", err)
    }
    return rows, nil
}

func (r *PGRepository) MarkSent(ctx context.Context, tx *gorm.DB, id uuid.UUID) error {
    now := time.Now()
    err := tx.WithContext(ctx).Model(&Outbox{}).
        Where("id = ?", id).
        Updates(map[string]any{
            "status":     StatusSent,
            "sent_at":    now,
            "last_error": nil,
            "attempts":   gorm.Expr("attempts + 1"),
        }).Error
    if err != nil {
        return fmt.Errorf("outbox mark sent: %w", err)
    }
    return nil
}

func (r *PGRepository) MarkRetry(ctx context.Context, tx *gorm.DB, id uuid.UUID, nextRetryAt time.Time, lastErr string) error {
    err := tx.WithContext(ctx).Model(&Outbox{}).
        Where("id = ?", id).
        Updates(map[string]any{
            "attempts":      gorm.Expr("attempts + 1"),
            "last_error":    lastErr,
            "next_retry_at": nextRetryAt,
        }).Error
    if err != nil {
        return fmt.Errorf("outbox mark retry: %w", err)
    }
    return nil
}

func (r *PGRepository) MarkDead(ctx context.Context, tx *gorm.DB, id uuid.UUID, lastErr string) error {
    err := tx.WithContext(ctx).Model(&Outbox{}).
        Where("id = ?", id).
        Updates(map[string]any{
            "status":     StatusDead,
            "attempts":   gorm.Expr("attempts + 1"),
            "last_error": lastErr,
        }).Error
    if err != nil {
        return fmt.Errorf("outbox mark dead: %w", err)
    }
    return nil
}

func (r *PGRepository) CountByStatus(ctx context.Context, status string) (int64, error) {
    var count int64
    err := r.db.WithContext(ctx).Model(&Outbox{}).
        Where("status = ?", status).
        Count(&count).Error
    if err != nil {
        return 0, fmt.Errorf("outbox count by status: %w", err)
    }
    return count, nil
}

// MarshalPayload is a package-level helper used by Enqueue call sites
// to serialize arbitrary payload structs to []byte before writing to the DB.
func MarshalPayload(v any) ([]byte, error) {
    b, err := json.Marshal(v)
    if err != nil {
        return nil, fmt.Errorf("marshal outbox payload: %w", err)
    }
    return b, nil
}
```

---

#### `internal/outbox/service.go` (new)

```go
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
//   return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
//       if err := tx.Create(&user).Error; err != nil { return err }
//       return svc.Enqueue(ctx, tx, "user.upsert", user.ID, payload)
//   })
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
//   ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
//   defer cancel()
//   if err := outboxSvc.Run(ctx); err != nil { log.Fatal(err) }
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

// EnqueueInTx is a convenience wrapper for call sites that have an existing
// *gorm.DB (not necessarily a new transaction). It delegates to Enqueue.
// Kept distinct from Enqueue so callers are explicit about whether they hold a tx.
func (s *Service) EnqueueInTx(ctx context.Context, tx *gorm.DB, eventType string, aggregateID uuid.UUID, payload any) error {
    return s.Enqueue(ctx, tx, eventType, aggregateID, payload)
}

// UnmarshalPayload is a helper for dispatcher implementations to decode
// the stored JSONB payload into a typed struct.
func UnmarshalPayload(data []byte, v any) error {
    if err := json.Unmarshal(data, v); err != nil {
        return fmt.Errorf("unmarshal outbox payload: %w", err)
    }
    return nil
}
```

Critical design decisions encoded in service.go:
- `Enqueue` signature is `(ctx, tx *gorm.DB, eventType, aggregateID, payload)` — NOT `(ctx, eventType, aggregateID, payload)`. The `*gorm.DB` parameter is the transaction handle. This is a deliberate API change from the B1 stub interface. See §8 (Open Questions) for the consumer-interface mismatch and the resolution.
- The drain loop checks `ctx.Done()` between batches, ensuring SIGTERM finishes the current batch before exiting.
- Per-batch transactions: all `MarkSent/MarkRetry/MarkDead` calls share one commit. If the process crashes between Supabase dispatch and commit, the row is retried — idempotency handles it.

---

#### `internal/outbox/dispatchers.go` (new)

```go
package outbox

import (
    "context"
    "fmt"
    "time"

    "github.com/google/uuid"
)

// Dispatcher routes an outbox event to the correct handler.
// A single interface allows the worker to swap implementations in tests.
type Dispatcher interface {
    Dispatch(ctx context.Context, event Outbox) error
}

// EventHandler handles a single event type.
type EventHandler func(ctx context.Context, event Outbox) error

// Registry routes events to handlers by event_type.
// Unknown event types are logged and skipped (not dead-lettered) so that
// new event types deployed in a later phase don't cause dead-letter spam
// when the worker hasn't been updated yet.
type Registry struct {
    handlers map[string]EventHandler
    log      interface{ Warn(msg string, args ...any) }
}

// NewRegistry creates an empty Registry.
func NewRegistry(log interface{ Warn(msg string, args ...any) }) *Registry {
    return &Registry{
        handlers: make(map[string]EventHandler),
        log:      log,
    }
}

// Register adds a handler for the given eventType. Call before Run.
func (r *Registry) Register(eventType string, h EventHandler) {
    r.handlers[eventType] = h
}

// Dispatch looks up the handler for event.EventType and calls it.
// Returns an error only if the handler returns an error.
// Unknown event types are warned about and skipped (return nil).
func (r *Registry) Dispatch(ctx context.Context, event Outbox) error {
    h, ok := r.handlers[event.EventType]
    if !ok {
        r.log.Warn("outbox: no handler for event_type",
            "event_type", event.EventType,
            "aggregate_id", event.AggregateID,
        )
        return nil // skip — do not dead-letter; a future worker version will handle it
    }
    return h(ctx, event)
}

// ---- user.upsert handler ----

// UserUpsertPayload is the payload shape for the user.upsert event.
// Producer: auth.Service.issueTokens (on every login/signup/oauth/face-scan).
// Worker action: INSERT INTO chat_users ON CONFLICT (id) DO UPDATE.
type UserUpsertPayload struct {
    UserID          uuid.UUID  `json:"user_id"`
    DisplayName     string     `json:"display_name"`
    AvatarURL       *string    `json:"avatar_url"`
    VerifiedGender  string     `json:"verified_gender"`
    IsBanned        bool       `json:"is_banned"`
    DeletedAt       *time.Time `json:"deleted_at"`
}

// NewUserUpsertHandler returns an EventHandler that upserts chat_users via
// the Supabase PostgREST REST API using the service-role key.
// The SupabaseClient parameter must implement the UpsertChatUser method
// (defined in internal/supabase/client.go — see §Group 4).
func NewUserUpsertHandler(client SupabaseRestClient) EventHandler {
    return func(ctx context.Context, event Outbox) error {
        var payload UserUpsertPayload
        if err := UnmarshalPayload(event.Payload, &payload); err != nil {
            return fmt.Errorf("user.upsert unmarshal: %w", err)
        }
        return client.UpsertChatUser(ctx, payload)
    }
}

// SupabaseRestClient is the minimal interface that dispatchers need from the
// Supabase HTTP client. Declared here (consumer-local pattern) so that
// internal/outbox does not import internal/supabase.
// *supabase.Client satisfies this interface structurally.
type SupabaseRestClient interface {
    UpsertChatUser(ctx context.Context, payload UserUpsertPayload) error
}

// ---- Event catalogue (B2 implements user.upsert end-to-end) ----
//
// The full catalogue is documented below so that B5/B6/etc. can register
// additional handlers without touching this comment block. Each entry names
// its producing phase and the Supabase target operation.
//
// | event_type                    | Phase | Producer                              | Supabase target                                          |
// |-------------------------------|-------|---------------------------------------|----------------------------------------------------------|
// | user.upsert                   |  B2   | auth.Service.issueTokens              | INSERT chat_users ON CONFLICT DO UPDATE                  |
// | user.delete                   |  B2*  | user.Service.DeleteAccount            | UPDATE chat_users SET deleted_at=now()                   |
// | conversation.create.dm        |  B5   | discovery.Service (mutual-match path) | INSERT conversations (kind='dm') + 2 chat_participants   |
// | conversation.create.coach_dm  |  B6   | booking.Service.Confirm               | INSERT conversations (kind='coach_dm') + 2 participants  |
// | conversation.archive          |  B5+B6| match.Service.Unmatch / booking.Cancel| UPDATE conversations SET deleted_at=now()                |
// | block.upsert                  | later | moderation.Service.Block              | INSERT chat_blocks ON CONFLICT DO NOTHING                |
// | block.delete                  | later | moderation.Service.Unblock            | DELETE FROM chat_blocks                                  |
//
// * user.delete: the producer is already wired (B1 enqueues with the stub);
//   the dispatcher is left as an optional B2 addition — see §8 Open Questions.
```

Note on `user.delete` dispatcher: the `user.delete` event is already produced (B1 wired `user.Service.DeleteAccount` to enqueue it). The dispatcher — `UPDATE chat_users SET deleted_at = now() WHERE id = ?` — is trivially cheap to add given the Registry infrastructure. Forge should add it if the implementation stays under 20 lines. If time-constrained, skip it and mark it as a B5 task. The spec marks it optional; see §8.

---

### Group 3: `cmd/worker/main.go` (new)

```go
// cmd/worker/main.go — outbox drain worker binary.
// Shares config, logger, and DB bootstrap with cmd/api/main.go.
// Run as a separate container; see docker-compose.yml worker service.
//
// Lifecycle:
//   1. Load config (same env file as API).
//   2. Init structured logger.
//   3. Connect to App PG (same DATABASE_URL).
//   4. Init Supabase REST client (SUPABASE_URL + SUPABASE_SERVICE_ROLE_KEY).
//   5. Build Registry with user.upsert handler (+ user.delete if implemented).
//   6. Run drain loop until SIGTERM/SIGINT.
//   7. Start minimal HTTP server on WORKER_PORT (default 9090) for /healthz.

package main

import (
    "context"
    "encoding/json"
    "fmt"
    "log"
    "log/slog"
    "net/http"
    "os"
    "os/signal"
    "syscall"
    "time"

    "github.com/joho/godotenv"
    "github.com/pairly/fit-backend/internal/config"
    "github.com/pairly/fit-backend/internal/outbox"
    "github.com/pairly/fit-backend/internal/platform/db"
    "github.com/pairly/fit-backend/internal/platform/logger"
    "github.com/pairly/fit-backend/internal/supabase"
)

func main() {
    if err := godotenv.Load(); err != nil {
        log.Println("no .env file found, reading environment variables directly")
    }

    cfg, err := config.Load()
    if err != nil {
        log.Fatalf("load config: %v", err)
    }

    slogger := logger.New(cfg.Log.Level, cfg.App.Env)
    slog.SetDefault(slogger)

    database, err := db.New(cfg.DB.URL, slogger)
    if err != nil {
        slogger.Error("connect to database", "error", err)
        os.Exit(1)
    }

    supabaseClient := supabase.New(cfg.Supabase.URL, cfg.Supabase.ServiceRoleKey)

    outboxRepo := outbox.NewPGRepository(database)

    registry := outbox.NewRegistry(slogger)
    registry.Register("user.upsert", outbox.NewUserUpsertHandler(supabaseClient))
    // user.delete (optional B2): uncomment when dispatcher is implemented
    // registry.Register("user.delete", outbox.NewUserDeleteHandler(supabaseClient))

    outboxSvc := outbox.NewService(
        outboxRepo,
        database,
        registry,
        slogger,
        cfg.Outbox.PollInterval,
        cfg.Outbox.BatchSize,
        cfg.Outbox.MaxAttempts,
    )

    // Minimal health server — exposes /healthz with dead+pending counts.
    // Runs on WORKER_PORT (default 9090). Starts in a goroutine; shuts down
    // when the drain loop's context is cancelled.
    workerPort := getEnv("WORKER_PORT", "9090")
    healthSrv := startHealthServer(workerPort, outboxRepo, slogger)

    ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
    defer stop()

    slogger.Info("outbox worker starting", "port", workerPort)
    if err := outboxSvc.Run(ctx); err != nil {
        slogger.Error("outbox worker exited with error", "error", err)
        os.Exit(1)
    }

    shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
    defer cancel()
    if err := healthSrv.Shutdown(shutdownCtx); err != nil {
        slogger.Warn("health server shutdown error", "error", err)
    }
    slogger.Info("outbox worker stopped")
}

// startHealthServer starts a minimal HTTP server exposing /healthz.
// Returns the *http.Server so the caller can call Shutdown on it.
func startHealthServer(port string, repo outbox.OutboxRepository, log *slog.Logger) *http.Server {
    mux := http.NewServeMux()
    mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
        ctx := r.Context()
        pending, _ := repo.CountByStatus(ctx, outbox.StatusPending)
        dead, _ := repo.CountByStatus(ctx, outbox.StatusDead)
        w.Header().Set("Content-Type", "application/json")
        w.WriteHeader(http.StatusOK)
        _ = json.NewEncoder(w).Encode(map[string]any{
            "status":  "ok",
            "pending": pending,
            "dead":    dead,
        })
    })
    srv := &http.Server{
        Addr:         fmt.Sprintf(":%s", port),
        Handler:      mux,
        ReadTimeout:  5 * time.Second,
        WriteTimeout: 5 * time.Second,
    }
    go func() {
        if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
            log.Error("health server error", "error", err)
        }
    }()
    return srv
}

func getEnv(key, fallback string) string {
    if v := os.Getenv(key); v != "" {
        return v
    }
    return fallback
}
```

Key design decisions:
- Signal handling uses `signal.NotifyContext` (Go 1.16+, already in the toolchain). On SIGTERM/SIGINT the context is cancelled; `Run` finishes its current batch then returns, then main shuts down the health server.
- Health server on `WORKER_PORT` (default 9090). The design §B.5 mentions `/health/outbox` — this spec uses `/healthz` for symmetry with the API's existing healthcheck (see `docker-compose.yml` `api` healthcheck).
- No `pprof` server in B2. Add in a future observability sweep per the deferred ledger.

---

### Group 4: `internal/supabase/client.go` (modified)

Extend the existing dead-code client to add `UpsertChatUser`. Do NOT reinvent the HTTP client — reuse `c.http` and `c.serviceRoleKey`.

```go
// Add these methods to the existing Client struct.
// Import "bytes", "encoding/json", "io", "net/http" if not already present.

// UpsertChatUser calls the Supabase PostgREST REST API to upsert a row into
// chat_users using the service-role key.
// URL: POST {baseURL}/rest/v1/chat_users?on_conflict=id
// Headers: apikey: service_role, Authorization: Bearer service_role,
//          Content-Type: application/json, Prefer: resolution=merge-duplicates,return=minimal
// Body: JSON of ChatUserRow.
// Duplicate-key responses (409 or 200 with merge) are treated as success.
func (c *Client) UpsertChatUser(ctx context.Context, payload outbox.UserUpsertPayload) error {
    row := map[string]any{
        "id":              payload.UserID.String(),
        "display_name":    payload.DisplayName,
        "avatar_url":      payload.AvatarURL,
        "verified_gender": payload.VerifiedGender,
        "is_banned":       payload.IsBanned,
        "deleted_at":      payload.DeletedAt,
        "updated_at":      time.Now().UTC(),
    }
    body, err := json.Marshal(row)
    if err != nil {
        return fmt.Errorf("supabase upsert chat_user marshal: %w", err)
    }

    url := c.baseURL + "/rest/v1/chat_users?on_conflict=id"
    req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
    if err != nil {
        return fmt.Errorf("supabase upsert chat_user request: %w", err)
    }
    req.Header.Set("apikey", c.serviceRoleKey)
    req.Header.Set("Authorization", "Bearer "+c.serviceRoleKey)
    req.Header.Set("Content-Type", "application/json")
    req.Header.Set("Prefer", "resolution=merge-duplicates,return=minimal")

    resp, err := c.http.Do(req)
    if err != nil {
        return fmt.Errorf("supabase upsert chat_user: %w", err)
    }
    defer resp.Body.Close()
    _, _ = io.ReadAll(resp.Body) // drain body for connection reuse

    // 200, 201, 204 are all success for PostgREST upsert.
    if resp.StatusCode >= 500 {
        return fmt.Errorf("supabase upsert chat_user: status %d", resp.StatusCode)
    }
    // 4xx that is not 409 is likely a schema mismatch or auth failure —
    // treat as retryable error so the row gets retried/dead-lettered.
    if resp.StatusCode >= 400 && resp.StatusCode != 409 {
        return fmt.Errorf("supabase upsert chat_user: status %d", resp.StatusCode)
    }
    // 409 conflict with merge-duplicates header is treated as success (idempotent).
    return nil
}
```

Import note: `internal/supabase/client.go` currently imports only `context`, `fmt`, `net/http`, `time`. B2 adds `bytes`, `encoding/json`, `io`. It also needs to import `github.com/pairly/fit-backend/internal/outbox` for the `UserUpsertPayload` type. Forge must verify this does not create an import cycle: `supabase` → `outbox` is fine (outbox does not import supabase; it declares `SupabaseRestClient` as a consumer-local interface). If a cycle is detected, Forge should move `UserUpsertPayload` to a new `internal/outbox/payloads.go` file and import from there.

---

### Group 5: `internal/config/config.go` (modified)

Add an `Outbox` sub-struct for the new worker tunables.

**Struct addition** — add inside `Config`:

```go
Outbox struct {
    PollInterval time.Duration // OUTBOX_POLL_INTERVAL; default 2s
    BatchSize    int           // OUTBOX_BATCH_SIZE; default 50
    MaxAttempts  int           // OUTBOX_MAX_ATTEMPTS; default 10
}
```

**Load additions** — after the existing Supabase block:

```go
outboxPoll, err := time.ParseDuration(getEnv("OUTBOX_POLL_INTERVAL", "2s"))
if err != nil {
    return nil, fmt.Errorf("invalid OUTBOX_POLL_INTERVAL: %w", err)
}
cfg.Outbox.PollInterval = outboxPoll
cfg.Outbox.BatchSize = getIntEnv("OUTBOX_BATCH_SIZE", 50)
cfg.Outbox.MaxAttempts = getIntEnv("OUTBOX_MAX_ATTEMPTS", 10)
```

---

### Group 6: `internal/auth/service.go` (modified)

#### 6a. Add `OutboxEnqueuer` consumer-local interface

Add the interface declaration at the top of the file (before `Service` struct), mirroring the pattern already in `internal/user/service.go` and `internal/admin/service.go`.

```go
// OutboxEnqueuer is the consumer-local interface for auth.Service.
// Satisfied structurally by *outbox.StubEnqueuer (B1) and *outbox.Service (B2+).
// Declared here (not imported from internal/outbox) per design §B.6.1.
type OutboxEnqueuer interface {
    Enqueue(ctx context.Context, tx *gorm.DB, eventType string, aggregateID uuid.UUID, payload any) error
}
```

#### 6b. Extend `Service` struct and `NewService` constructor

```go
type Service struct {
    repo        AuthRepository
    jwt         *JWTService
    supabaseJWT *SupabaseJWTService
    cfg         *config.Config
    faceVerif   Verifier
    emailer     email.Emailer
    fbVerif     FirebaseVerifier
    outbox      OutboxEnqueuer // nil-safe; when nil, enqueue is skipped
    db          *gorm.DB       // needed to pass tx to Enqueue inside issueTokens
}

func NewService(
    repo      AuthRepository,
    jwt       *JWTService,
    supabase  *SupabaseJWTService,
    cfg       *config.Config,
    faceVerif Verifier,
    emailer   email.Emailer,
    fbVerif   FirebaseVerifier,
    outbox    OutboxEnqueuer, // new — pass *outbox.Service from cmd/api/main.go
    db        *gorm.DB,       // new — used for outbox enqueue transaction
) *Service {
    return &Service{
        repo:        repo,
        jwt:         jwt,
        supabaseJWT: supabase,
        cfg:         cfg,
        faceVerif:   faceVerif,
        emailer:     emailer,
        fbVerif:     fbVerif,
        outbox:      outbox,
        db:          db,
    }
}
```

#### 6c. Modify `issueTokens` to enqueue `user.upsert`

The current `issueTokens` does NOT own a transaction (it calls `s.repo.CreateRefreshToken` which has its own implicit single-row write). To make the outbox row atomic with the domain write we must wrap `CreateRefreshToken` in a service-owned transaction. However, `issueTokens` is called from `SignUp`, `Login`, `OAuthLogin`, and `VerifyFaceScan` — all of which call `s.repo.CreateUser` or `s.repo.UpdateUser` separately before `issueTokens`. Wrapping `CreateRefreshToken` + outbox INSERT in a transaction at the `issueTokens` level is safe and sufficient.

Design decision (per §B.6.1 "service-owned txn"): `issueTokens` opens a transaction that wraps only `CreateRefreshToken` + `outbox.Enqueue`. The user row itself is written by the caller (SignUp, OAuthLogin) before `issueTokens` — that write is on the caller's implicit auto-commit. This is acceptable because the user row is already committed when `issueTokens` runs; the worst-case crash scenario is: user row committed, refresh token + outbox row NOT committed → next login creates a new refresh token and a fresh `user.upsert` event. No data is lost; the user simply re-mirrors on next login.

For `SignUp` specifically, the ideal would be one transaction wrapping `CreateUser` + `CreateRefreshToken` + `outbox.Enqueue`. That would require refactoring `SignUp`. The design §Risks/tradeoffs #2 explicitly says "`issueTokens` path needs to enqueue defensively, not only on SignUp" — accepting the two-commit shape is intentional.

```go
// issueTokens creates a new access + refresh token pair for a user,
// and enqueues user.upsert in a single transaction (B2+).
func (s *Service) issueTokens(ctx context.Context, user *User) (*AuthResponse, error) {
    raw, hash, err := GenerateRefreshToken()
    if err != nil {
        return nil, fmt.Errorf("generating refresh token: %w", err)
    }

    var accessToken string
    err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
        refreshToken := &RefreshToken{
            ID:        uuid.New(),
            UserID:    user.ID,
            TokenHash: hash,
            ExpiresAt: time.Now().Add(s.cfg.JWT.RefreshTTL),
        }
        if err := s.repo.CreateRefreshToken(ctx, refreshToken); err != nil {
            return fmt.Errorf("storing refresh token: %w", err)
        }

        if s.outbox != nil {
            payload := buildUserUpsertPayload(user)
            if err := s.outbox.Enqueue(ctx, tx, "user.upsert", user.ID, payload); err != nil {
                // Soft-fail: enqueue failure must not break login.
                // Log and continue — the user will get a user.upsert on next login.
                slog.WarnContext(ctx, "outbox enqueue user.upsert failed (soft-fail)",
                    "user_id", user.ID, "error", err)
            }
        }

        var signErr error
        genderVerified := user.VerifiedGender == string(domain.GenderMale) || user.VerifiedGender == string(domain.GenderFemale)
        accessToken, _, signErr = s.jwt.SignAccessToken(user.ID, domain.Role(user.Role), genderVerified, string(domain.TierFree))
        return signErr
    })
    if err != nil {
        return nil, fmt.Errorf("issue tokens tx: %w", err)
    }

    resp := &AuthResponse{
        AccessToken:  accessToken,
        RefreshToken: raw,
        ExpiresIn:    int64(s.cfg.JWT.AccessTTL.Seconds()),
        User:         user.ToResponse(),
    }

    // Supabase JWT — soft-fail unchanged from B1.
    if s.supabaseJWT != nil {
        sbToken, sbExp, mintErr := s.supabaseJWT.MintToken(user.ID)
        if mintErr != nil {
            slog.WarnContext(ctx, "supabase jwt mint failed (soft-fail)",
                "user_id", user.ID, "error", mintErr)
        } else {
            resp.SupabaseToken = sbToken
            resp.SupabaseTokenExpiresIn = sbExp
        }
    }

    return resp, nil
}

// buildUserUpsertPayload constructs the user.upsert payload from an auth.User.
// The display_name field uses the user's first photo or a fallback empty string —
// in B2 we use email prefix as a placeholder since profiles are in user.Profile
// (cross-domain read from auth.Service is not possible without import cycle).
// B5 should extend this with a cross-service profile fetch or a denormalised field.
func buildUserUpsertPayload(user *User) map[string]any {
    displayName := ""
    if user.Email != nil {
        // Fallback: email prefix as temporary display name.
        // Profiles live in user.Profile; auth.Service cannot read them.
        // Mobile will see the real display_name once profile onboarding completes
        // and triggers a subsequent user.upsert (wired in a future B-phase).
        at := 0
        for i, c := range *user.Email {
            if c == '@' {
                at = i
                break
            }
        }
        if at > 0 {
            displayName = (*user.Email)[:at]
        }
    }
    return map[string]any{
        "user_id":          user.ID,
        "display_name":     displayName,
        "avatar_url":       nil,
        "verified_gender":  user.VerifiedGender,
        "is_banned":        false,
        "deleted_at":       user.DeletedAt,
    }
}
```

**Important**: `gorm.DB` is not currently a field on `auth.Service`. Forge must add `db *gorm.DB` to the struct and update `NewService` as shown in §6b. The `auth.PGRepository` already holds a `*gorm.DB` internally; do NOT reach into it. The `database` variable from `cmd/api/main.go` is already in scope at the `auth.NewService` call site.

**Import additions** for `internal/auth/service.go`:
- `"gorm.io/gorm"` (already transitively available; add to explicit imports)

---

### Group 7: `cmd/api/main.go` (modified)

Replace `outboxStub` with the real `*outbox.Service`. The three consumer services currently receive `outboxStub`; they will receive `outboxSvc` instead.

```go
// Replace the B1 outbox stub block:
//   outboxStub := outbox.NewStubEnqueuer()
// With:

outboxRepo := outbox.NewPGRepository(database)
outboxRegistry := outbox.NewRegistry(slogger)
// Dispatchers are registered in cmd/worker/main.go; the API only enqueues.
// The registry here is empty intentionally — the API does not dispatch.
// Pass a registry anyway so *outbox.Service satisfies the interface.
outboxSvc := outbox.NewService(
    outboxRepo,
    database,
    outboxRegistry,
    slogger,
    cfg.Outbox.PollInterval,
    cfg.Outbox.BatchSize,
    cfg.Outbox.MaxAttempts,
)

// Update the three consumer service constructors:
authSvc  := auth.NewService(authRepo, jwt, supabaseJWT, cfg, faceVerif, emailer, fbVerif, outboxSvc, database)
userSvc  := user.NewService(userRepo, blob, cfg, outboxSvc)
adminSvc := admin.NewService(adminRepo, outboxSvc)
```

Note: passing an empty `outboxRegistry` to `outboxSvc` in the API process means `Run()` would be a no-op drain (no dispatchers). The API never calls `Run()` — it only calls `Enqueue()`. This is intentional: the API enqueues; the worker drains. They share the App PG but their `*outbox.Service` instances are independent process-local objects reading from the same table.

---

### Group 8: Dockerfile (modified)

Add the worker binary to the existing multi-stage build. Single final stage (simpler than two final stages — both binaries land in the same image, selected by compose `command:`).

```dockerfile
# ---- build stage ----
FROM golang:1.26-alpine AS build
WORKDIR /src
RUN apk add --no-cache git ca-certificates
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/api    ./cmd/api
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/migrate ./cmd/migrate
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/worker  ./cmd/worker

# ---- runtime stage ----
FROM alpine:3.21
RUN apk add --no-cache ca-certificates && adduser -D -u 1001 appuser
COPY --from=build /out/api     /api
COPY --from=build /out/migrate /migrate
COPY --from=build /out/worker  /worker
COPY --from=build /src/migrations /migrations
EXPOSE 8080
USER appuser
ENTRYPOINT ["/api"]
```

Rationale for single final stage vs two: the image is already small (alpine base + binaries); maintaining two Dockerfiles for what is effectively one deploy unit (same env vars, same App PG) adds more complexity than value. `docker compose` selects the binary via `command:`. This is the same pattern used by `cmd/migrate`.

---

### Group 9: `docker-compose.yml` (modified)

Add the `worker` service. The worker shares the same image and env_file as the API. It depends on postgres being healthy (same dependency as `migrate` and `api`). No `depends_on: api` — the worker and API are independent consumers of App PG.

```yaml
  worker:
    build: .
    command: ["/worker"]
    env_file:
      - .env
    environment:
      DATABASE_URL: postgres://pairly:pairly@postgres:5432/pairly?sslmode=disable
      APP_ENV: development
    depends_on:
      migrate:
        condition: service_completed_successfully
      postgres:
        condition: service_healthy
    restart: unless-stopped
    healthcheck:
      test: ["CMD-SHELL", "wget -qO- http://localhost:9090/healthz || exit 1"]
      interval: 10s
      timeout: 5s
      retries: 5
```

Add this service block after the `api` service block in the existing `docker-compose.yml`.

The `docker-compose.override.yml` does NOT need a `worker` entry unless the worker needs the Firebase credentials mount. In B2 it does not; the worker only talks to App PG and Supabase REST. If a future phase requires secrets, add to override then.

---

### Group 10: `.env.example` (modified)

Append the new outbox tunables after the existing Supabase block:

```
# Outbox worker tunables
# OUTBOX_POLL_INTERVAL: how long to sleep between empty-batch polls (default 2s).
OUTBOX_POLL_INTERVAL=2s
# OUTBOX_BATCH_SIZE: rows per drain loop iteration (default 50).
OUTBOX_BATCH_SIZE=50
# OUTBOX_MAX_ATTEMPTS: dead-letter threshold per row (default 10).
OUTBOX_MAX_ATTEMPTS=10
# WORKER_PORT: health server port for cmd/worker (default 9090).
WORKER_PORT=9090
```

---

## 3. Migration SQL Summary

| File | Type | Purpose |
|---|---|---|
| `migrations/000013_create_supabase_outbox.up.sql` | App PG | `supabase_outbox` table + 2 indexes |
| `migrations/000013_create_supabase_outbox.down.sql` | App PG | Drop indexes + table |

No Supabase (PostgREST) migrations in B2. All B2 Supabase interaction is via the REST API (PostgREST), not SQL migrations. The `chat_users` table and its indexes already exist from the B1 Supabase migration.

---

## 4. New Environment Variables

| Variable | Default | Required | Used by | Notes |
|---|---|---|---|---|
| `OUTBOX_POLL_INTERVAL` | `2s` | No | `internal/config` | Sleep between empty-batch polls |
| `OUTBOX_BATCH_SIZE` | `50` | No | `internal/config` | Max rows per ClaimBatch call |
| `OUTBOX_MAX_ATTEMPTS` | `10` | No | `internal/config` | Dead-letter threshold per row |
| `WORKER_PORT` | `9090` | No | `cmd/worker` | Health server port (read in worker main, not config) |

All four are optional with sensible defaults. No required variables are added.

Variables already loaded that B2 now actively uses:
| Variable | Already in config.go | Notes |
|---|---|---|
| `SUPABASE_URL` | Yes | PostgREST base URL for `UpsertChatUser` |
| `SUPABASE_SERVICE_ROLE_KEY` | Yes | Auth header for PostgREST calls from the worker |

---

## 5. Acceptance Criteria

Migration

- [ ] `docker compose run migrate up` advances schema_migrations to version 13 without error.
- [ ] `SELECT column_name FROM information_schema.columns WHERE table_name = 'supabase_outbox';` returns exactly 10 columns: `id`, `event_type`, `aggregate_id`, `payload`, `status`, `attempts`, `last_error`, `next_retry_at`, `created_at`, `sent_at`.
- [ ] Both indexes exist: `\di supabase_outbox*` shows `idx_outbox_drain` and `idx_outbox_aggregate`.
- [ ] `docker compose run migrate down` to version 12 drops the table and indexes cleanly.

Build + vet

- [ ] `go build ./...` passes with no errors after all Go changes.
- [ ] `go vet ./...` passes with no warnings.

Outbox package

- [ ] `go test ./internal/outbox/... -race -count=1` passes.
- [ ] `outbox.StubEnqueuer` from `stub.go` is still present and its tests still pass (`go test ./internal/outbox/... -run TestStub`).
- [ ] `*outbox.Service` satisfies `auth.OutboxEnqueuer`, `user.OutboxEnqueuer`, and `admin.OutboxEnqueuer` at compile time (the build passing is the gate).

Enqueue on login / signup

- [ ] `POST /api/v1/auth/signup` with a new email produces exactly one row in `supabase_outbox` with `event_type = 'user.upsert'` and `status = 'pending'`.
- [ ] `POST /api/v1/auth/login` with an existing user also produces a `user.upsert` row (convergence path for pre-B2 users — per design §Risks/tradeoffs #2).
- [ ] `DELETE /api/v1/users/me` produces a row with `event_type = 'user.delete'`, `status = 'pending'` (already wired in B1; confirm still works with the real repo).

Worker drain

- [ ] `docker compose up worker` starts the worker container; it logs `outbox worker started` on startup.
- [ ] After signup (which enqueues `user.upsert`), the worker drains the row within 3 seconds: `SELECT status FROM supabase_outbox WHERE event_type='user.upsert' ORDER BY created_at DESC LIMIT 1;` shows `status = 'sent'`.
- [ ] `SELECT * FROM chat_users WHERE id = '<user-uuid>';` in Supabase PostgREST (service-role) returns a row with the correct `id` matching the App PG `users.id`.
- [ ] Reprocessing the same row (manually setting `status='pending'` in App PG) results in an idempotent UPSERT — the `chat_users` row is unchanged and the outbox row moves back to `status='sent'`.
- [ ] Worker `GET :9090/healthz` returns `{"status":"ok","pending":<n>,"dead":<n>}` with HTTP 200.

Graceful shutdown

- [ ] `docker compose stop worker` (which sends SIGTERM) exits the worker container within 5 seconds and exits cleanly (exit code 0).
- [ ] Sending SIGTERM mid-drain (worker actively processing a batch) finishes the current batch before exiting — no row is left in `status='pending'` after the batch commits.

Failure modes

- [ ] Stop the worker container (`docker compose stop worker`), call signup 3 times, restart (`docker compose start worker`) — all 3 `user.upsert` rows drain and produce `chat_users` rows in Supabase.
- [ ] Simulate a Supabase 5xx by temporarily setting `SUPABASE_URL=http://127.0.0.1:9999` (unreachable) in the worker: rows increment `attempts` and schedule `next_retry_at` in the future; no row moves to `dead` until `attempts = OUTBOX_MAX_ATTEMPTS`.
- [ ] After 10 failed attempts (manually set `attempts=9, next_retry_at=now()` in psql and restart with bad URL): the row moves to `status='dead'` and `slog.Error` fires with `outbox dead-letter`.

Wiring

- [ ] `cmd/api/main.go` no longer references `outboxStub` (the B1 stub construction is removed).
- [ ] All three consumers (`authSvc`, `userSvc`, `adminSvc`) receive `outboxSvc` (the real `*outbox.Service`).

---

## 6. Test Strategy

### Unit tests

**`internal/outbox/service_test.go` (new)**

Use hand-written fakes (repo fake + dispatcher fake) consistent with the existing `email_otp_test.go fakeRepo` style. No `testify/mock`.

| Test | Arrange | Assert |
|---|---|---|
| `TestEnqueue_WritesRow` | fakeRepo.Insert records the call; fakeDB.Transaction passes tx through | `fakeRepo.lastInserted.EventType == "user.upsert"` |
| `TestRun_DrainsBatch` | fakeRepo.ClaimBatch returns 2 rows; fakeDispatcher returns nil; ctx cancelled after first iteration | both rows pass through Dispatch; both MarkSent called |
| `TestRun_RetryOnDispatchError` | fakeDispatcher returns error; row.Attempts=0; maxAttempts=10 | MarkRetry called; MarkSent not called |
| `TestRun_DeadLetterAtMaxAttempts` | fakeDispatcher returns error; row.Attempts=9; maxAttempts=10 | MarkDead called; slog.Error fires (capture via slog.SetDefault) |
| `TestRun_SkipsUnknownEventType` | Registry has no handler for "unknown.event"; ClaimBatch returns 1 row with unknown type | no error; Dispatch returns nil; MarkSent called (Registry skips + returns nil) |
| `TestRun_GracefulShutdown` | ctx cancelled before drainOnce; Run returns nil | Run returns without error |
| `TestBackoffWithJitter` | attempt 1..10 | returned time is in range [now + 30s*0.8, now + 30m*1.2] |

**`internal/outbox/dispatchers_test.go` (new)**

| Test | Arrange | Assert |
|---|---|---|
| `TestUserUpsertHandler_CallsClient` | fakeClient records UpsertChatUser call; valid payload bytes | UpsertChatUser called with correct UserUpsertPayload |
| `TestUserUpsertHandler_UnmarshalError` | payload is `[]byte("not json")` | returns non-nil error; UpsertChatUser not called |
| `TestRegistry_UnknownEventType` | no handler registered; Dispatch called | returns nil; no panic |
| `TestRegistry_KnownEventType` | handler registered; Dispatch called | handler invoked; error propagated |

**`internal/supabase/client_upsert_test.go` (new)**

Use `httptest.NewServer` to mock the PostgREST endpoint:

| Test | Server response | Assert |
|---|---|---|
| `TestUpsertChatUser_201` | 201 Created | returns nil |
| `TestUpsertChatUser_409` | 409 Conflict | returns nil (idempotent) |
| `TestUpsertChatUser_500` | 500 | returns non-nil error |
| `TestUpsertChatUser_403` | 403 | returns non-nil error |
| `TestUpsertChatUser_BodyShape` | 200, capture body | JSON contains `"id"`, `"display_name"`, `"is_banned"`, `"updated_at"` keys |

**`internal/auth/service_test.go` (extend)**

| Test | Arrange | Assert |
|---|---|---|
| `TestIssueTokens_EnqueuesUserUpsert` | outboxFake records Enqueue call; db is real test DB or sqlmock | fakeOutbox.lastEventType == "user.upsert"; fakeOutbox.lastAggregateID == user.ID |
| `TestIssueTokens_OutboxNil_DoesNotPanic` | outbox field is nil | returns AuthResponse; no panic |
| `TestIssueTokens_EnqueueFailure_SoftFail` | fakeOutbox returns error | AuthResponse still returned; no error propagated |

Pattern: extend existing auth fakes per `email_otp_test.go` style. Forge should check whether `auth.NewService` already has a test fixture — update it to accept the two new args (`outbox`, `db`).

### Integration tests

The repository-level methods (`PGRepository.Insert`, `ClaimBatch`, `MarkSent`, `MarkRetry`, `MarkDead`) are integration-level. No `repository_test.go` files exist anywhere in the repo today (per B1 resume doc); coverage for these methods lives in the smoke test layer (verified by hand against `docker compose up`).

---

## 7. Smoke Test

Run `docker compose up --build` to start postgres, run migrate (creates version 13), start api, and start worker.

```bash
# ---- 1. Signup — should produce an outbox row ----
SIGNUP=$(curl -s -X POST http://localhost:8080/api/v1/auth/signup \
  -H "Content-Type: application/json" \
  -d '{"email":"b2smoke@example.com","password":"Passw0rd!"}')

echo $SIGNUP | jq .
# Expected: { "access_token": "...", "supabase_token": "ey...", ... }

USER_ID=$(echo $SIGNUP | jq -r '.user.id')
ACCESS_TOKEN=$(echo $SIGNUP | jq -r '.access_token')
echo "USER_ID=$USER_ID"

# ---- 2. Confirm outbox row was written in App PG ----
psql $DATABASE_URL -c \
  "SELECT id, event_type, status, aggregate_id FROM supabase_outbox WHERE aggregate_id = '$USER_ID';"
# Expected: one row, event_type='user.upsert', status='pending' (or 'sent' if worker is fast)

# ---- 3. Wait up to 5s for worker to drain ----
sleep 3

psql $DATABASE_URL -c \
  "SELECT status, sent_at FROM supabase_outbox WHERE aggregate_id = '$USER_ID';"
# Expected: status='sent', sent_at IS NOT NULL

# ---- 4. Confirm chat_users row in Supabase via PostgREST ----
# Requires SUPABASE_URL and SUPABASE_SERVICE_ROLE_KEY from .env
source .env
curl -s \
  -H "apikey: $SUPABASE_SERVICE_ROLE_KEY" \
  -H "Authorization: Bearer $SUPABASE_SERVICE_ROLE_KEY" \
  "$SUPABASE_URL/rest/v1/chat_users?id=eq.$USER_ID&select=id,display_name,verified_gender,is_banned,deleted_at" \
  | jq .
# Expected: [{ "id": "<USER_ID>", "display_name": "b2smoke", "verified_gender": "unverified", "is_banned": false, "deleted_at": null }]

# ---- 5. Login — should produce a second user.upsert row ----
ACCESS_TOKEN2=$(curl -s -X POST http://localhost:8080/api/v1/auth/login \
  -H "Content-Type: application/json" \
  -d '{"email":"b2smoke@example.com","password":"Passw0rd!"}' | jq -r '.access_token')

sleep 3

psql $DATABASE_URL -c \
  "SELECT count(*) FROM supabase_outbox WHERE aggregate_id = '$USER_ID' AND event_type='user.upsert' AND status='sent';"
# Expected: count = 2 (signup + login)

# ---- 6. Test idempotency — manually re-enqueue and re-drain ----
psql $DATABASE_URL -c \
  "UPDATE supabase_outbox SET status='pending', next_retry_at=NOW(), attempts=0 WHERE aggregate_id='$USER_ID' AND event_type='user.upsert' ORDER BY created_at DESC LIMIT 1;"

sleep 3

psql $DATABASE_URL -c \
  "SELECT status FROM supabase_outbox WHERE aggregate_id='$USER_ID' ORDER BY created_at DESC LIMIT 1;"
# Expected: status='sent'

# Confirm Supabase row is unchanged (same id, no duplicate)
curl -s \
  -H "apikey: $SUPABASE_SERVICE_ROLE_KEY" \
  -H "Authorization: Bearer $SUPABASE_SERVICE_ROLE_KEY" \
  "$SUPABASE_URL/rest/v1/chat_users?id=eq.$USER_ID" \
  | jq 'length'
# Expected: 1 (not 2 — UPSERT did not duplicate)

# ---- 7. Worker backlog drain test ----
docker compose stop worker

# Signup 3 more users
for i in 1 2 3; do
  curl -s -X POST http://localhost:8080/api/v1/auth/signup \
    -H "Content-Type: application/json" \
    -d "{\"email\":\"b2smoke${i}@example.com\",\"password\":\"Passw0rd!\"}" > /dev/null
done

psql $DATABASE_URL -c \
  "SELECT count(*) FROM supabase_outbox WHERE status='pending' AND event_type='user.upsert';"
# Expected: count = 3

docker compose start worker
sleep 5

psql $DATABASE_URL -c \
  "SELECT count(*) FROM supabase_outbox WHERE status='pending' AND event_type='user.upsert';"
# Expected: count = 0 (all drained)

# ---- 8. Graceful shutdown test ----
docker compose stop worker
# docker compose logs worker | tail -5 should show:
# "outbox worker shutting down"
# "outbox worker stopped"

docker compose logs worker | grep -E "shutting down|stopped"
# Expected: both lines present

# ---- 9. Worker health check ----
docker compose start worker
curl -s http://localhost:9090/healthz | jq .
# Expected: { "status": "ok", "pending": 0, "dead": 0 }

# ---- 10. user.delete — confirm still enqueues with real repo ----
curl -s -X DELETE http://localhost:8080/api/v1/users/me \
  -H "Authorization: Bearer $ACCESS_TOKEN" -v
# Expected: HTTP 204

psql $DATABASE_URL -c \
  "SELECT event_type, status FROM supabase_outbox WHERE aggregate_id='$USER_ID' AND event_type='user.delete';"
# Expected: one row, event_type='user.delete', status='pending' or 'sent'
# (If user.delete dispatcher is implemented as optional B2: status='sent' after drain)
```

---

## 8. Open Questions

### Resolved before writing this spec

All §J.2 open questions were resolved 2026-05-25. No blocking ambiguities remain for B2.

### Under-specifications found during spec writing

**1. `Enqueue` signature change from B1 stub to real service (load-bearing for consumers)**

The B1 `StubEnqueuer.Enqueue` signature is `(ctx, eventType, aggregateID, payload) error` — no `*gorm.DB`. The real `Service.Enqueue` adds `tx *gorm.DB` as the second parameter so the INSERT is transactional.

This means the consumer-local `OutboxEnqueuer` interfaces in `internal/user/service.go` and `internal/admin/service.go` **must be updated** from:
```go
Enqueue(ctx context.Context, eventType string, aggregateID uuid.UUID, payload any) error
```
to:
```go
Enqueue(ctx context.Context, tx *gorm.DB, eventType string, aggregateID uuid.UUID, payload any) error
```

The B1 unit tests (`internal/user/service_delete_test.go`, `internal/admin/service_delete_test.go`) test the stub interface. After updating the interface, the test fakes must also be updated. This is an approved change to B1 test files — the mandate "do NOT modify existing B1 tests" in the spec brief refers to behavioral test intent, not test-compilation. Forge must update the fakes to accept the new signature.

The `user.PGRepository.DeleteAccount` and `admin.PGRepository.DeleteUser` already call `outbox.Enqueue` inside a `tx.Transaction(...)` callback. They will need to pass `tx` explicitly. One-line change per call site.

**2. `auth.Service` does not currently hold a `*gorm.DB` — two new constructor args**

The `auth.NewService` constructor currently takes 7 args. B2 adds 2 more (`outbox OutboxEnqueuer`, `db *gorm.DB`). All callers (only `cmd/api/main.go`) must be updated. This is a known change, fully specced in §6b.

**3. `buildUserUpsertPayload` — display_name is email prefix, not profile display_name**

`auth.Service` cannot read `user.Profile` (it would create a cross-domain import cycle). The `display_name` sent to `chat_users` on signup is the email prefix. This is intentional for B2. When the user completes profile onboarding (`user.Service.UpdateProfile`), a second `user.upsert` event should be enqueued — this is a B-phase gap. B5 or a follow-on task should wire `user.Service.UpdateProfile` to enqueue `user.upsert` with the real display name (noted in the event catalogue comment in `dispatchers.go`).

**4. Optional `user.delete` dispatcher — Forge decision**

The `user.delete` event is already produced (B1). Adding a dispatcher in B2 is 10–15 lines: unmarshal `{"user_id": uuid}`, call `UPDATE chat_users SET deleted_at = now() WHERE id = ?` via PostgREST (`PATCH /rest/v1/chat_users?id=eq.<uuid>` with `{"deleted_at": "<timestamp>"}`). Forge should implement it if the implementation is straightforward. If time-constrained, skip and track as B5 debt. Either way, the `user.delete` outbox rows will accumulate as `pending` (the Registry's unknown-event-type skip returns nil, so they will actually mark sent — see Registry.Dispatch implementation). Forge should verify this behavior is acceptable or set `StatusSkipped` instead.

Wait — this is an under-specification: the Registry currently returns nil for unknown event types (treated the same as success), which means `user.delete` rows will be marked `sent` even when no handler processes them. If this is not the desired behavior, Forge should either: (a) implement the `user.delete` dispatcher (recommended), or (b) add a `StatusSkipped` status so unhandled events are identifiable. Quill recommends (a) — implement the dispatcher in B2.

---

## 9. Handoff to Forge

Forge implements all groups in this spec in one commit. The key integration points to verify:

1. The `Enqueue(ctx, tx, ...)` signature change propagates correctly through all three consumer-local interfaces (auth, user, admin) and their fakes in the B1 unit tests.
2. `auth.NewService` receives two new args (outbox, db) — update `cmd/api/main.go` call site.
3. `supabase.Client.UpsertChatUser` does not create an import cycle (`supabase` → `outbox` is allowed; `outbox` → `supabase` would not be, but that direction does not exist — `outbox` declares `SupabaseRestClient` as a local interface).
4. The worker binary builds as a second target in Dockerfile and boots cleanly in compose.
5. The B1 unit tests remain green after the interface signature update.

Trace will verify: `go test ./... -race -count=1` passes; `docker compose up --build` reaches a steady state with all services healthy; the smoke test in §7 executes end-to-end with `status='sent'` in App PG and a matching row in Supabase `chat_users`.
