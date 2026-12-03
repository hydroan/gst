// Package ratelimiter is a gin middleware limiting the rate of requests per
// key: a request over the limit is refused with 429 and told when to come
// back. The buckets are kept in the process or, with WithRedis, in Redis for
// the replicas of a deployment to share.
package ratelimiter

import (
	"math"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/requestctx"
	"github.com/hydroan/gst/internal/response"
	"github.com/hydroan/gst/internal/transport/inflight"
	"github.com/hydroan/gst/internal/transport/ratelimit"
)

// The headers a response of a limited route carries: X-RateLimit-Limit, the
// capacity of the bucket, and X-RateLimit-Remaining, the tokens it has left,
// on every response, and on a refusal Retry-After, the seconds until the
// bucket holds a token again. The names are spelt the way net/http writes a
// header name, which is how they leave the server.
const (
	headerLimit      = "X-Ratelimit-Limit"
	headerRemaining  = "X-Ratelimit-Remaining"
	headerRetryAfter = "Retry-After"
)

// errTooManyRequests is the refusal of a request over the limit, built once:
// a limiter refuses the most under the heaviest traffic, and a refusal that
// built its error would capture a stack for each.
var errTooManyRequests = gst.NewError(http.StatusTooManyRequests, ratelimit.TooManyRequestsMsg)

// Bucket sizes the token bucket every key gets: it holds up to Capacity
// tokens, each request spends one, and one token comes back every
// RefillEvery. A key can therefore burst Capacity requests at once and then
// keep up one request per RefillEvery.
type Bucket = ratelimit.Bucket

// RateLimiter returns a gin middleware that holds the requests of every key
// to a bucket sized by bucket, the client IP being the key unless WithKeyFunc
// names another. A request over the limit is refused with 429 and a
// Retry-After header naming the seconds until the bucket holds a token again;
// every response of a limited route says where its key stands, the capacity
// of the bucket in X-RateLimit-Limit and the tokens left in
// X-RateLimit-Remaining.
//
// Every call builds a limiter with buckets of its own, so two limiters never
// share a bucket even when their key functions return the same key. The
// buckets live in the process, where every replica of a deployment limits on
// its own and the replicas behind one balancer together let through as many
// times the limit as there are replicas, unless WithRedis keeps them in
// Redis for the replicas to share.
//
// It panics when the capacity or the refill interval of bucket is not
// positive, when an empty bucket would take more than a century to refill,
// or when the name given to WithRedis is one it refuses, so a limit that
// cannot be honored fails where it is written instead of quietly limiting
// nothing.
//
// Example, from an init function (see middleware.Register): a limiter that lets
// each client IP burst 20 requests and then keep up ten a second, leaving GET
// requests alone:
//
//	middleware.Register(ratelimiter.RateLimiter(
//		ratelimiter.Bucket{Capacity: 20, RefillEvery: 100 * time.Millisecond},
//		ratelimiter.WithSkipFunc(func(c *gin.Context) bool {
//			return c.Request.Method == http.MethodGet
//		}),
//	))
func RateLimiter(bucket Bucket, opts ...Option) gin.HandlerFunc {
	conf := newConfig(opts)
	keyFunc := conf.keyFunc
	if keyFunc == nil {
		keyFunc = requestctx.GinClientIP
	}
	limiter := ratelimit.New(inflight.TransportHTTP, bucket, conf.keyFunc == nil, conf.redisName)
	limit := strconv.Itoa(bucket.Capacity)

	return func(c *gin.Context) {
		if conf.skipFunc != nil && conf.skipFunc(c) {
			return
		}

		remaining, retryAfter, err := limiter.Take(c.Request.Context(), keyFunc(c))
		if err != nil {
			response.Abort(c, err)
			return
		}
		c.Header(headerLimit, limit)
		c.Header(headerRemaining, strconv.Itoa(remaining))
		if retryAfter > 0 {
			// Retry-After counts whole seconds: the wait rounds up, so that a
			// client coming back when told finds a token.
			c.Header(headerRetryAfter, strconv.Itoa(int(math.Ceil(retryAfter.Seconds()))))
			response.Abort(c, errTooManyRequests)
			return
		}
	}
}
