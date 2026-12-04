package grpc

import (
	"github.com/hydroan/gst/internal/grpcclient"
	"github.com/hydroan/gst/internal/transport/circuitbreaker"
	"google.golang.org/grpc"
)

// This file holds the connection a project calls another gst service on.

// NewClient returns the connection to the gRPC listener of another gst
// service at target, the connection the clients the protobuf plugin
// generated take, pb.NewXxxServiceClient(conn). It is grpc.NewClient with
// what the framework puts on every connection, opts applied after it: the
// calls go round the addresses target resolves to (round_robin; inside
// Kubernetes, the name of a headless Service resolves to the addresses of
// its pods); a call carries the trace of its context the two ways the
// server reads it, the x-trace-id metadata and, with tracing on, the W3C
// trace context of a client span opened under the span of its context; and
// every call is timed in rpc_client_call_duration_seconds. The transport
// credentials are the caller's to pass, as grpc.NewClient asks,
// grpc.WithTransportCredentials(insecure.NewCredentials()) for a listener
// serving plaintext; no deadline is set, a call ending when its context
// does. A connection is safe for concurrent use: make it once and share it.
func NewClient(target string, opts ...grpc.DialOption) (*grpc.ClientConn, error) {
	return grpcclient.New(target, opts...)
}

// WithCircuitBreaker returns the option that has a connection made by
// NewClient drop the unary calls of a method on its own side while its
// server fails them, sparing a server that is down or overloaded the load
// and the caller the wait. Over the last ten seconds, once the connection
// made five calls of a method or more and the server failed more than one in
// three — answered Unknown, DeadlineExceeded, Unimplemented, Internal,
// Unavailable or DataLoss, or not at all — the connection drops each call of
// the method before sending it with a probability that grows with the
// failures, and the call fails with the status Unavailable and an error
// ErrCircuitBreakerOpen is found in. A call its caller canceled counts for
// nothing, and the streams go through no breaker.
func WithCircuitBreaker() grpc.DialOption {
	return grpcclient.WithCircuitBreaker()
}

// ErrCircuitBreakerOpen is what a call fails with when the breaker of its
// connection dropped it (see WithCircuitBreaker), the call not being sent;
// errors.Is finds it in the error of the call. It is the value
// httpclient.ErrCircuitBreakerOpen is as well.
var ErrCircuitBreakerOpen = circuitbreaker.ErrOpen
