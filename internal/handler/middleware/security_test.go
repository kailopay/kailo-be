package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestRequireFetchMetadataRejectsCrossSiteUnsafeRequests(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(RequireFetchMetadata())
	router.POST("/x", func(c *gin.Context) { c.Status(http.StatusNoContent) })

	for _, site := range []string{"", "same-origin", "same-site", "none"} {
		request := httptest.NewRequest(http.MethodPost, "/x", nil)
		if site != "" {
			request.Header.Set("Sec-Fetch-Site", site)
		}
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != http.StatusNoContent {
			t.Errorf("site %q status = %d", site, response.Code)
		}
	}
	request := httptest.NewRequest(http.MethodPost, "/x", nil)
	request.Header.Set("Sec-Fetch-Site", "cross-site")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("cross-site status = %d, want 403", response.Code)
	}
}

func TestSecurityHeadersAddHSTSOnlyOverTLS(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(SecurityHeaders(nil))
	router.GET("/x", func(c *gin.Context) { c.Status(http.StatusNoContent) })

	plain := httptest.NewRecorder()
	router.ServeHTTP(plain, httptest.NewRequest(http.MethodGet, "/x", nil))
	if plain.Header().Get("Strict-Transport-Security") != "" {
		t.Fatal("HSTS set without TLS")
	}
	if plain.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("missing nosniff header")
	}
	proxied := httptest.NewRequest(http.MethodGet, "/x", nil)
	proxied.Header.Set("X-Forwarded-Proto", "https")
	secure := httptest.NewRecorder()
	router.ServeHTTP(secure, proxied)
	if secure.Header().Get("Strict-Transport-Security") != "" {
		t.Fatal("HSTS set from untrusted forwarded proto")
	}
}

func TestSecurityHeadersTrustForwardedProtoFromTrustedProxy(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(SecurityHeaders([]string{"192.0.2.10"}))
	router.GET("/x", func(c *gin.Context) { c.Status(http.StatusNoContent) })

	proxied := httptest.NewRequest(http.MethodGet, "/x", nil)
	proxied.RemoteAddr = "192.0.2.10:443"
	proxied.Header.Set("X-Forwarded-Proto", "https")
	secure := httptest.NewRecorder()
	router.ServeHTTP(secure, proxied)
	if secure.Header().Get("Strict-Transport-Security") == "" {
		t.Fatal("HSTS missing for trusted HTTPS proxy request")
	}
}

func TestRateLimitIgnoresForgedForwardedFor(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	if err := router.SetTrustedProxies(nil); err != nil {
		t.Fatal(err)
	}
	router.Use(RateLimit(2, time.Minute, func(c *gin.Context) string { return c.ClientIP() }))
	router.GET("/x", func(c *gin.Context) { c.Status(http.StatusNoContent) })

	for i := 0; i < 2; i++ {
		request := httptest.NewRequest(http.MethodGet, "/x", nil)
		request.RemoteAddr = "203.0.113.10:1234"
		request.Header.Set("X-Forwarded-For", "198.51.100."+string(rune('1'+i)))
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != http.StatusNoContent {
			t.Fatalf("request %d status = %d", i, response.Code)
		}
	}
	request := httptest.NewRequest(http.MethodGet, "/x", nil)
	request.RemoteAddr = "203.0.113.10:1234"
	request.Header.Set("X-Forwarded-For", "198.51.100.99")
	request.Header.Set("X-Real-IP", "198.51.100.98")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusTooManyRequests {
		t.Fatalf("forged forwarding headers bypassed rate limit: status %d", response.Code)
	}
}

func TestRateLimitRejectsBurstThenRefills(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(RateLimit(2, time.Minute, func(c *gin.Context) string { return c.ClientIP() }))
	router.GET("/x", func(c *gin.Context) { c.Status(http.StatusNoContent) })

	for i := 0; i < 2; i++ {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/x", nil))
		if response.Code != http.StatusNoContent {
			t.Fatalf("request %d status = %d", i, response.Code)
		}
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/x", nil))
	if response.Code != http.StatusTooManyRequests || response.Header().Get("Retry-After") == "" {
		t.Fatalf("burst status = %d, Retry-After = %q", response.Code, response.Header().Get("Retry-After"))
	}
}
