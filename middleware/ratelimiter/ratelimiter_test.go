package ratelimiter_test

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/middleware/ratelimiter"
	"github.com/stretchr/testify/require"
)

// slowRefill is far longer than any test run, so a token a test spends does not
// come back while the test is still looking.
const slowRefill = time.Hour

// The headers of a limited route's responses, spelt the way net/http writes
// a header name.
const (
	headerLimit      = "X-Ratelimit-Limit"
	headerRemaining  = "X-Ratelimit-Remaining"
	headerRetryAfter = "Retry-After"
)

// TestRateLimiterAllowsBurstThenRefusesAndSaysWhenToComeBack pins the core
// contract: a key may spend its whole bucket, every response naming the
// capacity of the bucket and the tokens left in it, and the request after
// that is refused with 429, the sentence of the limiter and the seconds until
// the bucket holds a token again, rounded up.
func TestRateLimiterAllowsBurstThenRefusesAndSaysWhenToComeBack(t *testing.T) {
	engine := newLimitedEngine(t, ratelimiter.Bucket{Capacity: 2, RefillEvery: slowRefill}, ratelimiter.WithKeyFunc(constantKey(t.Name())))

	first := probe(engine, "")
	require.Equal(t, http.StatusOK, first.Code)
	require.Equal(t, "2", first.Header().Get(headerLimit))
	require.Equal(t, "1", first.Header().Get(headerRemaining))
	require.Empty(t, first.Header().Get(headerRetryAfter))

	second := probe(engine, "")
	require.Equal(t, http.StatusOK, second.Code)
	require.Equal(t, "0", second.Header().Get(headerRemaining))

	refused := probe(engine, "")
	require.Equal(t, http.StatusTooManyRequests, refused.Code)
	require.Contains(t, refused.Body.String(), "too many requests")
	require.Equal(t, "2", refused.Header().Get(headerLimit))
	require.Equal(t, "0", refused.Header().Get(headerRemaining))
	require.Equal(t, "3600", refused.Header().Get(headerRetryAfter))
}

// TestRateLimiterRefillsOneTokenPerInterval pins the refill half of the bucket:
// a spent token comes back once one refill interval has passed, and a refusal
// before that names the second the interval rounds up to.
func TestRateLimiterRefillsOneTokenPerInterval(t *testing.T) {
	engine := newLimitedEngine(t, ratelimiter.Bucket{Capacity: 1, RefillEvery: 50 * time.Millisecond}, ratelimiter.WithKeyFunc(constantKey(t.Name())))

	require.Equal(t, http.StatusOK, probe(engine, "").Code)
	refused := probe(engine, "")
	require.Equal(t, http.StatusTooManyRequests, refused.Code)
	require.Equal(t, "1", refused.Header().Get(headerRetryAfter))

	time.Sleep(100 * time.Millisecond)
	require.Equal(t, http.StatusOK, probe(engine, "").Code)
}

// TestRateLimiterIsolatesKeys pins that a bucket belongs to one key: exhausting
// one key leaves another free to spend its own.
func TestRateLimiterIsolatesKeys(t *testing.T) {
	var key string
	engine := newLimitedEngine(t, ratelimiter.Bucket{Capacity: 1, RefillEvery: slowRefill}, ratelimiter.WithKeyFunc(func(*gin.Context) string { return key }))

	key = t.Name() + "/first"
	require.Equal(t, http.StatusOK, probe(engine, "").Code)
	require.Equal(t, http.StatusTooManyRequests, probe(engine, "").Code)

	key = t.Name() + "/second"
	require.Equal(t, http.StatusOK, probe(engine, "").Code)
}

