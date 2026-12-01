package grpcserver

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/internal/lifecycle"
	"github.com/hydroan/gst/internal/logger"
	"github.com/hydroan/gst/internal/metrics"
	"github.com/hydroan/gst/internal/transport/streamctx"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	"golang.org/x/net/http2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection/grpc_reflection_v1"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

// The tests share the package's state, so they reset it and run one at a
// time.

// accessLog and recoveryLog record what the server logs during a test, in
// place of the file loggers Init builds.
var accessLog, recoveryLog *observer.ObservedLogs

// reset clears what a previous test registered or started, and points the
// server's loggers at fresh recorders.
func reset(t *testing.T) {
	t.Helper()
	Stop(context.Background())
	registrations = nil
	methods = nil
	commonInterceptors = nil
	authInterceptors = nil
	started.Store(false)
	drainTimeout = lifecycle.StopTimeout
	config.App.GRPC = config.GRPC{Listen: "127.0.0.1", Reflection: true}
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

// serve registers the service gst.test.Echo with one unary rpc per entry
// of handlers, named by its key, and describes its rpcs to the server with
// described, the way the generated registration file describes them. Each
// rpc takes and answers an empty message, answering with the error its
// handler returns, and runs the server's interceptors first, the way the
// code the protobuf plugin generates does.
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
	Register(func(r grpc.ServiceRegistrar) {
		r.RegisterService(&grpc.ServiceDesc{
			ServiceName: "gst.test.Echo",
			HandlerType: (*any)(nil),
			Methods:     descs,
			Streams:     streamDescs,
			Metadata:    "gst/test/echo.proto",
		}, nil)
	}, described...)
}

// echo registers the rpc Ping, answering an empty message with an empty
// message. A call sends on entered when it begins, and, given release,
// holds until release is closed.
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

// start runs Run in a goroutine and returns the address the listener
// bound; Stop runs when the test ends.
func start(t *testing.T) string {
	t.Helper()
	bound := make(chan net.Addr, 1)
	listened = func(addr net.Addr) { bound <- addr }
	t.Cleanup(func() { listened = nil })
	errs := make(chan error, 1)
	go func() { errs <- Run() }()
	select {
	case addr := <-bound:
		t.Cleanup(func() { Stop(context.Background()) })
		return addr.String()
	case err := <-errs:
		t.Fatalf("Run returned before listening: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("the listener did not open in time")
	}
	return ""
}

// dial connects to addr with creds, insecure by default.
func dial(t *testing.T, addr string, creds credentials.TransportCredentials) *grpc.ClientConn {
	t.Helper()
	if creds == nil {
		creds = insecure.NewCredentials()
	}
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(creds))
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

// http2Conn opens a raw HTTP/2 connection to addr, the client preface and
// an empty SETTINGS frame sent, and returns the framer reading and writing
// it, for a test driving what a gRPC client keeps out of sight: the pings
// it sends, the GOAWAY frames it gets and the connection closing under it.
// The connection has ten seconds to live, so a frame that never comes
// fails the test with a deadline error instead of holding it.
func http2Conn(t *testing.T, addr string) *http2.Framer {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	require.NoError(t, conn.SetDeadline(time.Now().Add(10*time.Second)))
	_, err = io.WriteString(conn, http2.ClientPreface)
	require.NoError(t, err)
	framer := http2.NewFramer(conn, conn)
	require.NoError(t, framer.WriteSettings())
	return framer
}

// nextFrameOf reads frames from framer until one of type T arrives and
// returns it, failing the test on a GOAWAY frame arriving first, which
// says the server ended the connection instead.
func nextFrameOf[T http2.Frame](t *testing.T, framer *http2.Framer) T {
	t.Helper()
	for {
		frame, err := framer.ReadFrame()
		require.NoError(t, err)
		if f, ok := frame.(T); ok {
			return f
		}
		if goAway, ok := frame.(*http2.GoAwayFrame); ok {
			t.Fatalf("the server went away, %s, before a %T arrived", goAway.DebugData(), *new(T))
		}
	}
}

// selfSigned writes a self-signed certificate and its key for 127.0.0.1
// into a temporary directory and returns their paths.
func selfSigned(t *testing.T) (certFile, keyFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "gst test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	keyDER, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)
	dir := t.TempDir()
	certFile = filepath.Join(dir, "cert.pem")
	keyFile = filepath.Join(dir, "key.pem")
	require.NoError(t, os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600))
	require.NoError(t, os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600))
	return certFile, keyFile
}

