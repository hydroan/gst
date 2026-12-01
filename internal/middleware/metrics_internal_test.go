package middleware

import (
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"syscall"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/internal/logger"
	"github.com/hydroan/gst/internal/metrics"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	io_prometheus_client "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
)

// methodQuery is the QUERY method, which net/http names no constant for.
const methodQuery = "QUERY"

// TestRequestsAreTimedInTheRequestDuration pins
// http_server_request_duration_seconds, the conventions'
// http.server.request.duration: every request the listener answered is one
// observation, labeled by its method, by the scheme it arrived over, by the
// pattern of the route that served it, by the status it was answered with
// and by the version of HTTP it spoke. A method the conventions do not know
// is _OTHER, a request no route matched has no route, and a status of 500 or
// above is the request's error type as well.
func TestRequestsAreTimedInTheRequestDuration(t *testing.T) {
	gin.SetMode(gin.TestMode)
	originalLogger := logger.HTTP
	logger.HTTP = zap.NewNop()
	t.Cleanup(func() { logger.HTTP = originalLogger })

	router := gin.New()
	router.Use(accessLogger())
	router.Handle(http.MethodGet, "/api/timed-samples/:id", func(c *gin.Context) { c.Status(http.StatusOK) })
	router.Handle(methodQuery, "/api/timed-samples/:id", func(c *gin.Context) { c.Status(http.StatusOK) })
	router.Handle("PURGE", "/api/timed-samples/:id", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	router.Handle(http.MethodPost, "/api/timed-samples", func(c *gin.Context) { c.Status(http.StatusServiceUnavailable) })

	for name, tt := range map[string]struct {
		method, target string
		over           func(r *http.Request)
		want           prometheus.Labels
	}{
		"a request a route served": {
			method: http.MethodGet, target: "/api/timed-samples/7",
			want: prometheus.Labels{
				metrics.LabelHTTPRequestMethod: "GET", labelURLScheme: "http", labelRoute: "/api/timed-samples/:id",
				metrics.LabelHTTPResponseStatusCode: "200", metrics.LabelErrorType: "", metrics.LabelNetworkProtocolVersion: "1.1",
			},
		},
		"the QUERY method, which the conventions know": {
			method: methodQuery, target: "/api/timed-samples/7",
			want: prometheus.Labels{
				metrics.LabelHTTPRequestMethod: "QUERY", labelURLScheme: "http", labelRoute: "/api/timed-samples/:id",
				metrics.LabelHTTPResponseStatusCode: "200", metrics.LabelErrorType: "", metrics.LabelNetworkProtocolVersion: "1.1",
			},
		},
		"a method the conventions do not know": {
			method: "PURGE", target: "/api/timed-samples/7",
			want: prometheus.Labels{
				metrics.LabelHTTPRequestMethod: "_OTHER", labelURLScheme: "http", labelRoute: "/api/timed-samples/:id",
				metrics.LabelHTTPResponseStatusCode: "204", metrics.LabelErrorType: "", metrics.LabelNetworkProtocolVersion: "1.1",
			},
		},
		"a request no route matched": {
			method: http.MethodGet, target: "/api/timed-samples-of-no-route/7",
			want: prometheus.Labels{
				metrics.LabelHTTPRequestMethod: "GET", labelURLScheme: "http", labelRoute: "",
				metrics.LabelHTTPResponseStatusCode: "404", metrics.LabelErrorType: "", metrics.LabelNetworkProtocolVersion: "1.1",
			},
		},
		"a failure of the server's own": {
			method: http.MethodPost, target: "/api/timed-samples",
			want: prometheus.Labels{
				metrics.LabelHTTPRequestMethod: "POST", labelURLScheme: "http", labelRoute: "/api/timed-samples",
				metrics.LabelHTTPResponseStatusCode: "503", metrics.LabelErrorType: "503", metrics.LabelNetworkProtocolVersion: "1.1",
			},
		},
		"a request over TLS speaking HTTP/2": {
			method: http.MethodGet, target: "/api/timed-samples/7",
			over: func(r *http.Request) {
				r.TLS = &tls.ConnectionState{}
				r.Proto, r.ProtoMajor, r.ProtoMinor = "HTTP/2.0", 2, 0
			},
			want: prometheus.Labels{
				metrics.LabelHTTPRequestMethod: "GET", labelURLScheme: "https", labelRoute: "/api/timed-samples/:id",
				metrics.LabelHTTPResponseStatusCode: "200", metrics.LabelErrorType: "", metrics.LabelNetworkProtocolVersion: "2",
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			observed := func() uint64 { return histogramCount(t, requestDuration.With(tt.want)) }
			before := observed()

			r := httptest.NewRequest(tt.method, tt.target, nil)
			if tt.over != nil {
				tt.over(r)
			}
			router.ServeHTTP(httptest.NewRecorder(), r)

			require.Equal(t, before+1, observed())
		})
	}

	problems, err := testutil.CollectAndLint(requestDuration)
	require.NoError(t, err)
	require.Empty(t, problems, "the metric is named and described the way Prometheus asks")
}

// TestTheDurationOfASampledRequestNamesItsTrace pins the exemplars of
// http_server_request_duration_seconds: the duration of a request whose trace
// is sampled carries the trace id as its exemplar, and the duration of a
// request of a trace that is not sampled, or of no trace, carries none.
func TestTheDurationOfASampledRequestNamesItsTrace(t *testing.T) {
	gin.SetMode(gin.TestMode)
	originalLogger := logger.HTTP
	logger.HTTP = zap.NewNop()
	t.Cleanup(func() { logger.HTTP = originalLogger })
	router := gin.New()
	router.Use(accessLogger())
	router.GET("/api/traced-samples", func(c *gin.Context) { c.Status(http.StatusOK) })
	router.GET("/api/untraced-samples", func(c *gin.Context) { c.Status(http.StatusOK) })
	traceID, err := trace.TraceIDFromHex("0af7651916cd43dd8448eb211c80319c")
	require.NoError(t, err)
	spanID, err := trace.SpanIDFromHex("b7ad6b7169203331")
	require.NoError(t, err)
	serve := func(target string, flags trace.TraceFlags) *io_prometheus_client.Histogram {
		span := trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: spanID, TraceFlags: flags})
		r := httptest.NewRequest(http.MethodGet, target, nil)
		router.ServeHTTP(httptest.NewRecorder(), r.WithContext(trace.ContextWithSpanContext(r.Context(), span)))
		return histogramOf(t, requestDuration.With(prometheus.Labels{
			metrics.LabelHTTPRequestMethod: "GET", labelURLScheme: "http", labelRoute: target,
			metrics.LabelHTTPResponseStatusCode: "200", metrics.LabelErrorType: "", metrics.LabelNetworkProtocolVersion: "1.1",
		}))
	}

	require.Equal(t, []string{"0af7651916cd43dd8448eb211c80319c"}, exemplarTraceIDs(serve("/api/traced-samples", trace.FlagsSampled)))

	require.Empty(t, exemplarTraceIDs(serve("/api/untraced-samples", 0)), "a trace that is not sampled is no exemplar")
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/untraced-samples", nil))
	require.Empty(t, exemplarTraceIDs(serve("/api/untraced-samples", 0)), "nor is a request of no trace")
}

