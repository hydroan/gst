package grpc_test

import (
	"context"
	"net"
	"testing"

	gstgrpc "github.com/hydroan/gst/grpc"
	"github.com/hydroan/gst/internal/execctx"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
)

// TestNewClientIsTheFrameworksConnection pins that NewClient hands a project
// the connection the framework puts its defaults on: a call made on it
// carries the trace id of its execution as x-trace-id.
func TestNewClientIsTheFrameworksConnection(t *testing.T) {
	received := make(chan metadata.MD, 1)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := grpc.NewServer()
	grpc_health_v1.RegisterHealthServer(srv, metadataProbe{received: received})
	go func() { _ = srv.Serve(listener) }()
	t.Cleanup(srv.Stop)

	conn, err := gstgrpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	traceID := execctx.NewTraceID()
	_, err = grpc_health_v1.NewHealthClient(conn).Check(execctx.WithTraceID(t.Context(), traceID), &grpc_health_v1.HealthCheckRequest{})
	require.NoError(t, err)
	require.Equal(t, []string{traceID}, (<-received).Get(execctx.HeaderTraceID))
}

// metadataProbe is a health service handing the metadata each check arrives
// with to received.
type metadataProbe struct {
	grpc_health_v1.UnimplementedHealthServer

	received chan<- metadata.MD
}

func (p metadataProbe) Check(ctx context.Context, _ *grpc_health_v1.HealthCheckRequest) (*grpc_health_v1.HealthCheckResponse, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	p.received <- md
	return &grpc_health_v1.HealthCheckResponse{Status: grpc_health_v1.HealthCheckResponse_SERVING}, nil
}
