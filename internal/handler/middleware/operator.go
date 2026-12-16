package middleware

import (
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// RequireOperatorToken protects operator-only surfaces with a static bearer
// token. It is intentionally separate from customer API keys and SEP-10: an
// operator credential must never be accepted on wallet routes.
func RequireOperatorToken(token string) gin.HandlerFunc {
	expected := []byte(strings.TrimSpace(token))
	return func(c *gin.Context) {
		if len(expected) == 0 {
			c.AbortWithStatus(http.StatusNotFound)
			return
		}
		parts := strings.Fields(c.GetHeader("Authorization"))
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") ||
			subtle.ConstantTimeCompare([]byte(parts[1]), expected) != 1 {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "operator credentials required"})
			return
		}
		c.Next()
	}
}
