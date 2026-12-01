package metrics_test

import (
	"math"
	"slices"
	"testing"

	"github.com/hydroan/gst/internal/metrics"
	"github.com/prometheus/client_golang/prometheus"
	io_prometheus_client "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"
)

// TestNewHistogramVecBuildsANativeHistogramBesideTheClassicBuckets pins what
// NewHistogramVec builds: a histogram on the default registry, the one the
// metrics endpoint serves, holding the classic buckets its options name, as
// they are, and beside them a native histogram whose buckets grow by a
// factor of 1.1 at most, the schema Prometheus numbers 3, and which widens
// its buckets rather than hold more than a hundred of them.
func TestNewHistogramVecBuildsANativeHistogramBesideTheClassicBuckets(t *testing.T) {
	durations := metrics.NewHistogramVec(prometheus.HistogramOpts{
		Name: "sample_duration_seconds", Help: "Duration of samples.", Buckets: []float64{0.1, 1},
	}, []string{"kind"})
	histogram := durations.WithLabelValues("sample")

	histogram.Observe(0.5)
	families, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	require.True(t, slices.ContainsFunc(families, func(family *io_prometheus_client.MetricFamily) bool {
		return family.GetName() == "sample_duration_seconds"
	}), "the histogram is on the default registry")
	held := histogramOf(t, histogram)
	require.Len(t, held.GetBucket(), 2, "the classic buckets stay")
	require.NotNil(t, held.Schema, "a native histogram is beside them")
	require.EqualValues(t, 3, held.GetSchema(), "its buckets grow by a factor of 1.1 at most")

	// Observations spread over more buckets of that width than a series
	// holds: eight orders of magnitude, over two hundred buckets.
	for i := range 2000 {
		histogram.Observe(1e-6 * math.Pow(1.01, float64(i)))
	}
	held = histogramOf(t, histogram)
	var buckets uint32
	for _, span := range held.GetPositiveSpan() {
		buckets += span.GetLength()
	}
	require.LessOrEqual(t, buckets, uint32(100), "a series holds a hundred buckets at most")
	require.Less(t, held.GetSchema(), int32(3), "and widens them to stay under it")
	require.Equal(t, uint64(2001), held.GetSampleCount())
}

// TestObserveWithExemplarNamesTheTraceOfASampledObservation pins the
// exemplars of the histograms: an observation of a sampled trace carries the
// trace id as its exemplar, under trace_id, on the bucket it fell in; an
// observation of a trace that is not sampled, or of no trace, is recorded
// with none; and an observer that keeps no exemplars is handed the
// observation as it is.
func TestObserveWithExemplarNamesTheTraceOfASampledObservation(t *testing.T) {
	durations := prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: "sample_traced_duration_seconds", Help: "Duration of traced samples.", Buckets: []float64{1},
	}, []string{"kind"})
	traceID, err := trace.TraceIDFromHex("0af7651916cd43dd8448eb211c80319c")
	require.NoError(t, err)
	spanID, err := trace.SpanIDFromHex("b7ad6b7169203331")
	require.NoError(t, err)
	span := func(flags trace.TraceFlags) trace.SpanContext {
		return trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: spanID, TraceFlags: flags})
	}

	sampled := durations.WithLabelValues("sampled")
	metrics.ObserveWithExemplar(sampled, 0.5, span(trace.FlagsSampled))
	held := histogramOf(t, sampled)
	require.Equal(t, uint64(1), held.GetSampleCount())
	exemplar := held.GetBucket()[0].GetExemplar()
	require.NotNil(t, exemplar, "the observation of a sampled trace has an exemplar")
	require.Len(t, exemplar.GetLabel(), 1)
	require.Equal(t, "trace_id", exemplar.GetLabel()[0].GetName())
	require.Equal(t, "0af7651916cd43dd8448eb211c80319c", exemplar.GetLabel()[0].GetValue())
	require.InDelta(t, 0.5, exemplar.GetValue(), 0)

	plain := durations.WithLabelValues("not sampled")
	metrics.ObserveWithExemplar(plain, 0.5, span(0))
	metrics.ObserveWithExemplar(plain, 0.5, trace.SpanContext{})
	held = histogramOf(t, plain)
	require.Equal(t, uint64(2), held.GetSampleCount())
	require.Nil(t, held.GetBucket()[0].GetExemplar(), "an observation of no sampled trace has no exemplar")

	var observed []float64
	metrics.ObserveWithExemplar(prometheus.ObserverFunc(func(seconds float64) { observed = append(observed, seconds) }), 0.5, span(trace.FlagsSampled))
	require.Equal(t, []float64{0.5}, observed, "an observer that keeps no exemplars records the observation as it is")
}

// histogramOf returns what the series of a histogram holds.
func histogramOf(t *testing.T, series prometheus.Observer) *io_prometheus_client.Histogram {
	t.Helper()

	metric, ok := series.(prometheus.Metric)
	require.True(t, ok, "a series of a histogram is a metric")
	var sample io_prometheus_client.Metric
	require.NoError(t, metric.Write(&sample))
	return sample.GetHistogram()
}
