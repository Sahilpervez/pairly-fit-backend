// Package cachetest provides in-process test doubles for the cache.Cache
// interface. Import this package from *_test.go files only — it is never
// imported by production code, so it does not ship in the final binary.
package cachetest

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pairly/fit-backend/internal/platform/cache"
)

// FakeCache is an in-memory implementation of cache.Cache backed by a
// map[string][]byte. It performs real JSON marshal/unmarshal so that tests
// exercise the same serialisation path as production. It is safe for
// concurrent use.
type FakeCache struct {
	mu    sync.Mutex
	store map[string][]byte

	// Sets counts the number of successful SetJSON calls.
	Sets int
	// Dels records every key passed to Del.
	Dels []string

	// TryCalls counts TryConsume invocations (for spy assertions).
	TryCalls int

	// counters maps QuotaKeys.Swipes / .Superlikes string → *int64.
	counters   map[string]*int64
	countersMu sync.Mutex

	// rlCounters maps a rate-limit key → current count (for RateLimitAllow).
	rlCounters map[string]int
	rlLimits   map[string]int
	rlMu       sync.Mutex

	// seenKeys tracks keys passed to SeenOnce (for cross-instance dedup tests).
	seenKeys map[string]struct{}
	seenMu   sync.Mutex
}

// NewFakeCache returns an initialised *FakeCache.
func NewFakeCache() *FakeCache {
	return &FakeCache{
		store:      map[string][]byte{},
		Dels:       []string{},
		counters:   map[string]*int64{},
		rlCounters: map[string]int{},
		rlLimits:   map[string]int{},
		seenKeys:   map[string]struct{}{},
	}
}

// GetJSON deserialises the stored value into dest.
// Returns (true, nil) on hit, (false, nil) on miss.
func (f *FakeCache) GetJSON(_ context.Context, key string, dest any) (bool, error) {
	f.mu.Lock()
	b, ok := f.store[key]
	f.mu.Unlock()
	if !ok {
		return false, nil
	}
	if err := json.Unmarshal(b, dest); err != nil {
		return false, nil
	}
	return true, nil
}

// SetJSON serialises v and stores it under key. The ttl parameter is ignored
// (no expiry in the fake).
func (f *FakeCache) SetJSON(_ context.Context, key string, v any, _ time.Duration) error {
	b, err := json.Marshal(v)
	if err != nil {
		return nil // mirror fail-open behaviour
	}
	f.mu.Lock()
	f.store[key] = b
	f.Sets++
	f.mu.Unlock()
	return nil
}

// Del removes each key and records them in Dels.
func (f *FakeCache) Del(_ context.Context, keys ...string) error {
	f.mu.Lock()
	for _, k := range keys {
		delete(f.store, k)
		f.Dels = append(f.Dels, k)
	}
	f.mu.Unlock()
	return nil
}

// TryConsume performs an in-memory atomic check-and-increment that mirrors
// the Valkey Lua script semantics. Every swipe increments the swipes counter;
// a superlike increments both. Returns ok=true always (fake is never "down").
func (f *FakeCache) TryConsume(_ context.Context, keys cache.QuotaKeys, limits cache.QuotaLimits, isSuperlike bool, _ time.Time) (cache.CounterResult, bool, error) {
	f.mu.Lock()
	f.TryCalls++
	f.mu.Unlock()

	f.countersMu.Lock()
	defer f.countersMu.Unlock()

	if _, ok := f.counters[keys.Swipes]; !ok {
		var z int64
		f.counters[keys.Swipes] = &z
	}
	if _, ok := f.counters[keys.Superlikes]; !ok {
		var z int64
		f.counters[keys.Superlikes] = &z
	}

	sw := atomic.LoadInt64(f.counters[keys.Swipes])
	sl := atomic.LoadInt64(f.counters[keys.Superlikes])

	if sw >= int64(limits.Swipes) {
		return cache.CounterResult{Allowed: false, SwipesUsed: int(sw), SuperlikesUsed: int(sl)}, true, nil
	}
	if isSuperlike && sl >= int64(limits.Superlikes) {
		return cache.CounterResult{Allowed: false, SwipesUsed: int(sw), SuperlikesUsed: int(sl)}, true, nil
	}

	atomic.AddInt64(f.counters[keys.Swipes], 1)
	sw++
	if isSuperlike {
		atomic.AddInt64(f.counters[keys.Superlikes], 1)
		sl++
	}
	return cache.CounterResult{Allowed: true, SwipesUsed: int(sw), SuperlikesUsed: int(sl)}, true, nil
}

// GetCounters returns the current counter values from the in-memory map.
// Returns ok=true always. Absent keys are reported as 0.
func (f *FakeCache) GetCounters(_ context.Context, keys cache.QuotaKeys) (int, int, bool, error) {
	f.countersMu.Lock()
	defer f.countersMu.Unlock()
	var sw, sl int64
	if p, ok := f.counters[keys.Swipes]; ok {
		sw = atomic.LoadInt64(p)
	}
	if p, ok := f.counters[keys.Superlikes]; ok {
		sl = atomic.LoadInt64(p)
	}
	return int(sw), int(sl), true, nil
}

