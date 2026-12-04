package interceptor

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/internal/grpcclient"
	"github.com/hydroan/gst/internal/logger"
	"github.com/hydroan/gst/internal/requestctx"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection"
	"google.golang.org/grpc/reflection/grpc_reflection_v1"
	"google.golang.org/protobuf/types/known/emptypb"
)

// The tests share the package's state, so they reset it and run one at a
// time.

// accessLog and recoveryLog record what the chains log during a test, in
// place of the file loggers Init builds.
var accessLog, recoveryLog *observer.ObservedLogs

// What a test serves, for start to build a server with: the functions
// registering its services, and the rpcs it described them with.
var (
	servedServices []func(grpc.ServiceRegistrar)
	servedMethods  map[string]Method
)

// reset clears what a previous test registered or served, and points the
// loggers of the chains at fresh recorders.
func reset(t *testing.T) {
	t.Helper()
	mu.Lock()
	commonInterceptors, authInterceptors, built = nil, nil, false
	methods, trustedProxies = nil, nil
	mu.Unlock()
	servedServices, servedMethods = nil, nil
	config.App.Server.TrustedProxies = nil
	config.App.Server.WriteTimeout = 0
	config.App.Server.MaxInFlightRequests = 0
	accessLog = observe(t, &logger.GRPC)
	recoveryLog = observe(t, &logger.Recovery)
}

// observe swaps *target for a logger recording into the returned recorder
// until the test ends.
func observe(t *testing.T, target **zap.Logger) *observer.ObservedLogs {
	t.Helper()
	core, logs := observer.New(zapcore.DebugLevel)
	saved := *target
	*target = zap.New(core)
	t.Cleanup(func() { *target = saved })
	return logs
}

// serve has the test serve the service gst.test.Echo with one unary rpc per
// entry of handlers, named by its key, described to the chains with
// described, the way the generated registration file describes the rpcs of
// a service to the server. Each rpc takes and answers an empty message,
// answering with the error its handler returns, and runs the server's
// interceptors first, the way the code the protobuf plugin generates does.
func serve(handlers map[string]func(ctx context.Context) error, described ...Method) {
	serveWith(handlers, nil, described...)
}

// serveWith is serve with the streaming rpcs of gst.test.Echo as well, each
// named by streams and served by the handler of its desc, a client stream,
// a server stream or both as the desc says; the server runs them through
// the stream chain itself.
func serveWith(handlers map[string]func(ctx context.Context) error, streams map[string]grpc.StreamDesc, described ...Method) {
	streamDescs := make([]grpc.StreamDesc, 0, len(streams))
	for name, desc := range streams {
		desc.StreamName = name
		streamDescs = append(streamDescs, desc)
	}
	descs := make([]grpc.MethodDesc, 0, len(handlers))
	for name, handle := range handlers {
		fullMethod := "/gst.test.Echo/" + name
		descs = append(descs, grpc.MethodDesc{
			MethodName: name,
			Handler: func(_ any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
				in := new(emptypb.Empty)
				if err := dec(in); err != nil {
					return nil, err
				}
				handler := func(ctx context.Context, _ any) (any, error) {
					if err := handle(ctx); err != nil {
						return nil, err
					}
					return &emptypb.Empty{}, nil
				}
				if interceptor == nil {
					return handler(ctx, in)
				}
				return interceptor(ctx, in, &grpc.UnaryServerInfo{FullMethod: fullMethod}, handler)
			},
		})
	}
	servedServices = append(servedServices, func(r grpc.ServiceRegistrar) {
		r.RegisterService(&grpc.ServiceDesc{
			ServiceName: "gst.test.Echo",
			HandlerType: (*any)(nil),
			Methods:     descs,
			Streams:     streamDescs,
			Metadata:    "gst/test/echo.proto",
		}, nil)
	})
	if servedMethods == nil {
		servedMethods = make(map[string]Method, len(described))
	}
	for _, m := range described {
		servedMethods[m.Name] = m
	}
}

// echo has the test serve the rpc Ping, answering an empty message with an
// empty message. A call sends on entered when it begins, and, given
// release, holds until release is closed.
func echo(entered chan<- struct{}, release <-chan struct{}) {
	serve(map[string]func(context.Context) error{"Ping": func(context.Context) error {
		if entered != nil {
			entered <- struct{}{}
		}
		if release != nil {
			<-release
		}
		return nil
	}})
}

// start serves what the test served on a server carrying the chains, with
// the health and the reflection service beside them the way the framework's
// server carries its own, and returns the address it listens on. The server
// stops when the test ends: its streams are told, and the calls in flight
// are waited for, so that none is still writing its access-log entry when
// the test puts the loggers back.
func start(t *testing.T) string {
	t.Helper()
	trusted, err := requestctx.TrustedProxies(config.App.Server.TrustedProxies)
	require.NoError(t, err)
	stopping, stop := context.WithCancel(context.Background())
	srv := grpc.NewServer(ServerOptions(stopping, servedMethods, trusted)...)
	for _, register := range servedServices {
		register(srv)
	}
	grpc_health_v1.RegisterHealthServer(srv, health.NewServer())
	reflection.Register(srv)
	PresetCalls(srv)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() {
		stop()
		drained := make(chan struct{})
		go func() {
			srv.GracefulStop()
			close(drained)
		}()
		select {
		case <-drained:
		case <-time.After(5 * time.Second):
			srv.Stop()
			<-drained
		}
	})
	return lis.Addr().String()
}

// dial connects to addr with creds, insecure by default.
func dial(t *testing.T, addr string, creds credentials.TransportCredentials) *grpc.ClientConn {
	t.Helper()
	if creds == nil {
		creds = insecure.NewCredentials()
	}
	conn, err := grpcclient.New(addr, grpc.WithTransportCredentials(creds))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// call invokes the rpc name of gst.test.Echo over conn.
func call(ctx context.Context, conn *grpc.ClientConn, name string, opts ...grpc.CallOption) error {
	return conn.Invoke(ctx, "/gst.test.Echo/"+name, &emptypb.Empty{}, &emptypb.Empty{}, opts...)
}

// healthOf checks the health of service over conn, the server's overall
// health when service is empty.
func healthOf(t *testing.T, conn *grpc.ClientConn, service string) grpc_health_v1.HealthCheckResponse_ServingStatus {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rsp, err := grpc_health_v1.NewHealthClient(conn).Check(ctx, &grpc_health_v1.HealthCheckRequest{Service: service})
	require.NoError(t, err)
	return rsp.GetStatus()
}

// services lists the services the server reflection service names.
func services(t *testing.T, conn *grpc.ClientConn) ([]string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream, err := grpc_reflection_v1.NewServerReflectionClient(conn).ServerReflectionInfo(ctx)
	if err != nil {
		return nil, err
	}
	if err = stream.Send(&grpc_reflection_v1.ServerReflectionRequest{MessageRequest: &grpc_reflection_v1.ServerReflectionRequest_ListServices{}}); err != nil {
		return nil, err
	}
	rsp, err := stream.Recv()
	if err != nil {
		return nil, err
	}
	var names []string
	for _, s := range rsp.GetListServicesResponse().GetService() {
		names = append(names, s.GetName())
	}
	return names, nil
}
