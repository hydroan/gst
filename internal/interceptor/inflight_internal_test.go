package interceptor

import (
	"context"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/internal/metrics"
	"github.com/hydroan/gst/internal/transport/inflight"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
)

// TestAUnaryCallPastTheLimitIsAnsweredUnavailable pins the limit on the
// calls answered at once, with one slot and a call holding it: a unary call
// is answered Unavailable with inflight.OverloadedMsg, the sentence of the
// HTTP listener's 503, and a grpc-retry-pushback-ms trailer of one second,
// the pause that 503 names, and counted as refused over gRPC, while a check of
// the health service is answered and a stream opens; and the slot is the
// next call's once the one holding it is answered.
func TestAUnaryCallPastTheLimitIsAnsweredUnavailable(t *testing.T) {
	reset(t)
	config.App.Server.MaxInFlightRequests = 1
	entered, held := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	t.Cleanup(release)
	serveWith(map[string]func(context.Context) error{
		"Held": func(context.Context) error {
			entered <- struct{}{}
			<-held
			return nil
		},
		"Prompt": func(context.Context) error { return nil },
	}, map[string]grpc.StreamDesc{"Watch": {ServerStreams: true, Handler: func(any, grpc.ServerStream) error { return nil }}})
	conn := dial(t, start(t), nil)
	refused := func() float64 {
		return metricSample(t, "gst_requests_rejected_total", map[string]string{"transport": metrics.TransportGRPC}).GetCounter().GetValue()
	}
	answered := make(chan error, 1)
	go func() { answered <- call(context.Background(), conn, "Held") }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the call holding the slot was not served")
	}
	before := refused()

	var trailer metadata.MD
	err := call(context.Background(), conn, "Prompt", grpc.Trailer(&trailer))

	require.Equal(t, codes.Unavailable, status.Code(err))
	require.Equal(t, inflight.OverloadedMsg, status.Convert(err).Message())
	require.Equal(t, []string{"1000"}, trailer.Get(keyRetryPushback))
	require.InDelta(t, before+1, refused(), 0)
	require.Equal(t, grpc_health_v1.HealthCheckResponse_SERVING, healthOf(t, conn, ""))
	watching, err := conn.NewStream(context.Background(), &grpc.StreamDesc{StreamName: "Watch", ServerStreams: true}, "/gst.test.Echo/Watch")
	require.NoError(t, err)
	require.ErrorIs(t, watching.RecvMsg(&emptypb.Empty{}), io.EOF)

	release()
	select {
	case err := <-answered:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the call holding the slot was not answered")
	}
	require.NoError(t, call(context.Background(), conn, "Prompt"))
}