// TestRateLimiterInstancesKeepSeparateBuckets pins that a bucket belongs to one
// limiter as well as to one key. Two limiters chained on a route both key by
// client IP by default — a generous one in front of the whole API and a strict
// one for a sensitive path, say — and each must spend its own burst under its
// own parameters instead of sharing whichever bucket the first one created.
func TestRateLimiterInstancesKeepSeparateBuckets(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.GET("/probe",
		ratelimiter.RateLimiter(ratelimiter.Bucket{Capacity: 3, RefillEvery: slowRefill}),
		ratelimiter.RateLimiter(ratelimiter.Bucket{Capacity: 2, RefillEvery: slowRefill}),
		func(c *gin.Context) { c.String(http.StatusOK, "ok") })

	const client = "198.51.100.21:5000"
	require.Equal(t, http.StatusOK, probe(engine, client).Code)
	require.Equal(t, http.StatusOK, probe(engine, client).Code,
		"the strict limiter still holds the second of its own two tokens")
	require.Equal(t, http.StatusTooManyRequests, probe(engine, client).Code,
		"the strict limiter has spent its own burst")
}

// TestRateLimiterKeysByClientNetworkByDefault pins the default key: without a
// KeyFunc each client gets its own bucket, an IPv4 client by its address,
// whatever port it sends from, and an IPv6 client by the /64 it sends from,
// whatever address of it.
func TestRateLimiterKeysByClientNetworkByDefault(t *testing.T) {
	engine := newLimitedEngine(t, ratelimiter.Bucket{Capacity: 1, RefillEvery: slowRefill})

	require.Equal(t, http.StatusOK, probe(engine, "198.51.100.11:5000").Code)
	require.Equal(t, http.StatusTooManyRequests, probe(engine, "198.51.100.11:5001").Code,
		"a second port is the same client, so it shares the bucket")
	require.Equal(t, http.StatusOK, probe(engine, "198.51.100.12:5000").Code,
		"a different address must get its own bucket")

	require.Equal(t, http.StatusOK, probe(engine, "[2001:db8:1:2::11]:5000").Code)
	require.Equal(t, http.StatusTooManyRequests, probe(engine, "[2001:db8:1:2::12]:5000").Code,
		"another address of the same /64 is the same client")
	require.Equal(t, http.StatusOK, probe(engine, "[2001:db8:1:3::11]:5000").Code,
		"an address of another /64 must get its own bucket")
}

// TestRateLimiterTakesAKeyFunctionAtItsWord pins that the grouping of the
// default key is the default's alone: a key function returning the client
// address gets a bucket per address, two of one /64 included.
func TestRateLimiterTakesAKeyFunctionAtItsWord(t *testing.T) {
	engine := newLimitedEngine(t, ratelimiter.Bucket{Capacity: 1, RefillEvery: slowRefill},
		ratelimiter.WithKeyFunc(func(c *gin.Context) string { return c.ClientIP() }))

	require.Equal(t, http.StatusOK, probe(engine, "[2001:db8:1:4::11]:5000").Code)
	require.Equal(t, http.StatusOK, probe(engine, "[2001:db8:1:4::12]:5000").Code)
}

// TestRateLimiterHonorsSkipFunc pins the bypass: a skipped request never
// touches a bucket, so it stays allowed past the burst and its response says
// nothing of one.
func TestRateLimiterHonorsSkipFunc(t *testing.T) {
	engine := newLimitedEngine(t,
		ratelimiter.Bucket{Capacity: 1, RefillEvery: slowRefill},
		ratelimiter.WithKeyFunc(constantKey(t.Name())),
		ratelimiter.WithSkipFunc(func(c *gin.Context) bool { return c.GetHeader("X-Probe-Skip") == "yes" }),
	)

	require.Equal(t, http.StatusOK, probe(engine, "").Code)
	require.Equal(t, http.StatusTooManyRequests, probe(engine, "").Code)
	skipped := probe(engine, "", "X-Probe-Skip", "yes")
	require.Equal(t, http.StatusOK, skipped.Code)
	require.Empty(t, skipped.Header().Get(headerLimit))
	require.Empty(t, skipped.Header().Get(headerRemaining))
}

