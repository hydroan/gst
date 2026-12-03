package metrics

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
