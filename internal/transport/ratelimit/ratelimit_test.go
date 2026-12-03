package ratelimit_test

import (
	"math"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hydroan/gst/internal/transport/inflight"
	"github.com/hydroan/gst/internal/transport/ratelimit"
	"github.com/stretchr/testify/require"
)

// slowRefill is far longer than any test run, so a token a test spends does not
// come back while the test is still looking.
const slowRefill = time.Hour

// century is the longest an empty bucket may take to refill.
const century = 100 * 365 * 24 * time.Hour

// TestTakeAllowsTheBurstThenRefusesAndSaysHowLong pins the core contract: a
// key may spend its whole bucket, each request told the whole tokens left to
// it, and the request after that is refused, told how long until the bucket
// holds a token again, the refill interval less the time since the bucket
// ran out.
func TestTakeAllowsTheBurstThenRefusesAndSaysHowLong(t *testing.T) {
	limiter := ratelimit.New(inflight.TransportHTTP, ratelimit.Bucket{Capacity: 2, RefillEvery: slowRefill}, false, nil)

	remaining, retryAfter, err := limiter.Take(t.Context(), t.Name())
	require.NoError(t, err)
	require.Equal(t, 1, remaining)
	require.Zero(t, retryAfter)

	remaining, retryAfter, err = limiter.Take(t.Context(), t.Name())
	require.NoError(t, err)
	require.Zero(t, remaining)
	require.Zero(t, retryAfter)

	remaining, retryAfter, err = limiter.Take(t.Context(), t.Name())
	require.NoError(t, err)
	require.Zero(t, remaining)
	require.Greater(t, retryAfter, slowRefill-time.Minute)
	require.LessOrEqual(t, retryAfter, slowRefill)
}

// TestTakeRefillsOneTokenPerInterval pins the refill half of the bucket: a
// spent token comes back once one refill interval has passed, and a refusal
// before that names no more than the interval.
func TestTakeRefillsOneTokenPerInterval(t *testing.T) {
	const refill = 50 * time.Millisecond
	limiter := ratelimit.New(inflight.TransportHTTP, ratelimit.Bucket{Capacity: 1, RefillEvery: refill}, false, nil)

	_, retryAfter, err := limiter.Take(t.Context(), t.Name())
	require.NoError(t, err)
	require.Zero(t, retryAfter)
	_, retryAfter, err = limiter.Take(t.Context(), t.Name())
	require.NoError(t, err)
	require.Positive(t, retryAfter)
	require.LessOrEqual(t, retryAfter, refill)

	time.Sleep(2 * refill)
	_, retryAfter, err = limiter.Take(t.Context(), t.Name())
	require.NoError(t, err)
	require.Zero(t, retryAfter)
}

// TestTakeKeepsABucketPerKeyAndPerLimiter pins whom a bucket belongs to: one
// key of one limiter. Exhausting a key leaves another free to spend its own,
// and two limiters given the same key, a generous one in front of a whole
// API and a strict one for a sensitive path, each spend their own burst under
// their own parameters instead of sharing whichever bucket was built first.
func TestTakeKeepsABucketPerKeyAndPerLimiter(t *testing.T) {
	strict := ratelimit.New(inflight.TransportHTTP, ratelimit.Bucket{Capacity: 1, RefillEvery: slowRefill}, false, nil)
	generous := ratelimit.New(inflight.TransportHTTP, ratelimit.Bucket{Capacity: 2, RefillEvery: slowRefill}, false, nil)
	refused := func(limiter *ratelimit.Limiter, key string) bool {
		_, retryAfter, err := limiter.Take(t.Context(), key)
		require.NoError(t, err)
		return retryAfter > 0
	}

	require.False(t, refused(strict, t.Name()+"/first"))
	require.True(t, refused(strict, t.Name()+"/first"))
	require.False(t, refused(strict, t.Name()+"/second"))

	require.False(t, refused(generous, t.Name()+"/first"))
	require.False(t, refused(generous, t.Name()+"/first"),
		"the generous limiter still holds the second of its own two tokens")
	require.True(t, refused(generous, t.Name()+"/first"))
}

