package grpcclient_test

import (
	"context"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/hydroan/gst/internal/execctx"
	"github.com/hydroan/gst/internal/grpcclient"
	"github.com/hydroan/gst/internal/testutil/tracingtest"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/resolver"
	"google.golang.org/grpc/resolver/manual"
	"google.golang.org/grpc/status"
)

// traceparent is the metadata the W3C trace context of a call travels in.
const traceparent = "traceparent"

// TestNewSpreadsTheCallsOverTheAddressesOfItsTarget pins the balancing a
// connection starts with, round_robin: the calls go round the addresses its
// target resolves to, where grpc-go by itself sends them all to the first;
// and a service config the caller passes takes its place.
func TestNewSpreadsTheCallsOverTheAddressesOfItsTarget(t *testing.T) {
	first, second := new(probe), new(probe)
	addresses := []resolver.Address{{Addr: serve(t, first)}, {Addr: serve(t, second)}}

	spread := manual.NewBuilderWithScheme("spread")
	spread.InitialState(resolver.State{Addresses: addresses})
	health := grpc_health_v1.NewHealthClient(dial(t, "spread:///probe", grpc.WithResolvers(spread)))
	for range 200 {
		if first.reached.Load() > 0 && second.reached.Load() > 0 {
			break
		}
		_, err := health.Check(t.Context(), &grpc_health_v1.HealthCheckRequest{}, grpc.WaitForReady(true))
		require.NoError(t, err)
	}
	require.Positive(t, first.reached.Load(), "the first address got calls")
	require.Positive(t, second.reached.Load(), "the second address got calls")

	pinned := manual.NewBuilderWithScheme("pinned")
	pinned.InitialState(resolver.State{Addresses: addresses})
	health = grpc_health_v1.NewHealthClient(dial(t, "pinned:///probe", grpc.WithResolvers(pinned),
		grpc.WithDefaultServiceConfig(`{"loadBalancingConfig":[{"pick_first":{}}]}`)))
	reachedFirst, reachedSecond := first.reached.Load(), second.reached.Load()
	for range 20 {
		_, err := health.Check(t.Context(), &grpc_health_v1.HealthCheckRequest{}, grpc.WaitForReady(true))
		require.NoError(t, err)
	}
	require.Equal(t, reachedFirst+20, first.reached.Load(), "pick_first, the caller's choice, sends every call to the first address")
	require.Equal(t, reachedSecond, second.reached.Load())
}

// TestNewCarriesTheTraceIdOfTheCallersContext pins the trace id a call
// carries: the one of the execution its context belongs to, in the
// x-trace-id metadata the server takes up when no W3C trace context comes
// with the call, on a unary call and on a stream alike; a context that
// belongs to no trace sends neither, tracing being off.
func TestNewCarriesTheTraceIdOfTheCallersContext(t *testing.T) {
	p := new(probe)
	health := grpc_health_v1.NewHealthClient(dial(t, serve(t, p)))
	traceID := execctx.NewTraceID()
	ctx := execctx.WithTraceID(t.Context(), traceID)

	_, err := health.Check(ctx, &grpc_health_v1.HealthCheckRequest{})
	require.NoError(t, err)
	require.Equal(t, []string{traceID}, p.lastMetadata().Get(execctx.HeaderTraceID))

	stream, err := health.Watch(ctx, &grpc_health_v1.HealthCheckRequest{})
	require.NoError(t, err)
	_, err = stream.Recv()
	require.NoError(t, err)
	require.Equal(t, []string{traceID}, p.lastMetadata().Get(execctx.HeaderTraceID), "a stream carries it as well")

	_, err = health.Check(t.Context(), &grpc_health_v1.HealthCheckRequest{})
	require.NoError(t, err)
	require.Empty(t, p.lastMetadata().Get(execctx.HeaderTraceID), "a context that belongs to no trace sends none")
	require.Empty(t, p.lastMetadata().Get(traceparent))
}

