package dcache

import (
	"context"
	"testing"
	"time"

	"github.com/panjf2000/ants/v2"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
)

// lostEvents is the value type of the cache the metrics test loses events
// of, which no other test caches, so the counts under its name are that
// test's.
type lostEvents struct {
	N int `json:"n"`
}

// TestEventsNotPublishedAreCounted pins gst_dcache_events_failed_total and
// gst_dcache_events_dropped_total: a replicated cache has both from the
// moment it exists, at zero, under the name its value type prints as; an
// event Kafka did not take counts as failed, and one the full publishing
// pool had no worker for as dropped, each beside the instance's own counter.
func TestEventsNotPublishedAreCounted(t *testing.T) {
	ctx := context.Background()
	dc, err := newReplicatedCache[lostEvents](newFakeStore[lostEvents]())
	require.NoError(t, err)
	const name = "dcache.lostEvents"
	failed := func() float64 { return testutil.ToFloat64(eventsFailedTotal.WithLabelValues(name)) }
	dropped := func() float64 { return testutil.ToFloat64(eventsDroppedTotal.WithLabelValues(name)) }

	served, err := testutil.GatherAndCount(prometheus.DefaultGatherer, "gst_dcache_events_failed_total", "gst_dcache_events_dropped_total")
	require.NoError(t, err)
	require.GreaterOrEqual(t, served, 2, "a cache that has lost nothing has both series")
	require.InDelta(t, 0, failed(), 0)
	require.InDelta(t, 0, dropped(), 0)

	// A producer that is closed takes no event.
	dc.pub.Close()
	require.NoError(t, dc.Set(ctx, "failed-key", lostEvents{N: 1}, time.Minute))
	require.Eventually(t, func() bool { return failed() == 1 }, 30*time.Second, 10*time.Millisecond)
	require.EqualValues(t, 1, dc.publishFailed.Load())
	require.InDelta(t, 0, dropped(), 0)

	// A pool whose one worker is held has none for the next event.
	busy, err := ants.NewPool(1, ants.WithNonblocking(true))
	require.NoError(t, err)
	hold := make(chan struct{})
	require.NoError(t, busy.Submit(func() { <-hold }))
	dc.pubPool.Release()
	dc.pubPool = busy
	t.Cleanup(func() {
		close(hold)
		busy.Release()
	})
	require.NoError(t, dc.Set(ctx, "dropped-key", lostEvents{N: 2}, time.Minute))
	require.InDelta(t, 1, dropped(), 0)
	require.EqualValues(t, 1, dc.publishDropped.Load())
	require.InDelta(t, 1, failed(), 0)

	for _, collector := range []prometheus.Collector{eventsFailedTotal, eventsDroppedTotal} {
		problems, err := testutil.CollectAndLint(collector)
		require.NoError(t, err)
		require.Empty(t, problems, "the metric is named and described the way Prometheus asks")
	}
}

// panickedGoroutine is the value type of the cache the test below panics a
// goroutine of, which no other test caches.
type panickedGoroutine struct {
	N int `json:"n"`
}

// TestAPanicOfACacheGoroutineIsRecoveredAndCounted pins what a goroutine of
// a replicated cache does with a panic: it ends without taking the process
// down, and the panic is counted with the panics the framework recovered
// from, under the replicated cache.
func TestAPanicOfACacheGoroutineIsRecoveredAndCounted(t *testing.T) {
	dc, err := newReplicatedCache[panickedGoroutine](newFakeStore[panickedGoroutine]())
	require.NoError(t, err)
	recovered := func() float64 {
		families, err := prometheus.DefaultGatherer.Gather()
		require.NoError(t, err)
		for _, family := range families {
			if family.GetName() != "gst_panics_recovered_total" {
				continue
			}
			for _, series := range family.GetMetric() {
				if series.GetLabel()[0].GetValue() == "dcache" {
					return series.GetCounter().GetValue()
				}
			}
		}
		require.Fail(t, "gst_panics_recovered_total has no series of the replicated caches on the default registry")
		return 0
	}
	before := recovered()

	require.NotPanics(t, func() {
		defer dc.logPanic("sample goroutine")
		panic("sample panic")
	})

	require.InDelta(t, before+1, recovered(), 0)
}