// TestTakeAdmitsExactlyTheBurstOfRequestsArrivingAtOnce pins that the bucket
// of a key is found or built in one step: the requests arriving at once on a
// key with no bucket yet draw on one bucket, so as many are let through as
// it holds, however many arrive. Built without that step, each would build a
// full bucket of its own and be let through.
func TestTakeAdmitsExactlyTheBurstOfRequestsArrivingAtOnce(t *testing.T) {
	const capacity, callers, rounds = 5, 200, 40
	limiter := ratelimit.New(inflight.TransportHTTP, ratelimit.Bucket{Capacity: capacity, RefillEvery: slowRefill}, false, nil)

	for round := range rounds {
		key := t.Name() + string(rune('a'+round))
		var allowed atomic.Int64
		var wg sync.WaitGroup
		start := make(chan struct{})
		for range callers {
			wg.Go(func() {
				<-start
				if _, retryAfter, err := limiter.Take(t.Context(), key); err == nil && retryAfter == 0 {
					allowed.Add(1)
				}
			})
		}
		close(start)
		wg.Wait()
		require.EqualValues(t, capacity, allowed.Load(), "round %d", round)
	}
}

// TestTakeHoldsAClientAddressByItsNetwork pins what a limiter built for
// client addresses keys by: an IPv6 address by its /64 prefix, so that a
// client changing address within the prefix it was handed stays on one
// bucket; an IPv4 address by itself, written as an IPv6 address or not; and
// a key that is no address as it is. A limiter built for other keys takes
// an address like any key.
func TestTakeHoldsAClientAddressByItsNetwork(t *testing.T) {
	bucket := ratelimit.Bucket{Capacity: 1, RefillEvery: slowRefill}
	byAddress := ratelimit.New(inflight.TransportHTTP, bucket, true, nil)
	byKey := ratelimit.New(inflight.TransportHTTP, bucket, false, nil)
	refused := func(limiter *ratelimit.Limiter, key string) bool {
		_, retryAfter, err := limiter.Take(t.Context(), key)
		require.NoError(t, err)
		return retryAfter > 0
	}

	require.False(t, refused(byAddress, "2001:db8:1:2::7"))
	require.True(t, refused(byAddress, "2001:db8:1:2:ffff::9"), "another address of the same /64")
	require.False(t, refused(byAddress, "2001:db8:1:3::7"), "an address of another /64")

	require.False(t, refused(byAddress, "198.51.100.7"))
	require.False(t, refused(byAddress, "198.51.100.8"), "an IPv4 address is its own key")
	require.True(t, refused(byAddress, "::ffff:198.51.100.7"), "the same IPv4 address written as an IPv6 one")

	require.False(t, refused(byAddress, ""))
	require.True(t, refused(byAddress, ""), "a key that is no address is a key like any other")

	require.False(t, refused(byKey, "2001:db8:1:2::7"))
	require.False(t, refused(byKey, "2001:db8:1:2::8"), "a key of the project's own is taken at its word")
}

// TestNewPanicsOnABucketThatCannotBeHonored pins that a bucket without a
// positive capacity or refill interval, or one that would take more than a
// century to refill, fails where the limiter is built, naming what is wrong
// with it, a refill time that would overflow among them; one that takes the
// century exactly still builds.
func TestNewPanicsOnABucketThatCannotBeHonored(t *testing.T) {
	for name, tc := range map[string]struct {
		bucket ratelimit.Bucket
		want   string
	}{
		"no bucket":         {ratelimit.Bucket{}, "ratelimiter: bucket capacity must be positive, got 0"},
		"negative capacity": {ratelimit.Bucket{Capacity: -1, RefillEvery: time.Second}, "ratelimiter: bucket capacity must be positive, got -1"},
		"no refill":         {ratelimit.Bucket{Capacity: 1}, "ratelimiter: bucket refill interval must be positive, got 0s"},
		"negative refill":   {ratelimit.Bucket{Capacity: 1, RefillEvery: -time.Second}, "ratelimiter: bucket refill interval must be positive, got -1s"},
		"a century and more": {
			ratelimit.Bucket{Capacity: 2, RefillEvery: century/2 + time.Nanosecond},
			"ratelimiter: a bucket of 2 tokens refilled every 438000h0m0.000000001s takes more than a century to refill",
		},
		"a refill time that overflows": {
			ratelimit.Bucket{Capacity: math.MaxInt, RefillEvery: time.Hour},
			"ratelimiter: a bucket of 9223372036854775807 tokens refilled every 1h0m0s takes more than a century to refill",
		},
	} {
		t.Run(name, func(t *testing.T) {
			require.PanicsWithError(t, tc.want, func() { ratelimit.New(inflight.TransportHTTP, tc.bucket, false, nil) })
		})
	}

	require.NotPanics(t, func() {
		ratelimit.New(inflight.TransportHTTP, ratelimit.Bucket{Capacity: 2, RefillEvery: century / 2}, false, nil)
	})
}
