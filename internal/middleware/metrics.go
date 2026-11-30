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
)

// The labels of requestDuration: the attributes the OpenTelemetry semantic
// conventions give http.server.request.duration, written the way Prometheus
// writes a name. The error type is the one label it shares with the metrics
// of other packages, see metrics.LabelErrorType.
const (
	labelRequestMethod      = "http_request_method"
	labelURLScheme          = "url_scheme"
	labelRoute              = "http_route"
	labelResponseStatusCode = "http_response_status_code"
	labelProtocolVersion    = "network_protocol_version"
)

// methodQuery is the QUERY method, the one method the conventions know that
// net/http names no constant for.
const methodQuery = "QUERY"

// methodOther is the method label of a request whose method is none of
// those the conventions know (see knownMethod), their _OTHER.
const methodOther = "_OTHER"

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
var requestDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
	Name:    "http_server_request_duration_seconds",
	Help:    "Duration of HTTP server requests.",
	Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.25, 0.5, 0.75, 1, 2.5, 5, 7.5, 10},
}, []string{labelRequestMethod, labelURLScheme, labelRoute, labelResponseStatusCode, metrics.LabelErrorType, labelProtocolVersion})

// activeRequests counts the requests the listener is answering right now, a
// stream for as long as it is open among them, the conventions'
// http.server.active_requests: by method and by the scheme the request
// arrived over, which is all a request is known by before a route served it.
var activeRequests = promauto.NewGaugeVec(prometheus.GaugeOpts{
	Name: "http_server_active_requests",
	Help: "Number of active HTTP server requests.",
}, []string{labelRequestMethod, labelURLScheme})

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
// its labels name them and which took elapsed, in requestDuration.
func observeRequest(c *gin.Context, method, scheme string, elapsed time.Duration) {
	status := c.Writer.Status()
	code := strconv.Itoa(status)
	var errorType string
	if status >= http.StatusInternalServerError {
		errorType = code
	}
	requestDuration.
		WithLabelValues(method, scheme, c.FullPath(), code, errorType, protocolVersion(c.Request)).
		Observe(elapsed.Seconds())
}

// knownMethod returns method when it is one the conventions know — the
// methods of RFC 9110, PATCH and QUERY — and methodOther for any other: the
// method of a request is whatever its client wrote, and a label taking it as
// it comes would let a client grow the series without bound.
func knownMethod(method string) string {
	switch method {
	case http.MethodConnect, http.MethodDelete, http.MethodGet, http.MethodHead, http.MethodOptions,
		http.MethodPatch, http.MethodPost, http.MethodPut, http.MethodTrace, methodQuery:
		return method
	}
	return methodOther
}

// protocolVersion returns the version of HTTP r spoke the way the
// conventions write one — 1.0, 1.1, 2 or 3 — and nothing for a version that
// is none of them, which no listener serves.
func protocolVersion(r *http.Request) string {
	switch r.ProtoMajor {
	case 1:
		if r.ProtoMinor == 0 {
			return "1.0"
		}
		return "1.1"
	case 2:
		return "2"
	case 3:
		return "3"
	}
	return ""
}
