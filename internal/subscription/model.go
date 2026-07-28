package subscription

import (
	"errors"
	"time"

	"github.com/google/uuid"
)

// Subscription maps to the subscriptions table (migration 000009).
type Subscription struct {
	ID               uuid.UUID  `gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
	UserID           uuid.UUID  `gorm:"column:user_id;not null"`
	Tier             string     `gorm:"not null;default:'free'"`
	Status           string     `gorm:"not null;default:'active'"`
	StartedAt        time.Time  `gorm:"column:started_at;not null;default:now()"`
	CurrentPeriodEnd *time.Time `gorm:"column:current_period_end"`
	Provider         *string    `gorm:"column:provider"`
	ProviderRef      *string    `gorm:"column:provider_ref"`
	CreatedAt        time.Time  `gorm:"column:created_at;not null;default:now()"`
	UpdatedAt        time.Time  `gorm:"column:updated_at;not null;default:now()"`
}

func (Subscription) TableName() string { return "subscriptions" }

// ToResponse converts a Subscription to SubscriptionResponse.
func (s *Subscription) ToResponse() SubscriptionResponse {
	return SubscriptionResponse{
		Tier:             s.Tier,
		Status:           s.Status,
		StartedAt:        &s.StartedAt,
		CurrentPeriodEnd: s.CurrentPeriodEnd,
	}
}

// DailyQuota maps to the daily_quotas table (migration 000005), PK (user_id, day).
type DailyQuota struct {
	UserID         uuid.UUID `gorm:"column:user_id;not null"`
	Day            time.Time `gorm:"column:day;type:date;not null"`
	SwipesUsed     int       `gorm:"column:swipes_used;not null;default:0"`
	SuperlikesUsed int       `gorm:"column:superlikes_used;not null;default:0"`
}

func (DailyQuota) TableName() string { return "daily_quotas" }

// QuotaSnapshot is the value type the discoveryQuotaAdapter consumes.
// IsPremium is resolved from the live effectiveTier at read time.
type QuotaSnapshot struct {
	SwipesUsed     int
	SuperlikesUsed int
	IsPremium      bool
}

// Domain sentinels.
var (
	ErrNotFound = errors.New("subscription not found")
	// ErrInvalidSignature is raised from Handler.webhook (not Service) — signature
	// verification against the raw request body happens at the transport layer,
	// before WebhookRequest is even unmarshaled. See Handler.webhook.
	ErrInvalidSignature = errors.New("invalid webhook signature")
)
