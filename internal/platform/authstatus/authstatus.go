// Package authstatus provides a Valkey-cached, Postgres-fallback check for
// whether a user account may authenticate (not deleted, not banned).
//
// THIS PACKAGE IS THE ONE DELIBERATE INVERSION OF CLAUDE.md RULE #3
// (fail-open cache) IN THIS CODEBASE. Rule #3 exists so a Valkey outage
// cannot produce a 5xx on a *content* read. A revocation check is not a
// content read: failing open here means a deleted or banned account keeps
// authenticating, which is exactly the bug this package exists to fix. So
// Checker.IsActive falls through to Postgres on a cache miss OR a cache
// error, and only a genuine Postgres error is surfaced to the caller.
//
// Do NOT "fix" this back to fail-open. If you are here because a Valkey
// outage caused a latency spike in middleware.RequireAuth, the correct
// response is to raise activeTTL below or add a short-lived in-process LRU —
// never to skip this check. See docs/phase9-design.md §9.A/A2 and
// docs/phase9-a-spec.md §2 for the full rationale.
package authstatus

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/pairly/fit-backend/internal/platform/cache"
)

const (
	// activeTTL bounds staleness if an Invalidate call is lost — short enough
	// that the worst case is well under a support-response time.
	activeTTL = 5 * time.Minute
	// inactiveTTL exceeds the hardcoded 15m access-token TTL (GAPS #4), so a
	// revoked token is dead from cache for its entire remaining life — no
	// repeated PG hits from a replay loop.
	inactiveTTL = 20 * time.Minute
)

// Key returns the cache key for a user's auth-status entry.
func Key(userID uuid.UUID) string {
	return "pf:auth:status:" + userID.String() + ":v1"
}

// Status is the cached auth-status value.
type Status struct {
	Active bool `json:"active"`
}

// Lookup resolves a user's live active status from Postgres. A func, not an
// interface: there is exactly one implementation, and no domain package owns
// "is this user allowed to authenticate" today. main.go wires this closing
// over *gorm.DB. Implementations should use:
//
//	SELECT EXISTS(SELECT 1 FROM users WHERE id = ? AND deleted_at IS NULL AND is_banned = false)
//
// (EXISTS, not a bare boolean expression, so a nonexistent/forged userID
// deterministically yields false rather than a zero-row scan ambiguity.)
type Lookup func(ctx context.Context, userID uuid.UUID) (bool, error)

// Checker resolves and caches account-revocation status. Structurally
// satisfies middleware.AccountChecker (IsActive) and both
// user.AuthStatusInvalidator / admin.AuthStatusInvalidator (Invalidate) — no
// adapter struct needed; main.go passes one *Checker to all three call sites.
type Checker struct {
	cache  cache.Cache
	lookup Lookup
	log    *slog.Logger
}

// NewChecker constructs a Checker.
func NewChecker(c cache.Cache, lookup Lookup, log *slog.Logger) *Checker {
	return &Checker{cache: c, lookup: lookup, log: log}
}

// IsActive reports whether userID may authenticate. active=false means the
// account is deleted or banned — callers must map this to 401, not 5xx.
// A non-nil error means Postgres was unreachable — callers MUST map this to
// 503, never to "inactive"; collapsing a DB outage into "account deleted"
// would sign every user out during a database blip.
func (c *Checker) IsActive(ctx context.Context, userID uuid.UUID) (bool, error) {
	key := Key(userID)
	var cached Status
	if found, _ := c.cache.GetJSON(ctx, key, &cached); found {
		return cached.Active, nil
	}

	// Cache miss OR cache error (GetJSON's contract collapses both into
	// found=false) — fall through to Postgres. This is the fail-closed half
	// of the design; see the package doc comment.
	active, err := c.lookup(ctx, userID)
	if err != nil {
		c.log.WarnContext(ctx, "authstatus: postgres lookup failed",
			slog.String("user_id", userID.String()), slog.Any("err", err))
		return false, err
	}

	ttl := activeTTL
	if !active {
		ttl = inactiveTTL
	}
	_ = c.cache.SetJSON(ctx, key, Status{Active: active}, ttl)
	return active, nil
}

// Invalidate deletes the cached auth-status entry so the next IsActive call
// re-derives from Postgres. Callers must invoke this AFTER their owning
// transaction commits, not before — invalidating pre-commit risks a
// concurrent IsActive re-caching a stale "active" value if the transaction
// later rolls back.
func (c *Checker) Invalidate(ctx context.Context, userID uuid.UUID) error {
	return c.cache.Del(ctx, Key(userID))
}
