package ratelimit

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// labelTransport is the label of rejected.
const labelTransport = "transport"

// rejected counts the requests the limiters refused, by the transport each
// arrived over. A request refused is answered like any other its listener
// answers, 429 or ResourceExhausted, and is timed with the rest; the count
// is what says a limit is being reached. It carries neither the key nor the
// limiter: the keys of a limit are as many as its clients.
var rejected = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "gst_ratelimit_rejected_total",
	Help: "Total requests refused because their key had spent the bucket of a rate limiter, by the transport they arrived over.",
}, []string{labelTransport})
