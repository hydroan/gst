package audit

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// writeFailuresTotal counts the events that never reached the sink. The
// operation such an event records has ended and its request was answered, so
// nothing else reports the gap in the security record; the count is what an
// alert watches.
var writeFailuresTotal = promauto.NewCounter(prometheus.CounterOpts{
	Name: "gst_audit_write_failures_total",
	Help: "Total audit entries that could not be written",
})
