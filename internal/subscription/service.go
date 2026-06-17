package subscription

import (
	"context"
	"crypto/subtle"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/pairly/fit-backend/internal/config"
	"github.com/pairly/fit-backend/internal/domain"
	"github.com/pairly/fit-backend/internal/platform/cache"
)

// Service handles subscription business logic.
type Service struct {
	repo           Repository
	cfg            *config.Config
	log            *slog.Logger
	cache          cache.Cache
	entitlementTTL time.Duration
}

// NewService creates a new subscription Service.
func NewService(repo Repository, cfg *config.Config, log *slog.Logger, c cache.Cache) *Service {
	return &Service{
		repo:           repo,
		cfg:            cfg,
		log:            log,
		cache:          c,
		entitlementTTL: cfg.Cache.EntitlementTTL,
	}
}

// effectiveTier resolves the live tier for a user from the DB.
// Rules (in order):
//  1. No row → TierFree (not an error).
//  2. Other repo error → TierFree + propagate.
//  3. status != "active" → TierFree.
//  4. status == "active" AND CurrentPeriodEnd != nil AND *CurrentPeriodEnd < now → TierFree (lazy expiry, no row write).
//  5. Otherwise → the row's tier.
func (s *Service) effectiveTier(ctx context.Context, userID uuid.UUID) (domain.SubscriptionTier, error) {
	sub, err := s.repo.GetNewestByUser(ctx, userID)
	if err != nil {
		if err == ErrNotFound {
			return domain.TierFree, nil
		}
		return domain.TierFree, fmt.Errorf("fetching subscription: %w", err)
	}

	if sub.Status != string(domain.SubActive) {
		return domain.TierFree, nil
	}

	if sub.CurrentPeriodEnd != nil && sub.CurrentPeriodEnd.Before(time.Now()) {
		// Lazy expiry: period has elapsed — treat as free without writing the row.
		return domain.TierFree, nil
	}

	return domain.SubscriptionTier(sub.Tier), nil
}

// IsPremium returns true when the user's effective tier is not free.
// Best-effort: a subscription lookup failure must not break the feed or boost —
// errors are logged and false is returned (never breaks caller).
func (s *Service) IsPremium(ctx context.Context, userID uuid.UUID) bool {
	t, err := s.effectiveTier(ctx, userID)
	if err != nil {
		s.log.Warn("subscription tier lookup failed (best-effort)", "user_id", userID, "error", err)
		return false
	}
	return t != domain.TierFree
}

// GetMine returns the subscription response for a user.
// No row → synthesized free (never 404).
// With row → reports Tier=string(effectiveTier), Status=row.Status (status text unmodified;
// lazy-expiry edge: tier reflects entitlement but status text is not auto-flipped per design).
func (s *Service) GetMine(ctx context.Context, userID uuid.UUID) (SubscriptionResponse, error) {
	key := entitlementKey(userID)
	var cached SubscriptionResponse
	if found, _ := s.cache.GetJSON(ctx, key, &cached); found {
		return cached, nil
	}

	sub, err := s.repo.GetNewestByUser(ctx, userID)
	if err != nil {
		if err == ErrNotFound {
			// Synthesized free — no row exists yet.
			resp := SubscriptionResponse{
				Tier:             string(domain.TierFree),
				Status:           string(domain.SubActive),
				StartedAt:        nil,
				CurrentPeriodEnd: nil,
			}
			_ = s.cache.SetJSON(ctx, key, resp, s.entitlementTTL)
			return resp, nil
		}
		return SubscriptionResponse{}, fmt.Errorf("fetching subscription: %w", err)
	}

	// Use effectiveTier to apply lazy-expiry logic for the tier field.
	tier, err := s.effectiveTier(ctx, userID)
	if err != nil {
		return SubscriptionResponse{}, err
	}

	resp := SubscriptionResponse{
		Tier:             string(tier),
		Status:           sub.Status, // status text unmodified; tier reflects entitlement
		StartedAt:        &sub.StartedAt,
		CurrentPeriodEnd: sub.CurrentPeriodEnd,
	}
	_ = s.cache.SetJSON(ctx, key, resp, s.entitlementTTL)
	return resp, nil
}

