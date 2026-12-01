// Package promauto stands in for client_golang's promauto package in the
// fixture, the way the prometheus stand-in does for its package.
package promauto

import "github.com/prometheus/client_golang/prometheus"

type Factory struct{}

func With(r prometheus.Registerer) Factory { return Factory{} }

func NewHistogram(opts prometheus.HistogramOpts) *prometheus.Histogram {
	return prometheus.NewHistogram(opts)
}

func NewHistogramVec(opts prometheus.HistogramOpts, labels []string) *prometheus.HistogramVec {
	return prometheus.NewHistogramVec(opts, labels)
}

func NewGaugeVec(opts prometheus.GaugeOpts, labels []string) *prometheus.GaugeVec {
	return prometheus.NewGaugeVec(opts, labels)
}

func (Factory) NewHistogram(opts prometheus.HistogramOpts) *prometheus.Histogram {
	return prometheus.NewHistogram(opts)
}

func (Factory) NewHistogramVec(opts prometheus.HistogramOpts, labels []string) *prometheus.HistogramVec {
	return prometheus.NewHistogramVec(opts, labels)
}
