package inflight_test

import (
	"sync"
	"sync/atomic"
	"testing"

	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/internal/metrics"
	"github.com/hydroan/gst/internal/transport/inflight"
	"github.com/stretchr/testify/require"
)

// TestTryAcquireRefusesTheRequestsPastTheLimit pins the slots the listeners
// take: as many as server.max_in_flight_requests says, out of one count for
// both transports, a slot given back being the next request's to take, a
// limit of zero or less refusing no request, and requests arriving at once
// getting the slots there are and not one more.
func TestTryAcquireRefusesTheRequestsPastTheLimit(t *testing.T) {
	// limited holds the server to limit requests at once for the test.
	limited := func(t *testing.T, limit int) {
		t.Helper()
		original := config.App.Server.MaxInFlightRequests
		config.App.Server.MaxInFlightRequests = limit
		t.Cleanup(func() { config.App.Server.MaxInFlightRequests = original })
	}
	// acquired takes a slot over each of transports, which the test gives
	// back as it ends.
	acquired := func(t *testing.T, transports ...string) {
		t.Helper()
		for _, transport := range transports {
			require.True(t, inflight.TryAcquire(transport))
			t.Cleanup(inflight.Release)
		}
	}

	t.Run("one count for both transports", func(t *testing.T) {
		limited(t, 3)
		acquired(t, metrics.TransportHTTP, metrics.TransportGRPC, metrics.TransportHTTP)

		require.False(t, inflight.TryAcquire(metrics.TransportHTTP))
		require.False(t, inflight.TryAcquire(metrics.TransportGRPC))
	})

	t.Run("a slot given back is taken again", func(t *testing.T) {
		limited(t, 1)
		require.True(t, inflight.TryAcquire(metrics.TransportHTTP))
		require.False(t, inflight.TryAcquire(metrics.TransportGRPC))

		inflight.Release()

		acquired(t, metrics.TransportGRPC)
	})

	for name, limit := range map[string]int{"no limit at zero": 0, "no limit below zero": -1} {
		t.Run(name, func(t *testing.T) {
			limited(t, limit)

			acquired(t, metrics.TransportHTTP, metrics.TransportGRPC, metrics.TransportHTTP, metrics.TransportGRPC)
		})
	}

	t.Run("requests arriving at once", func(t *testing.T) {
		const limit, arriving = 8, 64
		limited(t, limit)
		var (
			admitted atomic.Int64
			start    = make(chan struct{})
			done     sync.WaitGroup
		)
		for range arriving {
			done.Go(func() {
				<-start
				if inflight.TryAcquire(metrics.TransportHTTP) {
					admitted.Add(1)
				}
			})
		}

		close(start)
		done.Wait()

		for range admitted.Load() {
			t.Cleanup(inflight.Release)
		}
		require.EqualValues(t, limit, admitted.Load())
	})
}
