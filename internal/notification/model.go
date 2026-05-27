package notification

import (
	"encoding/json"
	"sync"
	"time"

	"github.com/google/uuid"
)

// Notification maps to the notifications table.
type Notification struct {
	ID        uuid.UUID       `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
	UserID    uuid.UUID       `gorm:"column:user_id;not null"`
	Kind      string          `gorm:"column:kind;not null"`
	Payload   json.RawMessage `gorm:"column:payload;type:jsonb"`
	ReadAt    *time.Time      `gorm:"column:read_at"`
	CreatedAt time.Time       `gorm:"column:created_at;not null;default:now()"`
}

// TableName returns the table name for Notification.
func (Notification) TableName() string { return "notifications" }

// PushToken maps to the push_tokens table.
type PushToken struct {
	ID         uuid.UUID  `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
	UserID     uuid.UUID  `gorm:"column:user_id;not null"`
	Platform   string     `gorm:"column:platform;not null"`
	Token      string     `gorm:"column:token;not null"`
	LastUsedAt *time.Time `gorm:"column:last_used_at"`
	CreatedAt  time.Time  `gorm:"column:created_at;not null;default:now()"`
}

// TableName returns the table name for PushToken.
func (PushToken) TableName() string { return "push_tokens" }

// SupabaseMessageWebhookPayload is the JSON body sent by fn_notify_new_message
// via pg_net.http_post. Field names match exactly what the SQL trigger builds.
// All UUIDs arrive as plain UUID strings (no braces).
type SupabaseMessageWebhookPayload struct {
	Event          string    `json:"event"`
	MessageID      uuid.UUID `json:"message_id"`
	ConversationID uuid.UUID `json:"conversation_id"`
	SenderID       uuid.UUID `json:"sender_id"`
	RecipientID    uuid.UUID `json:"recipient_id"`
	Kind           string    `json:"kind"`
	CreatedAt      string    `json:"created_at"`
}

// MessageIDCache is a small fixed-capacity in-memory idempotency store keyed by
// message UUID. Thread-safe via a RWMutex. Capacity-bounded with simple eviction:
// once cap is reached, the oldest half is dropped (FIFO order maintained via a
// []uuid.UUID insertion-order slice paired with a map).
//
// For v1 (single-instance API), this is sufficient. Horizontal scaling would
// require a shared store (see deferred ledger "Durable webhook delivery").
type MessageIDCache struct {
	cap   int
	mu    sync.RWMutex
	seen  map[uuid.UUID]struct{}
	order []uuid.UUID // insertion order for eviction
}

// NewMessageIDCache returns a cache with the given capacity (recommended: 2048).
func NewMessageIDCache(cap int) *MessageIDCache {
	return &MessageIDCache{
		cap:   cap,
		seen:  make(map[uuid.UUID]struct{}, cap),
		order: make([]uuid.UUID, 0, cap),
	}
}

// Contains reports whether id has been seen before. Thread-safe.
func (c *MessageIDCache) Contains(id uuid.UUID) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	_, ok := c.seen[id]
	return ok
}

// Add records id as seen. If capacity is reached, the oldest cap/2 entries are
// evicted before inserting. Thread-safe.
func (c *MessageIDCache) Add(id uuid.UUID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, exists := c.seen[id]; exists {
		return // already present
	}
	if len(c.order) >= c.cap {
		evict := c.cap / 2
		for _, old := range c.order[:evict] {
			delete(c.seen, old)
		}
		c.order = c.order[evict:]
	}
	c.seen[id] = struct{}{}
	c.order = append(c.order, id)
}
