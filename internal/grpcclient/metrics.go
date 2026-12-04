package grpcclient

import (
	"context"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/hydroan/gst/internal/metrics"
	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/genproto/googleapis/rpc/code"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/stats"
	"google.golang.org/grpc/status"
)

// callDuration times every call a connection makes, unary or stream, the
// conventions' rpc.client.call.duration, under the labels the attributes it
// gives the metric take in Prometheus: by the method, service and all, by the
// status the call ended with, in the name the protocol gives it — OK,
// NOT_FOUND — and by the address and the port of the server. Every status but
// OK is the call's error type as well, the conventions counting each as the
// error of a client, where the server's own call duration counts only the
// statuses that say the server failed.
//
// The buckets are the ones the conventions advise for the metric.
var callDuration = metrics.NewHistogramVec(prometheus.HistogramOpts{
	Name: "rpc_client_call_duration_seconds",
	Help: "Measures the duration of an outgoing Remote Procedure Call (RPC).",
	Buckets: []float64{
		0.0001, 0.00025, 0.0005, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05,
		0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60,
	},
}, []string{
	metrics.LabelRPCSystemName, metrics.LabelRPCMethod, metrics.LabelRPCStatusCode, metrics.LabelErrorType,
	metrics.LabelServerAddress, metrics.LabelServerPort,
})

// methodKey keys the full method of a call on its context (see timedCalls).
type methodKey struct{}

// timedCalls is the stats handler timing the calls of a connection in
// callDuration: from the start of a call to its end, with the status a unary
// call answered with or a stream ended with, as grpc-go reports them
// (stats.End), labeled with server, the server of the connection, and with
// the trace id of the call's span as the exemplar when the trace is sampled
// (see metrics.ObserveWithExemplar). grpc-go reports the end of a stream its
// caller gave up on as well, which an interceptor would not see.
//
// New sets server once grpc-go has read the target, before it hands the
// connection on, and so before any call.
type timedCalls struct {
	server server
}

func (*timedCalls) TagRPC(ctx context.Context, info *stats.RPCTagInfo) context.Context {
	return context.WithValue(ctx, methodKey{}, info.FullMethodName)
}

func (t *timedCalls) HandleRPC(ctx context.Context, rs stats.RPCStats) {
	end, ok := rs.(*stats.End)
	if !ok {
		return
	}
	fullMethod, _ := ctx.Value(methodKey{}).(string)
	statusCode := status.Code(end.Error)
	name := code.Code(statusCode).String() //nolint:gosec // G115: a status code is one of the protocol's seventeen; any other prints as its number.
	var errorType string
	if statusCode != codes.OK {
		errorType = name
	}
	metrics.ObserveWithExemplar(
		callDuration.WithLabelValues(metrics.RPCSystemNameGRPC, strings.TrimPrefix(fullMethod, "/"), name, errorType, t.server.address, t.server.port),
		end.EndTime.Sub(end.BeginTime).Seconds(), trace.SpanContextFromContext(ctx),
	)
}

func (*timedCalls) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context { return ctx }

func (*timedCalls) HandleConn(context.Context, stats.ConnStats) {}

// server is the address and the port of the server a connection calls, as
// the calls are timed and dropped by.
type server struct {
	address string
	port    string
}

// The schemes of the targets that name a unix socket, whose path keeps its
// leading slash.
const (
	schemeUnix         = "unix"
	schemeUnixAbstract = "unix-abstract"
)

// serverOf returns the server of target, a canonical gRPC target (see
// grpc.ClientConn.CanonicalTarget), the way otelgrpc reads one for the
// attributes of its spans: the host and the port of its endpoint,
// dns:///sample.internal:443 being sample.internal and 443 whatever authority
// it names; an endpoint without a numeric port, and the path of a unix
// socket, are the address alone; and a target that is no URL, or names no
// endpoint, is its own address. otelgrpc keeps its reading to itself, and
// grpc-go's resolver.Target.Endpoint drops the leading slash of a socket
// path.
func serverOf(target string) server {
	u, err := url.Parse(target)
	if err != nil {
		return server{address: target}
	}
	endpoint := u.Path
	if u.Scheme != schemeUnix && u.Scheme != schemeUnixAbstract {
		endpoint = strings.TrimPrefix(endpoint, "/")
	}
	if endpoint == "" {
		endpoint = u.Opaque
	}
	if endpoint == "" {
		return server{address: target}
	}
	host, port, err := net.SplitHostPort(endpoint)
	if err != nil {
		return server{address: endpoint}
	}
	if _, err = strconv.Atoi(port); err != nil {
		return server{address: host}
	}
	return server{address: host, port: port}
}