// TestRunOpensNoListenerWithoutAService pins that a process registering no
// gRPC service exposes no port: Run returns at once, having listened on
// nothing, and Stop has nothing to stop.
func TestRunOpensNoListenerWithoutAService(t *testing.T) {
	reset(t)
	listened = func(net.Addr) { t.Error("a listener opened without a service") }
	t.Cleanup(func() { listened = nil })

	require.NoError(t, Run())
	require.Nil(t, server)
	Stop(context.Background())
}

// TestHasServicesReportsARegistration guards HasServices, what a test
// harness reads to know whether Run will open a listener at all.
func TestHasServicesReportsARegistration(t *testing.T) {
	reset(t)
	require.False(t, HasServices())

	serve(map[string]func(ctx context.Context) error{"Ping": func(context.Context) error { return nil }})
	require.True(t, HasServices())
}

// TestRunServesTheRegisteredServicesWithHealthAndReflection pins what the
// listener carries: the registered service, the standard health service
// answering SERVING for the process and for each service the server
// carries by name, NOT_FOUND for a name it does not, until Drain turns
// every status to NOT_SERVING, and the reflection service listing them
// all.
func TestRunServesTheRegisteredServicesWithHealthAndReflection(t *testing.T) {
	reset(t)
	echo(nil, nil)
	conn := dial(t, start(t), nil)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, call(ctx, conn, "Ping"))
	require.Equal(t, grpc_health_v1.HealthCheckResponse_SERVING, healthOf(t, conn, ""))
	require.Equal(t, grpc_health_v1.HealthCheckResponse_SERVING, healthOf(t, conn, "gst.test.Echo"), "a probe may ask for one service by name")
	_, err := grpc_health_v1.NewHealthClient(conn).Check(ctx, &grpc_health_v1.HealthCheckRequest{Service: "gst.test.Nowhere"})
	require.Equal(t, codes.NotFound, status.Code(err))
	names, err := services(t, conn)
	require.NoError(t, err)
	require.Contains(t, names, "gst.test.Echo")
	require.Contains(t, names, "grpc.health.v1.Health")

	Drain()

	require.Equal(t, grpc_health_v1.HealthCheckResponse_NOT_SERVING, healthOf(t, conn, ""))
	require.Equal(t, grpc_health_v1.HealthCheckResponse_NOT_SERVING, healthOf(t, conn, "gst.test.Echo"))
	require.NoError(t, call(ctx, conn, "Ping"), "draining fails readiness, the service itself keeps answering")
}

// TestRunLeavesReflectionOutWhenDisabled pins the reflection switch.
func TestRunLeavesReflectionOutWhenDisabled(t *testing.T) {
	reset(t)
	config.App.GRPC.Reflection = false
	echo(nil, nil)
	conn := dial(t, start(t), nil)

	_, err := services(t, conn)

	require.Equal(t, codes.Unimplemented, status.Code(err))
}

