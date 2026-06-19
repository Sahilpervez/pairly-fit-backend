package subscription

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/config"
	"github.com/pairly/fit-backend/internal/domain"
	"github.com/pairly/fit-backend/internal/platform/cache"
	"github.com/pairly/fit-backend/internal/platform/cache/cachetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// --- helpers -----------------------------------------------------------------

// quotaCfg returns a config with quota limits set.
func quotaCfg(swipes, superlikes int) *config.Config {
	cfg := &config.Config{}
	cfg.Cache.EntitlementTTL = 2 * time.Minute
	cfg.FreeSwipesPerDay = swipes
	cfg.FreeSuperlikesPerDay = superlikes
	return cfg
}

// --- nextUTCMidnight tests ---------------------------------------------------

func TestNextUTCMidnight_Basic(t *testing.T) {
	now := time.Date(2026, 6, 18, 14, 30, 0, 0, time.UTC)
	got := nextUTCMidnight(now)
	want := time.Date(2026, 6, 19, 0, 0, 0, 0, time.UTC)
	assert.Equal(t, want, got)
}

func TestNextUTCMidnight_23_59(t *testing.T) {
	now := time.Date(2026, 6, 18, 23, 59, 59, 0, time.UTC)
	got := nextUTCMidnight(now)
	want := time.Date(2026, 6, 19, 0, 0, 0, 0, time.UTC)
	assert.Equal(t, want, got)
	assert.True(t, got.After(now), "result must be after now")
	assert.True(t, got.Sub(now) <= 2*time.Second, "TTL must be very short (~1s)")
}

func TestNextUTCMidnight_Midnight(t *testing.T) {
	// Called exactly at midnight — should give next day, not same instant.
	now := time.Date(2026, 6, 18, 0, 0, 0, 0, time.UTC)
	got := nextUTCMidnight(now)
	want := time.Date(2026, 6, 19, 0, 0, 0, 0, time.UTC)
	assert.Equal(t, want, got)
	assert.True(t, got.After(now))
}

// --- quotaKeys tests ----------------------------------------------------------

func TestQuotaKeys_Format(t *testing.T) {
	userID := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	day := time.Date(2026, 6, 18, 14, 0, 0, 0, time.UTC)
	keys := quotaKeys(userID, day)

	assert.True(t, strings.HasPrefix(keys.Swipes, "pf:quota:"), "swipes key must start with pf:quota:")
	assert.True(t, strings.HasSuffix(keys.Swipes, ":swipes"), "swipes key must end with :swipes")
	assert.Contains(t, keys.Swipes, "2026-06-18")
	assert.Contains(t, keys.Swipes, userID.String())

	assert.True(t, strings.HasPrefix(keys.Superlikes, "pf:quota:"), "superlikes key must start with pf:quota:")
	assert.True(t, strings.HasSuffix(keys.Superlikes, ":superlikes"), "superlikes key must end with :superlikes")

	// Base must be identical; only the suffix differs.
	swipesBase := strings.TrimSuffix(keys.Swipes, ":swipes")
	superlikesBase := strings.TrimSuffix(keys.Superlikes, ":superlikes")
	assert.Equal(t, swipesBase, superlikesBase, "swipes and superlikes share the same key prefix")
}

// --- TryConsumeQuota tests ---------------------------------------------------

// TestTryConsumeQuota_PremiumBypass: premium user → allowed=true, TryCalls==0.
func TestTryConsumeQuota_PremiumBypass(t *testing.T) {
	fc := cachetest.NewFakeCache()
	repo := &countingSubRepo{
		getNewestResult: &Subscription{
			Tier:   string(domain.TierPlus),
			Status: string(domain.SubActive),
		},
	}
	svc := NewService(repo, quotaCfg(2, 1), slog.Default(), fc)

	allowed, snap, err := svc.TryConsumeQuota(context.Background(), uuid.New(), false)

	require.NoError(t, err)
	assert.True(t, allowed)
	assert.True(t, snap.IsPremium)
	assert.Equal(t, 0, fc.TryCalls, "premium must bypass Valkey counter entirely")
	assert.Equal(t, 0, repo.getQuotaCalls, "premium must do no PG quota read for the gate")
	assert.Equal(t, 0, repo.incrementQuotaCalls, "premium must do no PG counter write for the gate")
}

