// Package grpcclient opens the connections a gst service calls another gst
// service on over gRPC, the counterpart of package httpclient for HTTP: a
// standard *grpc.ClientConn, which the clients the protobuf plugin generated
// take as they are, carrying on every call what the framework's own server
// reads of its caller. The public grpc package forwards New and
// WithCircuitBreaker to a project as NewClient and WithCircuitBreaker; the
// test support and the framework's own tests dial through them as well.
package grpcclient

import (
	"context"
	"strings"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/internal/execctx"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

// roundRobin is the service config a connection starts with: its calls go
// round the addresses its target resolves to, where grpc-go by itself
// (pick_first) sends them all to the first that answers. A service config
// the caller passes takes its place.
const roundRobin = `{"loadBalancingConfig":[{"round_robin":{}}]}`

// keyTraceID carries the trace id of a call: execctx.HeaderTraceID, the
// header the HTTP client carries it in, lowercased once here. Metadata
// lowercases a key on every write, and allocates to do it when the key is not
// lowercase already.
var keyTraceID = strings.ToLower(execctx.HeaderTraceID)

// New returns the connection to target the way grpc.NewClient does, opts,
// the transport credentials among them, applied after what the framework
// puts on every connection: its calls go round the addresses target resolves
// to (round_robin); a call carries the trace id of the execution its context
// belongs to as x-trace-id metadata, and, with tracing on, opens a client
// span under the span of its context and carries its W3C trace context (see
// tracedCalls); and every call is timed in rpc_client_call_duration_seconds
// (see timedCalls). No deadline is set: a call ends when its context does.
func New(target string, opts ...grpc.DialOption) (*grpc.ClientConn, error) {
	timed := new(timedCalls)
	conn, err := grpc.NewClient(target, append([]grpc.DialOption{
		grpc.WithDefaultServiceConfig(roundRobin),
		grpc.WithChainUnaryInterceptor(unaryCall),
		grpc.WithChainStreamInterceptor(streamCall),
		grpc.WithStatsHandler(new(tracedCalls)),
		grpc.WithStatsHandler(timed),
	}, opts...)...)
	if err != nil {
		return nil, errors.Wrap(err, "failed to create the gRPC client")
	}
	timed.server = serverOf(conn.CanonicalTarget())
	return conn, nil
}

// unaryCall and streamCall put on each call of a connection the trace id of
// the execution its context belongs to (see outgoing).
func unaryCall(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	return invoker(outgoing(ctx), method, req, reply, cc, opts...)
}

func streamCall(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
	return streamer(outgoing(ctx), desc, cc, method, opts...)
}

// outgoing returns ctx carrying the trace id of the execution it belongs to
// as x-trace-id metadata, which the server takes the trace up from when no
// W3C trace context comes with the call; a context that belongs to no trace
// sends none.
func outgoing(ctx context.Context) context.Context {
	if traceID := execctx.FromContext(ctx).TraceID; traceID != "" {
		return metadata.AppendToOutgoingContext(ctx, keyTraceID, traceID)
	}
	return ctx
}
