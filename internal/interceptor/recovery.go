package interceptor

import (
	"context"

	"github.com/hydroan/gst/internal/execctx"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/i18n"
	"github.com/hydroan/gst/internal/lifecycle"
	"github.com/hydroan/gst/internal/logfield"
	"github.com/hydroan/gst/internal/logger"
	"github.com/hydroan/gst/internal/metrics"
	"github.com/hydroan/gst/internal/tracing"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// keyRecoveredMethod is the field of a recovery-log entry naming the rpc the
// panic came in, by its full name.
const keyRecoveredMethod = "rpc_method"

// recovered is the recovery handler of both chains, which recovers a panic of a
// handler the way every place the framework runs the code of a project recovers
// one: the panic is counted (see metrics.PanicRecovered), recorded on the
// call's span (see tracing.RecordPanic) and logged to logger.Recovery, the
// recovery log the HTTP listener's panics go to as well, as the error
// describing it, with the stack of the line that panicked (see
// lifecycle.PanicError), beside the trace id and the rpc of the call. The call
// is answered codes.Internal with the fixed message grpcstatus.Error answers
// the server's own failures with: what the panic was stays in the log and the
// span, and the caller quotes back the trace id the response header carries.
func recovered(ctx context.Context, p any) error {
	metrics.PanicRecovered(metrics.KindGRPC)
	// RecordPanic builds the error describing the panic for its caller
	// whether or not the span records; nothing here reads that error, so a
	// call no span records skips it.
	if span := trace.SpanFromContext(ctx); span.IsRecording() {
		_ = tracing.RecordPanic(span, p)
	}
	if log := logger.Recovery; log != nil {
		method, _ := grpc.Method(ctx)
		log.Error("grpc call panicked",
			zap.Error(lifecycle.PanicError(p)),
			logfield.TraceID(execctx.FromContext(ctx).TraceID),
			zap.String(keyRecoveredMethod, method),
		)
	}
	return status.Error(codes.Internal, i18n.Translate(gst.FailureMsg))
}
