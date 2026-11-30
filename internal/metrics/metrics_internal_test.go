package metrics

import (
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	io_prometheus_client "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/require"
)

// TestStreamOpenedCountsTheStreamUntilItIsOver pins the stream metrics: a
// stream is one of the open streams of its transport,
// gst_stream_active_connections, from StreamOpened until the function it
// returned is called, and is then one observation of how long a stream lasted,
// gst_stream_connection_duration_seconds, as a stream that closed normally or
// as one the shutdown of the server ended. Every transport has its count of
// open streams from the start.
func TestStreamOpenedCountsTheStreamUntilItIsOver(t *testing.T) {
	require.Equal(t, 3, testutil.CollectAndCount(streamActiveConnections), "every transport has its count from the start")
	open := func() float64 {
		return testutil.ToFloat64(streamActiveConnections.WithLabelValues(TransportWebSockets))
	}
	lasted := func(status string) uint64 {
		series, ok := streamConnectionDuration.WithLabelValues(TransportWebSockets, status).(prometheus.Metric)
		require.True(t, ok, "a series of a histogram is a metric")
		var sample io_prometheus_client.Metric
		require.NoError(t, series.Write(&sample))
		return sample.GetHistogram().GetSampleCount()
	}
	held, normally, byShutdown := open(), lasted(statusNormalClosure), lasted(statusAppShutdown)

	first, second := StreamOpened(TransportWebSockets), StreamOpened(TransportWebSockets)
	require.InDelta(t, held+2, open(), 0)

	first(false)
	require.InDelta(t, held+1, open(), 0)
	require.Equal(t, normally+1, lasted(statusNormalClosure))
	require.Equal(t, byShutdown, lasted(statusAppShutdown))

	second(true)
	require.InDelta(t, held, open(), 0)
	require.Equal(t, byShutdown+1, lasted(statusAppShutdown))

	for _, collector := range []prometheus.Collector{streamActiveConnections, streamConnectionDuration} {
		problems, err := testutil.CollectAndLint(collector)
		require.NoError(t, err)
		require.Empty(t, problems, "the metric is named and described the way Prometheus asks")
	}
}

// TestPanicRecoveredCountsThePanicUnderItsKind pins gst_panics_recovered_total:
// a panic counts under the kind of server that recovered from it and under no
// other, and each kind has its count from the start.
func TestPanicRecoveredCountsThePanicUnderItsKind(t *testing.T) {
	require.Equal(t, 2, testutil.CollectAndCount(panicsRecovered), "each kind has its count from the start")
	recovered := func(kind string) float64 { return testutil.ToFloat64(panicsRecovered.WithLabelValues(kind)) }
	overHTTP, overGRPC := recovered(KindHTTP), recovered(KindGRPC)

	PanicRecovered(KindHTTP)

	require.InDelta(t, overHTTP+1, recovered(KindHTTP), 0)
	require.InDelta(t, overGRPC, recovered(KindGRPC), 0)
	problems, err := testutil.CollectAndLint(panicsRecovered)
	require.NoError(t, err)
	require.Empty(t, problems, "the metric is named and described the way Prometheus asks")
}
