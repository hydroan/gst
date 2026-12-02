package interceptor

import (
	"context"
	"testing"
	"time"

	"github.com/hydroan/gst/internal/errorstack"
	"github.com/hydroan/gst/internal/execctx"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/i18n"
	"github.com/hydroan/gst/internal/metrics"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// TestAPanicAnswersInternalAndIsLoggedWithItsStack pins the bounds of a
// panic in a handler: the caller gets codes.Internal with the message the
// HTTP envelope carries for the same case, the server goes on answering,
// and the recovery log, the one the HTTP listener's panics go to, has one
// entry with the panic as its error, the stack of the line that panicked on
// that error, the rpc and the trace id.
func TestAPanicAnswersInternalAndIsLoggedWithItsStack(t *testing.T) {
	reset(t)
	serve(map[string]func(context.Context) error{
		"Boom": func(context.Context) error { panic("boom") },
		"Ping": func(context.Context) error { return nil },
	})
	conn := dial(t, start(t), nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	const traceID = "0f0e0d0c0b0a09080706050403020100"
	ctx = metadata.AppendToOutgoingContext(ctx, "x-trace-id", traceID)
	var header metadata.MD
	recoveredFrom := func() float64 {
		return metricSample(t, "gst_panics_recovered_total", map[string]string{"kind": metrics.KindGRPC}).GetCounter().GetValue()
	}
	before := recoveredFrom()

	err := call(ctx, conn, "Boom", grpc.Header(&header))

	require.InDelta(t, before+1, recoveredFrom(), 0, "the panic counts in gst_panics_recovered_total under the gRPC server")
	require.Equal(t, codes.Internal, status.Code(err))
	require.Equal(t, gst.FailureMsg, status.Convert(err).Message())
	require.Equal(t, []string{traceID}, header.Get("x-trace-id"), "the caller quotes the trace id back from the header of the failed call")
	require.NoError(t, call(ctx, conn, "Ping"), "the server must outlive the panic")
	entries := recoveryLog.All()
	require.Len(t, entries, 1)
	require.Equal(t, "grpc call panicked", entries[0].Message)
	fields := entries[0].ContextMap()
	require.Equal(t, "boom", fields["error"])
	require.Equal(t, "/gst.test.Echo/Boom", fields["rpc_method"])
	require.Equal(t, traceID, fields[execctx.KeyTraceID])
	var panicked error
	for _, field := range entries[0].Context {
		if field.Key == "error" {
			panicked, _ = field.Interface.(error)
		}
	}
	require.Contains(t, errorstack.Origin(panicked), "recovery_internal_test.go", "the stack must locate the line that panicked")
}

// TestAPanicTheStopAndTheDeadlineAnswerInTheLanguageOfTheProcess pins the
// language of the three answers the server words itself rather than through
// grpcstatus.Error: a panic is answered Internal, a stream the stop ended
// Unavailable and a unary call out of time DeadlineExceeded, each with its
// sentence in the language the process answers in, the one the HTTP listener
// answers the same case in.
func TestAPanicTheStopAndTheDeadlineAnswerInTheLanguageOfTheProcess(t *testing.T) {
	require.NoError(t, i18n.SetLanguage(i18n.Chinese))
	t.Cleanup(func() { require.NoError(t, i18n.SetLanguage(i18n.English)) })

	panicked := recovered(context.Background(), "boom")
	require.Equal(t, codes.Internal, status.Code(panicked))
	require.Equal(t, "服务器无法处理该请求。", status.Convert(panicked).Message())

	stopping, stop := context.WithCancel(context.Background())
	stop()
	// The handler returns once the stop has ended the context of its stream,
	// the way a stream waiting on its client does.
	stopped := streamShutdown(stopping)(nil, contextStream{ctx: context.Background()}, &grpc.StreamServerInfo{IsServerStream: true},
		func(_ any, ss grpc.ServerStream) error {
			<-ss.Context().Done()
			return nil
		})
	require.Equal(t, codes.Unavailable, status.Code(stopped))
	require.Equal(t, "服务器正在关闭", status.Convert(stopped).Message())

	_, late := deadline(time.Millisecond)(context.Background(), nil, &grpc.UnaryServerInfo{}, func(ctx context.Context, _ any) (any, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	require.Equal(t, codes.DeadlineExceeded, status.Code(late))
	require.Equal(t, "请求超时", status.Convert(late).Message())
}

// contextStream is a server stream that only answers its context.
type contextStream struct {
	grpc.ServerStream

	ctx context.Context
}

// Context returns the context the stream was given.
func (s contextStream) Context() context.Context { return s.ctx }
