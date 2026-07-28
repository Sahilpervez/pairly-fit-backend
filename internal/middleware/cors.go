package middleware

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// CORS returns a CORS middleware restricted to allowedOrigins.
//
// GAPS #9: this used to send `Access-Control-Allow-Origin: *` on every
// response while also allowing the Authorization header, so any browser-based
// consumer (admin panel, Swagger behind a public tunnel) had zero origin
// protection. Bearer-token auth limits the practical CSRF exposure — that is
// why it was medium and not high — but a wildcard is not a policy.
//
// Behavior:
//   - allowedOrigins containing "*" (the development default) keeps the old
//     wildcard, and no Vary header is needed because the answer is constant.
//   - otherwise the request's Origin is echoed back only on an exact match; a
//     non-matching (or absent) Origin gets no Allow-Origin header at all, which
//     is what makes the browser block the response. Preflights still terminate
//     with 204 so a rejected origin fails at the CORS check rather than looking
//     like a routing error.
func CORS(allowedOrigins []string) gin.HandlerFunc {
	wildcard := false
	allowed := make(map[string]struct{}, len(allowedOrigins))
	for _, o := range allowedOrigins {
		o = strings.TrimSpace(o)
		if o == "" {
			continue
		}
		if o == "*" {
			wildcard = true
			continue
		}
		allowed[o] = struct{}{}
	}
	// An all-blank list is a misconfiguration, not a request to block every
	// browser; fall back to the previous behavior rather than silently
	// breaking every web consumer.
	if !wildcard && len(allowed) == 0 {
		wildcard = true
	}

	return func(c *gin.Context) {
		origin := c.GetHeader("Origin")

		switch {
		case wildcard:
			c.Header("Access-Control-Allow-Origin", "*")
		case origin != "":
			if _, ok := allowed[origin]; ok {
				c.Header("Access-Control-Allow-Origin", origin)
				// The response varies by Origin — caches must not hand one
				// origin's response to another.
				c.Header("Vary", "Origin")
			}
		}

		c.Header("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		c.Header("Access-Control-Allow-Headers", "Origin, Content-Type, Authorization, X-Request-ID")
		c.Header("Access-Control-Expose-Headers", "X-Request-ID")

		if c.Request.Method == http.MethodOptions {
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}
