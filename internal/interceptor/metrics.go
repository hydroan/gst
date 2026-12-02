package interceptor

import (
	"strings"
	"time"

	"github.com/hydroan/gst/internal/metrics"
	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/genproto/googleapis/rpc/code"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
)

// The labels of callDuration: the attributes the OpenTelemetry semantic
// conventions give rpc.server.call.duration, written the way Prometheus
// writes a name. The error type is the one label it shares with the metrics
// of other packages, see metrics.LabelErrorType.
const (
	labelSystemName = "rpc_system_name"
	labelMethod     = "rpc_method"
	labelStatusCode = "rpc_status_code"
)

// systemName is the system label of every call the server answers: the
// conventions' name of gRPC.
const systemName = "grpc"

// callDuration times every call the server answered, unary or stream, the
// conventions' rpc.server.call.duration: by the method, service and all, and
// by the status the call ended with, in the name the protocol gives it — OK,
// NOT_FOUND. A status that says the server failed, the ones the conventions
// list for a server (see observeCall), is the call's error type as well.
//
// The buckets are the ones the conventions advise for the metric.
var callDuration = metrics.NewHistogramVec(prometheus.HistogramOpts{
	Name: "rpc_server_call_duration_seconds",
	Help: "Measures the duration of an incoming Remote Procedure Call (RPC).",
	Buckets: []float64{
		0.0001, 0.00025, 0.0005, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05,
		0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60,
	},
}, []string{labelSystemName, labelMethod, labelStatusCode, metrics.LabelErrorType})

// observeCall records the call of fullMethod, which ended with status and
// took elapsed, in callDuration, the trace id of span its exemplar when the
// trace is sampled (see metrics.ObserveWithExemplar). The method is labeled
// the way the conventions write one, the service and the method without the
// slash grpc-go leads a full method with; the status by the name the
// protocol gives the code, which the code's own String does not spell.
func observeCall(fullMethod string, status codes.Code, elapsed time.Duration, span trace.SpanContext) {
	name := code.Code(status).String() //nolint:gosec // G115: a status code is one of the protocol's seventeen; any other prints as its number.
	var errorType string
	switch status {
	case codes.Unknown, codes.DeadlineExceeded, codes.Unimplemented, codes.Internal, codes.Unavailable, codes.DataLoss:
		errorType = name
	}
	metrics.ObserveWithExemplar(
		callDuration.WithLabelValues(systemName, strings.TrimPrefix(fullMethod, "/"), name, errorType),
		elapsed.Seconds(), span,
	)
}

// PresetCalls gives every method srv serves its series of calls that ended
// OK, at zero, so a dashboard finds a method before its first call.
func PresetCalls(srv *grpc.Server) {
	for service, info := range srv.GetServiceInfo() {
		for _, method := range info.Methods {
			callDuration.WithLabelValues(systemName, service+"/"+method.Name, code.Code_OK.String(), "")
		}
	}
}
