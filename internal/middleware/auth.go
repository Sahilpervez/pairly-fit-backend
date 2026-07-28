package middleware

import (
	"context"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/pairly/fit-backend/internal/domain"
	"github.com/pairly/fit-backend/internal/platform/httpx"
)

const (
	UserIDKey         = "userID"
	UserRoleKey       = "userRole"
	GenderVerifiedKey = "genderVerified"
	PremiumTierKey    = "premiumTier"
)

type TokenVerifier interface {
	VerifyToken(token string) (userID string, role domain.Role, genderVerified bool, tier string, err error)
}

// AccountChecker is the consumer-local interface for the A2 revocation check.
// Satisfied structurally by *authstatus.Checker — see
// docs/phase9-design.md §9.A/A2 and internal/platform/authstatus's package
// doc comment for why this deliberately inverts CLAUDE.md rule #3.
type AccountChecker interface {
	IsActive(ctx context.Context, userID uuid.UUID) (bool, error)
}

// RequireAuth verifies the bearer JWT and, when checker is non-nil, the
// account's live revocation status (A2). Passing checker=nil preserves the
// pre-A2 behavior exactly (defensive default; the sole production call site
// in cmd/api/main.go always passes a real *authstatus.Checker).
func RequireAuth(verifier TokenVerifier, checker AccountChecker) gin.HandlerFunc {
	return func(c *gin.Context) {
		header := c.GetHeader("Authorization")
		if header == "" || !strings.HasPrefix(header, "Bearer ") {
			httpx.Unauthorized(c, "missing or invalid authorization header")
			c.Abort()
			return
		}
		token := strings.TrimPrefix(header, "Bearer ")
		userID, role, gv, tier, err := verifier.VerifyToken(token)
		if err != nil {
			httpx.Unauthorized(c, "invalid or expired token")
			c.Abort()
			return
		}

		if checker != nil {
			uid, perr := uuid.Parse(userID)
			if perr != nil {
				httpx.Unauthorized(c, "invalid or expired token")
				c.Abort()
				return
			}
			active, aerr := checker.IsActive(c.Request.Context(), uid)
			if aerr != nil {
				// Postgres unreachable — 503, NOT 401. A 401 here trips the
				// mobile app's global sign-out handler on a mere DB blip.
				// See docs/phase9-design.md §9.A/A2 handoff constraint #2.
				httpx.ServiceUnavailable(c, "unable to verify account status")
				c.Abort()
				return
			}
			if !active {
				httpx.UnauthorizedCoded(c, "account_deleted", "account is deleted or banned")
				c.Abort()
				return
			}
		}

		c.Set(UserIDKey, userID)
		c.Set(UserRoleKey, role)
		c.Set(GenderVerifiedKey, gv)
		c.Set(PremiumTierKey, tier)
		c.Next()
	}
}

func RequireRole(roles ...domain.Role) gin.HandlerFunc {
	allowed := make(map[domain.Role]struct{}, len(roles))
	for _, r := range roles {
		allowed[r] = struct{}{}
	}
	return func(c *gin.Context) {
		role, _ := c.Get(UserRoleKey)
		r, ok := role.(domain.Role)
		if !ok {
			httpx.Unauthorized(c, "missing authentication")
			c.Abort()
			return
		}
		if _, ok := allowed[r]; !ok {
			httpx.Forbidden(c, "insufficient permissions")
			c.Abort()
			return
		}
		c.Next()
	}
}
