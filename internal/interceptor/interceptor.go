// Package interceptor holds the interceptors the gRPC server runs every call
// through and the machinery that mounts the rest: the chains of the
// framework's own, a unary one and a stream one, the registry Register and
// RegisterAuth fill, and what a call carries past them — who is calling, the
// action its method maps to. The server hands ServerOptions the methods it
// serves and gets back the options that mount the chains; the public
// interceptor and grpc packages forward the part a project uses.
package interceptor

import (
	"context"
	"log/slog"
	"sync"

	grpcmiddleware "github.com/grpc-ecosystem/go-grpc-middleware/v2"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors"
	"github.com/grpc-ecosystem/go-grpc-middleware/v2/interceptors/selector"
	"github.com/hydroan/gst/internal/execctx"
	"github.com/hydroan/gst/internal/grpcstatus"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/logfield"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/status"
)

// Interceptor is an interceptor registered through Register or RegisterAuth: it
// reads what the call carries, its metadata, its caller, the action it maps to
// (see Route), and returns the context the call goes on with, the caller
// established on it (see WithCaller), or the error refusing the call: a status
// error answers as it is, a service error with the code its HTTP status maps to
// and its message, any other error as Internal (see refused). The one form
// serves a unary call and a stream alike, which is why an interceptor here
// transforms the context rather than wrapping the handler the way a
// grpc.UnaryServerInterceptor does: an authentication runs once, ahead of the
// first message either way. The public grpc.Interceptor forwards to it.
type Interceptor func(ctx context.Context) (context.Context, error)

var (
	// mu guards the three below: the interceptors Register and RegisterAuth
	// keep for ServerOptions, and whether ServerOptions has run.
	mu sync.Mutex
	// commonInterceptors and authInterceptors are the interceptors Register
	// and RegisterAuth queued, in order: the project's, run inside the
	// framework's own chain on every method and on the non-public methods
	// respectively.
	commonInterceptors []Interceptor
	authInterceptors   []Interceptor
	// built records that ServerOptions built the chains, from when a
	// registration is a programming error.
	built bool
)

// Register queues interceptors to run on every call, unary or stream, after
// the framework's own chain and before the ones RegisterAuth queued, in the
// order given, the way the HTTP listener runs the middleware its Register
// adds on every route; the calls of the server's own services are left alone
// (see ownServices), the way the listener's probes run outside that
// middleware. The public interceptor.Register forwards to it. A package init
// function calls it: once the chains are built it panics, an interceptor
// arriving later being one no call would run through.
func Register(interceptors ...Interceptor) {
	mu.Lock()
	defer mu.Unlock()
	if built {
		panic("interceptor: Register after the server was built; register interceptors in package init functions")
	}
	commonInterceptors = append(commonInterceptors, interceptors...)
}

// RegisterAuth queues interceptors to run on every call to a method not
// declared public, after the ones Register queued, in the order given: the
// place for authentication and authorization, the way the HTTP listener runs
// the middleware its RegisterAuth adds on the routes of its authenticated
// group. The public interceptor.RegisterAuth forwards to it. Like Register
// it panics once the chains are built.
func RegisterAuth(interceptors ...Interceptor) {
	mu.Lock()
	defer mu.Unlock()
	if built {
		panic("interceptor: RegisterAuth after the server was built; register interceptors in package init functions")
	}
	authInterceptors = append(authInterceptors, interceptors...)
}

// projectCall matches the calls the common interceptors run on: every call
// but those of the server's own services.
var projectCall = selector.MatchFunc(func(_ context.Context, meta interceptors.CallMeta) bool {
	return !ownServices[meta.Service]
})

// guardedCall matches the calls the auth interceptors run on (see
// requiresAuth).
var guardedCall = selector.MatchFunc(func(_ context.Context, meta interceptors.CallMeta) bool {
	return requiresAuth(meta.Service, meta.FullMethod())
})

// projectUnaryInterceptors returns the interceptors Register and RegisterAuth
// queued as the unary chain runs them, in order: the common ones behind the
// selector leaving the server's own services alone, then the auth ones behind
// the one leaving the public methods alone as well.
func projectUnaryInterceptors() []grpc.UnaryServerInterceptor {
	var chain []grpc.UnaryServerInterceptor
	for _, ic := range commonInterceptors {
		chain = append(chain, selector.UnaryServerInterceptor(unaryOf(ic), projectCall))
	}
	for _, ic := range authInterceptors {
		chain = append(chain, selector.UnaryServerInterceptor(unaryOf(ic), guardedCall))
	}
	return chain
}

// projectStreamInterceptors returns the same interceptors as the stream
// chain runs them, in the same order and behind the same selectors.
func projectStreamInterceptors() []grpc.StreamServerInterceptor {
	var chain []grpc.StreamServerInterceptor
	for _, ic := range commonInterceptors {
		chain = append(chain, selector.StreamServerInterceptor(streamOf(ic), projectCall))
	}
	for _, ic := range authInterceptors {
		chain = append(chain, selector.StreamServerInterceptor(streamOf(ic), guardedCall))
	}
	return chain
}

// unaryOf runs ic on a unary call: the handler gets the context ic
// returns, or the call is refused with the status its error maps to (see
// refused).
func unaryOf(ic Interceptor) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		next, err := ic(ctx)
		if err != nil {
			return nil, refused(ctx, err)
		}
		return handler(next, req)
	}
}

// streamOf runs ic on a stream, once, ahead of the first message: the
// handler gets the stream on the context ic returns, or the stream is
// refused with the status its error maps to (see refused).
func streamOf(ic Interceptor) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		next, err := ic(ss.Context())
		if err != nil {
			return refused(ss.Context(), err)
		}
		return handler(srv, withStreamContext(next, ss))
	}
}

// refused maps the error an interceptor returned to the status the call is
// refused with: a status error as it is; a service error, gst.Error, by the
// code its HTTP status maps to and its client-safe message, what the HTTP
// middleware's Abort answers for the same refusal; any other error as
// Internal with the server failure message (see grpcstatus.Error). gRPC itself
// would answer any other error as Unknown with its text, the wrapped cause
// included. The error goes to the framework's log first, where the
// listener's own warnings go, with the call's trace id and the cause the
// answer leaves out, at the level its answer calls for (see
// gst.FailureLevel), the way a failing service operation is logged before
// it is mapped; the access log keeps its one entry for the call.
func refused(ctx context.Context, err error) error {
	if _, ok := status.FromError(err); ok {
		return err
	}
	log := zap.L().Info
	switch level := gst.FailureLevel(err); {
	case level >= slog.LevelError:
		log = zap.L().Error
	case level >= slog.LevelWarn:
		log = zap.L().Warn
	}
	log("interceptor refused the call", zap.Error(err), logfield.TraceID(execctx.FromContext(ctx).TraceID))
	return grpcstatus.Error(err)
}

// withStreamContext returns ss carrying ctx as its context, what the
// handler and the calls downstream read the call's metadata and caller
// from.
func withStreamContext(ctx context.Context, ss grpc.ServerStream) grpc.ServerStream {
	wrapped := grpcmiddleware.WrapServerStream(ss)
	wrapped.WrappedContext = ctx
	return wrapped
}