// TestRateLimiterIgnoresWhatAnOptionLeavesUnset pins that a nil option in the
// variadic list is skipped rather than dereferenced, and that a nil key or
// skip function counts as not given: the default key, the client address,
// stays in force and nothing is skipped.
func TestRateLimiterIgnoresWhatAnOptionLeavesUnset(t *testing.T) {
	engine := newLimitedEngine(t, ratelimiter.Bucket{Capacity: 1, RefillEvery: slowRefill},
		nil, ratelimiter.WithKeyFunc(nil), ratelimiter.WithSkipFunc(nil))

	require.Equal(t, http.StatusOK, probe(engine, "198.51.100.31:5000").Code)
	require.Equal(t, http.StatusTooManyRequests, probe(engine, "198.51.100.31:5000").Code)
	require.Equal(t, http.StatusOK, probe(engine, "198.51.100.32:5000").Code)
}

// TestOptionsTolerateNilConfig pins that options are safe to apply to a nil
// config.
func TestOptionsTolerateNilConfig(t *testing.T) {
	require.NotPanics(t, func() {
		ratelimiter.WithKeyFunc(func(*gin.Context) string { return "sample" })(nil)
		ratelimiter.WithSkipFunc(func(*gin.Context) bool { return true })(nil)
		ratelimiter.WithRedis("sample")(nil)
	})
}

// TestRateLimiterPanicsOnABucketThatCannotBeHonored pins that a limit which
// cannot be honored fails where it is written, one never given among them: a
// limiter has no bucket of its own to fall back on.
func TestRateLimiterPanicsOnABucketThatCannotBeHonored(t *testing.T) {
	require.PanicsWithError(t, "ratelimiter: bucket capacity must be positive, got 0", func() {
		ratelimiter.RateLimiter(ratelimiter.Bucket{})
	})
	require.PanicsWithError(t, "ratelimiter: bucket refill interval must be positive, got 0s", func() {
		ratelimiter.RateLimiter(ratelimiter.Bucket{Capacity: 1})
	})
}

// TestRateLimiterPanicsOnARedisNameItCannotKeepItsBucketsUnder pins that the
// name given to WithRedis reaches the limiter and is checked where the
// limiter is written: an empty one and one another limiter already has are
// refused, since the replicas of a deployment find one another's buckets by
// the name and two limiters under one would spend one bucket.
func TestRateLimiterPanicsOnARedisNameItCannotKeepItsBucketsUnder(t *testing.T) {
	bucket := ratelimiter.Bucket{Capacity: 1, RefillEvery: slowRefill}
	require.PanicsWithError(t, "ratelimiter: the name a limiter keeps its buckets in redis under must not be empty", func() {
		ratelimiter.RateLimiter(bucket, ratelimiter.WithRedis(""))
	})

	// The names are taken for the life of the process, which may run the test
	// more than once.
	name := t.Name() + "/" + strconv.FormatInt(time.Now().UnixNano(), 36)
	ratelimiter.RateLimiter(bucket, ratelimiter.WithRedis(name))
	require.PanicsWithError(t, `ratelimiter: another limiter keeps its buckets in redis under the name "`+name+`"`, func() {
		ratelimiter.RateLimiter(bucket, ratelimiter.WithRedis(name))
	})
}

// newLimitedEngine builds a router whose only route is rate limited by a
// limiter built from bucket and opts.
func newLimitedEngine(t *testing.T, bucket ratelimiter.Bucket, opts ...ratelimiter.Option) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)

	engine := gin.New()
	engine.GET("/probe", ratelimiter.RateLimiter(bucket, opts...), func(c *gin.Context) { c.String(http.StatusOK, "ok") })
	return engine
}

// probe sends one request to the limited route. An empty remoteAddr keeps the
// address httptest assigns; headers are given as key/value pairs.
func probe(engine *gin.Engine, remoteAddr string, headers ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/probe", nil)
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}

	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, req)
	return recorder
}

// constantKey returns a KeyFunc pinning every request to one bucket, whatever
// address it arrives from.
func constantKey(key string) func(*gin.Context) string {
	return func(*gin.Context) string { return key }
}
