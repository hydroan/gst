package interceptor

import (
	"context"

	"github.com/hydroan/gst/internal/i18n"
	"github.com/hydroan/gst/internal/metrics"
	"github.com/hydroan/gst/internal/transport/inflight"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// What the Unavailable of inFlightLimit tells its client about coming back:
// the grpc-retry-pushback-ms trailer, which a client with a retry policy
// waits out before its retry, and the second it names in milliseconds, the
// pause the HTTP listener's 503 names in its Retry-After header.
const (
	keyRetryPushback    = "grpc-retry-pushback-ms"
	retryPushbackMillis = "1000"
)

// inFlightLimit is the interceptor that holds the unary calls to the slots
// the server has, server.max_in_flight_requests of them for the gRPC server
// and the HTTP listener together (see inflight.TryAcquire): the counterpart
// of the limit on the HTTP listener's API routes. A call that finds every
// slot taken is answered Unavailable with inflight.OverloadedMsg, in the
// language the process answers in, and a grpc-retry-pushback-ms trailer of
// one second, at once and ahead of every interceptor of the project; one
// that got a slot gives it back when its handler returns, on a panic as
// well.
//
// ServerOptions mounts it behind the selector that leaves the server's own
// services alone (see projectCall), so a check of the health service is
// answered whatever the load, the way the HTTP listener's probes are. A stream
// takes no slot either, the stream chain carrying no such stage: a stream stays
// open for as long as its client does, and counted among the calls it would
// leave them none.
func inFlightLimit(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	if !inflight.TryAcquire(metrics.TransportGRPC) {
		// A call whose trailer cannot be set is refused all the same.
		_ = grpc.SetTrailer(ctx, metadata.Pairs(keyRetryPushback, retryPushbackMillis))
		return nil, status.Error(codes.Unavailable, i18n.Translate(inflight.OverloadedMsg))
	}
	defer inflight.Release()
	return handler(ctx, req)
}
