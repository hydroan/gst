package inflight

import (
	"testing"

	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/internal/metrics"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
)

// TestRejectedCountsTheRefusalsOfEachTransport pins what
// gst_requests_rejected_total counts: a request refused for the limit, under
// the transport it arrived over, and no request that got its slot.
func TestRejectedCountsTheRefusalsOfEachTransport(t *testing.T) {
	original := config.App.Server.MaxInFlightRequests
	config.App.Server.MaxInFlightRequests = 1
	t.Cleanup(func() { config.App.Server.MaxInFlightRequests = original })
	refused := func(transport string) float64 { return testutil.ToFloat64(rejected.WithLabelValues(transport)) }
	httpBefore, grpcBefore := refused(metrics.TransportHTTP), refused(metrics.TransportGRPC)

	require.True(t, TryAcquire(metrics.TransportHTTP))
	t.Cleanup(Release)
	require.False(t, TryAcquire(metrics.TransportGRPC))
	require.False(t, TryAcquire(metrics.TransportGRPC))
	require.False(t, TryAcquire(metrics.TransportHTTP))

	require.InDelta(t, 1, refused(metrics.TransportHTTP)-httpBefore, 0)
	require.InDelta(t, 2, refused(metrics.TransportGRPC)-grpcBefore, 0)
}

// TestRejectedCountsUnderTheTransportsDashboardsQuery pins the values of the
// transport label gst_requests_rejected_total carries from the start, the
// ones a dashboard queries the refusals by: http and grpc.
func TestRejectedCountsUnderTheTransportsDashboardsQuery(t *testing.T) {
	families, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	var transports []string
	for _, family := range families {
		if family.GetName() != "gst_requests_rejected_total" {
			continue
		}
		for _, series := range family.GetMetric() {
			for _, label := range series.GetLabel() {
				if label.GetName() == metrics.LabelTransport {
					transports = append(transports, label.GetValue())
				}
			}
		}
	}
	require.ElementsMatch(t, []string{"http", "grpc"}, transports)
}
