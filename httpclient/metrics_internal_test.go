package httpclient

import (
	"net/http"
	"testing"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/prometheus/client_golang/prometheus"
	io_prometheus_client "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/require"
)

// TestObserveRequestNamesThePortTheSchemeStandsFor pins the port label of a
// request sent to a server whose address names no port: 80 for a server
// reached without TLS and 443 for one reached with it, and the port the
// address names where it names one.
func TestObserveRequestNamesThePortTheSchemeStandsFor(t *testing.T) {
	for target, wantPort := range map[string]string{
		"http://plain.metrics.internal/api/samples":       "80",
		"https://secure.metrics.internal/api/samples":     "443",
		"https://named.metrics.internal:8443/api/samples": "8443",
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, target, nil)
		require.NoError(t, err)

		observeRequest(req, nil, errors.New("no route to host"), time.Millisecond)

		series, ok := requestDuration.
			WithLabelValues(http.MethodGet, req.URL.Hostname(), wantPort, "", "_OTHER", "").(prometheus.Metric)
		require.True(t, ok, "a series of a histogram is a metric")
		var sample io_prometheus_client.Metric
		require.NoError(t, series.Write(&sample))
		require.Equal(t, uint64(1), sample.GetHistogram().GetSampleCount(), target)
	}
}
