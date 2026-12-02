package interceptor

import (
	"context"
	"net/netip"

	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/recovery"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/selector"
	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/internal/tracing"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.uber.org/zap"
	"google.golang.org/grpc"
)

// unguardedMethodsMsg is the warning ServerOptions logs.
const unguardedMethodsMsg = "grpc server serves non-public methods with no auth interceptor registered"

// ServerOptions returns the options that mount on a server the chains every
// call of it runs through, the registered interceptors in them. described
// are the rpcs the server serves, keyed by their full name, and trusted the
// networks whose peers may speak for the client, server.trusted_proxies as
// the server read it (see enterCall). It closes the registration, the chains
// holding what Register and RegisterAuth kept by now, and warns of the
// non-public methods among described when no auth interceptor was
// registered: each is served to anyone. The HTTP listener warns the same way
// for a route of its authenticated group with nothing registered on it, and
// a project may authenticate in an interceptor registered for every method,
// so this is a warning and not a refusal.
//
// The chains run their stages in the order the HTTP listener runs their
// counterparts: the call scope first, so every call downstream carries a
// trace id, and is timed in the metrics and leaves an access-log entry with
// what everything inside the scope made of it, the Internal the recovery
// turns a panic into among it; recovery, which covers the handler and
// everything after it; the deadline of a unary call (see deadline), which
// holds what follows to server.write_timeout, mounted for a write timeout
// above zero alone, the way the HTTP listener mounts its own; the limit on
// the calls answered at once (see inFlightLimit), which the server's own
// services are left out of; then the interceptors the project registered,
// closest to the handler, the way the HTTP listener mounts the project's
// middleware behind its own. The stream chain runs the same stages but the
// deadline and the limit on a stream, which outlives the time a request is
// given and takes no slot of the requests', the rpcs of the Stream actions
// and the health and reflection services' among them: the scope and the
// project's interceptors run once ahead of the first message (see
// streamScope and streamOf); innermost, the stream gets the context that ends
// when the server begins to stop, stopping, and the stop's answer (see
// streamShutdown).
//
// Every stage of the framework's own is unexported: neither chain is a menu a
// project picks from, and an exported interceptor is one for a project to
// register (see Register and RegisterAuth), never a stage of these.
//
// With OpenTelemetry enabled the options also carry otelgrpc's stats
// handler, the counterpart of the HTTP listener's tracing middleware: it
// opens the server span of every call, unary or stream, at the transport
// layer ahead of the chains, from the trace context the call's metadata
// carries through the propagators tracing.Init installed, names it by the full
// method, records the rpc attributes of the semantic conventions and the
// status the call ended with, and ends it after the response went out. The
// call scope reads the span for the call's trace id (see unaryScope). The
// handler records no message events: the HTTP span carries no body events
// either.
func ServerOptions(stopping context.Context, described map[string]Method, trusted []netip.Prefix) []grpc.ServerOption {
	mu.Lock()
	defer mu.Unlock()
	built = true
	methods, trustedProxies = described, trusted
	if unguarded := nonPublicMethods(); len(unguarded) > 0 && len(authInterceptors) == 0 {
		zap.S().Warnw(unguardedMethodsMsg, "methods", unguarded)
	}
	onPanic := recovery.WithRecoveryHandlerContext(recovered)
	unary := []grpc.UnaryServerInterceptor{unaryScope, recovery.UnaryServerInterceptor(onPanic)}
	if timeout := config.App.Server.WriteTimeout; timeout > 0 {
		unary = append(unary, deadline(timeout))
	}
	unary = append(unary, selector.UnaryServerInterceptor(inFlightLimit, projectCall))
	unary = append(unary, projectUnaryInterceptors()...)
	stream := []grpc.StreamServerInterceptor{streamScope, recovery.StreamServerInterceptor(onPanic)}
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