// SeedCounters NX-seeds: only stores a key if it is not already present,
// mirroring the SET…NX semantics of the real implementation.
func (f *FakeCache) SeedCounters(_ context.Context, keys cache.QuotaKeys, swipes, superlikes int, _ time.Time) error {
	f.countersMu.Lock()
	defer f.countersMu.Unlock()
	if _, ok := f.counters[keys.Swipes]; !ok {
		v := int64(swipes)
		f.counters[keys.Swipes] = &v
	}
	if _, ok := f.counters[keys.Superlikes]; !ok {
		v := int64(superlikes)
		f.counters[keys.Superlikes] = &v
	}
	return nil
}

// CountersExist reports whether both quota counter keys are present in the in-memory map.
// Returns ok=true always (fake is never "down"). Callers must call SeedCounters (or allow
// TryConsume to auto-create) before CountersExist can return bothPresent=true.
func (f *FakeCache) CountersExist(_ context.Context, keys cache.QuotaKeys) (bool, bool, error) {
	f.countersMu.Lock()
	defer f.countersMu.Unlock()
	_, swOK := f.counters[keys.Swipes]
	_, slOK := f.counters[keys.Superlikes]
	return swOK && slOK, true, nil
}

// SetCounter directly plants a single counter key in the fake store. It is
// intended for tests that need to simulate partial-seed state (e.g. only the
// swipes key is present) without going through SeedCounters, which always
// seeds both keys together. Do not use in production code.
func (f *FakeCache) SetCounter(key string, value int64) {
	f.countersMu.Lock()
	defer f.countersMu.Unlock()
	v := value
	f.counters[key] = &v
}

// RLCounters returns a snapshot of the rate-limit counters map.
// Intended for test assertions only.
func (f *FakeCache) RLCounters() map[string]int {
	f.rlMu.Lock()
	defer f.rlMu.Unlock()
	snap := make(map[string]int, len(f.rlCounters))
	for k, v := range f.rlCounters {
		snap[k] = v
	}
	return snap
}

// RateLimitAllow performs an in-memory fixed-window rate-limit check.
// Returns ok=true always (fake is never "down").
// The window param is ignored (no TTL in the fake).
func (f *FakeCache) RateLimitAllow(_ context.Context, key string, limit int, _ time.Duration) (bool, bool, error) {
	f.rlMu.Lock()
	defer f.rlMu.Unlock()
	f.rlCounters[key]++
	f.rlLimits[key] = limit
	if f.rlCounters[key] > limit {
		return false, true, nil
	}
	return true, true, nil
}

// SeenOnce atomically records key as first-seen in the in-memory set.
// Returns ok=true always. TTL param is ignored.
func (f *FakeCache) SeenOnce(_ context.Context, key string, _ time.Duration) (bool, bool, error) {
	f.seenMu.Lock()
	defer f.seenMu.Unlock()
	if _, exists := f.seenKeys[key]; exists {
		return false, true, nil
	}
	f.seenKeys[key] = struct{}{}
	return true, true, nil
}

// ---- ErrCache -----------------------------------------------------------

// ErrCache is an always-failing cache implementation that still honours the
// fail-open contract: GetJSON returns (false, nil), SetJSON and Del return
// nil. The counter methods return ok=false to signal cache-down to callers.
// Use it in tests to prove that a cache error never propagates to the caller.
type ErrCache struct{}

func (e *ErrCache) GetJSON(_ context.Context, _ string, _ any) (bool, error) {
	return false, nil
}

func (e *ErrCache) SetJSON(_ context.Context, _ string, _ any, _ time.Duration) error {
	return nil
}

func (e *ErrCache) Del(_ context.Context, _ ...string) error {
	return nil
}

func (e *ErrCache) TryConsume(_ context.Context, _ cache.QuotaKeys, _ cache.QuotaLimits, _ bool, _ time.Time) (cache.CounterResult, bool, error) {
	return cache.CounterResult{}, false, nil // ok=false = fail-open signal
}

func (e *ErrCache) GetCounters(_ context.Context, _ cache.QuotaKeys) (int, int, bool, error) {
	return 0, 0, false, nil
}

func (e *ErrCache) SeedCounters(_ context.Context, _ cache.QuotaKeys, _, _ int, _ time.Time) error {
	return nil
}

func (e *ErrCache) CountersExist(_ context.Context, _ cache.QuotaKeys) (bool, bool, error) {
	return false, false, nil // ok=false = Valkey-down signal; routes to PG-gate fallback
}

func (e *ErrCache) RateLimitAllow(_ context.Context, _ string, _ int, _ time.Duration) (bool, bool, error) {
	return false, false, nil // ok=false = Valkey-down signal; caller falls to in-memory limiter
}

func (e *ErrCache) SeenOnce(_ context.Context, _ string, _ time.Duration) (bool, bool, error) {
	return false, false, nil // ok=false = Valkey-down signal; caller falls to in-memory MessageIDCache
}
