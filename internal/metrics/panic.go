package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// The kinds of work a recovered panic is counted under, the values of the
// kind label: a request the HTTP listener answered, a call the gRPC server
// answered, a round of a cronjob, the work of a leader, the work run under a
// lock, a login observer, and a goroutine of a replicated cache.
const (
	KindHTTP          = "http"
	KindGRPC          = "grpc"
	KindCronjob       = "cronjob"
	KindLeader        = "leader"
	KindLock          = "lock"
	KindLoginObserver = "login_observer"
	KindDcache        = "dcache"
)

// labelKind is the label of panicsRecovered.
const labelKind = "kind"

// panicsRecovered counts the panics the framework recovered from, wherever it
// runs the code of a project. A panic recovered ends its work the way any
// failure of the work's own does, a request answered 500, a call answered
// Internal, a round, a tenure or the work under a lock ended with an error, and
// so is told from none of them by the duration metrics; the count is what says
// the code has a defect, and what an alert watches.
var panicsRecovered = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "gst_panics_recovered_total",
	Help: "Total panics the framework recovered from, by the kind of work that panicked.",
}, []string{labelKind})

// init gives each kind its count from the start, at zero.
func init() {
	for _, kind := range []string{KindHTTP, KindGRPC, KindCronjob, KindLeader, KindLock, KindLoginObserver, KindDcache} {
		panicsRecovered.WithLabelValues(kind)
	}
}

// PanicRecovered counts a panic recovered from in work of kind.
func PanicRecovered(kind string) {
	panicsRecovered.WithLabelValues(kind).Inc()
}
