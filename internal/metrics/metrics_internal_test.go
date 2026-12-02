package metrics

import (
	"context"
	"net"
	"os"
	"testing"
	"time"

	"github.com/cockroachdb/errors"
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
		require.NotNil(t, sample.GetHistogram().Schema, "the histogram is a native one as well")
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
// a panic counts under the kind of work it was recovered from and under no
// other, and each of the four kinds, a request, a call, a round of a cronjob
// and the work of a leader, has its count from the start.
func TestPanicRecoveredCountsThePanicUnderItsKind(t *testing.T) {
	series := make(chan prometheus.Metric, 8)
	panicsRecovered.Collect(series)
	close(series)
	var kinds []string
	for counted := range series {
		var sample io_prometheus_client.Metric
		require.NoError(t, counted.Write(&sample))
		kinds = append(kinds, sample.GetLabel()[0].GetValue())
	}
	require.ElementsMatch(t, []string{KindHTTP, KindGRPC, KindCronjob, KindLeader, KindLock, KindLoginObserver, KindDcache}, kinds, "each kind has its count from the start")
	recovered := func(kind string) float64 { return testutil.ToFloat64(panicsRecovered.WithLabelValues(kind)) }
	overHTTP, overGRPC := recovered(KindHTTP), recovered(KindGRPC)

	PanicRecovered(KindHTTP)

	require.InDelta(t, overHTTP+1, recovered(KindHTTP), 0)
	require.InDelta(t, overGRPC, recovered(KindGRPC), 0)
	problems, err := testutil.CollectAndLint(panicsRecovered)
	require.NoError(t, err)
	require.Empty(t, problems, "the metric is named and described the way Prometheus asks")
}

// TestDBClientOperationDurationLabelsAnOperation pins
// db_client_operation_duration_seconds: an operation is one observation of
// the time it took, in the buckets the conventions advise, labeled with the
// system, the database and the server of the client that ran it and with
// its own table and operation; the port labels it only on a client
// configured for an address, at a port other than the default one; a failure
// the database answered a code for carries the code as its status code and
// its error type, and one it answered none for the class of the failure,
// canceled, timeout or the fallback.
func TestDBClientOperationDurationLabelsAnOperation(t *testing.T) {
	// A system no client of the framework's is of tells the series of the
	// test from every other.
	const system = "sample_system"
	observed := func(labels ...string) *io_prometheus_client.Histogram {
		series, ok := dbClientOperationDuration.WithLabelValues(append([]string{system}, labels...)...).(prometheus.Metric)
		require.True(t, ok, "a series of a histogram is a metric")
		var sample io_prometheus_client.Metric
		require.NoError(t, series.Write(&sample))
		return sample.GetHistogram()
	}

	NewDBClientOperationDuration(system, "records", "db.internal", 3307, 3306).Record("items", "SELECT", "", nil, 2*time.Millisecond)
	ran := observed("records", "items", "SELECT", "", "", "db.internal", "3307")
	require.Equal(t, uint64(1), ran.GetSampleCount())
	require.InDelta(t, 0.002, ran.GetSampleSum(), 1e-9)
	bounds := make([]float64, 0, len(ran.GetBucket()))
	for _, bucket := range ran.GetBucket() {
		bounds = append(bounds, bucket.GetUpperBound())
	}
	require.Equal(t, []float64{0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5, 10}, bounds)
	require.NotNil(t, ran.Schema, "the histogram is a native one as well")

	t.Run("the_port_labels_an_operation_only_where_it_is_not_the_default", func(t *testing.T) {
		NewDBClientOperationDuration(system, "ports", "db.internal", 3306, 3306).Record("", "", "", nil, time.Millisecond)
		require.Equal(t, uint64(1), observed("ports", "", "", "", "", "db.internal", "").GetSampleCount())

		NewDBClientOperationDuration(system, "ports", "", 3307, 3306).Record("", "", "", nil, time.Millisecond)
		require.Equal(t, uint64(1), observed("ports", "", "", "", "", "", "").GetSampleCount())
	})

	t.Run("a_failure_carries_its_code_or_its_class", func(t *testing.T) {
		client := NewDBClientOperationDuration(system, "failures", "", 0, 0)
		failed := func(statusCode, errorType string) uint64 {
			return observed("failures", "", "", statusCode, errorType, "", "").GetSampleCount()
		}

		client.Record("", "", "1062", errors.New("Duplicate entry"), time.Millisecond)
		require.Equal(t, uint64(1), failed("1062", "1062"))

		client.Record("", "", "", errors.Wrap(context.Canceled, "failed to list"), time.Millisecond)
		require.Equal(t, uint64(1), failed("", errorTypeCanceled))

		client.Record("", "", "", errors.Wrap(context.DeadlineExceeded, "failed to list"), time.Millisecond)
		client.Record("", "", "", &net.OpError{Op: "read", Err: os.ErrDeadlineExceeded}, time.Millisecond)
		require.Equal(t, uint64(2), failed("", errorTypeTimeout))

		client.Record("", "", "", errors.New("invalid connection"), time.Millisecond)
		require.Equal(t, uint64(1), failed("", valueOther))
	})

	problems, err := testutil.CollectAndLint(dbClientOperationDuration)
	require.NoError(t, err)
	require.Empty(t, problems, "the metric is named and described the way Prometheus asks")
}
