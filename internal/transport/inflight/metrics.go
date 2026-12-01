package inflight

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// labelTransport is the label of rejected.
const labelTransport = "transport"

// rejected counts the requests TryAcquire refused, by the transport each
// arrived over. A request refused is answered like any other its listener
// could not serve, 503 or Unavailable, and is timed with the rest; the count
// is what tells the refusals of the limit from the failures of the work, and
// what says the limit is being reached.
var rejected = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "gst_requests_rejected_total",
	Help: "Total requests refused because the server was answering as many as server.max_in_flight_requests allows, by the transport they arrived over.",
}, []string{labelTransport})

// init gives each transport its count from the start, at zero.
func init() {
	for _, transport := range []string{TransportHTTP, TransportGRPC} {
		rejected.WithLabelValues(transport)
	}
}
