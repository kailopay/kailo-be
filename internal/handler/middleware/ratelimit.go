package middleware

import (
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

// RateLimit applies an in-process token bucket per key. It is a first line of
// defence for a single instance; deployments with multiple replicas should also
// rate limit at the edge.
func RateLimit(limit int, window time.Duration, key func(*gin.Context) string) gin.HandlerFunc {
	if limit <= 0 || window <= 0 {
		return func(c *gin.Context) { c.Next() }
	}
	rate := float64(limit) / window.Seconds()
	limiter := &tokenBuckets{buckets: map[string]*tokenBucket{}, now: time.Now, rate: rate, burst: float64(limit)}
	return func(c *gin.Context) {
		if !limiter.allow(key(c)) {
			c.Header("Retry-After", strconv.Itoa(int(math.Ceil(1/rate))))
			c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"error": "rate limit exceeded"})
			return
		}
		c.Next()
	}
}

type tokenBucket struct {
	tokens float64
	last   time.Time
}

type tokenBuckets struct {
	mu      sync.Mutex
	buckets map[string]*tokenBucket
	now     func() time.Time
	rate    float64
	burst   float64
}

func (b *tokenBuckets) allow(key string) bool {
	now := b.now()
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.buckets) > 10_000 {
		for existing, bucket := range b.buckets {
			if now.Sub(bucket.last) > time.Minute {
				delete(b.buckets, existing)
			}
		}
	}
	bucket, ok := b.buckets[key]
	if !ok {
		bucket = &tokenBucket{tokens: b.burst, last: now}
		b.buckets[key] = bucket
	}
	bucket.tokens = math.Min(b.burst, bucket.tokens+now.Sub(bucket.last).Seconds()*b.rate)
	bucket.last = now
	if bucket.tokens < 1 {
		return false
	}
	bucket.tokens--
	return true
}
