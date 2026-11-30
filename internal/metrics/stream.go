package metrics

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// The transports a stream is counted under, the values of the transport
// label: an event stream and the WebSocket connection of a stream, named the
// way the OpenTelemetry semantic conventions name the two for SignalR, and a
// gRPC stream.
const (
	TransportServerSentEvents = "server_sent_events"
	TransportWebSockets       = "web_sockets"
	TransportGRPC             = "grpc"
)

// The labels of the stream metrics, and the values of the status one: how a
// stream ended, in the conventions' words for a SignalR connection.
const (
	labelTransport = "transport"
	labelStatus    = "status"

	statusNormalClosure = "normal_closure"
	statusAppShutdown   = "app_shutdown"
)

// The stream metrics count the long-lived connections the server holds — an
// event stream, a WebSocket connection, a gRPC stream — the way the
// conventions count the connections of SignalR: how many are open, and how
// long each lasted once it is over. A stream is also the request or the call
// it arrived as, and is timed as one where requests and calls are; what these
// add is the view of the connections themselves, which the duration of a
// request that never ends does not give while the stream is open.
//
// The buckets are the ones the conventions advise for the duration of a
// connection.
var (
	streamActiveConnections = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "gst_stream_active_connections",
		Help: "Number of streams that are currently open on the server.",
	}, []string{labelTransport})

	streamConnectionDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "gst_stream_connection_duration_seconds",
		Help:    "The duration of streams on the server.",
		Buckets: []float64{0.01, 0.02, 0.05, 0.1, 0.2, 0.5, 1, 2, 5, 10, 30, 60, 120, 300},
	}, []string{labelTransport, labelStatus})
)

// init gives every transport its count of open streams from the start, at
// zero.
func init() {
	for _, transport := range []string{TransportServerSentEvents, TransportWebSockets, TransportGRPC} {
		streamActiveConnections.WithLabelValues(transport)
	}
}

// StreamOpened counts a stream of transport that opened just now, and returns
// the function its owner calls once, when the stream is over: it takes the
// stream out of the count and records how long it lasted, as a stream the
// shutdown of the server ended when shutdown says so and as one that closed
// normally otherwise.
func StreamOpened(transport string) (closed func(shutdown bool)) {
	active := streamActiveConnections.WithLabelValues(transport)
	active.Inc()
	opened := time.Now()
	return func(shutdown bool) {
		active.Dec()
		status := statusNormalClosure
		if shutdown {
			status = statusAppShutdown
		}
		streamConnectionDuration.WithLabelValues(transport, status).Observe(time.Since(opened).Seconds())
	}
}
