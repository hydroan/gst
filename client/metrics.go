package client

import (
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/hydroan/gst/internal/metrics"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// What the port label of a request is read from when the address of its
// server names no port: the scheme a server is reached over TLS by, and the
// ports a server listens on by default with TLS and without.
const (
	schemeHTTPS      = "https"
	defaultPortHTTP  = "80"
	defaultPortHTTPS = "443"
)

// requestDuration times every request a client sends, the OpenTelemetry
// semantic conventions' http.client.request.duration: by method, by the
// address and the port of the server it was sent to, by the status it was
// answered with and by the version of HTTP the answer spoke. A request the
// server answered with a status of 400 or above carries that status as its
// error type as well; one that got no answer carries the class of its
// failure (see metrics.ErrorType), and neither a status nor a version.
//
// A request is the one a call of the client makes, timed from its sending to
// the headers of its answer: the redirects http.Client follows on the way
// are part of it, and the reading of the body — the events of an SSE stream,
// the content of a download, the messages of a stream after its handshake —
// is not.
//
// It is recorded where the client hands a request to its http.Client (see
// Client.sendRequest and Client.dialStream), not by client_golang's
// promhttp.InstrumentRoundTripperDuration: that one labels a request by code
// and method alone, and is a transport wrapped around the http.Client's own.
// net/http bounds the requests of an http.Client whose transport is not one
// of its own by a timer and a goroutine a request, and a request that runs
// out of the client's timeout then fails with one of several errors.
//
// The buckets are the ones the conventions advise for the metric.
var requestDuration = metrics.NewHistogramVec(prometheus.HistogramOpts{
	Name:    "http_client_request_duration_seconds",
	Help:    "Duration of HTTP client requests.",
	Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.25, 0.5, 0.75, 1, 2.5, 5, 7.5, 10},
}, []string{
	metrics.LabelHTTPRequestMethod, metrics.LabelServerAddress, metrics.LabelServerPort,
	metrics.LabelHTTPResponseStatusCode, metrics.LabelErrorType, metrics.LabelNetworkProtocolVersion,
})

// circuitBreakerRejected counts the requests the breaker of a client dropped
// before sending them (see WithCircuitBreaker), by the address and the port of
// the server they were meant for: while it grows, that server fails the
// requests of a client, and the client spares it some of them.
var circuitBreakerRejected = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "gst_client_circuit_breaker_rejected_total",
	Help: "Total requests the circuit breaker of an HTTP client dropped before sending them, by the server they were meant for.",
}, []string{metrics.LabelServerAddress, metrics.LabelServerPort})

// observeRequest records in requestDuration the request req, which took
// elapsed to be answered with rsp or, rsp being nil, to fail with err.
func observeRequest(req *http.Request, rsp *http.Response, err error, elapsed time.Duration) {
	var code, errorType, version string
	if rsp != nil {
		code = strconv.Itoa(rsp.StatusCode)
		if rsp.StatusCode >= http.StatusBadRequest {
			errorType = code
		}
		version = metrics.NetworkProtocolVersion(rsp.ProtoMajor, rsp.ProtoMinor)
	} else {
		errorType = metrics.ErrorType(err)
	}
	requestDuration.
		WithLabelValues(metrics.HTTPRequestMethod(req.Method), req.URL.Hostname(), serverPort(req.URL), code, errorType, version).
		Observe(elapsed.Seconds())
}

// serverPort returns the port label of the server at u: the port u names, or
// else the one its scheme stands for.
func serverPort(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}
	if u.Scheme == schemeHTTPS {
		return defaultPortHTTPS
	}
	return defaultPortHTTP
}