// TestStopCutsTheCallsItsDrainLeftRunning pins that Stop waits for the
// calls in flight up to drainTimeout and then closes the connections they
// hold, the way the HTTP listener does: a call the drain cannot finish ends
// with an error instead of holding the teardown.
func TestStopCutsTheCallsItsDrainLeftRunning(t *testing.T) {
	reset(t)
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	echo(entered, release)
	conn := dial(t, start(t), nil)
	drainTimeout = 200 * time.Millisecond

	result := make(chan error, 1)
	go func() { result <- call(context.Background(), conn, "Ping") }()
	<-entered

	begin := time.Now()
	Stop(context.Background())

	require.Less(t, time.Since(begin), 5*time.Second, "Stop must not wait past drainTimeout")
	require.Nil(t, server)
	select {
	case err := <-result:
		require.Error(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the cut call did not end")
	}
	// The handler the cut left running ends on its own once released, and
	// its access-log entry is the last thing it writes; the test outlives it.
	close(release)
	require.Eventually(t, func() bool { return accessLog.Len() == 1 }, 5*time.Second, 10*time.Millisecond)
}

// TestStopEndsTheStreamsAsTheUnaryCallsDrain pins what Stop does to the
// calls in flight: a unary call runs to completion within the window, while
// a stream ends the moment the stop begins, its context ending with the
// shutdown and the stream answered Unavailable, "the server is shutting
// down", so the client resumes on another replica: a server stream or a
// bidirectional one whose handler returned nil or Canceled once its context
// ended, the health service's Watch among them, and so does a stream
// waiting on the client for its next message, or for its first, in
// RecvMsg, which the stop ends the same way (see shutdownStream). A client
// stream that answered before its context ended keeps its answer: a
// response already built is not thrown away for a retry that would repeat
// its writes. Stop returns once the unary call drained, well within the
// window, and the access log records the streams as Unavailable.
func TestStopEndsTheStreamsAsTheUnaryCallsDrain(t *testing.T) {
	reset(t)
	entered := make(chan struct{}, 8)
	release := make(chan struct{})
	ended := func(ss grpc.ServerStream) {
		entered <- struct{}{}
		<-ss.Context().Done()
	}
	streams := map[string]grpc.StreamDesc{
		"Watch": {ServerStreams: true, Handler: func(_ any, ss grpc.ServerStream) error {
			ended(ss)
			return nil
		}},
		"Chat": {ServerStreams: true, ClientStreams: true, Handler: func(_ any, ss grpc.ServerStream) error {
			ended(ss)
			return status.FromContextError(ss.Context().Err()).Err()
		}},
		"Upload": {ClientStreams: true, Handler: func(_ any, ss grpc.ServerStream) error {
			ended(ss)
			return ss.SendMsg(&emptypb.Empty{})
		}},
		// Relay reads the message the client opened with and then waits on
		// the client for the next one, the way a service in Recv does;
		// Await waits for the first, the way the generated handler of a
		// route with parameters does.
		"Relay": {ServerStreams: true, ClientStreams: true, Handler: func(_ any, ss grpc.ServerStream) error {
			if err := ss.RecvMsg(&emptypb.Empty{}); err != nil {
				return err
			}
			entered <- struct{}{}
			return ss.RecvMsg(&emptypb.Empty{})
		}},
		"Await": {ServerStreams: true, Handler: func(_ any, ss grpc.ServerStream) error {
			entered <- struct{}{}
			return ss.RecvMsg(&emptypb.Empty{})
		}},
	}
	serveWith(map[string]func(context.Context) error{"Ping": func(context.Context) error {
		entered <- struct{}{}
		<-release
		return nil
	}}, streams)
	conn := dial(t, start(t), nil)
	drainTimeout = 5 * time.Second
	held := func() float64 {
		return metricSample(t, "gst_stream_active_connections", map[string]string{"transport": metrics.TransportGRPC}).GetGauge().GetValue()
	}
	endedByTheStop := func() uint64 {
		labels := map[string]string{"transport": metrics.TransportGRPC, "status": "app_shutdown"}
		return metricSample(t, "gst_stream_connection_duration_seconds", labels).GetHistogram().GetSampleCount()
	}
	heldBefore, endedBefore := held(), endedByTheStop()

	open := func(name string, first bool) grpc.ClientStream {
		desc := streams[name]
		cs, err := conn.NewStream(context.Background(), &grpc.StreamDesc{StreamName: name, ServerStreams: desc.ServerStreams, ClientStreams: desc.ClientStreams}, "/gst.test.Echo/"+name)
		require.NoError(t, err)
		if first {
			require.NoError(t, cs.SendMsg(&emptypb.Empty{}))
		}
		return cs
	}
	watching, chatting, uploading := open("Watch", true), open("Chat", true), open("Upload", true)
	relaying, awaiting := open("Relay", true), open("Await", false)
	require.NoError(t, watching.CloseSend())
	watchingHealth, err := grpc_health_v1.NewHealthClient(conn).Watch(context.Background(), &grpc_health_v1.HealthCheckRequest{})
	require.NoError(t, err)
	_, err = watchingHealth.Recv()
	require.NoError(t, err, "the health watch answers the status first")
	unary := make(chan error, 1)
	go func() { unary <- call(context.Background(), conn, "Ping") }()
	for range 6 {
		<-entered
	}
	require.Eventually(t, func() bool { return held() == heldBefore+6 }, 5*time.Second, 10*time.Millisecond,
		"the five streams of the service and the health watch are the streams the server holds")

	stopped := make(chan struct{})
	begin := time.Now()
	go func() {
		Stop(context.Background())
		close(stopped)
	}()

	requireShutDown := func(name string, recv func() error) {
		t.Helper()
		errs := make(chan error, 1)
		go func() { errs <- recv() }()
		select {
		case err := <-errs:
			require.Equal(t, codes.Unavailable, status.Code(err), "%s: %v", name, err)
			require.Equal(t, streamctx.ShutdownMsg, status.Convert(err).Message(), name)
		case <-time.After(5 * time.Second):
			t.Fatalf("the %s stream did not end when the stop began", name)
		}
	}
	requireShutDown("Watch", func() error { return watching.RecvMsg(&emptypb.Empty{}) })
	requireShutDown("Chat", func() error { return chatting.RecvMsg(&emptypb.Empty{}) })
	requireShutDown("health Watch", func() error { _, err := watchingHealth.Recv(); return err })
	requireShutDown("Relay", func() error { return relaying.RecvMsg(&emptypb.Empty{}) })
	requireShutDown("Await", func() error { return awaiting.RecvMsg(&emptypb.Empty{}) })
	require.NoError(t, uploading.CloseSend())
	require.NoError(t, uploading.RecvMsg(&emptypb.Empty{}), "a client stream that answered keeps its answer")
	select {
	case <-stopped:
		t.Fatal("Stop returned before the unary call drained")
	default:
	}
	close(release)
	require.NoError(t, <-unary, "a unary call drains to completion")
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not return once the calls drained")
	}
	require.Less(t, time.Since(begin), drainTimeout, "Stop waited for no window to run out")
	require.Eventually(t, func() bool {
		unavailable := 0
		for _, entry := range accessLog.All() {
			if entry.ContextMap()[keyGrpcCode] == codes.Unavailable.String() {
				unavailable++
			}
		}
		return unavailable == 5
	}, 5*time.Second, 10*time.Millisecond, "the streams the stop ended are logged as Unavailable")
	require.Eventually(t, func() bool { return held() == heldBefore && endedByTheStop() == endedBefore+6 },
		5*time.Second, 10*time.Millisecond, "every stream is out of the count, each as one the stop ended")
}

