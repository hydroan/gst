package main

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestCheckHistograms runs the check over a fixture module. Five histograms
// are reported: one built beside the framework's constructor, in another
// file of its package (internal/metrics/stream.go), and four built in
// another package (sample/sample.go) through promauto's functions,
// prometheus's own, and the methods of promauto's Factory. Nothing is
// reported for the constructor itself (internal/metrics/histogram.go), a
// histogram built by it, a gauge, a function of the package's own named like
// a constructor, or a histogram a test file builds (sample/sample_test.go).
func TestCheckHistograms(t *testing.T) {
	root, pkgs := loadFixture(t, "testdata/histograms/module")
	violations, err := checkHistograms(root, pkgs)
	require.NoError(t, err)
	const advice = " builds a histogram without a native one: build it with NewHistogramVec of internal/metrics (internal/metrics/histogram.go), the one constructor of the framework's histograms"
	require.Equal(t, []violation{
		{
			File:    "sample/sample.go",
			Message: "Call to github.com/prometheus/client_golang/prometheus.NewHistogram at sample/sample.go:13" + advice,
		},
		{
			File:    "internal/metrics/stream.go",
			Message: "Call to github.com/prometheus/client_golang/prometheus.NewHistogramVec at internal/metrics/stream.go:7" + advice,
		},
		{
			File:    "sample/sample.go",
			Message: "Call to github.com/prometheus/client_golang/prometheus/promauto.NewHistogram at sample/sample.go:15" + advice,
		},
		{
			File:    "sample/sample.go",
			Message: "Call to github.com/prometheus/client_golang/prometheus/promauto.NewHistogramVec at sample/sample.go:12" + advice,
		},
		{
			File:    "sample/sample.go",
			Message: "Call to github.com/prometheus/client_golang/prometheus/promauto.NewHistogramVec at sample/sample.go:14" + advice,
		},
	}, violations)
}
