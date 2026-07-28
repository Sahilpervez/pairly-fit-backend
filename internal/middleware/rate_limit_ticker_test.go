package middleware

import (
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// TestRateLimiter_StopEndsCleanupGoroutine pins GAPS #14: the cleanup loop used
// to be `for range time.Tick(...)`, whose ticker is unreachable and whose
// goroutine can never exit — every constructed limiter leaked one forever.
func TestRateLimiter_StopEndsCleanupGoroutine(t *testing.T) {
	before := runtime.NumGoroutine()

	limiters := make([]*rateLimiter, 0, 50)
	for range 50 {
		limiters = append(limiters, newRateLimiter(10, time.Minute))
	}
	assert.Greater(t, runtime.NumGoroutine(), before, "each limiter runs a cleanup goroutine")

	for _, rl := range limiters {
		rl.Stop()
		rl.Stop() // idempotent: must not panic on a double close
	}

	// Give the cleanup goroutines a moment to observe the stop signal.
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	assert.LessOrEqual(t, runtime.NumGoroutine(), before, "stopped limiters must not leave goroutines behind")
}

func TestRateLimiter_AllowStillEnforcesLimitAfterRefactor(t *testing.T) {
	rl := newRateLimiter(2, time.Minute)
	defer rl.Stop()

	assert.True(t, rl.allow("1.2.3.4"))
	assert.True(t, rl.allow("1.2.3.4"))
	assert.False(t, rl.allow("1.2.3.4"), "third request in the window is over the limit")
	assert.True(t, rl.allow("5.6.7.8"), "limits are per-IP")
}