// Checkout is a pure stub — no DB write. Tier does not change until a webhook arrives
// (Stripe-like semantics: checkout session creation ≠ activation).
func (s *Service) Checkout(_ context.Context, _ uuid.UUID, req CheckoutRequest) (CheckoutResponse, error) {
	sess := "mock_sess_" + uuid.New().String()
	return CheckoutResponse{
		Provider:    "mock",
		SessionID:   sess,
		CheckoutURL: "https://pay.pairly.fit/mock/checkout/" + sess,
		Tier:        req.Tier,
	}, nil
}

// HandleWebhook validates the signature, then convergently upserts the subscription row.
// Returns 200 on every successful apply including replays (idempotent, no 409).
func (s *Service) HandleWebhook(ctx context.Context, req WebhookRequest) (WebhookResponse, error) {
	// Signature check FIRST — constant-time compare per design mandate.
	if !s.validSignature(req.Signature) {
		return WebhookResponse{}, ErrInvalidSignature
	}

	userID, err := uuid.Parse(req.UserID)
	if err != nil {
		return WebhookResponse{}, fmt.Errorf("invalid user_id: %w", err)
	}

	// WebhookRequest has no period field — pass nil for periodEnd.
	// Lazy-expiry only triggers when a future reconcile sets current_period_end.
	sub, err := s.repo.UpsertFromWebhook(ctx, userID, req.Tier, req.Status, req.ProviderRef, nil)
	if err != nil {
		return WebhookResponse{}, err
	}

	_ = s.cache.Del(ctx, entitlementKey(userID))
	return WebhookResponse{Tier: sub.Tier, Status: sub.Status}, nil
}

// QuotaSnapshot returns the current quota state for a user on the given day,
// including the live IsPremium flag. Errors are propagated (the swipe path must
// not silently bypass quota on a DB error — safe-fail over silent bypass).
func (s *Service) QuotaSnapshot(ctx context.Context, userID uuid.UUID, day time.Time) (QuotaSnapshot, error) {
	dq, err := s.repo.GetQuota(ctx, userID, day)
	if err != nil {
		return QuotaSnapshot{}, err
	}

	t, err := s.effectiveTier(ctx, userID)
	if err != nil {
		return QuotaSnapshot{}, err
	}

	return QuotaSnapshot{
		SwipesUsed:     dq.SwipesUsed,
		SuperlikesUsed: dq.SuperlikesUsed,
		IsPremium:      t != domain.TierFree,
	}, nil
}

// IncrementQuota delegates to the repository.
func (s *Service) IncrementQuota(ctx context.Context, userID uuid.UUID, day time.Time, isSuperlike bool) error {
	return s.repo.IncrementQuota(ctx, userID, day, isSuperlike)
}

// QuotaToday builds the full QuotaTodayResponse from a single QuotaSnapshot call.
func (s *Service) QuotaToday(ctx context.Context, userID uuid.UUID) (QuotaTodayResponse, error) {
	now := time.Now()
	snap, err := s.QuotaSnapshot(ctx, userID, now)
	if err != nil {
		return QuotaTodayResponse{}, err
	}

	swipesLimit := s.cfg.FreeSwipesPerDay
	superlikesLimit := s.cfg.FreeSuperlikesPerDay
	if snap.IsPremium {
		swipesLimit = -1
		superlikesLimit = -1
	}

	return QuotaTodayResponse{
		Day:             utcDay(now).Format("2006-01-02"),
		SwipesUsed:      snap.SwipesUsed,
		SuperlikesUsed:  snap.SuperlikesUsed,
		SwipesLimit:     swipesLimit,
		SuperlikesLimit: superlikesLimit,
		IsPremium:       snap.IsPremium,
	}, nil
}

// entitlementKey returns the cache key for a user's subscription entitlement.
func entitlementKey(id uuid.UUID) string {
	return "pf:subscription:entitlement:" + id.String() + ":v1"
}

// webhookSecret returns the configured webhook shared secret.
// Uses cfg.FaceScan.HMACSecret (FACE_SCAN_HMAC_SECRET env var) — optional, no required-check,
// matching the existing optional treatment of this config field. If empty, only an empty
// signature field passes constant-time comparison.
func (s *Service) webhookSecret() string {
	return s.cfg.FaceScan.HMACSecret
}

// validSignature performs a constant-time comparison of the request signature against
// the configured shared secret. Constant-time even on a stub — design mandate.
func (s *Service) validSignature(sig string) bool {
	return subtle.ConstantTimeCompare([]byte(sig), []byte(s.webhookSecret())) == 1
}