// TestAStreamIsCountedAsAStreamTheServerHolds pins what a stream is to the
// stream metrics, on the default registry, the one the metrics endpoint
// serves: one of the open streams of its transport,
// gst_stream_active_connections, while its handler runs, and then one
// observation of gst_stream_connection_duration_seconds as a stream that
// closed normally. A stream the stop ended is one the shutdown ended, see
// TestStopEndsTheStreamsAsTheUnaryCallsDrain.
func TestAStreamIsCountedAsAStreamTheServerHolds(t *testing.T) {
	reset(t)
	entered, release := make(chan struct{}), make(chan struct{})
	serveWith(map[string]func(context.Context) error{}, map[string]grpc.StreamDesc{
		"Brief": {ServerStreams: true, Handler: func(_ any, _ grpc.ServerStream) error {
			close(entered)
			<-release
			return nil
		}},
	})
	conn := dial(t, start(t), nil)
	held := func() float64 {
		return metricSample(t, "gst_stream_active_connections", map[string]string{"transport": metrics.TransportGRPC}).GetGauge().GetValue()
	}
	closedNormally := func() uint64 {
		labels := map[string]string{"transport": metrics.TransportGRPC, "status": "normal_closure"}
		return metricSample(t, "gst_stream_connection_duration_seconds", labels).GetHistogram().GetSampleCount()
	}
	heldBefore, closedBefore := held(), closedNormally()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	stream, err := conn.NewStream(ctx, &grpc.StreamDesc{StreamName: "Brief", ServerStreams: true}, "/gst.test.Echo/Brief")
	require.NoError(t, err)
	require.NoError(t, stream.SendMsg(&emptypb.Empty{}))
	require.NoError(t, stream.CloseSend())
	<-entered
	require.InDelta(t, heldBefore+1, held(), 0, "a stream counts while its handler runs")

	close(release)
	require.ErrorIs(t, stream.RecvMsg(&emptypb.Empty{}), io.EOF)
	require.Eventually(t, func() bool { return held() == heldBefore && closedNormally() == closedBefore+1 },
		5*time.Second, 10*time.Millisecond, "the stream is out of the count, as one that closed normally")
}