// TestRequestsInFlightAreCountedInTheActiveRequests pins
// http_server_active_requests, the conventions' http.server.active_requests:
// a request counts, under its method and the scheme it arrived over, from
// the moment the listener has it until it is answered, and a panic past the
// logger takes it out of the count as an answer does.
func TestRequestsInFlightAreCountedInTheActiveRequests(t *testing.T) {
	gin.SetMode(gin.TestMode)
	originalLogger := logger.HTTP
	logger.HTTP = zap.NewNop()
	t.Cleanup(func() { logger.HTTP = originalLogger })
	inFlight := func() float64 {
		return testutil.ToFloat64(activeRequests.WithLabelValues(http.MethodGet, "http"))
	}

	var during float64
	router := gin.New()
	router.Use(accessLogger())
	router.GET("/api/held-samples", func(c *gin.Context) {
		during = inFlight()
		c.Status(http.StatusOK)
	})
	router.GET("/api/failing-samples", func(*gin.Context) { panic("probe failed") })
	before := inFlight()

	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/held-samples", nil))
	require.InDelta(t, before+1, during, 0, "a request counts while it is being answered")
	require.InDelta(t, before, inFlight(), 0, "and no longer once it is")

	require.Panics(t, func() {
		router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/failing-samples", nil))
	})
	require.InDelta(t, before, inFlight(), 0, "a panic past the logger takes the request out of the count as well")

	problems, err := testutil.CollectAndLint(activeRequests)
	require.NoError(t, err)
	require.Empty(t, problems, "the metric is named and described the way Prometheus asks")
}

