package dcache

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// labelCache labels a series with the replicated cache it counts for, named
// by its value type.
const labelCache = "cache"

// The events a replicated cache did not get to its peers: a set or a delete
// it applied to its own store and could not publish, which leaves the peers
// holding what they held. An instance that lost events and the peers it lost
// them for go on answering, each from its own store, so the two counts are
// what tells that the instances have stopped agreeing.
var (
	// eventsDroppedTotal counts the events dropped before they were sent,
	// the pool that publishes them being full.
	eventsDroppedTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gst_dcache_events_dropped_total",
		Help: "Total set and delete events a replicated cache dropped because its publishing pool was full.",
	}, []string{labelCache})

	// eventsFailedTotal counts the events Kafka did not take.
	eventsFailedTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gst_dcache_events_failed_total",
		Help: "Total set and delete events a replicated cache failed to publish to Kafka.",
	}, []string{labelCache})
)
