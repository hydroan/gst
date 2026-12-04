package metrics_test

import (
	"testing"

	"github.com/hydroan/gst/internal/metrics"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
)

// TestRPCMethodDropsTheLeadingSlash pins the value rpc_method takes for the
// full method grpc-go gives a call: the service and the method without the
// slash it leads with.
func TestRPCMethodDropsTheLeadingSlash(t *testing.T) {
	require.Equal(t, "sample.v1.SampleService/Get", metrics.RPCMethod("/sample.v1.SampleService/Get"))
}

// TestRPCStatusCodeNamesTheCodeTheWayTheProtocolDoes pins the value
// rpc_status_code takes for each status: the name the protocol gives the
// code, which the code's own String does not spell, and the number of a code
// the protocol does not know.
func TestRPCStatusCodeNamesTheCodeTheWayTheProtocolDoes(t *testing.T) {
	for c, want := range map[codes.Code]string{
		codes.OK:               "OK",
		codes.NotFound:         "NOT_FOUND",
		codes.DeadlineExceeded: "DEADLINE_EXCEEDED",
		codes.Unauthenticated:  "UNAUTHENTICATED",
		codes.Code(99):         "99",
	} {
		require.Equal(t, want, metrics.RPCStatusCode(c), c.String())
	}
}