// TestRunServesTLSWhenEnabled pins that with tls_enabled the listener speaks
// TLS with the configured certificate: a TLS client is answered and its
// calls report TLS, a plaintext one is not.
func TestRunServesTLSWhenEnabled(t *testing.T) {
	reset(t)
	config.App.GRPC.TLSEnabled = true
	config.App.GRPC.CertFile, config.App.GRPC.KeyFile = selfSigned(t)
	seen := make(chan observed, 1)
	look(seen)
	addr := start(t)

	secure := dial(t, addr, credentials.NewTLS(&tls.Config{InsecureSkipVerify: true})) // a self-signed test certificate
	require.Equal(t, grpc_health_v1.HealthCheckResponse_SERVING, healthOf(t, secure, ""))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, call(ctx, secure, "Look"))
	require.True(t, (<-seen).meta.TLS())

	plain := dial(t, addr, nil)
	require.Error(t, call(ctx, plain, "Look"))
}

// TestRegisterAfterRunPanics pins that a service registered once the
// server runs is a programming error, reported at once rather than served
// by nothing.
func TestRegisterAfterRunPanics(t *testing.T) {
	reset(t)
	echo(nil, nil)
	start(t)

	require.Panics(t, func() { echo(nil, nil) })
}

// TestRunFailsOnAnAddressItCannotBind pins that a listener that cannot open
// reports its error, which bootstrap turns into the process failing, instead
// of serving nothing quietly.
func TestRunFailsOnAnAddressItCannotBind(t *testing.T) {
	reset(t)
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = taken.Close() })
	addr, ok := taken.Addr().(*net.TCPAddr)
	require.True(t, ok)
	config.App.GRPC.Port = addr.Port
	echo(nil, nil)

	require.Error(t, Run())
}

// TestRunLimitsTheMessagesItReceivesToMaxRecvMsgSize pins the
// max_recv_msg_size key: a message above it is refused with
// ResourceExhausted, and with the key unset grpc-go's own limit of 4MiB
// holds. Ping ignores what its message carries, so the message may be
// 2048 bytes, above the 1000 of "1KB".
func TestRunLimitsTheMessagesItReceivesToMaxRecvMsgSize(t *testing.T) {
	oversized := &wrapperspb.BytesValue{Value: make([]byte, 2048)}
	t.Run("unset, grpc-go's 4MiB holds", func(t *testing.T) {
		reset(t)
		echo(nil, nil)
		conn := dial(t, start(t), nil)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		require.NoError(t, conn.Invoke(ctx, "/gst.test.Echo/Ping", oversized, &emptypb.Empty{}))
	})
	t.Run("1KB refuses a 2048-byte message", func(t *testing.T) {
		reset(t)
		config.App.GRPC.MaxRecvMsgSize = 1000
		echo(nil, nil)
		conn := dial(t, start(t), nil)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		err := conn.Invoke(ctx, "/gst.test.Echo/Ping", oversized, &emptypb.Empty{})
		require.Equal(t, codes.ResourceExhausted, status.Code(err))
		require.NoError(t, call(ctx, conn, "Ping"), "an empty message is within the limit")
	})
}

