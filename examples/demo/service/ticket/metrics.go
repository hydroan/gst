package ticket

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// ticketsCreated counts the tickets filed, a metric of the project's own. The
// framework serves the default Prometheus registry at /metrics, its own
// metrics among it, and a metric registers there as promauto builds it: the
// project writes nothing else for it to be scraped. The name leads with the
// application and ends the way Prometheus asks of a counter.
var ticketsCreated = promauto.NewCounter(prometheus.CounterOpts{
	Name: "demo_tickets_created_total",
	Help: "Total tickets filed.",
})