// TestNewContinuesTheSpanOfTheCallersContext pins the W3C side of the
// trace: with tracing on, a call made inside a span opens a client span
// under it, named by the method, and carries its trace context as
// traceparent, the trace the server continues; a call made outside any span
// opens none and carries the trace id of its execution alone, the
// connection inventing no trace of its own. The connection is made before
// tracing is turned on, the way a package variable of a project is, and
// traces all the same.
func TestNewContinuesTheSpanOfTheCallersContext(t *testing.T) {
	p := new(probe)
	health := grpc_health_v1.NewHealthClient(dial(t, serve(t, p)))
	tracingtest.Enable(t)
	recorder := tracingtest.Record(t)

	ctx, caller := otel.Tracer("sample").Start(t.Context(), "caller")
	_, err := health.Check(ctx, &grpc_health_v1.HealthCheckRequest{})
	caller.End()
	require.NoError(t, err)

	sent := p.lastMetadata().Get(traceparent)
	require.Len(t, sent, 1)
	require.Contains(t, sent[0], caller.SpanContext().TraceID().String())
	span := tracingtest.EndedNamed(t, recorder, "grpc.health.v1.Health/Check")
	require.Equal(t, trace.SpanKindClient, span.SpanKind())
	require.Equal(t, caller.SpanContext().SpanID(), span.Parent().SpanID())
	require.Contains(t, sent[0], span.SpanContext().SpanID().String(), "the server continues the client span")

	traceID := execctx.NewTraceID()
	ended := len(recorder.Ended())
	_, err = health.Check(execctx.WithTraceID(t.Context(), traceID), &grpc_health_v1.HealthCheckRequest{})
	require.NoError(t, err)
	require.Empty(t, p.lastMetadata().Get(traceparent), "a call outside any span carries no trace context")
	require.Equal(t, []string{traceID}, p.lastMetadata().Get(execctx.HeaderTraceID))
	require.Len(t, recorder.Ended(), ended, "and opens no span")
}

// TestNewLeavesACallTracingFoundOffAloneToItsEnd pins that a call is traced
// as a whole or not at all: a stream opened while tracing is off goes
// untraced to its end though tracing is turned on before it ends, the span of
// its caller left to the caller to end.
func TestNewLeavesACallTracingFoundOffAloneToItsEnd(t *testing.T) {
	health := grpc_health_v1.NewHealthClient(dial(t, serve(t, new(probe))))
	ctx, caller := sdktrace.NewTracerProvider().Tracer("sample").Start(t.Context(), "caller")
	stream, err := health.Watch(ctx, &grpc_health_v1.HealthCheckRequest{})
	require.NoError(t, err)

	tracingtest.Enable(t)
	for {
		if _, err = stream.Recv(); err != nil {
			break
		}
	}
	require.ErrorIs(t, err, io.EOF)
	require.True(t, caller.IsRecording(), "the span of the caller is the caller's to end")
	caller.End()
}

// TestNewTimesEveryCall pins rpc_client_call_duration_seconds, the
// conventions' rpc.client.call.duration: every call a connection makes,
// unary or stream, is one observation, in the buckets the conventions advise,
// labeled by the system, the method, the status it ended with and the
// address and the port of the server; every status but OK is its error type
// as well, the conventions counting each as the error of a client.
func TestNewTimesEveryCall(t *testing.T) {
	p := new(probe)
	addr := serve(t, p)
	health := grpc_health_v1.NewHealthClient(dial(t, addr))

	_, err := health.Check(t.Context(), &grpc_health_v1.HealthCheckRequest{})
	require.NoError(t, err)
	p.answers(status.Error(codes.NotFound, "sample not found"))
	_, err = health.Check(t.Context(), &grpc_health_v1.HealthCheckRequest{})
	require.Equal(t, codes.NotFound, status.Code(err))
	p.answers(nil)
	stream, err := health.Watch(t.Context(), &grpc_health_v1.HealthCheckRequest{})
	require.NoError(t, err)
	for {
		if _, err = stream.Recv(); err != nil {
			break
		}
	}
	require.ErrorIs(t, err, io.EOF)

	require.Equal(t, map[string]uint64{
		"grpc.health.v1.Health/Check|OK|":                 1,
		"grpc.health.v1.Health/Check|NOT_FOUND|NOT_FOUND": 1,
		"grpc.health.v1.Health/Watch|OK|":                 1,
	}, callsTimed(t, addr))

	problems, err := testutil.GatherAndLint(prometheus.DefaultGatherer, "rpc_client_call_duration_seconds")
	require.NoError(t, err)
	require.Empty(t, problems, "the metric is named and described the way Prometheus asks")
}

