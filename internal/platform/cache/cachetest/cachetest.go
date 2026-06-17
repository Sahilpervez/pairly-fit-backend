// Package cachetest provides in-process test doubles for the cache.Cache
// interface. Import this package from *_test.go files only — it is never
// imported by production code, so it does not ship in the final binary.
package cachetest

import (
	"context"
	"encoding/json"
	"sync"
	"time"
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
}

// NewFakeCache returns an initialised *FakeCache.
func NewFakeCache() *FakeCache {
	return &FakeCache{
		store: map[string][]byte{},
		Dels:  []string{},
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

// Incr is a stub that returns (0, nil).
func (f *FakeCache) Incr(_ context.Context, _ string, _ time.Duration) (int64, error) {
	return 0, nil
}

// ---- ErrCache -----------------------------------------------------------

// ErrCache is an always-failing cache implementation that still honours the
// fail-open contract: GetJSON returns (false, nil), SetJSON and Del return
// nil. Use it in tests to prove that a cache error never propagates to the
// caller.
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

func (e *ErrCache) Incr(_ context.Context, _ string, _ time.Duration) (int64, error) {
	return 0, nil
}
