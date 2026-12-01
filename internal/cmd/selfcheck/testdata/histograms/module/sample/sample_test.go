package sample

import "github.com/prometheus/client_golang/prometheus"

// tried is a histogram a test builds to try the code on.
var tried = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "tried_duration_seconds"}, nil)
