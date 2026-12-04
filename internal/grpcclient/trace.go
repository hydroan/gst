package grpcclient

import (
	"context"
	"sync/atomic"

	"github.com/hydroan/gst/internal/tracing"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc/stats"
)

// tracedKey keys, on the context of a call, the handler of otelgrpc that
// tagged it (see tracedCalls).
type tracedKey struct{}

// tracedCalls is otelgrpc's client handler, the OpenTelemetry instrumentation
// of the calls of a connection, as the tracing of the process stands at each
// call: while tracing is on, a call made in a span opens a client span under
// it and carries its W3C trace context (traceparent), which the server
// continues. A call made outside any span, or while tracing is off, is left
// alone: it carries the trace id of its execution in the x-trace-id metadata
// alone (see outgoing), the trace the server takes up, so the connection
// invents no trace of its own, the way package httpclient invents none.
//
// otelgrpc's handler takes the tracer of the provider installed when the
// handler is made, and a connection may be made before the framework turns
// tracing on — a package variable of a project is — so the handler is made
// at the first call that finds tracing on, the way the server's is made once
// the framework has started.
type tracedCalls struct {
	handler atomic.Pointer[stats.Handler]
}

func (t *tracedCalls) TagRPC(ctx context.Context, info *stats.RPCTagInfo) context.Context {
	if !trace.SpanContextFromContext(ctx).IsValid() {
		return ctx
	}
	handler := t.current()
	if handler == nil {
		return ctx
	}
	return handler.TagRPC(context.WithValue(ctx, tracedKey{}, handler), info)
}

// HandleRPC hands the events of a call to the handler that tagged it, so a
// call that started with tracing off is left alone to its end.
func (t *tracedCalls) HandleRPC(ctx context.Context, rs stats.RPCStats) {
	if handler, ok := ctx.Value(tracedKey{}).(stats.Handler); ok {
		handler.HandleRPC(ctx, rs)
	}
}

func (t *tracedCalls) TagConn(ctx context.Context, info *stats.ConnTagInfo) context.Context {
	if handler := t.handler.Load(); handler != nil {
		return (*handler).TagConn(ctx, info)
	}
	return ctx
}

func (t *tracedCalls) HandleConn(ctx context.Context, cs stats.ConnStats) {
	if handler := t.handler.Load(); handler != nil {
		(*handler).HandleConn(ctx, cs)
	}
}

// current returns otelgrpc's client handler while tracing is on, made at the
// first call that finds it on, and nil while it is off.
func (t *tracedCalls) current() stats.Handler {
	if !tracing.IsEnabled() {
		return nil
	}
	if handler := t.handler.Load(); handler != nil {
		return *handler
	}
	made := otelgrpc.NewClientHandler()
	t.handler.CompareAndSwap(nil, &made)
	return *t.handler.Load()
}