// TestTryConsumeQuota_FreeUserValkey: FakeCache limits={swipes:2, superlikes:1};
// first 2 swipes allowed; 3rd rejected. TryCalls==3.
func TestTryConsumeQuota_FreeUserValkey(t *testing.T) {
	fc := cachetest.NewFakeCache()
	repo := &countingSubRepo{} // ErrNotFound → free tier
	svc := NewService(repo, quotaCfg(2, 1), slog.Default(), fc)

	ctx := context.Background()
	userID := uuid.New()

	allowed1, _, err := svc.TryConsumeQuota(ctx, userID, false)
	require.NoError(t, err)
	assert.True(t, allowed1, "first swipe must be allowed")

	allowed2, _, err := svc.TryConsumeQuota(ctx, userID, false)
	require.NoError(t, err)
	assert.True(t, allowed2, "second swipe must be allowed")

	allowed3, _, err := svc.TryConsumeQuota(ctx, userID, false)
	require.NoError(t, err)
	assert.False(t, allowed3, "third swipe must be rejected (at limit)")

	assert.Equal(t, 3, fc.TryCalls)
}

// TestTryConsumeQuota_FailOpen_ErrCache: ErrCache returns ok=false →
// PG gate is used; no panic; no 5xx. With 0 used in PG, must allow.
func TestTryConsumeQuota_FailOpen_ErrCache(t *testing.T) {
	repo := &countingSubRepo{} // free user; PG returns 0 used
	svc := NewService(repo, quotaCfg(5, 2), slog.Default(), &cachetest.ErrCache{})

	allowed, snap, err := svc.TryConsumeQuota(context.Background(), uuid.New(), false)

	require.NoError(t, err, "ErrCache must not propagate a 5xx")
	assert.True(t, allowed)
	assert.False(t, snap.IsPremium)
}

// TestTryConsumeQuota_Noop: NoopCache → ok=false → PG gate path used.
func TestTryConsumeQuota_Noop(t *testing.T) {
	repo := &countingSubRepo{}
	svc := NewService(repo, quotaCfg(5, 2), slog.Default(), &cache.NoopCache{})

	allowed, _, err := svc.TryConsumeQuota(context.Background(), uuid.New(), false)

	require.NoError(t, err)
	assert.True(t, allowed, "Noop path falls back to PG gate; 0 used → allowed")
}

// TestTryConsumeQuota_ColdStartAntiBypass is the security-relevant case (also covers
// Phase 3 cold path: CountersExist returns cold → seed runs from PG → anti-bypass holds).
// (design §3.4): a free user whose Postgres count is already AT the limit must
// be rejected on the very FIRST swipe after a cold Valkey key — the cold key is
// seeded from Postgres (NOT 0), so eviction/restart can never re-grant a fresh
// full quota. A regression here would be a quota-bypass exploit.
func TestTryConsumeQuota_ColdStartAntiBypass(t *testing.T) {
	fc := cachetest.NewFakeCache() // cold: no counters seeded yet
	repo := &countingSubRepo{
		getQuotaResult: &DailyQuota{SwipesUsed: 2, SuperlikesUsed: 0}, // PG already at limit
	}
	svc := NewService(repo, quotaCfg(2, 1), slog.Default(), fc)

	allowed, snap, err := svc.TryConsumeQuota(context.Background(), uuid.New(), false)

	require.NoError(t, err)
	assert.False(t, allowed, "cold key must seed from PG count (2) and reject at limit (2) — no quota bypass")
	assert.Equal(t, 2, snap.SwipesUsed, "snapshot reflects the seeded-from-PG count, not 0")
	assert.Equal(t, 1, fc.TryCalls, "the gate was consulted exactly once")
}

