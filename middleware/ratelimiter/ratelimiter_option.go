package ratelimiter

import "github.com/gin-gonic/gin"

// Option configures the limiter RateLimiter builds.
type Option func(*config)

// config describes what the options of one RateLimiter call set.
type config struct {
	keyFunc  func(*gin.Context) string
	skipFunc func(*gin.Context) bool
}

// newConfig applies opts over the default limiter: keyed by client IP,
// skipping nothing. A nil option is ignored.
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
