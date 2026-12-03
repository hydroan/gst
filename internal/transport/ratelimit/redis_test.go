package ratelimit_test

import (
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/internal/transport/inflight"
	"github.com/hydroan/gst/internal/transport/ratelimit"
	gstredis "github.com/hydroan/gst/redis"
	"github.com/stretchr/testify/require"
)

// TestALimiterInRedisDecidesAsOneInTheProcessDoes pins that keeping the
// buckets in Redis changes where they are kept and nothing of what they say:
// over one sequence of requests, a limiter of each kind lets through and
// refuses the same ones, leaves every key the same tokens and names the same
// wait, the addresses of one IPv6 network spending one bucket in both.
func TestALimiterInRedisDecidesAsOneInTheProcessDoes(t *testing.T) {
	bucket := ratelimit.Bucket{Capacity: 3, RefillEvery: slowRefill}
	inProcess := ratelimit.New(inflight.TransportHTTP, bucket, true, nil)
	inRedis := ratelimit.New(inflight.TransportHTTP, bucket, true, new(redisName(t)))

	for i, key := range []string{
		"198.51.100.7", "2001:db8:1:2::7", "198.51.100.7", "2001:db8:1:2::8", "sample",
		"2001:db8:1:2::9", "198.51.100.7", "2001:db8:1:2::7", "198.51.100.7", "2001:db8:1:3::7",
		"::ffff:198.51.100.7", "sample",
	} {
		wantRemaining, wantWait, err := inProcess.Take(t.Context(), key)
		require.NoError(t, err)
		remaining, wait, err := inRedis.Take(t.Context(), key)
		require.NoError(t, err)

		require.Equal(t, wantRemaining, remaining, "request %d, of %q", i, key)
		require.Equal(t, wantWait > 0, wait > 0, "request %d, of %q", i, key)
		require.InDelta(t, wantWait.Seconds(), wait.Seconds(), 1, "request %d, of %q", i, key)
	}
}

// TestALimiterInRedisRefillsOneTokenPerInterval pins the refill half of a
// bucket kept in Redis, and what a refusal promises: the wait it names is no
// longer than one interval, and a key coming back when told finds a token.
func TestALimiterInRedisRefillsOneTokenPerInterval(t *testing.T) {
	const refill = 100 * time.Millisecond
	limiter := ratelimit.New(inflight.TransportHTTP, ratelimit.Bucket{Capacity: 1, RefillEvery: refill}, false, new(redisName(t)))

	_, wait, err := limiter.Take(t.Context(), "sample")
	require.NoError(t, err)
	require.Zero(t, wait)
	_, wait, err = limiter.Take(t.Context(), "sample")
	require.NoError(t, err)
	require.Positive(t, wait)
	require.LessOrEqual(t, wait, refill)

	time.Sleep(wait)
	_, wait, err = limiter.Take(t.Context(), "sample")
	require.NoError(t, err)
	require.Zero(t, wait)
}

// TestALimiterInRedisAdmitsExactlyTheBurstOfRequestsArrivingAtOnce pins that
// a bucket kept in Redis is found, or built, and spent in one step: of the
// requests reaching a key with no bucket yet at the same moment, as many are
// let through as the bucket holds.
func TestALimiterInRedisAdmitsExactlyTheBurstOfRequestsArrivingAtOnce(t *testing.T) {
	const capacity, callers, rounds = 5, 40, 5
	limiter := ratelimit.New(inflight.TransportHTTP, ratelimit.Bucket{Capacity: capacity, RefillEvery: slowRefill}, false, new(redisName(t)))

	for round := range rounds {
		key := strconv.Itoa(round)
		var admitted atomic.Int64
		var start, done sync.WaitGroup
		start.Add(1)
		for range callers {
			done.Go(func() {
				start.Wait()
				_, wait, err := limiter.Take(t.Context(), key)
				if err == nil && wait == 0 {
					admitted.Add(1)
				}
			})
		}
		start.Done()
		done.Wait()

		require.EqualValues(t, capacity, admitted.Load(), "round %d", round)
	}
}