// TestTryConsumeQuota_WriteThroughFailure_NoRollback proves design §5: when the
// Valkey INCR succeeds but the PG write-through fails, the swipe is still
// allowed (Valkey is the live gate), the Valkey increment is NOT rolled back,
// and PG IncrementQuota is attempted exactly once (no double-count, no retry).
func TestTryConsumeQuota_WriteThroughFailure_NoRollback(t *testing.T) {
	fc := cachetest.NewFakeCache()
	repo := &countingSubRepo{
		incrementQuotaErr: assertErr{}, // write-through fails
	}
	svc := NewService(repo, quotaCfg(5, 2), slog.Default(), fc)

	userID := uuid.New()
	allowed, snap, err := svc.TryConsumeQuota(context.Background(), userID, false)

	require.NoError(t, err, "PG write-through failure must not surface as a 5xx — Valkey is the gate")
	assert.True(t, allowed, "swipe is allowed: Valkey already recorded it")
	assert.Equal(t, 1, snap.SwipesUsed, "snapshot is the Valkey post-increment count")
	assert.Equal(t, 1, repo.incrementQuotaCalls, "write-through attempted exactly once (no retry, no rollback INCR)")

	// Valkey counter must NOT have been rolled back: a second swipe sees count=1.
	sw, _, _, _ := fc.GetCounters(context.Background(), quotaKeys(userID, utcDay(time.Now())))
	assert.Equal(t, 1, sw, "Valkey increment must persist despite PG write-through failure (no rollback)")
}

// assertErr is a trivial error used to force the write-through failure branch.
type assertErr struct{}

func (assertErr) Error() string { return "forced write-through failure" }

// TestTryConsumeQuota_ReadAfterWriteConsistency proves design §6/§8: the read
// path (QuotaToday) reports the SAME post-increment count the gate enforced,
// because both use the same Valkey keys. A swipe followed by QuotaToday must
// show the incremented value.
func TestTryConsumeQuota_ReadAfterWriteConsistency(t *testing.T) {
	fc := cachetest.NewFakeCache()
	repo := &countingSubRepo{} // free user, PG starts at 0
	svc := NewService(repo, quotaCfg(5, 2), slog.Default(), fc)

	ctx := context.Background()
	userID := uuid.New()

	allowed, _, err := svc.TryConsumeQuota(ctx, userID, false)
	require.NoError(t, err)
	require.True(t, allowed)

	today, err := svc.QuotaToday(ctx, userID)
	require.NoError(t, err)
	assert.Equal(t, 1, today.SwipesUsed, "QuotaToday must reflect the gate's post-increment count from the same Valkey key")
	assert.Equal(t, 5, today.SwipesLimit)
	assert.False(t, today.IsPremium)
}

// TestTryConsumeQuota_WarmPath_NoPGRead proves that when both Valkey counter keys are
// already present, TryConsumeQuota skips GetQuota entirely (zero PG reads). This is
// the Phase 3 warm-path optimisation: a single Valkey EXISTS replaces a Postgres read.
func TestTryConsumeQuota_WarmPath_NoPGRead(t *testing.T) {
	fc := cachetest.NewFakeCache()
	repo := &countingSubRepo{} // free user; GetQuota returns DailyQuota{} if called

	userID := uuid.New()
	now := time.Now()
	day := utcDay(now)
	keys := quotaKeys(userID, day)

	// Pre-seed the FakeCache so CountersExist returns (true, true, nil).
	// SeedCounters NX-seeds both keys; TryConsume will then find them warm.
	err := fc.SeedCounters(context.Background(), keys, 1, 0, nextUTCMidnight(now))
	require.NoError(t, err)

	svc := NewService(repo, quotaCfg(5, 2), slog.Default(), fc)

	allowed, snap, err := svc.TryConsumeQuota(context.Background(), userID, false)

	require.NoError(t, err)
	assert.True(t, allowed, "warm path: swipe must be allowed (1 used, limit=5)")
	assert.Equal(t, 2, snap.SwipesUsed, "warm path: snapshot reflects post-increment count (seeded at 1, incremented to 2)")
	assert.Equal(t, 0, repo.getQuotaCalls, "warm path: PG GetQuota must NOT be called when cache keys are present")
}

