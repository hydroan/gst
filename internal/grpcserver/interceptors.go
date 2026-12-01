package grpcserver

import (
	"context"

	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/recovery"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/selector"
	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/internal/tracing"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
)

// chains returns the chains the server runs every call through, in the order
// the HTTP listener runs their counterparts: the request scope first, so every
// call downstream carries a trace id, and is timed in the metrics and leaves an
// access-log entry with what everything inside the scope made of it, the
// Internal the recovery turns a panic into among it; recovery, which covers the
// handler and everything after it; the deadline of a unary call (see deadline),
// which holds what follows to server.write_timeout, mounted for a write timeout
// above zero alone, the way the HTTP listener mounts its own; the limit on the
// calls answered at once (see inFlightLimit), which the server's own services
// are left out of; then the interceptors the project registered (see Use and
// UseAuth), closest to the handler, the way the HTTP listener mounts the
// project's middleware behind its own. The stream chain runs the same stages
// but the deadline and the limit on a stream, which outlives the time a
// request is given and takes no slot of the requests', the rpcs of the Stream
// actions and the health and reflection services' among them: the scope and
// the project's interceptors run once ahead of the first message (see
// requestScopeStream and streamOf); innermost, the stream gets the context that
// ends when the server begins to stop, stopping, and the stop's answer (see
// streamShutdown).
//
// Every stage of the framework's own is unexported: neither chain is a menu a
// project picks from, and an exported interceptor is one for a project to
// register (see Use and UseAuth), never a stage of these.
//
// With OpenTelemetry enabled the server also carries otelgrpc's stats
// handler, the counterpart of the HTTP listener's tracing middleware: it
// opens the server span of every call, unary or stream, at the transport
// layer ahead of the chains, from the trace context the call's metadata
// carries through the propagators tracing.Init installed, names it by the full
// method, records the rpc attributes of the semantic conventions and the
// status the call ended with, and ends it after the response went out. The
// request scope reads the span for the call's trace id (see requestScope).
// The handler records no message events: the HTTP span carries no body
// events either.
func chains(stopping context.Context) []grpc.ServerOption {
	onPanic := recovery.WithRecoveryHandlerContext(recovered)
	unary := []grpc.UnaryServerInterceptor{requestScope, recovery.UnaryServerInterceptor(onPanic)}
	if timeout := config.App.Server.WriteTimeout; timeout > 0 {
		unary = append(unary, deadline(timeout))
	}
	unary = append(unary, selector.UnaryServerInterceptor(inFlightLimit, projectCall))
	unary = append(unary, projectUnaryInterceptors()...)
	stream := []grpc.StreamServerInterceptor{requestScopeStream, recovery.StreamServerInterceptor(onPanic)}
	stream = append(stream, projectStreamInterceptors()...)
	stream = append(stream, streamShutdown(stopping))
	opts := []grpc.ServerOption{
		grpc.ChainUnaryInterceptor(unary...),
		grpc.ChainStreamInterceptor(stream...),
	}
	if tracing.IsEnabled() {
		opts = append(opts, grpc.StatsHandler(otelgrpc.NewServerHandler()))
	}
	return opts
}
