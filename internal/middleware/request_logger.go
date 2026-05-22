package middleware

import (
	"log/slog"
	"time"

	"github.com/gin-gonic/gin"
)

// SlogRequestLogger emits one structured log line per request after the
// handler chain returns. It replaces gin.Logger() so requests are not
// logged twice to stdout. Register it AFTER RequestID() so the request_id
// is populated in the context.
func SlogRequestLogger(log *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		reqID, _ := c.Get(RequestIDKey)
		log.Info("http_request",
			"method", c.Request.Method,
			"path", c.Request.URL.Path,
			"status", c.Writer.Status(),
			"duration_ms", time.Since(start).Milliseconds(),
			"request_id", reqID,
			"client_ip", c.ClientIP(),
		)
	}
}