// probe is the health service the tests call: Check and List answer what
// answers set, Watch sends one message and ends with it, and each counts the
// call that reached it and keeps the metadata it arrived with.
type probe struct {
	grpc_health_v1.UnimplementedHealthServer

	reached atomic.Int64

	mu       sync.Mutex
	answer   error
	metadata metadata.MD
}

func (p *probe) Check(ctx context.Context, _ *grpc_health_v1.HealthCheckRequest) (*grpc_health_v1.HealthCheckResponse, error) {
	if err := p.arrive(ctx); err != nil {
		return nil, err
	}
	return &grpc_health_v1.HealthCheckResponse{Status: grpc_health_v1.HealthCheckResponse_SERVING}, nil
}

func (p *probe) List(ctx context.Context, _ *grpc_health_v1.HealthListRequest) (*grpc_health_v1.HealthListResponse, error) {
	if err := p.arrive(ctx); err != nil {
		return nil, err
	}
	return &grpc_health_v1.HealthListResponse{}, nil
}

func (p *probe) Watch(_ *grpc_health_v1.HealthCheckRequest, stream grpc.ServerStreamingServer[grpc_health_v1.HealthCheckResponse]) error {
	if err := p.arrive(stream.Context()); err != nil {
		return err
	}
	return stream.Send(&grpc_health_v1.HealthCheckResponse{Status: grpc_health_v1.HealthCheckResponse_SERVING})
}

// arrive counts a call that reached the probe, keeps the metadata it arrived
// with and returns what the probe answers.
func (p *probe) arrive(ctx context.Context) error {
	p.reached.Add(1)
	md, _ := metadata.FromIncomingContext(ctx)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.metadata = md
	return p.answer
}

// answers has the calls that reach the probe from now on answer err.
func (p *probe) answers(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.answer = err
}

// lastMetadata returns the metadata the last call that reached the probe
// arrived with.
func (p *probe) lastMetadata() metadata.MD {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.metadata
}

// serve starts a gRPC server with p on a port of the loopback, for the test
// to stop when it ends, and returns the address it listens at.
func serve(t *testing.T, p *probe) string {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := grpc.NewServer()
	grpc_health_v1.RegisterHealthServer(srv, p)
	go func() { _ = srv.Serve(listener) }()
	t.Cleanup(srv.Stop)
	return listener.Addr().String()
}

// dial connects to target in plaintext, with opts besides, for the test to
// close when it ends.
func dial(t *testing.T, target string, opts ...grpc.DialOption) *grpc.ClientConn {
	t.Helper()

	conn, err := grpcclient.New(target, append([]grpc.DialOption{grpc.WithTransportCredentials(insecure.NewCredentials())}, opts...)...)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// callsTimed returns the count of the calls rpc_client_call_duration_seconds
// holds for the server at addr under each combination of method, status and
// error type, the three written with bars between them, having checked that
// each series is a gRPC one in the buckets the conventions advise for the
// metric and a native histogram as well.
func callsTimed(t *testing.T, addr string) map[string]uint64 {
	t.Helper()

	host, port, err := net.SplitHostPort(addr)
	require.NoError(t, err)
	families, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	timed := map[string]uint64{}
	for _, family := range families {
		if family.GetName() != "rpc_client_call_duration_seconds" {
			continue
		}
		for _, series := range family.GetMetric() {
			labels := map[string]string{}
			for _, label := range series.GetLabel() {
				labels[label.GetName()] = label.GetValue()
			}
			if labels["server_address"] != host || labels["server_port"] != port {
				continue
			}
			require.Equal(t, "grpc", labels["rpc_system_name"])
			bounds := make([]float64, 0, len(series.GetHistogram().GetBucket()))
			for _, bucket := range series.GetHistogram().GetBucket() {
				bounds = append(bounds, bucket.GetUpperBound())
			}
			require.Equal(t, []float64{0.0001, 0.00025, 0.0005, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60}, bounds)
			require.NotNil(t, series.GetHistogram().Schema, "the histogram is a native one as well")
			timed[labels["rpc_method"]+"|"+labels["rpc_status_code"]+"|"+labels["error_type"]] += series.GetHistogram().GetSampleCount()
		}
	}
	return timed
}
