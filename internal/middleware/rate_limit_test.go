package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/pairly/fit-backend/internal/platform/cache/cachetest"
	"github.com/stretchr/testify/assert"
)

func init() {
	gin.SetMode(gin.TestMode)
}

func buildMiddlewareEngine(mw gin.HandlerFunc) *gin.Engine {
	r := gin.New()
	r.GET("/test", mw, func(c *gin.Context) {
		c.Status(http.StatusOK)
	})
	return r
}

func doRequest(engine *gin.Engine, ip string) int {
	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	req.Header.Set("X-Forwarded-For", ip)
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	return w.Code
}

func TestAuthRateLimit_AllowUnderLimit(t *testing.T) {
	fc := cachetest.NewFakeCache()
	mw := AuthRateLimit(fc, 3, time.Minute)
	engine := buildMiddlewareEngine(mw)

	for i := 0; i < 3; i++ {
		code := doRequest(engine, "1.2.3.4")
		assert.Equal(t, http.StatusOK, code, "request %d should be allowed", i+1)
	}
}

func TestAuthRateLimit_DenyOverLimit(t *testing.T) {
	fc := cachetest.NewFakeCache()
	mw := AuthRateLimit(fc, 3, time.Minute)
	engine := buildMiddlewareEngine(mw)

	for i := 0; i < 3; i++ {
		doRequest(engine, "1.2.3.4")
	}
	code := doRequest(engine, "1.2.3.4")
	assert.Equal(t, http.StatusTooManyRequests, code, "4th request should be denied")
}

func TestAuthRateLimit_FailOpen_ErrCache(t *testing.T) {
	ec := &cachetest.ErrCache{}
	// ErrCache returns ok=false → falls to in-memory limiter with limit=2.
	mw := AuthRateLimit(ec, 2, time.Minute)
	engine := buildMiddlewareEngine(mw)

	code1 := doRequest(engine, "10.0.0.1")
	assert.Equal(t, http.StatusOK, code1, "first request should be allowed via in-memory")

	code2 := doRequest(engine, "10.0.0.1")
	assert.Equal(t, http.StatusOK, code2, "second request should be allowed via in-memory")

	code3 := doRequest(engine, "10.0.0.1")
	assert.Equal(t, http.StatusTooManyRequests, code3, "third request should be denied by in-memory limiter")
}

func TestAuthRateLimit_ValkeyDeny_SkipsInMemory(t *testing.T) {
	// FakeCache with limit=0 means count=1 > 0 → (false, true, nil) on first call.
	// ok=true and allowed=false → in-memory is NOT consulted.
	fc := cachetest.NewFakeCache()
	mw := AuthRateLimit(fc, 0, time.Minute)
	engine := buildMiddlewareEngine(mw)

	code := doRequest(engine, "2.2.2.2")
	assert.Equal(t, http.StatusTooManyRequests, code, "Valkey deny (ok=true) must be returned without consulting in-memory")
}
