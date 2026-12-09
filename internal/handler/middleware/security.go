package middleware

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// SecurityHeaders sets conservative response headers and HSTS when the request
// reached the API over TLS (directly or through a trusted proxy).
func SecurityHeaders() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("X-Frame-Options", "DENY")
		c.Header("Referrer-Policy", "no-referrer")
		if c.Request.TLS != nil || strings.EqualFold(strings.TrimSpace(c.GetHeader("X-Forwarded-Proto")), "https") {
			c.Header("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		c.Next()
	}
}

// RequireFetchMetadata rejects cross-site unsafe requests when the browser
// supplies Sec-Fetch-Site. API clients that do not send the header keep working;
// cookie-authenticated browser requests are additionally checked by the order
// principal middleware.
func RequireFetchMetadata() gin.HandlerFunc {
	return func(c *gin.Context) {
		switch c.Request.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			c.Next()
			return
		}
		site := strings.ToLower(strings.TrimSpace(c.GetHeader("Sec-Fetch-Site")))
		switch site {
		case "", "same-origin", "same-site", "none":
			c.Next()
		default:
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "cross-site request rejected"})
		}
	}
}
