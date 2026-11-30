package grpcserver

import (
	"context"
	"fmt"
	"runtime/debug"

	"github.com/hydroan/gst/internal/execctx"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/i18n"
	"github.com/hydroan/gst/internal/logfield"
	"github.com/hydroan/gst/internal/logger"
	"github.com/hydroan/gst/internal/metrics"
	"github.com/hydroan/gst/internal/tracing"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// recovered is the recovery handler of both chains. It counts the panic (see
// metrics.PanicRecovered), records it on the call's span the way the HTTP
// recovery middleware does on the request's (see tracing.RecordPanic), logs it
// with the method, the trace id and the stack to the recovery log, the one the
// HTTP listener's panics go to, and answers codes.Internal with the fixed
// message StatusError answers the server's own failures with; what the panic
// was stays in the log and the span, and the caller quotes back the trace id
// the response header carries.
func recovered(ctx context.Context, p any) error {
	metrics.PanicRecovered(metrics.KindGRPC)
	// RecordPanic builds the error describing the panic for its caller
	// whether or not the span records; nothing here reads that error, so a
	// call no span records skips it.
	if span := trace.SpanFromContext(ctx); span.IsRecording() {
		_ = tracing.RecordPanic(span, p)
	}
	if logger.Recovery != nil {
		method, _ := grpc.Method(ctx)
		logger.Recovery.Error(
			fmt.Sprintf("[recovery] panic recovered:\n%s\n%v\n%s", method, p, debug.Stack()),
			logfield.TraceID(execctx.FromContext(ctx).TraceID),
		)
	}
	return status.Error(codes.Internal, i18n.Translate(gst.FailureMsg))
}
