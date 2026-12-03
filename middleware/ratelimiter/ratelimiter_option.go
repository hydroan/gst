package ratelimiter

import "github.com/gin-gonic/gin"

// Option configures the limiter RateLimiter builds.
type Option func(*config)

// config describes what the options of one RateLimiter call set.
type config struct {
	keyFunc  func(*gin.Context) string
	skipFunc func(*gin.Context) bool
	// redisName is the name given to WithRedis; nil when the option is not
	// among those of the call.
	redisName *string
}

// newConfig applies opts over the default limiter: keyed by client IP,
// skipping nothing, its buckets kept in the process. A nil option is
// ignored.
func newConfig(opts []Option) *config {
	conf := new(config)
	for _, opt := range opts {
		if opt != nil {
			opt(conf)
		}
	}
	return conf
}

// WithKeyFunc sets how a request maps to the key whose bucket it spends. Keys
// only need to be unique within one limiter. A nil keyFunc is ignored and the
// default, the client IP, stays in force.
//
// The default holds a client by the network it sends from: an IPv6 client by
// its /64 prefix, which it is typically handed whole and may send from any
// address of, and an IPv4 client by its address. A key function is taken at
// its word, an address it returns included.
//
// Common keys:
//
//	c.ClientIP()                                             per client address
//	c.GetString(requestctx.KeyUserID)                        per authenticated user
//	c.FullPath()                                             per route
//	c.GetHeader("X-API-Key")                                 per API key
//	c.FullPath() + ":" + c.GetString(requestctx.KeyUserID)   per user per route
//
// A key read from the authenticated caller is there only once the
// authentication middleware has run: a limiter keyed by it is mounted with
// middleware.RegisterAuth after that middleware, since before it every request
// reads the empty string and all of them spend one bucket.
func WithKeyFunc(keyFunc func(c *gin.Context) string) Option {
	return func(conf *config) {
		if conf == nil || keyFunc == nil {
			return
		}
		conf.keyFunc = keyFunc
	}
}

// WithSkipFunc sets a function that determines whether to skip rate limiting
// for a request. Returns true to bypass rate limiting (e.g. health check
// endpoints, internal IPs). A nil skipFunc is ignored.
func WithSkipFunc(skipFunc func(c *gin.Context) bool) Option {
	return func(conf *config) {
		if conf == nil || skipFunc == nil {
			return
		}
		conf.skipFunc = skipFunc
	}
}

// WithRedis keeps the buckets of the limiter in Redis, under name, for the
// replicas of a deployment to spend together: a key is held to one bucket
// across all of them, where it otherwise has one in each. The limiter goes
// through the Redis client of the process and keeps a bucket at
// "<namespace>:ratelimit:<name>:<key>". The replicas find one another's
// buckets by the name, so it is written out, the same in every replica.
//
// RateLimiter panics when name is empty, holds a colon, or is already the
// name of another limiter of the process, one of the gRPC interceptor
// included; and a process whose configuration leaves Redis disabled refuses
// to start.
//
// Every request then costs one round trip to Redis, which has to be version
// 7 or newer. When Redis does not decide a request within 250 milliseconds,
// answering late or with an error, the limiter decides from buckets of its
// own process, every replica limiting on its own, and goes back to Redis
// once Redis can decide requests again; the requests decided in between are
// counted in gst_ratelimit_fallback_total.
func WithRedis(name string) Option {
	return func(conf *config) {
		if conf == nil {
			return
		}
		conf.redisName = &name
	}
}