// TestPanicsTheListenerRecoveredFromAreCounted pins the HTTP listener's part
// of gst_panics_recovered_total, on the default registry, the one the metrics
// endpoint serves: a panic of a handler counts once; a connection its client
// broke, which gin's recovery answers before the listener's own runs, does
// not.
func TestPanicsTheListenerRecoveredFromAreCounted(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recoveredFrom := func() float64 {
		families, err := prometheus.DefaultGatherer.Gather()
		require.NoError(t, err)
		for _, family := range families {
			if family.GetName() != "gst_panics_recovered_total" {
				continue
			}
			for _, series := range family.GetMetric() {
				if series.GetLabel()[0].GetValue() == metrics.KindHTTP {
					return series.GetCounter().GetValue()
				}
			}
		}
		require.Fail(t, "gst_panics_recovered_total has no series of the HTTP listener on the default registry")
		return 0
	}
	router := gin.New()
	router.Use(recoveryWithTracing(nil, false))
	router.GET("/api/failing-samples", func(*gin.Context) { panic("probe failed") })
	router.GET("/api/gone-samples", func(*gin.Context) {
		panic(&net.OpError{Op: "write", Err: os.NewSyscallError("write", syscall.EPIPE)})
	})
	before := recoveredFrom()

	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/failing-samples", nil))
	require.InDelta(t, before+1, recoveredFrom(), 0)

	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/gone-samples", nil))
	require.InDelta(t, before+1, recoveredFrom(), 0, "a connection its client broke is no panic of a handler")
}

// histogramCount returns how many observations the series holds.
func histogramCount(t *testing.T, series prometheus.Observer) uint64 {
	t.Helper()
	return histogramOf(t, series).GetSampleCount()
}

// histogramOf returns what the series of a histogram holds, having checked
// that it is a native histogram as well as a classic one.
func histogramOf(t *testing.T, series prometheus.Observer) *io_prometheus_client.Histogram {
	t.Helper()
	histogram, ok := series.(prometheus.Metric)
	require.True(t, ok, "a series of a histogram is a metric")
	var sample io_prometheus_client.Metric
	require.NoError(t, histogram.Write(&sample))
	require.NotNil(t, sample.GetHistogram().Schema, "the histogram is a native one as well")
	return sample.GetHistogram()
}

// exemplarTraceIDs returns the trace ids the buckets of histogram carry as
// exemplars.
func exemplarTraceIDs(histogram *io_prometheus_client.Histogram) []string {
	var ids []string
	for _, bucket := range histogram.GetBucket() {
		for _, label := range bucket.GetExemplar().GetLabel() {
			if label.GetName() == "trace_id" {
				ids = append(ids, label.GetValue())
			}
		}
	}
	return ids
}
