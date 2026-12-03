package middleware

import (
	"time"

	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/middleware/ratelimiter"
)

// headerCaller is the header naming the caller a request is counted against,
// by its API key.
const headerCaller = "X-Api-Key"

// apiKeyQuota holds the requests carrying an API key to four in a row and
// one more every fifteen seconds after that, per key and across the whole
// deployment: WithRedis keeps the buckets in Redis, so the replicas spend
// one bucket per key between them, where each would otherwise hand the key a
// bucket of its own. A request carrying no key is left alone.
var apiKeyQuota = ratelimiter.RateLimiter(
	ratelimiter.Bucket{Capacity: 4, RefillEvery: 15 * time.Second},
	ratelimiter.WithRedis("api_key_http"),
	ratelimiter.WithKeyFunc(func(c *gin.Context) string { return c.GetHeader(headerCaller) }),
	ratelimiter.WithSkipFunc(func(c *gin.Context) bool { return c.GetHeader(headerCaller) == "" }),
)
