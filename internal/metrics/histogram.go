package metrics

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"go.opentelemetry.io/otel/trace"
)

// The settings of the native histogram every histogram of the framework
// carries beside its classic buckets (see NewHistogramVec): the factor a
// bucket grows by over the one before it, the most buckets a series holds
// before it widens them, and how long a series that widened its buckets goes
// before it starts over on narrow ones. They are the ones controller-runtime
// gives its histograms.
const (
	nativeHistogramBucketFactor     = 1.1
	nativeHistogramMaxBucketNumber  = 100
	nativeHistogramMinResetDuration = time.Hour
)

// NewHistogramVec builds the histogram opts and labelNames describe on the
// default registry, as promauto.NewHistogramVec does, with a native histogram
// beside the classic buckets opts names: a scraper that asks for native
// histograms reads the observations in buckets the series sized itself, and
// any other reads the classic buckets. Every histogram of the framework is
// built by it, which selfcheck holds the framework to, so that none goes
// without the native one.
func NewHistogramVec(opts prometheus.HistogramOpts, labelNames []string) *prometheus.HistogramVec {
	opts.NativeHistogramBucketFactor = nativeHistogramBucketFactor
	opts.NativeHistogramMaxBucketNumber = nativeHistogramMaxBucketNumber
	opts.NativeHistogramMinResetDuration = nativeHistogramMinResetDuration
	return promauto.NewHistogramVec(opts, labelNames)
}

// exemplarTraceID is the label an exemplar carries the trace id of its
// observation under, the name the OpenTelemetry specification gives it in
// the exemplars of Prometheus.
const exemplarTraceID = "trace_id"

// ObserveWithExemplar records seconds in observer, the series of a histogram,
// and where span belongs to a trace that is sampled gives the observation the
// id of the trace as its exemplar: what a scraper finds on the bucket the
// observation fell in, in OpenMetrics and in protobuf alike though not in the
// text format of Prometheus, and follows from a latency to the trace of one
// request that took it. The observation of a trace that is not sampled, which
// no backend holds, is recorded plain.
//
// The label of the exemplar is a constant and its value the 32 hexadecimal
// digits of a trace id, so the labels are ones client_golang accepts, which
// panics on labels it does not.
func ObserveWithExemplar(observer prometheus.Observer, seconds float64, span trace.SpanContext) {
	exemplar, ok := observer.(prometheus.ExemplarObserver)
	if !ok || !span.IsSampled() {
		observer.Observe(seconds)
		return
	}
	exemplar.ObserveWithExemplar(seconds, prometheus.Labels{exemplarTraceID: span.TraceID().String()})
}