// TestTryConsumeQuota_PartialSeed_TreatedAsCold ensures that when only one of the
// two counter keys is present (e.g. after an uneven eviction or a mid-seed race),
// CountersExist returns bothPresent=false and the service falls through to the cold
// path: GetQuota is called and SeedCounters re-seeds the missing key via NX.
// This is the unit-level regression for design §5 "TestExistsGate_BothMustExist".
func TestTryConsumeQuota_PartialSeed_TreatedAsCold(t *testing.T) {
	fc := cachetest.NewFakeCache()
	repo := &countingSubRepo{
		getQuotaResult: &DailyQuota{SwipesUsed: 1, SuperlikesUsed: 0},
	}

	userID := uuid.New()
	now := time.Now()
	day := utcDay(now)
	keys := quotaKeys(userID, day)

	// Inject only the swipes key — superlikes key is absent.
	// CountersExist must return (false, true, nil) → cold path → GetQuota runs.
	fc.SetCounter(keys.Swipes, 1)

	svc := NewService(repo, quotaCfg(5, 2), slog.Default(), fc)

	allowed, snap, err := svc.TryConsumeQuota(context.Background(), userID, false)

	require.NoError(t, err)
	assert.True(t, allowed, "partial-seed: swipe is allowed (seeded at 1, limit=5)")
	assert.Equal(t, 1, repo.getQuotaCalls, "partial-seed: PG GetQuota must be called (only one key present = cold)")
	// After SeedCounters NX and TryConsume, swipes counter is 2 (seeded at 1, incremented).
	assert.Equal(t, 2, snap.SwipesUsed, "partial-seed: snapshot reflects post-increment count")
}

// --- QuotaSnapshot tests -----------------------------------------------------

// TestQuotaSnapshot_ValkeyHit: GetCounters ok=true → snapshot from Valkey, no PG quota call.
func TestQuotaSnapshot_ValkeyHit(t *testing.T) {
	fc := cachetest.NewFakeCache()
	repo := &countingSubRepo{} // free user; GetQuota should NOT be called

	// Pre-seed the fake cache so GetCounters returns (3, 1, ok=true).
	userID := uuid.New()
	now := time.Now()
	day := utcDay(now)
	keys := quotaKeys(userID, day)
	_ = fc.SeedCounters(context.Background(), keys, 3, 1, nextUTCMidnight(now))

	svc := NewService(repo, quotaCfg(5, 2), slog.Default(), fc)

	snap, err := svc.QuotaSnapshot(context.Background(), userID, now)
	require.NoError(t, err)
	assert.Equal(t, 3, snap.SwipesUsed)
	assert.Equal(t, 1, snap.SuperlikesUsed)
	assert.False(t, snap.IsPremium)
	assert.Equal(t, 0, repo.getQuotaCalls, "PG GetQuota must not be called on Valkey hit")
}

// TestQuotaSnapshot_ValkeyColdFallback: GetCounters ok=false (ErrCache) →
// snapshot falls back to PG.
func TestQuotaSnapshot_ValkeyColdFallback(t *testing.T) {
	repo := &countingSubRepo{
		getQuotaResult: &DailyQuota{SwipesUsed: 2, SuperlikesUsed: 0},
	}
	svc := NewService(repo, quotaCfg(5, 2), slog.Default(), &cachetest.ErrCache{})

	snap, err := svc.QuotaSnapshot(context.Background(), uuid.New(), time.Now())
	require.NoError(t, err)
	assert.Equal(t, 2, snap.SwipesUsed)
	assert.False(t, snap.IsPremium)
	assert.Equal(t, 1, repo.getQuotaCalls, "PG GetQuota must be called on cache miss")
}
