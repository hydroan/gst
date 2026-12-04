package circuitbreaker

import (
	"github.com/hydroan/gst/internal/metrics"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// rejected counts the calls the breakers dropped before sending them, by the
// transport of the client that meant to send them and the address and the
// port of the server they were meant for: while it grows, that server fails
// the calls of a client, and the client spares it some of them.
var rejected = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "gst_client_circuit_breaker_rejected_total",
	Help: "Total calls the circuit breaker of a client dropped before sending them, by the transport of the client and the server they were meant for.",
}, []string{metrics.LabelTransport, metrics.LabelServerAddress, metrics.LabelServerPort})
