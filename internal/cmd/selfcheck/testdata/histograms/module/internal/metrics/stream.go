package metrics

import "github.com/prometheus/client_golang/prometheus"

// streamDuration is built beside the constructor, in another file of its
// package, and not by it.
var streamDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "stream_duration_seconds"}, nil)
