package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// The kinds of server a recovered panic is counted under, the values of the
// kind label: the HTTP listener and the gRPC server.
const (
	KindHTTP = "http"
	KindGRPC = "grpc"
)

// labelKind is the label of panicsRecovered.
const labelKind = "kind"

// panicsRecovered counts the panics the two servers recovered from. A panic
// recovered is answered the way any failure of the server's own is, a 500 or
// an Internal, and so is told from none of them by the duration metrics;
// the count is what says a handler has a defect, and what an alert watches.
var panicsRecovered = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "gst_panics_recovered_total",
	Help: "Total panics the server recovered from while answering a request or a call.",
}, []string{labelKind})

// init gives each kind its count from the start, at zero.
func init() {
	for _, kind := range []string{KindHTTP, KindGRPC} {
		panicsRecovered.WithLabelValues(kind)
	}
}

// PanicRecovered counts a panic the server of kind recovered from.
func PanicRecovered(kind string) {
	panicsRecovered.WithLabelValues(kind).Inc()
}