// TestALimiterInRedisKeepsABucketUnderItsNameUntilTheBucketIsFull pins what
// a limiter writes to Redis, which is what the replicas of a deployment find
// one another's buckets by: a hash at
// "<namespace>:ratelimit:<name>:<key>", holding the tokens left and the
// instant they were counted at, that expires when the bucket is full again;
// and that a request refused writes nothing, the bucket keeping the instant
// and the expiry of the last request let through.
func TestALimiterInRedisKeepsABucketUnderItsNameUntilTheBucketIsFull(t *testing.T) {
	saved := config.App.Redis.Namespace
	config.App.Redis.Namespace = "sample"
	t.Cleanup(func() { config.App.Redis.Namespace = saved })
	client, err := gstredis.Client()
	require.NoError(t, err)
	name := redisName(t)
	limiter := ratelimit.New(inflight.TransportHTTP, ratelimit.Bucket{Capacity: 2, RefillEvery: time.Minute}, true, &name)
	key := "sample:ratelimit:" + name + ":2001:db8:1:2::/64"

	_, _, err = limiter.Take(t.Context(), "2001:db8:1:2::7")
	require.NoError(t, err)

	tokens, err := client.HGet(t.Context(), key, "tokens").Float64()
	require.NoError(t, err)
	require.InDelta(t, 1, tokens, 0)
	lifetime, err := client.PTTL(t.Context(), key).Result()
	require.NoError(t, err)
	require.Greater(t, lifetime, 50*time.Second)
	require.LessOrEqual(t, lifetime, time.Minute)

	_, _, err = limiter.Take(t.Context(), "2001:db8:1:2::8")
	require.NoError(t, err)
	written, err := client.HGetAll(t.Context(), key).Result()
	require.NoError(t, err)
	_, wait, err := limiter.Take(t.Context(), "2001:db8:1:2::9")
	require.NoError(t, err)
	require.Positive(t, wait)

	afterRefusal, err := client.HGetAll(t.Context(), key).Result()
	require.NoError(t, err)
	require.Equal(t, written, afterRefusal)
	lifetime, err = client.PTTL(t.Context(), key).Result()
	require.NoError(t, err)
	require.Greater(t, lifetime, 110*time.Second)
	require.LessOrEqual(t, lifetime, 2*time.Minute)
}

// TestLimitersInRedisKeepSeparateBucketsByName pins that the name is what
// sets the buckets of a limiter apart in Redis: two limiters given one key
// each spend a bucket of their own, sized by their own parameters.
func TestLimitersInRedisKeepSeparateBucketsByName(t *testing.T) {
	strict := ratelimit.New(inflight.TransportHTTP, ratelimit.Bucket{Capacity: 1, RefillEvery: slowRefill}, false, new(redisName(t)))
	generous := ratelimit.New(inflight.TransportGRPC, ratelimit.Bucket{Capacity: 2, RefillEvery: slowRefill}, false, new(redisName(t)))
	refused := func(limiter *ratelimit.Limiter) bool {
		_, wait, err := limiter.Take(t.Context(), "sample")
		require.NoError(t, err)
		return wait > 0
	}

	require.False(t, refused(strict))
	require.True(t, refused(strict))
	require.False(t, refused(generous))
	require.False(t, refused(generous), "the generous limiter still holds the second of its own two tokens")
	require.True(t, refused(generous))
}

// TestNewPanicsOnANameNoLimiterCanKeepItsBucketsUnder pins that the name of
// the buckets in Redis is checked where the limiter is written: an empty
// one, which would say nothing of which buckets are meant; one holding the
// colon that ends it in a key; and one another limiter of the process has,
// of either transport, the two of which would spend one bucket.
func TestNewPanicsOnANameNoLimiterCanKeepItsBucketsUnder(t *testing.T) {
	bucket := ratelimit.Bucket{Capacity: 1, RefillEvery: slowRefill}

	require.PanicsWithError(t, "ratelimiter: the name a limiter keeps its buckets in redis under must not be empty", func() {
		ratelimit.New(inflight.TransportHTTP, bucket, false, new(""))
	})
	require.PanicsWithError(t, `ratelimiter: the name "sample:items" a limiter keeps its buckets in redis under must not hold a colon`, func() {
		ratelimit.New(inflight.TransportHTTP, bucket, false, new("sample:items"))
	})

	name := redisName(t)
	ratelimit.New(inflight.TransportHTTP, bucket, false, &name)
	require.PanicsWithError(t, `ratelimiter: another limiter keeps its buckets in redis under the name "`+name+`"`, func() {
		ratelimit.New(inflight.TransportGRPC, bucket, false, &name)
	})
}

// redisName returns a name for a limiter of t to keep its buckets in Redis
// under that no other limiter has had: the names are taken for the life of
// the process, and the buckets outlive in Redis the test that spent them.
func redisName(t *testing.T) string {
	t.Helper()
	return t.Name() + "/" + strconv.FormatInt(time.Now().UnixNano(), 36)
}
