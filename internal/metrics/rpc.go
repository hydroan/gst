package metrics

import (
	"strings"

	"google.golang.org/genproto/googleapis/rpc/code"
	"google.golang.org/grpc/codes"
)

// The labels the metrics of RPCs carry, the calls the process serves and the
// ones it sends alike: the attributes of the conventions written the way
// Prometheus writes a name.
const (
	// LabelRPCSystemName labels a series with the RPC system of the calls it
	// counts, the conventions' rpc.system.name (see RPCSystemNameGRPC).
	LabelRPCSystemName = "rpc_system_name"
	// LabelRPCMethod labels a series with the method of the calls it counts,
	// the service and the method without the slash grpc-go leads a full
	// method with, the conventions' rpc.method.
	LabelRPCMethod = "rpc_method"
	// LabelRPCStatusCode labels a series with the status the calls it counts
	// ended with, in the name the protocol gives the code, OK or NOT_FOUND,
	// the conventions' rpc.status_code.
	LabelRPCStatusCode = "rpc_status_code"
)

// RPCSystemNameGRPC is the value LabelRPCSystemName takes for the calls of
// gRPC, the conventions' name of the system.
const RPCSystemNameGRPC = "grpc"

// RPCMethod returns the value LabelRPCMethod takes for a call of fullMethod,
// the full method grpc-go gives a call: the service and the method without
// the slash it leads with, "/sample.v1.SampleService/Get" being
// "sample.v1.SampleService/Get".
func RPCMethod(fullMethod string) string {
	return strings.TrimPrefix(fullMethod, "/")
}

// RPCStatusCode returns the value LabelRPCStatusCode takes for a call that
// ended with c, the name the protocol gives the code, which the code's own
// String does not spell: codes.NotFound is NOT_FOUND, codes.OK is OK.
func RPCStatusCode(c codes.Code) string {
	return code.Code(c).String() //nolint:gosec // G115: a status code is one of the protocol's seventeen; any other prints as its number.
}
