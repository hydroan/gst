package sse

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// The hubs of the process count what they publish and what they lose, the
// way each hub does for itself (see HubStats): an event a subscriber's full
// buffer cost it never reaches that subscriber, and nothing else reports the
// loss. The count of the events published is what the count of the lost ones
// is read against.
var (
	eventsPublishedTotal = promauto.NewCounter(prometheus.CounterOpts{
		Name: "gst_sse_events_published_total",
		Help: "Total events published to the hubs.",
	})
	eventsDroppedTotal = promauto.NewCounter(prometheus.CounterOpts{
		Name: "gst_sse_events_dropped_total",
		Help: "Total events a subscriber of a hub lost to its full buffer.",
	})
)
