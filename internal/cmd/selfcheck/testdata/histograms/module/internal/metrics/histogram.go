// Package metrics declares the constructor the fixture's histograms are
// built by, in the one file that may call client_golang's.
package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

func NewHistogramVec(opts prometheus.HistogramOpts, labels []string) *prometheus.HistogramVec {
	return promauto.NewHistogramVec(opts, labels)
}
