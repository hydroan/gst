package inflight

import (
	"testing"

	"github.com/hydroan/gst/config"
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
	httpBefore, grpcBefore := refused(TransportHTTP), refused(TransportGRPC)

	require.True(t, TryAcquire(TransportHTTP))
	t.Cleanup(Release)
	require.False(t, TryAcquire(TransportGRPC))
	require.False(t, TryAcquire(TransportGRPC))
	require.False(t, TryAcquire(TransportHTTP))

	require.InDelta(t, 1, refused(TransportHTTP)-httpBefore, 0)
	require.InDelta(t, 2, refused(TransportGRPC)-grpcBefore, 0)
}
