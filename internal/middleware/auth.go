package middleware

import (
	"strings"

	"github.com/gin-gonic/gin"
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

func RequireAuth(verifier TokenVerifier) gin.HandlerFunc {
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
