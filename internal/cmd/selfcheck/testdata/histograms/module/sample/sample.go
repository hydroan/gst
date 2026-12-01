// Package sample builds histograms each of the ways the check reports, and
// the metrics it leaves alone.
package sample

import (
	"example.com/module/internal/metrics"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	registered = promauto.NewHistogramVec(prometheus.HistogramOpts{Name: "registered_duration_seconds"}, nil)
	plain      = prometheus.NewHistogram(prometheus.HistogramOpts{Name: "plain_duration_seconds"})
	elsewhere  = promauto.With(nil).NewHistogramVec(prometheus.HistogramOpts{Name: "elsewhere_duration_seconds"}, nil)
	single     = promauto.With(nil).NewHistogram(prometheus.HistogramOpts{Name: "single_duration_seconds"})

	native = metrics.NewHistogramVec(prometheus.HistogramOpts{Name: "native_duration_seconds"}, nil)
	gauge  = promauto.NewGaugeVec(prometheus.GaugeOpts{Name: "samples"}, nil)
	local  = NewHistogramVec("local_duration_seconds")
)

// NewHistogramVec is a function of the package's own named like a
// constructor of client_golang's.
func NewHistogramVec(name string) string { return name }
