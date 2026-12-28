package middleware

import (
	"net"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// SecurityHeaders sets conservative response headers and HSTS when the request
// reached the API over TLS, or when a trusted proxy forwarded HTTPS.
func SecurityHeaders(trustedProxies []string) gin.HandlerFunc {
	trusted := parseTrustedProxyNets(trustedProxies)
	return func(c *gin.Context) {
		c.Header("X-Content-Type-Options", "nosniff")
		c.Header("X-Frame-Options", "DENY")
		c.Header("Referrer-Policy", "no-referrer")
		if requestIsHTTPS(c.Request, trusted) {
			c.Header("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		c.Next()
	}
}

func requestIsHTTPS(request *http.Request, trusted []*net.IPNet) bool {
	if request.TLS != nil {
		return true
	}
	if !remoteAddrTrusted(request.RemoteAddr, trusted) {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(request.Header.Get("X-Forwarded-Proto")), "https")
}

func parseTrustedProxyNets(proxies []string) []*net.IPNet {
	nets := make([]*net.IPNet, 0, len(proxies))
	for _, proxy := range proxies {
		proxy = strings.TrimSpace(proxy)
		if proxy == "" {
			continue
		}
		if ip := net.ParseIP(proxy); ip != nil {
			bits := 32
			if ip.To4() == nil {
				bits = 128
			}
			nets = append(nets, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
			continue
		}
		_, network, err := net.ParseCIDR(proxy)
		if err == nil {
			nets = append(nets, network)
		}
	}
	return nets
}

func remoteAddrTrusted(remoteAddr string, trusted []*net.IPNet) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	for _, network := range trusted {
		if network.Contains(ip) {
			return true
		}
	}
	return false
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
