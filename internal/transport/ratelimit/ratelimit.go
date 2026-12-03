// Package ratelimit holds the rate limit a project puts on the requests of a
// key, a client address or whatever the project keys by: the one limiter the
// middleware of the HTTP listener and the interceptor of the gRPC server both
// take their decisions from, so that a key is held to the same bucket, by the
// same arithmetic, on either.
//
// A limiter gives every key a token bucket (see Bucket). It keeps the buckets
// in the process, where every replica of a deployment limits on its own and
// the replicas behind one balancer together let through as many times the
// limit as there are replicas; or, given a name to keep them under, in
// Redis, where the replicas spend one bucket per key between them.
package ratelimit

import (
	"context"
	"hash/maphash"
	"math"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/internal/cache/freelru"
	"github.com/hydroan/gst/internal/gst"
	"github.com/prometheus/client_golang/prometheus"
	"golang.org/x/time/rate"
)

// maxRefillTime bounds how long an empty bucket may take to refill. The refill
// time is also how long an idle bucket is kept, so the bound keeps that
// lifetime clear of overflow; a bucket that would take longer to refill is a
// configuration mistake rather than a limit anyone means.
const maxRefillTime = 100 * 365 * 24 * time.Hour

// addressPrefixBits is how much of an IPv6 address names the client a limit
// by address holds: the /64 a client is typically handed whole, any address
// of which it may send from.
const addressPrefixBits = 64

// keyLocks is how many locks a limiter spreads its keys over (see
// Limiter.locks).
const keyLocks = 64

// keyLockSeed seeds the hash a key picks its lock by.
var keyLockSeed = maphash.MakeSeed()

// keyLock is one of the locks of a limiter, padded to a cache line of its
// own, so that two keys holding neighboring locks do not wait on each other
// for the line.
type keyLock struct {
	sync.Mutex
	_ [56]byte
}

// Bucket sizes the token bucket every key of a limiter gets: it holds up to
// Capacity tokens, each request spends one, and one token comes back every
// RefillEvery. A key can therefore burst Capacity requests at once and then
// keep up one request per RefillEvery.
type Bucket struct {
	// Capacity is how many tokens the bucket holds.
	Capacity int
	// RefillEvery is how long one spent token takes to come back.
	RefillEvery time.Duration
}

// buckets holds one bucket per limiter and key, for the limiters keeping
// theirs in the process and for the others while Redis does not spend theirs.
//
// It names a backend instead of going through the cache facade on purpose. A
// bucket is security state, and the facade's forwarded backend is a
// framework-wide choice that may change: an admission-weighted one would drop
// writes for keys it considers cold, and every request from such a key would
// then build a fresh full bucket and be let through. Pinning the backend
// keeps that decision from reaching the limiter. Eviction still hands a key a
// fresh bucket once the store is full, which is the ordinary cost of bounding
// a rate limiter's memory, but it takes real pressure rather than a policy
// judgement about one key.
//
// Resolution is deferred to the first request because the backend reads the
// cache configuration when it builds an instance, and at package init that
// configuration is not loaded yet.
var buckets = sync.OnceValue(func() gst.Cache[*rate.Limiter] {
	return freelru.Cache[*rate.Limiter]()
})

// limiters numbers the limiters New builds. buckets is shared by the whole
// process, so each limiter keys its buckets under its own number: two
// limiters given the same key — both limiting by client address, say — would
// otherwise draw on one bucket, sized by whichever of them created it first.
// The number only has to be unique within the process, which is as far as the
// store reaches.
var limiters atomic.Uint64

// Limiter holds the requests of every key to a bucket of the key's own.
type Limiter struct {
	bucket Bucket
	// refill is the rate one token per bucket.RefillEvery comes to.
	refill rate.Limit
	// idleLifetime is how long a bucket no request touches is kept.
	idleLifetime time.Duration
	// keyPrefix sets the keys of this limiter apart in the store.
	keyPrefix string
	// addressKeys says the keys are client addresses (see New).
	addressKeys bool
	// rejected counts the requests Take refused.
	rejected prometheus.Counter
	// redis keeps the buckets in Redis; nil for a limiter keeping them in
	// the process.
	redis *redisBuckets
	// locks make finding the bucket of a key, or building it, one step:
	// without one the requests arriving at once on a key with no bucket yet
	// would each build a full one and all be let through. A key always takes
	// the same lock, picked by its hash, so the requests of one key wait for
	// each other and those of different keys mostly do not: one lock for
	// every key would hold a busy server to one decision at a time.
	locks [keyLocks]keyLock
}

