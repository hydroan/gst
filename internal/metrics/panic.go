package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// The kinds of work a recovered panic is counted under, the values of the
// kind label: a request the HTTP listener answered, a call the gRPC server
// answered, a round of a cronjob, and the work of a leader.
const (
	KindHTTP    = "http"
	KindGRPC    = "grpc"
	KindCronjob = "cronjob"
	KindLeader  = "leader"
)

// labelKind is the label of panicsRecovered.
const labelKind = "kind"

// panicsRecovered counts the panics the framework recovered from. A panic
// recovered ends its work the way any failure of the work's own does, a
// request answered 500, a call answered Internal, a round or a tenure ended
// with an error, and so is told from none of them by the duration metrics;
// the count is what says the code has a defect, and what an alert watches.
var panicsRecovered = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "gst_panics_recovered_total",
	Help: "Total panics the framework recovered from, by the kind of work that panicked.",
}, []string{labelKind})

// init gives each kind its count from the start, at zero.
func init() {
	for _, kind := range []string{KindHTTP, KindGRPC, KindCronjob, KindLeader} {
		panicsRecovered.WithLabelValues(kind)
	}
}

// PanicRecovered counts a panic recovered from in work of kind.
func PanicRecovered(kind string) {
	panicsRecovered.WithLabelValues(kind).Inc()
}
