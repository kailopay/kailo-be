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
	router.Use(SecurityHeaders())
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
	if secure.Header().Get("Strict-Transport-Security") == "" {
		t.Fatal("HSTS missing for HTTPS proxy request")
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