// New returns a limiter giving every key a bucket sized by bucket, for the
// requests that arrive over transport, the label its refusals are counted
// under. addressKeys says the keys Take is given are client addresses, which
// are then held by the network a client sends from rather than by the one
// address it used (see Take). redisName, when given, is the name the limiter
// keeps its buckets in Redis under, for the replicas of a deployment to
// spend together (see newRedisBuckets); a limiter given none keeps them in
// the process.
//
// It panics when the capacity or the refill interval is not positive, when
// an empty bucket would take more than a century to refill, or when the name
// is one no limiter can keep its buckets under, so a limit that cannot be
// honored fails where it is written instead of quietly limiting nothing. A
// package init function calls it, through the constructor of the middleware
// or the interceptor.
func New(transport string, bucket Bucket, addressKeys bool, redisName *string) *Limiter {
	if bucket.Capacity <= 0 {
		panic(errors.Newf("ratelimiter: bucket capacity must be positive, got %d", bucket.Capacity))
	}
	if bucket.RefillEvery <= 0 {
		panic(errors.Newf("ratelimiter: bucket refill interval must be positive, got %s", bucket.RefillEvery))
	}
	if bucket.RefillEvery > maxRefillTime/time.Duration(bucket.Capacity) {
		panic(errors.Newf("ratelimiter: a bucket of %d tokens refilled every %s takes more than a century to refill", bucket.Capacity, bucket.RefillEvery))
	}
	limiter := &Limiter{
		bucket: bucket,
		refill: rate.Every(bucket.RefillEvery),
		// A bucket left unused for Capacity × RefillEvery has refilled
		// completely, so dropping it then and handing its key a fresh one
		// later changes nothing: that is all the lifetime a bucket needs. The
		// extra millisecond covers the store keeping expiry to the
		// millisecond, and the check above bounds the product, so it cannot
		// overflow.
		idleLifetime: time.Duration(bucket.Capacity)*bucket.RefillEvery + time.Millisecond,
		// Digits cannot contain the colon that ends them, so no key can make
		// one limiter's prefix read as another's.
		keyPrefix:   strconv.FormatUint(limiters.Add(1), 10) + ":",
		addressKeys: addressKeys,
		rejected:    rejected.WithLabelValues(transport),
	}
	if redisName != nil {
		limiter.redis = newRedisBuckets(transport, bucket, *redisName)
	}
	return limiter
}

// Take spends one token of the bucket of key and reports what the bucket
// says of the request: remaining, the whole tokens left to the key; and
// retryAfter, zero for a request let through and, for one refused, how long
// until the bucket holds a token again, always positive. A request refused
// spends nothing and is counted under the limiter's transport.
//
// A limiter built for client addresses keys an IPv6 address by its /64
// prefix: a client is typically handed the whole /64 and may send from any
// address in it, so a bucket per address would hand it a fresh one whenever
// it changed address. An IPv4 address is its own key, one written as an IPv6
// address included, and so is a key that is no address at all.
//
// A limiter keeping its buckets in Redis spends the bucket there. When Redis
// does not spend it, answering late or with an error, the limiter spends the
// one the process keeps for the key instead, counting the request as decided
// that way, and so for every request until Redis spends a bucket again (see
// fallBack).
//
// An error means the bucket of the process could not be read: a service
// error answering 500 with UnavailableMsg, the cause attached. A bucket is
// security state, and a store that cannot answer refuses the request rather
// than switching the limit off.
func (l *Limiter) Take(ctx context.Context, key string) (remaining int, retryAfter time.Duration, err error) {
	if l.addressKeys {
		key = addressKey(key)
	}

	inRedis := false
	if l.redis != nil {
		remaining, retryAfter, inRedis = l.redis.take(ctx, key)
	}
	if !inRedis {
		if remaining, retryAfter, err = l.takeInProcess(ctx, key); err != nil {
			return 0, 0, err
		}
		if l.redis != nil {
			l.redis.fellBack.Inc()
		}
	}
	if retryAfter > 0 {
		l.rejected.Inc()
	}
	return remaining, retryAfter, nil
}

// takeInProcess is Take for the bucket the process keeps for key.
func (l *Limiter) takeInProcess(ctx context.Context, key string) (remaining int, retryAfter time.Duration, err error) {
	key = l.keyPrefix + key

	lock := &l.locks[maphash.String(keyLockSeed, key)%keyLocks]
	lock.Lock()
	bucket, err := buckets().Get(ctx, key)
	if errors.Is(err, gst.ErrEntryNotFound) {
		bucket, err = rate.NewLimiter(l.refill, l.bucket.Capacity), nil
	}
	if err == nil {
		// Every request restarts the bucket's lifetime, the refused ones too:
		// a lifetime counted from creation would hand a client hammering an
		// empty bucket a full one each time it ran out.
		err = buckets().Set(ctx, key, bucket, l.idleLifetime)
	}
	lock.Unlock()
	if err != nil {
		return 0, 0, gst.NewErrorWithCause(http.StatusInternalServerError, UnavailableMsg, err)
	}

	now := time.Now()
	// A request refused took nothing, so the bucket holds part of a token:
	// what is missing of it, at the pace tokens come back, is the wait.
	if !bucket.AllowN(now, 1) {
		tokens := bucket.TokensAt(now)
		return 0, max(time.Duration(math.Ceil((1-tokens)*float64(l.bucket.RefillEvery))), time.Nanosecond), nil
	}
	return max(int(bucket.TokensAt(now)), 0), 0, nil
}

// addressKey returns the key a client address is limited under: the /64
// prefix of an IPv6 address, "2001:db8:1:2::/64" for "2001:db8:1:2::7", and
// the address itself for an IPv4 one, "198.51.100.7" for it and for
// "::ffff:198.51.100.7". A key that is no address is returned as it is.
func addressKey(key string) string {
	addr, err := netip.ParseAddr(key)
	if err != nil {
		return key
	}
	if addr.Is4() {
		return key
	}
	if addr.Is4In6() {
		return addr.Unmap().String()
	}
	return netip.PrefixFrom(addr.WithZone(""), addressPrefixBits).Masked().String()
}
