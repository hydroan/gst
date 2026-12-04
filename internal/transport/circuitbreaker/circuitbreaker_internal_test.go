package circuitbreaker

import (
	"sync"
	"testing"
	"time"

	"github.com/hydroan/gst/internal/transport/inflight"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
)

// TestBreakerDropsAsTheServerFailsMore pins the arithmetic of the breaker: a
// call is dropped with the probability (requests − 1.5·accepts) /
// (requests + 1) over the last ten seconds, and none below five requests; a
// dropped call counts as one the server did not accept; and a nil breaker,
// the one of a client built without it, lets every call through.
func TestBreakerDropsAsTheServerFailsMore(t *testing.T) {
	t.Run("drops_none_below_five_requests", func(t *testing.T) {
		stub(t)
		b := New(inflight.TransportHTTP, "sample.internal", "443")
		for range minRequests - 1 {
			b.MarkFailed()
		}
		require.NoError(t, b.Allow())
	})

	t.Run("drops_with_the_probability_the_accepts_fall_short_by", func(t *testing.T) {
		_, chance := stub(t)
		b := New(inflight.TransportHTTP, "sample.internal", "443")
		for range minRequests {
			b.MarkFailed()
		}

		// Five requests, none accepted: 5/6.
		*chance = 0.83
		require.ErrorIs(t, b.Allow(), ErrOpen)
		// The drop is a sixth request: 6/7.
		*chance = 0.85
		require.ErrorIs(t, b.Allow(), ErrOpen)
		// And the second a seventh: 7/8.
		*chance = 0.876
		require.NoError(t, b.Allow())
	})

	t.Run("accepts_count_one_and_a_half_times", func(t *testing.T) {
		_, chance := stub(t)
		b := New(inflight.TransportHTTP, "sample.internal", "443")
		for range 6 {
			b.MarkSuccess()
		}
		for range 4 {
			b.MarkFailed()
		}
		// Ten requests, six accepted: 1/11. A call let through is counted
		// once it ends, so the one let through first leaves the probability
		// as it was for the one dropped after it.
		*chance = 0.091
		require.NoError(t, b.Allow())
		*chance = 0.09
		require.ErrorIs(t, b.Allow(), ErrOpen)

		b = New(inflight.TransportHTTP, "sample.internal", "443")
		for range 7 {
			b.MarkSuccess()
		}
		for range 3 {
			b.MarkFailed()
		}
		// Ten requests, seven accepted: accepted more than one in one and a
		// half, nothing is dropped.
		*chance = 0
		require.NoError(t, b.Allow())
	})

	t.Run("forgets_what_is_older_than_ten_seconds", func(t *testing.T) {
		clock, _ := stub(t)
		b := New(inflight.TransportHTTP, "sample.internal", "443")
		for range 2 * minRequests {
			b.MarkFailed()
		}
		*clock = clock.Add(window - bucketSpan)
		require.ErrorIs(t, b.Allow(), ErrOpen, "the failures are still in the window")
		*clock = clock.Add(bucketSpan)
		require.NoError(t, b.Allow(), "the failures aged out of the window")
	})

	t.Run("a_nil_breaker_lets_every_call_through", func(t *testing.T) {
		stub(t)
		var b *Breaker
		for range 2 * minRequests {
			b.MarkFailed()
		}
		require.NoError(t, b.Allow())
	})
}

// TestBreakerCountsTheCallsItDrops pins the count of the drops: each call
// Allow drops is counted under gst_client_circuit_breaker_rejected_total by
// the transport and the server New named, and a call it lets through is
// not.
func TestBreakerCountsTheCallsItDrops(t *testing.T) {
	stub(t)
	b := New(inflight.TransportGRPC, "sample.internal", "9090")
	dropped := rejected.WithLabelValues(inflight.TransportGRPC, "sample.internal", "9090")
	before := testutil.ToFloat64(dropped)

	for range minRequests - 1 {
		b.MarkFailed()
	}
	require.NoError(t, b.Allow())
	b.MarkFailed()
	for range 3 {
		require.ErrorIs(t, b.Allow(), ErrOpen)
	}
	require.InDelta(t, before+3, testutil.ToFloat64(dropped), 0)

	problems, err := testutil.GatherAndLint(prometheus.DefaultGatherer, "gst_client_circuit_breaker_rejected_total")
	require.NoError(t, err)
	require.Empty(t, problems, "the metric is named and described the way Prometheus asks")
}

// TestBreakerTakesConcurrentCalls has many goroutines ask the breaker and
// report their calls at once, for the race detector to see the breaker
// shared the way the calls of one client share it.
func TestBreakerTakesConcurrentCalls(t *testing.T) {
	b := New(inflight.TransportHTTP, "sample.internal", "443")
	var wg sync.WaitGroup
	for worker := range 8 {
		wg.Go(func() {
			for i := range 100 {
				if b.Allow() != nil {
					continue
				}
				if (worker+i)%2 == 0 {
					b.MarkFailed()
				} else {
					b.MarkSuccess()
				}
			}
		})
	}
	wg.Wait()
}

// stub has the breakers decide, until the test ends, by the clock and the
// chance it returns, both for the test to set (see Stub): the clock starts at
// a fixed instant, and the chance at 0.
func stub(t *testing.T) (clock *time.Time, chance *float64) {
	t.Helper()

	clock, chance = new(time.Time), new(float64)
	*clock = time.Unix(1_800_000_000, 0).UTC()
	t.Cleanup(Stub(clock, chance))
	return clock, chance
}
