package interceptor

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/internal/execctx"
	"github.com/hydroan/gst/internal/gst"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// TestRegisterRunsTheProjectInterceptorsInsideTheBuiltinChain pins where the
// interceptors a project registers run: inside the framework's own chain,
// the common ones before the auth ones and each group in registration
// order, and around the handler.
func TestRegisterRunsTheProjectInterceptorsInsideTheBuiltinChain(t *testing.T) {
	reset(t)
	var mu sync.Mutex
	var order []string
	note := func(name string) Interceptor {
		return func(ctx context.Context) (context.Context, error) {
			mu.Lock()
			order = append(order, name)
			mu.Unlock()
			return ctx, nil
		}
	}
	RegisterAuth(note("auth"))
	Register(note("common-1"), note("common-2"))
	serve(map[string]func(context.Context) error{"Ping": func(context.Context) error {
		mu.Lock()
		order = append(order, "handler")
		mu.Unlock()
		return nil
	}})
	conn := dial(t, start(t), nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	require.NoError(t, call(ctx, conn, "Ping"))

	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, []string{"common-1", "common-2", "auth", "handler"}, order)
}

// TestRegisterAuthSkipsThePublicMethods pins that the auth interceptors leave
// the methods a service registers as public alone and guard every other one,
// the way the HTTP listener keeps Public() routes out of the authenticated
// group.
func TestRegisterAuthSkipsThePublicMethods(t *testing.T) {
	reset(t)
	RegisterAuth(func(context.Context) (context.Context, error) {
		return nil, status.Error(codes.Unauthenticated, "no credentials")
	})
	serve(map[string]func(context.Context) error{
		"Ping": func(context.Context) error { return nil },
		"Look": func(context.Context) error { return nil },
	}, Method{Name: "/gst.test.Echo/Look", Public: true}, Method{Name: "/gst.test.Echo/Ping"})
	conn := dial(t, start(t), nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	require.NoError(t, call(ctx, conn, "Look"), "a public method needs no credentials")
	require.Equal(t, codes.Unauthenticated, status.Code(call(ctx, conn, "Ping")))
}

// TestRegisterAuthLeavesTheServersOwnServicesAlone pins that the interceptors
// RegisterAuth queued guard the project's methods alone: with one refusing
// every call, the health service still answers a check and a watch, the
// reflection service still lists the services, and the project's method is
// refused.
func TestRegisterAuthLeavesTheServersOwnServicesAlone(t *testing.T) {
	reset(t)
	RegisterAuth(func(context.Context) (context.Context, error) {
		return nil, status.Error(codes.Unauthenticated, "no credentials")
	})
	serve(map[string]func(context.Context) error{"Ping": func(context.Context) error { return nil }}, Method{Name: "/gst.test.Echo/Ping"})
	conn := dial(t, start(t), nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	require.Equal(t, grpc_health_v1.HealthCheckResponse_SERVING, healthOf(t, conn, ""))
	watch, err := grpc_health_v1.NewHealthClient(conn).Watch(ctx, &grpc_health_v1.HealthCheckRequest{})
	require.NoError(t, err)
	first, err := watch.Recv()
	require.NoError(t, err, "the health watch, a stream, takes no credentials either")
	require.Equal(t, grpc_health_v1.HealthCheckResponse_SERVING, first.GetStatus())
	names, err := services(t, conn)
	require.NoError(t, err)
	require.Contains(t, names, "gst.test.Echo")
	require.Equal(t, codes.Unauthenticated, status.Code(call(ctx, conn, "Ping")))
}

// TestRegisterLeavesTheServersOwnServicesAlone pins that the common
// interceptors leave the health and reflection services alone the way the auth
// interceptors do (see TestRegisterAuthLeavesTheServersOwnServicesAlone): they
// are the framework's, not the project's actions, the way the HTTP listener's
// probes run outside the middleware a project registers; a common interceptor
// refusing every call it sees still leaves a probe its answer.
func TestRegisterLeavesTheServersOwnServicesAlone(t *testing.T) {
	reset(t)
	Register(func(context.Context) (context.Context, error) {
		return nil, status.Error(codes.PermissionDenied, "refused")
	})
	serve(map[string]func(context.Context) error{"Ping": func(context.Context) error { return nil }}, Method{Name: "/gst.test.Echo/Ping"})
	conn := dial(t, start(t), nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	require.Equal(t, grpc_health_v1.HealthCheckResponse_SERVING, healthOf(t, conn, ""))
	watch, err := grpc_health_v1.NewHealthClient(conn).Watch(ctx, &grpc_health_v1.HealthCheckRequest{})
	require.NoError(t, err)
	first, err := watch.Recv()
	require.NoError(t, err, "the health watch, a stream, runs outside the common interceptors too")
	require.Equal(t, grpc_health_v1.HealthCheckResponse_SERVING, first.GetStatus())
	names, err := services(t, conn)
	require.NoError(t, err)
	require.Contains(t, names, "gst.test.Echo")
	require.Equal(t, codes.PermissionDenied, status.Code(call(ctx, conn, "Ping")), "the project's own methods stay intercepted")
}

// TestAPanicInAProjectInterceptorIsRecovered pins that the framework's
// recovery wraps the project's interceptors as it wraps the handler: the
// caller gets codes.Internal, the panic is logged and the server goes on.
func TestAPanicInAProjectInterceptorIsRecovered(t *testing.T) {
	reset(t)
	Register(func(context.Context) (context.Context, error) { panic("boom") })
	echo(nil, nil)
	conn := dial(t, start(t), nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	err := call(ctx, conn, "Ping")

	require.Equal(t, codes.Internal, status.Code(err))
	require.Len(t, recoveryLog.All(), 1)
	require.Equal(t, codes.Internal, status.Code(call(ctx, conn, "Ping")), "the server must outlive the panic")
}

// TestRegisterAfterTheChainsAreBuiltPanics pins that an interceptor
// registered once the chains of a server are built is a programming error,
// reported at once rather than left out of the chains quietly, like a
// service registered late.
func TestRegisterAfterTheChainsAreBuiltPanics(t *testing.T) {
	reset(t)
	echo(nil, nil)
	start(t)
	pass := func(ctx context.Context) (context.Context, error) { return ctx, nil }

	require.PanicsWithValue(t, "interceptor: Register after the server was built; register interceptors in package init functions", func() { Register(pass) })
	require.PanicsWithValue(t, "interceptor: RegisterAuth after the server was built; register interceptors in package init functions", func() { RegisterAuth(pass) })
}

// TestARefusalFromAProjectInterceptorAnswersItsStatus pins how the error an
// interceptor returns reaches the client: a status error as it is; a service
// error with the code its HTTP status maps to and its client-safe message,
// the cause it wraps kept out of the answer; any other error as Internal with
// the server failure message. Every error but a status error goes to the
// framework's log first, cause included, at the level its answer calls for
// (see gst.FailureLevel) and carrying the call's trace id, where the
// listener's own warnings go; the access log keeps its one entry a call.
func TestARefusalFromAProjectInterceptorAnswersItsStatus(t *testing.T) {
	reset(t)
	core, frameworkLog := observer.New(zapcore.DebugLevel)
	t.Cleanup(zap.ReplaceGlobals(zap.New(core)))
	RegisterAuth(func(ctx context.Context) (context.Context, error) {
		md, _ := metadata.FromIncomingContext(ctx)
		switch strings.Join(md.Get("refusal"), "") {
		case "status":
			return nil, status.Error(codes.Unauthenticated, "no credentials")
		case "service":
			return nil, gst.NewError(http.StatusForbidden, "forbidden")
		case "service with cause":
			return nil, gst.NewErrorWithCause(http.StatusUnauthorized, "no session", errors.New("session store unreachable"))
		default:
			return nil, errors.New("boom")
		}
	})
	serve(map[string]func(context.Context) error{"Ping": func(context.Context) error { return nil }})
	conn := dial(t, start(t), nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	for _, tt := range []struct {
		refusal string
		code    codes.Code
		message string
	}{
		{"status", codes.Unauthenticated, "no credentials"},
		{"service", codes.PermissionDenied, "forbidden"},
		{"service with cause", codes.Unauthenticated, "no session"},
		{"plain", codes.Internal, gst.FailureMsg},
	} {
		err := call(metadata.AppendToOutgoingContext(ctx, "refusal", tt.refusal), conn, "Ping")
		st, ok := status.FromError(err)
		require.True(t, ok, tt.refusal)
		require.Equal(t, tt.code, st.Code(), tt.refusal)
		require.Equal(t, tt.message, st.Message(), tt.refusal)
	}

	logged := frameworkLog.FilterMessage("interceptor refused the call").All()
	require.Len(t, logged, 3, "every error but a status error is logged before it is mapped")
	levels := make([]zapcore.Level, 0, len(logged))
	for _, entry := range logged {
		levels = append(levels, entry.Level)
		require.NotEmpty(t, entry.ContextMap()[execctx.KeyTraceID])
	}
	require.Equal(t, []zapcore.Level{zapcore.WarnLevel, zapcore.InfoLevel, zapcore.ErrorLevel}, levels,
		"a permission refused, a credential missing, the server's own failure: each at the level its answer calls for")
	require.Contains(t, logged[1].ContextMap()["error"], "session store unreachable")
	entries := accessLog.All()
	require.Len(t, entries, 4, "the access log keeps one entry a call, the refused ones included")
	for _, entry := range entries {
		require.Equal(t, "/gst.test.Echo/Ping", entry.Message)
	}
}
