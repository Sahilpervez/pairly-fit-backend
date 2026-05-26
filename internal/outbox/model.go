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
