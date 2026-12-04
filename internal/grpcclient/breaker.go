package grpcclient

import (
	"context"
	"sync"

	"github.com/hydroan/gst/internal/grpcstatus"
	"github.com/hydroan/gst/internal/transport/circuitbreaker"
	"github.com/hydroan/gst/internal/transport/inflight"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// WithCircuitBreaker returns the option that has a connection drop calls on
// its own side while its server fails them, sparing a server that is down or
// overloaded the load and the caller the wait: the arithmetic of
// circuitbreaker, over the last ten seconds, the breaker of a call being that
// of its method on the server the connection calls. A call that ended with a
// status saying the server failed (see grpcstatus.IsServerError), the
// Unavailable of a call that got no answer among them, counts as a failure;
// any other answer, a refusal included, as accepted; and a call its caller
// canceled counts for nothing. A call the breaker drops is not sent and
// fails with the status Unavailable and an error circuitbreaker.ErrOpen is
// found in.
//
// The breaker stands in front of the unary calls alone: a stream is opened
// before its server answers anything, and its end comes when its caller
// reads it, so neither says by itself whether the server is failing. A
// grpc.DialOption installs one chain of interceptors, and the unary one is
// it.
func WithCircuitBreaker() grpc.DialOption {
	breakers := new(breakerSet)
	return grpc.WithChainUnaryInterceptor(breakers.call)
}

// errDropped is the error a call the breaker dropped fails with.
var errDropped error = dropped{}

// dropped is the type of errDropped: Unavailable to status.Code and
// status.FromError, the status of a server that cannot take the call, and
// circuitbreaker.ErrOpen to errors.Is.
type dropped struct{}

// droppedStatus is the status a dropped call answers with.
var droppedStatus = status.New(codes.Unavailable, circuitbreaker.ErrOpen.Error())

func (dropped) Error() string { return circuitbreaker.ErrOpen.Error() }

func (dropped) GRPCStatus() *status.Status { return droppedStatus }

func (dropped) Unwrap() error { return circuitbreaker.ErrOpen }

// breakerSet holds the breakers of the calls a connection makes, one for
// each method of each server it calls, made at the first call of the method.
// They are keyed by the canonical target of the connection as well as the
// method, the way go-zero keys its own, so the option handed to two
// connections keeps the calls to different servers apart.
type breakerSet struct {
	breakers sync.Map // callKey → *circuitbreaker.Breaker
}

// callKey keys a breaker of a breakerSet.
type callKey struct {
	target string
	method string
}

// call is the interceptor of a breakerSet: it drops the call when the
// breaker of its method drops it, and counts the call in it once it ended.
func (s *breakerSet) call(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	breaker := s.of(cc.CanonicalTarget(), method)
	if breaker.Allow() != nil {
		return errDropped
	}
	err := invoker(ctx, method, req, reply, cc, opts...)
	switch statusCode := status.Code(err); {
	case statusCode == codes.Canceled:
	case grpcstatus.IsServerError(statusCode):
		breaker.MarkFailed()
	default:
		breaker.MarkSuccess()
	}
	return err
}

// of returns the breaker of the calls of method on the server at target,
// the one stored first when two calls make it at once.
func (s *breakerSet) of(target, method string) *circuitbreaker.Breaker {
	key := callKey{target: target, method: method}
	stored, ok := s.breakers.Load(key)
	if !ok {
		dest := serverOf(target)
		stored, _ = s.breakers.LoadOrStore(key, circuitbreaker.New(inflight.TransportGRPC, dest.address, dest.port))
	}
	breaker, _ := stored.(*circuitbreaker.Breaker)
	return breaker
}
