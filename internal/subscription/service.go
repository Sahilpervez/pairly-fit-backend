package subscription

import (
	"context"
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

// HandleWebhook convergently upserts the subscription row from an
// already-authenticated payload — signature verification happened in the
// handler (see Handler.webhook). Returns 200-equivalent on every successful
// apply including replays (idempotent, no 409).
func (s *Service) HandleWebhook(ctx context.Context, req WebhookRequest) (WebhookResponse, error) {
	userID, err := uuid.Parse(req.UserID)
	if err != nil {
		return WebhookResponse{}, fmt.Errorf("invalid user_id: %w", err)
	}
	// WebhookRequest has no period field — pass nil for periodEnd.
	return s.applyWebhook(ctx, userID, req.Tier, req.Status, req.ProviderRef, nil)
}

// applyWebhook is the shared convergent-upsert + entitlement-cache-invalidate
// tail used by both the generic dev/test webhook (HandleWebhook) and the
// RevenueCat webhook (HandleRevenueCatWebhook, Phase 9 D1).
func (s *Service) applyWebhook(ctx context.Context, userID uuid.UUID, tier, status, providerRef string, periodEnd *time.Time) (WebhookResponse, error) {
	sub, err := s.repo.UpsertFromWebhook(ctx, userID, tier, status, providerRef, periodEnd)
	if err != nil {
		return WebhookResponse{}, err
	}
	_ = s.cache.Del(ctx, entitlementKey(userID))
	return WebhookResponse{Tier: sub.Tier, Status: sub.Status}, nil
}

// revenueCatEventStatus maps a RevenueCat event.type to our subscription
// status. Returns ("", false) for event types this system intentionally
// ignores — see the event→status table in docs/phase9-design.md §9.D/D1.
func revenueCatEventStatus(eventType string) (string, bool) {
	switch eventType {
	case "INITIAL_PURCHASE", "RENEWAL", "UNCANCELLATION", "PRODUCT_CHANGE":
		return string(domain.SubActive), true
	case "CANCELLATION":
		return string(domain.SubCancelled), true
	case "EXPIRATION":
		return string(domain.SubExpired), true
	default:
		return "", false
	}
}

// HandleRevenueCatWebhook applies a RevenueCat subscription lifecycle event.
// ignored=true means the event was intentionally not applied (unrecognized
// event.type, or an event.type mapping to "active" whose product_id has no
// entry in cfg.Subscription.RevenueCatProductTiers) — the caller (Handler)
// must still respond 200, never a retry-provoking 4xx/5xx: RevenueCat retries
// on any non-2xx, and a product we will never recognise must not retry forever.
func (s *Service) HandleRevenueCatWebhook(ctx context.Context, userID uuid.UUID, eventType, productID, eventID string, expirationAtMs *int64) (ignored bool, err error) {
	status, known := revenueCatEventStatus(eventType)
	if !known {
		s.log.WarnContext(ctx, "revenuecat webhook: ignoring unrecognized event type",
			slog.String("event_type", eventType), slog.String("user_id", userID.String()))
		return true, nil
	}

	var tier string
	if status == string(domain.SubActive) {
		mapped, ok := s.cfg.Subscription.RevenueCatProductTiers[productID]
		if !ok {
			s.log.WarnContext(ctx, "revenuecat webhook: ignoring unmapped product_id",
				slog.String("product_id", productID), slog.String("user_id", userID.String()))
			return true, nil
		}
		tier = mapped
	} else {
		// CANCELLATION/EXPIRATION: tier is unchanged per design — but
		// UpsertFromWebhook always overwrites tier unconditionally, so we must
		// read the current value and write it straight back. See Decision D1-3.
		existing, gerr := s.repo.GetNewestByUser(ctx, userID)
		switch {
		case gerr == nil:
			tier = existing.Tier
		case gerr == ErrNotFound:
			tier = string(domain.TierFree)
		default:
			return false, fmt.Errorf("looking up current tier for revenuecat %s event: %w", eventType, gerr)
		}
	}

	var periodEnd *time.Time
	if expirationAtMs != nil {
		t := time.UnixMilli(*expirationAtMs)
		periodEnd = &t
	}

	if _, err := s.applyWebhook(ctx, userID, tier, status, eventID, periodEnd); err != nil {
		return false, err
	}
	return false, nil
}

// QuotaSnapshot returns the current quota state for a user on the given day.
// For free users it is Valkey-first: if GetCounters returns ok, the snapshot
// is built from Valkey values. Premium or cache-down falls back to PG GetQuota.
func (s *Service) QuotaSnapshot(ctx context.Context, userID uuid.UUID, day time.Time) (QuotaSnapshot, error) {
	t, err := s.effectiveTier(ctx, userID)
	if err != nil {
		return QuotaSnapshot{}, err
	}
	isPremium := t != domain.TierFree

	if !isPremium {
		keys := quotaKeys(userID, day)
		sw, sl, ok, _ := s.cache.GetCounters(ctx, keys)
		if ok {
			return QuotaSnapshot{
				SwipesUsed:     sw,
				SuperlikesUsed: sl,
				IsPremium:      false,
			}, nil
		}
	}

	// PG fallback: premium always lands here; free lands here only when cache is down.
	dq, err := s.repo.GetQuota(ctx, userID, day)
	if err != nil {
		return QuotaSnapshot{}, err
	}
	return QuotaSnapshot{
		SwipesUsed:     dq.SwipesUsed,
		SuperlikesUsed: dq.SuperlikesUsed,
		IsPremium:      isPremium,
	}, nil
}

// IncrementQuota delegates to the repository.
func (s *Service) IncrementQuota(ctx context.Context, userID uuid.UUID, day time.Time, isSuperlike bool) error {
	return s.repo.IncrementQuota(ctx, userID, day, isSuperlike)
}

// TryConsumeQuota is the atomic swipe-gate for the discovery path.
// Premium users: bypass counters, always allowed.
// Free users: Valkey-first atomic check-and-increment; synchronous PG write-through on success.
// Cache down (ok=false): falls back to legacy PG gate (QuotaSnapshot check + IncrementQuota).
// Never returns 5xx from a cache fault — fail-open.
func (s *Service) TryConsumeQuota(
	ctx context.Context,
	userID uuid.UUID,
	isSuperlike bool,
) (allowed bool, snap QuotaSnapshot, err error) {
	now := time.Now()
	day := utcDay(now)

	t, err := s.effectiveTier(ctx, userID)
	if err != nil {
		return false, QuotaSnapshot{}, err
	}

	if t != domain.TierFree {
		// Premium: unlimited, no counter.
		return true, QuotaSnapshot{IsPremium: true}, nil
	}

	// Free user: try Valkey-first atomic gate.
	keys := quotaKeys(userID, day)
	expireAt := nextUTCMidnight(now)
	limits := cache.QuotaLimits{
		Swipes:     s.cfg.FreeSwipesPerDay,
		Superlikes: s.cfg.FreeSuperlikesPerDay,
	}

	// Phase 3: skip the PG seed-read on the warm path. Seed from Postgres only when
	// the counter keys are cold (absent), preserving cold-start anti-bypass.
	present, existsOK, _ := s.cache.CountersExist(ctx, keys)
	if existsOK && !present {
		if dq, pgErr := s.repo.GetQuota(ctx, userID, day); pgErr == nil {
			_ = s.cache.SeedCounters(ctx, keys, dq.SwipesUsed, dq.SuperlikesUsed, expireAt)
		}
	}

	res, ok, _ := s.cache.TryConsume(ctx, keys, limits, isSuperlike, expireAt)
	if ok {
		if res.Allowed {
			// Synchronous PG write-through for durability and fail-open fallback accuracy.
			if wtErr := s.repo.IncrementQuota(ctx, userID, day, isSuperlike); wtErr != nil {
				s.log.WarnContext(ctx, "quota write-through failed (Valkey already incremented)",
					slog.String("user_id", userID.String()), slog.Any("err", wtErr))
				// Do NOT roll back Valkey increment — see design §5.
			}
		}
		return res.Allowed, QuotaSnapshot{
			SwipesUsed:     res.SwipesUsed,
			SuperlikesUsed: res.SuperlikesUsed,
			IsPremium:      false,
		}, nil
	}

	// Valkey down / Noop: fall back to pure-PG gate (legacy behavior).
	snap2, err2 := s.QuotaSnapshot(ctx, userID, day)
	if err2 != nil {
		return false, QuotaSnapshot{}, err2
	}
	if isSuperlike && snap2.SuperlikesUsed >= s.cfg.FreeSuperlikesPerDay {
		return false, snap2, nil
	}
	if !isSuperlike && snap2.SwipesUsed >= s.cfg.FreeSwipesPerDay {
		return false, snap2, nil
	}
	if err3 := s.repo.IncrementQuota(ctx, userID, day, isSuperlike); err3 != nil {
		return false, QuotaSnapshot{}, err3
	}
	// Re-read for accurate post-increment snapshot on the fallback path.
	snap3, _ := s.QuotaSnapshot(ctx, userID, day)
	return true, snap3, nil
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

