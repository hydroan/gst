package middleware

import (
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/internal/metrics"
	"github.com/hydroan/gst/internal/requestctx"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"go.opentelemetry.io/otel/trace"
)

// The labels of requestDuration that only a request served carries, the
// attributes the OpenTelemetry semantic conventions give
// http.server.request.duration written the way Prometheus writes a name. The
// rest of its labels are the ones it shares with the metrics of other
// packages, see the metrics package.
const (
	labelURLScheme = "url_scheme"
	labelRoute     = "http_route"
)

// requestDuration times every request the listener answered, the
// conventions' http.server.request.duration: by method, by the scheme the
// request arrived over, by the pattern of the route that served it, by the
// status it was answered with, and by the version of HTTP it spoke. A
// request no route matched has no pattern, and its route label is empty:
// the path a client asked for is the client's to choose, and would grow the
// series without bound. A response of the server's own failure, a status of
// 500 or above, carries that status as its error type as well.
//
// The buckets are the ones the conventions advise for the metric.
var requestDuration = metrics.NewHistogramVec(prometheus.HistogramOpts{
	Name:    "http_server_request_duration_seconds",
	Help:    "Duration of HTTP server requests.",
	Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.25, 0.5, 0.75, 1, 2.5, 5, 7.5, 10},
}, []string{
	metrics.LabelHTTPRequestMethod, labelURLScheme, labelRoute,
	metrics.LabelHTTPResponseStatusCode, metrics.LabelErrorType, metrics.LabelNetworkProtocolVersion,
})

// activeRequests counts the requests the listener is answering right now, a
// stream for as long as it is open among them, the conventions'
// http.server.active_requests: by method and by the scheme the request
// arrived over, which is all a request is known by before a route served it.
var activeRequests = promauto.NewGaugeVec(prometheus.GaugeOpts{
	Name: "http_server_active_requests",
	Help: "Number of active HTTP server requests.",
}, []string{metrics.LabelHTTPRequestMethod, labelURLScheme})

// requestScheme returns the scheme label of the request c: https for one
// that arrived over TLS, directly or as the forwarding headers of a proxy in
// front declare (see requestctx.GinTLS), http otherwise.
func requestScheme(c *gin.Context) string {
	if requestctx.GinTLS(c) {
		return "https"
	}
	return "http"
}

// observeRequest records the request c answered, of method and scheme as
// its labels name them and which took elapsed, in requestDuration, the trace
// id of span its exemplar when the trace is sampled (see
// metrics.ObserveWithExemplar).
func observeRequest(c *gin.Context, method, scheme string, elapsed time.Duration, span trace.SpanContext) {
	status := c.Writer.Status()
	code := strconv.Itoa(status)
	var errorType string
	if status >= http.StatusInternalServerError {
		errorType = code
	}
	metrics.ObserveWithExemplar(requestDuration.WithLabelValues(
		method, scheme, c.FullPath(), code, errorType,
		metrics.NetworkProtocolVersion(c.Request.ProtoMajor, c.Request.ProtoMinor),
	), elapsed.Seconds(), span)
}
