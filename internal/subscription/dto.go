package subscription

import "time"

// SubscriptionResponse is the API response for GET /subscriptions/me.
type SubscriptionResponse struct {
	Tier             string     `json:"tier"`
	Status           string     `json:"status"`
	StartedAt        *time.Time `json:"started_at,omitempty"`
	CurrentPeriodEnd *time.Time `json:"current_period_end,omitempty"`
}

// QuotaTodayResponse is the API response for GET /subscriptions/quota/today.
// Limit -1 means "unlimited" (premium). IsPremium mirrors effectiveTier != free.
type QuotaTodayResponse struct {
	Day             string `json:"day"`              // UTC date "YYYY-MM-DD"
	SwipesUsed      int    `json:"swipes_used"`
	SuperlikesUsed  int    `json:"superlikes_used"`
	SwipesLimit     int    `json:"swipes_limit"`     // cfg.FreeSwipesPerDay, or -1 if premium
	SuperlikesLimit int    `json:"superlikes_limit"` // cfg.FreeSuperlikesPerDay, or -1 if premium
	IsPremium       bool   `json:"is_premium"`
}

// CheckoutRequest is the body for POST /subscriptions/checkout. Rejects "free".
type CheckoutRequest struct {
	Tier string `json:"tier" validate:"required,oneof=plus gold"`
}

// CheckoutResponse is the API response for a mock checkout session.
type CheckoutResponse struct {
	Provider    string `json:"provider"`
	SessionID   string `json:"session_id"`
	CheckoutURL string `json:"checkout_url"`
	Tier        string `json:"tier"`
}

// WebhookRequest is the body for POST /subscriptions/webhook (public).
type WebhookRequest struct {
	Signature   string `json:"signature" binding:"required"`
	UserID      string `json:"user_id" binding:"required,uuid"`
	Tier        string `json:"tier" binding:"required,oneof=free plus gold"`
	Status      string `json:"status" binding:"required,oneof=active cancelled expired"`
	ProviderRef string `json:"provider_ref"`
}

// WebhookResponse is the API response for a successful webhook apply (incl. replays).
type WebhookResponse struct {
	Tier   string `json:"tier"`
	Status string `json:"status"`
}