// TestRunRefusesAMaxRecvMsgSizeAboveWhatAMessageMayCarry pins that a
// max_recv_msg_size over 2GiB, more than the 32-bit length of a message on
// the wire, is an error Run reports before it opens the listener, which
// brings the process down the way a port it cannot bind does, rather than a
// limit quietly left at grpc-go's own. Text that is not a size never gets
// this far: the configuration decode refuses it.
func TestRunRefusesAMaxRecvMsgSizeAboveWhatAMessageMayCarry(t *testing.T) {
	reset(t)
	config.App.GRPC.MaxRecvMsgSize = 3 << 30
	echo(nil, nil)
	opened := make(chan net.Addr, 1)
	listened = func(addr net.Addr) { opened <- addr }
	t.Cleanup(func() { listened = nil })
	t.Cleanup(func() { Stop(context.Background()) })
	errs := make(chan error, 1)
	go func() { errs <- Run() }()

	select {
	case err := <-errs:
		require.ErrorContains(t, err, "grpc.max_recv_msg_size")
	case <-opened:
		t.Fatal("the listener opened with a size it cannot apply")
	}
}

// TestRunRefusesADurationItCannotApply pins that a duration of the grpc
// section the listener could not run with, a negative one, or a
// keepalive_time or a max_connection_age under the second that is the
// least of either, is an error Run reports before it opens the listener,
// the way a max_recv_msg_size it cannot apply is; and that Run reports it
// with no service registered too, when it opens no listener at all: a key
// the listener could not run with is wrong whether the listener opens or
// not.
func TestRunRefusesADurationItCannotApply(t *testing.T) {
	for name, tc := range map[string]struct {
		key   string
		apply func(cfg *config.GRPC)
	}{
		"a_negative_keepalive_time":           {"grpc.keepalive_time", func(cfg *config.GRPC) { cfg.KeepaliveTime = -time.Second }},
		"a_keepalive_time_under_a_second":     {"grpc.keepalive_time", func(cfg *config.GRPC) { cfg.KeepaliveTime = 500 * time.Millisecond }},
		"a_negative_keepalive_timeout":        {"grpc.keepalive_timeout", func(cfg *config.GRPC) { cfg.KeepaliveTimeout = -time.Second }},
		"a_negative_keepalive_min_time":       {"grpc.keepalive_min_time", func(cfg *config.GRPC) { cfg.KeepaliveMinTime = -time.Second }},
		"a_negative_max_connection_age":       {"grpc.max_connection_age", func(cfg *config.GRPC) { cfg.MaxConnectionAge = -time.Second }},
		"a_max_connection_age_under_a_second": {"grpc.max_connection_age", func(cfg *config.GRPC) { cfg.MaxConnectionAge = 500 * time.Millisecond }},
		// The value a YAML integer 5 decodes to, a duration being a count
		// of nanoseconds.
		"a_max_connection_age_of_nanoseconds": {"grpc.max_connection_age", func(cfg *config.GRPC) { cfg.MaxConnectionAge = 5 * time.Nanosecond }},
		"a_negative_max_connection_age_grace": {"grpc.max_connection_age_grace", func(cfg *config.GRPC) { cfg.MaxConnectionAgeGrace = -time.Second }},
	} {
		t.Run(name, func(t *testing.T) {
			reset(t)
			tc.apply(&config.App.GRPC)
			echo(nil, nil)
			opened := make(chan net.Addr, 1)
			listened = func(addr net.Addr) { opened <- addr }
			t.Cleanup(func() { listened = nil })
			t.Cleanup(func() { Stop(context.Background()) })
			errs := make(chan error, 1)
			go func() { errs <- Run() }()

			select {
			case err := <-errs:
				require.ErrorContains(t, err, tc.key)
			case <-opened:
				t.Fatal("the listener opened with a duration it cannot apply")
			}
		})
	}

	t.Run("with_no_service_registered", func(t *testing.T) {
		reset(t)
		config.App.GRPC.MaxConnectionAge = -time.Second
		require.ErrorContains(t, Run(), "grpc.max_connection_age")

		reset(t)
		config.App.GRPC.MaxRecvMsgSize = 3 << 30
		require.ErrorContains(t, Run(), "grpc.max_recv_msg_size")
	})
}

