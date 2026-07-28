package middleware

import (
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/pairly/fit-backend/internal/platform/cache"
)

type visitor struct {
	count    int
	windowAt time.Time
}

type rateLimiter struct {
	mu       sync.Mutex
	visitors map[string]*visitor
	limit    int
	window   time.Duration
	stop     chan struct{}
	stopOnce sync.Once
}

func newRateLimiter(limit int, window time.Duration) *rateLimiter {
	rl := &rateLimiter{
		visitors: make(map[string]*visitor),
		limit:    limit,
		window:   window,
		stop:     make(chan struct{}),
	}
	go rl.cleanup()
	return rl
}

// Stop terminates the cleanup goroutine and releases its ticker. Safe to call
// more than once.
//
// The production limiter is a process-lifetime singleton and never stops, but
// the old `for range time.Tick(...)` loop could not be stopped at all: the
// ticker was unreachable and the goroutine ran forever, so a test constructing
// many limiters leaked one of each per construction (GAPS #14).
func (rl *rateLimiter) Stop() {
	rl.stopOnce.Do(func() { close(rl.stop) })
}

func (rl *rateLimiter) allow(ip string) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	v, ok := rl.visitors[ip]
	if !ok || time.Since(v.windowAt) > rl.window {
		rl.visitors[ip] = &visitor{count: 1, windowAt: time.Now()}
		return true
	}
	if v.count >= rl.limit {
		return false
	}
	v.count++
	return true
}

func (rl *rateLimiter) cleanup() {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-rl.stop:
			return
		case <-ticker.C:
			rl.mu.Lock()
			for ip, v := range rl.visitors {
				if time.Since(v.windowAt) > rl.window {
					delete(rl.visitors, ip)
				}
			}
			rl.mu.Unlock()
		}
	}
}

// AuthRateLimit returns a Gin middleware enforcing per-IP rate limiting.
// c: used for distributed enforcement via Valkey; falls back to the in-memory
// limiter when Valkey returns ok=false (unreachable or NoopCache).
func AuthRateLimit(c cache.Cache, limit int, window time.Duration) gin.HandlerFunc {
	inMem := newRateLimiter(limit, window)
	return func(ctx *gin.Context) {
		ip := ctx.ClientIP()
		key := "pf:rl:auth:ip:" + ip
		allowed, ok, _ := c.RateLimitAllow(ctx.Request.Context(), key, limit, window)
		if !ok {
			// Valkey unavailable or NoopCache: fall back to per-instance in-memory limiter.
			allowed = inMem.allow(ip)
		}
		if !allowed {
			ctx.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{
				"error": gin.H{
					"code":    "rate_limited",
					"message": "too many requests, please try again later",
				},
			})
			return
		}
		ctx.Next()
	}
}
