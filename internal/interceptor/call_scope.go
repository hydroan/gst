package interceptor

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/hydroan/gst/internal/execctx"
	"github.com/hydroan/gst/internal/grpcstatus"
	"github.com/hydroan/gst/internal/logfield"
	"github.com/hydroan/gst/internal/logger"
	"github.com/hydroan/gst/internal/requestctx"
	"github.com/hydroan/gst/internal/tracing"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

// trustedProxies are the networks whose peers may speak for the client,
// server.trusted_proxies as ServerOptions was handed it; the call scope
// resolves the client address of every call under it (see enterCall).
var trustedProxies []netip.Prefix

// The metadata keys the call scope reads, in the lowercase gRPC metadata
// keeps its keys in: keyUserAgent and keyAuthority are what the User-Agent
// header and the request's host arrive as.
const (
	keyUserAgent = "user-agent"
	keyAuthority = ":authority"
)

// keyTraceID carries the trace id in and out: execctx.HeaderTraceID, the
// header the HTTP listener carries it in, lowercased once here. Metadata
// lowercases a key on every read and write, and allocates to do it when
// the key is not lowercase already.
var keyTraceID = strings.ToLower(execctx.HeaderTraceID)

// keyGrpcCode is the access-log field naming the status code a call ended
// with, OK or NotFound. It is not the HTTP access log's status, a number: the
// two codes share no number space, so each listener's log names its own (see
// logfield.Status).
const keyGrpcCode = "grpc_code"

// accessLogFieldCap is the most fields an access-log entry carries, the
// eleven every entry has plus the error of a failed call, so the slice is
// allocated once per call; a test holds the worst case to it, which is what
// keeps it honest when a field is added.
const accessLogFieldCap = 12

// unaryScope gives a unary call what the HTTP listener's tracing and
// access-log middleware give a request (a stream gets the same from
// streamScope, both through enterCall and callScope.leave). It
// stamps the call's trace id on the context as the identity of the
// execution — the server span's when tracing is on, the span being the
// root the call's inner spans hang off; the caller's x-trace-id otherwise,
// which with tracing on seeds the span's trace id the way the X-Trace-ID
// header does over HTTP; or a generated one — and publishes it in the
// response header, which goes out with the status of a failed call as
// well; attaches the request metadata a ServiceContext built on the
// context answers for, and keeps the call record an authentication
// interceptor later adds the caller to (see WithCaller); and, once the
// handler returns, writes the call's entry to the access log with the
// fields the HTTP entry carries, the caller as established by then, the
// status being the code's name and, for a failed call, the status message
// beside it.
//
// The metadata names the action the call runs the way the HTTP listener
// names a request's: the route and HTTP method the registration described
// the rpc with, /api/records/:id and GET, STREAM for a Stream action (see
// Method), so a hook, a log or a span reads the same route and method
// whichever listener served the action, the method of a Stream action apart,
// which over HTTP is the GET of its handshake; the full method as path and
// request URI, the call's target on the wire the way a request's path is; the
// address of the peer and whether it speaks TLS, the authority the call was
// addressed to and the user agent; and whether the method requires auth, as
// the registration described it (see Method.Public). A method the
// registration described with no action, the health and reflection services'
// among them, keeps the full method as its route and POST, the method every
// gRPC call is on the wire, as its method. The client address a proxy in
// front forwards is believed from the peers server.trusted_proxies names
// alone, the stance the HTTP listener takes through gin, resolved by
// requestctx.ClientIP the way gin resolves it, from every value a header
// carries joined by commas, the way gin reads a header sent over several
// lines; from any other peer the address is the peer's own. The protocol such
// headers carry is not read: whether the connection speaks TLS is the
// connection's own fact.
func unaryScope(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	scope := enterCall(ctx, info.FullMethod)
	rsp, err := handler(scope.ctx, req)
	return rsp, scope.leave(err)
}

// streamScope is unaryScope for a stream: the scope is entered
// once, ahead of the first message, the handler gets the stream on the
// scoped context, and the access-log entry is written once the stream is
// over, with the status it ended with.
func streamScope(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
	scope := enterCall(ss.Context(), info.FullMethod)
	return scope.leave(handler(srv, withStreamContext(scope.ctx, ss)))
}

// callScope is a call inside its call scope: the context the handler
// runs on and what the access-log entry written when the call ends needs.
type callScope struct {
	ctx        context.Context
	fullMethod string
	record     *callRecord
	meta       requestctx.Metadata
	traceID    string
	start      time.Time
}

// serviceOf returns the service of the full method name of an rpc, the
// part between its slashes: grpc.health.v1.Health of
// /grpc.health.v1.Health/Check.
func serviceOf(fullMethod string) string {
	service, _, _ := strings.Cut(strings.TrimPrefix(fullMethod, "/"), "/")
	return service
}