// TestRunClosesAConnectionPastItsMaxConnectionAge pins the
// max_connection_age and max_connection_age_grace keys: a connection
// older than the age is told to go away, max_age the reason, and closed
// once the grace has passed. A raw HTTP/2 connection shows both, where a
// gRPC client would quietly reconnect.
func TestRunClosesAConnectionPastItsMaxConnectionAge(t *testing.T) {
	reset(t)
	config.App.GRPC.MaxConnectionAge = time.Second
	config.App.GRPC.MaxConnectionAgeGrace = 50 * time.Millisecond
	echo(nil, nil)
	framer := http2Conn(t, start(t))

	goAway := nextFrameOf[*http2.GoAwayFrame](t, framer)
	require.Equal(t, http2.ErrCodeNo, goAway.ErrCode)
	require.Equal(t, "max_age", string(goAway.DebugData()))
	// grpc-go closes the connection a second after the grace, the time it
	// leaves the client to read what was sent, so that the close is a FIN
	// and not a reset.
	for {
		_, err := framer.ReadFrame()
		if err == nil {
			continue
		}
		require.NotErrorIs(t, err, os.ErrDeadlineExceeded, "the server closes the connection once the grace has passed")
		return
	}
}

// TestRunEnforcesTheKeepalivePolicy pins the keepalive_min_time and
// keepalive_permit_without_stream keys through the pings the policy
// judges. With the keys unset grpc-go's own policy holds: a connection
// with no call on it pinging again within two hours is told to go away on
// its fourth ping, too_many_pings the reason, a strike per ping after the
// first and three strikes ending the connection. Permitting pings with no
// call on the connection, a millisecond apart at least, a fifth ping is
// answered like the four before it; the server answers a ping before it
// judges it, so the fifth is the one that tells the policies apart.
func TestRunEnforcesTheKeepalivePolicy(t *testing.T) {
	t.Run("unset, grpc-go's policy ends the connection on the fourth ping", func(t *testing.T) {
		reset(t)
		echo(nil, nil)
		framer := http2Conn(t, start(t))

		for i := range 4 {
			require.NoError(t, framer.WritePing(false, [8]byte{byte(i)}))
		}
		goAway := nextFrameOf[*http2.GoAwayFrame](t, framer)
		require.Equal(t, http2.ErrCodeEnhanceYourCalm, goAway.ErrCode)
		require.Equal(t, "too_many_pings", string(goAway.DebugData()))
	})
	t.Run("pings permitted without a call, a millisecond apart, are answered", func(t *testing.T) {
		reset(t)
		config.App.GRPC.KeepaliveMinTime = time.Millisecond
		config.App.GRPC.KeepalivePermitWithoutStream = true
		echo(nil, nil)
		framer := http2Conn(t, start(t))

		for i := range 5 {
			time.Sleep(5 * time.Millisecond)
			require.NoError(t, framer.WritePing(false, [8]byte{byte(i)}))
			require.True(t, nextFrameOf[*http2.PingFrame](t, framer).IsAck())
		}
	})
}

// TestRunWarnsWhenNoAuthInterceptorGuardsTheNonPublicMethods pins the
// warning a server starts with when it serves non-public methods and no
// auth interceptor was registered, and its absence once one is: the HTTP
// listener refuses nothing in the same situation, so neither does this one.
func TestRunWarnsWhenNoAuthInterceptorGuardsTheNonPublicMethods(t *testing.T) {
	warnings := func(t *testing.T) *observer.ObservedLogs {
		t.Helper()
		core, logs := observer.New(zapcore.WarnLevel)
		restore := zap.ReplaceGlobals(zap.New(core))
		t.Cleanup(restore)
		return logs
	}

	t.Run("without an auth interceptor", func(t *testing.T) {
		reset(t)
		logs := warnings(t)
		serve(map[string]func(context.Context) error{"Ping": func(context.Context) error { return nil }}, Method{Name: "/gst.test.Echo/Ping"})
		start(t)
		entries := logs.FilterMessage("grpc server serves non-public methods with no auth interceptor registered").All()
		require.Len(t, entries, 1)
		require.Equal(t, []any{"/gst.test.Echo/Ping"}, entries[0].ContextMap()["methods"])
	})

	t.Run("with one", func(t *testing.T) {
		reset(t)
		logs := warnings(t)
		UseAuth(func(ctx context.Context) (context.Context, error) { return ctx, nil })
		serve(map[string]func(context.Context) error{"Ping": func(context.Context) error { return nil }}, Method{Name: "/gst.test.Echo/Ping"})
		start(t)
		require.Empty(t, logs.FilterMessage("grpc server serves non-public methods with no auth interceptor registered").All())
	})
}