// enterCall enters the call scope of the call of fullMethod on ctx (see
// unaryScope): the trace id, the request metadata and the call record
// go on the context, and the trace id goes out in the response header.
func enterCall(ctx context.Context, fullMethod string) *callScope {
	start := time.Now()
	md, _ := metadata.FromIncomingContext(ctx)
	var traceID string
	if sc := trace.SpanContextFromContext(ctx); sc.HasTraceID() {
		traceID = sc.TraceID().String()
		ctx = tracing.ContextWithRequestRootSpan(ctx)
	} else {
		traceID = execctx.TraceIDOf(first(md, keyTraceID))
	}
	ctx = execctx.WithTraceID(ctx, traceID)
	address, tls := peerOf(ctx)
	if peer, err := netip.ParseAddr(address); err == nil {
		address = requestctx.ClientIP(peer, trustedProxies, func(name string) string { return strings.Join(md.Get(name), ",") }).String()
	}
	method := methods[fullMethod]
	route, httpMethod := fullMethod, http.MethodPost
	if method.Route != "" {
		route = method.Route
	}
	if method.HTTPMethod != "" {
		httpMethod = method.HTTPMethod
	}
	c := &callRecord{method: method, fields: requestctx.Fields{
		Route:        route,
		Path:         fullMethod,
		RequestURI:   fullMethod,
		Method:       httpMethod,
		ClientIP:     address,
		UserAgent:    first(md, keyUserAgent),
		Host:         first(md, keyAuthority),
		TLS:          tls,
		RequiresAuth: requiresAuth(serviceOf(fullMethod), fullMethod),
	}}
	meta := requestctx.New(c.fields)
	ctx = requestctx.WithMetadata(context.WithValue(ctx, callRecordKey{}, c), meta)
	// SetHeader fails only on a context carrying no call, which the
	// server's own contexts never are.
	_ = grpc.SetHeader(ctx, metadata.Pairs(keyTraceID, traceID))
	return &callScope{ctx: ctx, fullMethod: fullMethod, record: c, meta: meta, traceID: traceID, start: start}
}

// leave records the call, which ended with err, in the metrics (see
// observeCall), writes its access-log entry, the duration the one the metric
// records, and returns the error the call is answered with: err as it is when
// the call answers it so (see answeredAsIs), Internal otherwise. The entry's
// error field carries the status message of a failed call, or err itself when
// the call answers Internal for it, the way the HTTP access log carries the
// error of a response the listener could not encode.
func (s *callScope) leave(err error) error {
	mapped := err != nil && !answeredAsIs(err)
	answer := err
	if mapped {
		answer = grpcstatus.Error(err)
	}
	st := statusOf(answer)
	elapsed := time.Since(s.start)
	observeCall(s.fullMethod, st.Code(), elapsed, trace.SpanContextFromContext(s.ctx))
	if logger.GRPC == nil {
		// A process that never initialized its loggers, which bootstrap
		// always does before a server is built; its other loggers drop
		// entries too.
		return answer
	}
	fields := make([]zapcore.Field, 0, accessLogFieldCap)
	fields = append(
		fields,
		zap.String(keyGrpcCode, st.Code().String()),
		logfield.Method(s.meta.Method()),
		logfield.Username(s.record.caller.Username),
		logfield.UserID(s.record.caller.UserID),
		logfield.TenantID(s.record.caller.TenantID),
		logfield.TraceID(s.traceID),
		logfield.Route(s.meta.Route()),
		logfield.Path(s.meta.Path()),
		zap.String("ip", s.meta.ClientIP()),
		zap.String("user_agent", s.meta.UserAgent()),
		logfield.Duration(elapsed),
	)
	if err != nil {
		text := st.Message()
		if mapped {
			text = err.Error()
		}
		fields = append(fields, zap.String("error", text))
	}
	logger.GRPC.Info(s.fullMethod, fields...)
	return answer
}

// answeredAsIs reports whether the call answers err as it is: a status
// error, which the handler mapped already, or a context error, which
// grpc-go maps to Canceled or DeadlineExceeded itself. Any other error is
// the server's own failure, a value a generated ToProto could not write
// among them, answered Internal with gst.FailureMsg (see grpcstatus.Error) the
// way the HTTP listener answers a response it could not encode, the error
// itself in the access log.
func answeredAsIs(err error) bool {
	if _, ok := status.FromError(err); ok {
		return true
	}
	return status.FromContextError(err).Code() != codes.Unknown
}

// statusOf returns the status the server answers err with, the way grpc-go
// derives it: the status of a status error, Canceled or DeadlineExceeded for
// a context error, Unknown for any other error and OK for none.
func statusOf(err error) *status.Status {
	if err == nil {
		return status.New(codes.OK, "")
	}
	if st, ok := status.FromError(err); ok {
		return st
	}
	return status.FromContextError(err)
}

// first returns the first value md carries under key, "" when none.
func first(md metadata.MD, key string) string {
	if values := md.Get(key); len(values) > 0 {
		return values[0]
	}
	return ""
}

// peerOf returns the address of the peer the call came from, without its
// port the way gin's ClientIP reports an HTTP client, and whether the
// connection speaks TLS; "" and false for a call with no peer, which only a
// handler called outside a server sees.
func peerOf(ctx context.Context) (address string, tls bool) {
	p, ok := peer.FromContext(ctx)
	if !ok || p.Addr == nil {
		return "", false
	}
	address = p.Addr.String()
	if host, _, err := net.SplitHostPort(address); err == nil {
		address = host
	}
	_, tls = p.AuthInfo.(credentials.TLSInfo)
	return address, tls
}
