package ratelimiter_test

import (
	"context"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/interceptor/ratelimiter"
	"github.com/hydroan/gst/internal/grpcclient"
	"github.com/hydroan/gst/internal/grpcserver"
	"github.com/hydroan/gst/internal/interceptor"
	"github.com/hydroan/gst/internal/requestctx"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
)

// slowRefill is far longer than any test run, so a token a test spends does not
// come back while the test is still looking.
const slowRefill = time.Hour

// keyRetryPushback is the trailer a refusal names its wait in.
const keyRetryPushback = "grpc-retry-pushback-ms"

// TestRateLimiterAllowsBurstThenRefuses pins the core contract: a key may
// spend its whole bucket, each call going on with its context, and the call
// after that is refused with ResourceExhausted, the sentence of the HTTP
// middleware and no context to go on with.
func TestRateLimiterAllowsBurstThenRefuses(t *testing.T) {
	limit := ratelimiter.RateLimiter(ratelimiter.Bucket{Capacity: 2, RefillEvery: slowRefill}, ratelimiter.WithKeyFunc(constantKey(t.Name())))

	for range 2 {
		ctx, err := limit(t.Context())
		require.NoError(t, err)
		require.Equal(t, t.Context(), ctx)
	}

	ctx, err := limit(t.Context())
	require.Nil(t, ctx)
	require.Equal(t, codes.ResourceExhausted, status.Code(err))
	require.Equal(t, "too many requests", status.Convert(err).Message())
}

// TestRateLimiterKeysByClientNetworkByDefault pins the default key: without a
// KeyFunc each client gets its own bucket, an IPv4 client by its address and
// an IPv6 client by the /64 it sends from, whatever address of it.
func TestRateLimiterKeysByClientNetworkByDefault(t *testing.T) {
	limit := ratelimiter.RateLimiter(ratelimiter.Bucket{Capacity: 1, RefillEvery: slowRefill})
	refused := func(clientIP string) bool {
		_, err := limit(from(t, clientIP))
		return status.Code(err) == codes.ResourceExhausted
	}

	require.False(t, refused("198.51.100.11"))
	require.True(t, refused("198.51.100.11"))
	require.False(t, refused("198.51.100.12"), "a different address must get its own bucket")

	require.False(t, refused("2001:db8:1:2::11"))
	require.True(t, refused("2001:db8:1:2::12"), "another address of the same /64 is the same client")
	require.False(t, refused("2001:db8:1:3::11"), "an address of another /64 must get its own bucket")
}

// TestRateLimiterTakesAKeyFunctionAtItsWord pins that the grouping of the
// default key is the default's alone: a key function returning the client
// address gets a bucket per address, two of one /64 included.
func TestRateLimiterTakesAKeyFunctionAtItsWord(t *testing.T) {
	limit := ratelimiter.RateLimiter(ratelimiter.Bucket{Capacity: 1, RefillEvery: slowRefill},
		ratelimiter.WithKeyFunc(func(ctx context.Context) string { return requestctx.FromContext(ctx).ClientIP() }))

	_, err := limit(from(t, "2001:db8:1:4::11"))
	require.NoError(t, err)
	_, err = limit(from(t, "2001:db8:1:4::12"))
	require.NoError(t, err)
}

// TestRateLimiterHonorsSkipFunc pins the bypass: a skipped call never touches
// a bucket, so it stays allowed past the burst.
func TestRateLimiterHonorsSkipFunc(t *testing.T) {
	type skipKey struct{}
	limit := ratelimiter.RateLimiter(ratelimiter.Bucket{Capacity: 1, RefillEvery: slowRefill},
		ratelimiter.WithKeyFunc(constantKey(t.Name())),
		ratelimiter.WithSkipFunc(func(ctx context.Context) bool { return ctx.Value(skipKey{}) != nil }),
	)

	_, err := limit(t.Context())
	require.NoError(t, err)
	_, err = limit(t.Context())
	require.Equal(t, codes.ResourceExhausted, status.Code(err))
	skipped := context.WithValue(t.Context(), skipKey{}, true)
	ctx, err := limit(skipped)
	require.NoError(t, err)
	require.Equal(t, skipped, ctx)
}

// TestRateLimiterIgnoresWhatAnOptionLeavesUnset pins that a nil option in the
// variadic list is skipped rather than dereferenced, and that a nil key or
// skip function counts as not given: the default key, the client address,
// stays in force and nothing is skipped.
func TestRateLimiterIgnoresWhatAnOptionLeavesUnset(t *testing.T) {
	limit := ratelimiter.RateLimiter(ratelimiter.Bucket{Capacity: 1, RefillEvery: slowRefill},
		nil, ratelimiter.WithKeyFunc(nil), ratelimiter.WithSkipFunc(nil))

	_, err := limit(from(t, "198.51.100.31"))
	require.NoError(t, err)
	_, err = limit(from(t, "198.51.100.31"))
	require.Equal(t, codes.ResourceExhausted, status.Code(err))
	_, err = limit(from(t, "198.51.100.32"))
	require.NoError(t, err)
}

// TestOptionsTolerateNilConfig pins that options are safe to apply to a nil
// config.
func TestOptionsTolerateNilConfig(t *testing.T) {
	require.NotPanics(t, func() {
		ratelimiter.WithKeyFunc(func(context.Context) string { return "sample" })(nil)
		ratelimiter.WithSkipFunc(func(context.Context) bool { return true })(nil)
		ratelimiter.WithRedis("sample")(nil)
	})
}

// TestRateLimiterPanicsOnABucketThatCannotBeHonored pins that a limit which
// cannot be honored fails where it is written, one never given among them: a
// limiter has no bucket of its own to fall back on.
func TestRateLimiterPanicsOnABucketThatCannotBeHonored(t *testing.T) {
	require.PanicsWithError(t, "ratelimiter: bucket capacity must be positive, got 0", func() {
		ratelimiter.RateLimiter(ratelimiter.Bucket{})
	})
	require.PanicsWithError(t, "ratelimiter: bucket refill interval must be positive, got 0s", func() {
		ratelimiter.RateLimiter(ratelimiter.Bucket{Capacity: 1})
	})
}

// TestRateLimiterPanicsOnARedisNameItCannotKeepItsBucketsUnder pins that the
// name given to WithRedis reaches the limiter and is checked where the
// limiter is written: an empty one and one another limiter already has are
// refused, since the replicas of a deployment find one another's buckets by
// the name and two limiters under one would spend one bucket.
func TestRateLimiterPanicsOnARedisNameItCannotKeepItsBucketsUnder(t *testing.T) {
	bucket := ratelimiter.Bucket{Capacity: 1, RefillEvery: slowRefill}
	require.PanicsWithError(t, "ratelimiter: the name a limiter keeps its buckets in redis under must not be empty", func() {
		ratelimiter.RateLimiter(bucket, ratelimiter.WithRedis(""))
	})

	// The names are taken for the life of the process, which may run the test
	// more than once.
	name := t.Name() + "/" + strconv.FormatInt(time.Now().UnixNano(), 36)
	ratelimiter.RateLimiter(bucket, ratelimiter.WithRedis(name))
	require.PanicsWithError(t, `ratelimiter: another limiter keeps its buckets in redis under the name "`+name+`"`, func() {
		ratelimiter.RateLimiter(bucket, ratelimiter.WithRedis(name))
	})
}

// TestARefusalThroughTheServerTellsTheClientWhenToComeBack pins the refusal
// end to end, on the server's own listener with the limiter registered for
// every call: past the burst a unary call is answered ResourceExhausted with
// a grpc-retry-pushback-ms trailer naming the milliseconds until the bucket
// holds a token again, and so is a stream as it opens, which spends a token
// like a call.
func TestARefusalThroughTheServerTellsTheClientWhenToComeBack(t *testing.T) {
	interceptor.Register(ratelimiter.RateLimiter(ratelimiter.Bucket{Capacity: 2, RefillEvery: slowRefill}))
	grpcserver.Register(func(r grpc.ServiceRegistrar) {
		r.RegisterService(&grpc.ServiceDesc{
			ServiceName: "gst.test.Echo",
			HandlerType: (*any)(nil),
			Methods:     []grpc.MethodDesc{pingMethod()},
			Streams: []grpc.StreamDesc{{
				StreamName:    "Watch",
				ServerStreams: true,
				Handler:       func(any, grpc.ServerStream) error { return nil },
			}},
			Metadata: "gst/test/echo.proto",
		}, nil)
	}, interceptor.Method{Name: "/gst.test.Echo/Ping"}, interceptor.Method{Name: "/gst.test.Echo/Watch"})
	conn := dial(t, startServer(t))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	ping := func(trailer *metadata.MD) error {
		return conn.Invoke(ctx, "/gst.test.Echo/Ping", &emptypb.Empty{}, &emptypb.Empty{}, grpc.WaitForReady(true), grpc.Trailer(trailer))
	}
	requirePushback := func(trailer metadata.MD) {
		t.Helper()
		values := trailer.Get(keyRetryPushback)
		require.Len(t, values, 1)
		wait, err := strconv.Atoi(values[0])
		require.NoError(t, err)
		require.Greater(t, wait, int((slowRefill - time.Minute).Milliseconds()))
		require.LessOrEqual(t, wait, int(slowRefill.Milliseconds()))
	}

	var trailer metadata.MD
	require.NoError(t, ping(&trailer))
	require.Empty(t, trailer.Get(keyRetryPushback))
	require.NoError(t, ping(&trailer))

	err := ping(&trailer)
	require.Equal(t, codes.ResourceExhausted, status.Code(err))
	require.Equal(t, "too many requests", status.Convert(err).Message())
	requirePushback(trailer)

	watching, err := conn.NewStream(ctx, &grpc.StreamDesc{StreamName: "Watch", ServerStreams: true}, "/gst.test.Echo/Watch")
	require.NoError(t, err)
	require.NoError(t, watching.SendMsg(&emptypb.Empty{}))
	require.NoError(t, watching.CloseSend())
	require.Equal(t, codes.ResourceExhausted, status.Code(watching.RecvMsg(&emptypb.Empty{})))
	requirePushback(watching.Trailer())
}

// from returns the context of a call arriving from clientIP.
func from(t *testing.T, clientIP string) context.Context {
	t.Helper()
	return requestctx.WithMetadata(t.Context(), requestctx.New(requestctx.Fields{ClientIP: clientIP}))
}

// constantKey returns a KeyFunc pinning every call to one bucket, whatever
// address it arrives from.
func constantKey(key string) func(context.Context) string {
	return func(context.Context) string { return key }
}

// pingMethod builds the descriptor of the unary rpc Ping of gst.test.Echo,
// answering an empty message with an empty message after running the
// server's interceptors, the way generated code does.
func pingMethod() grpc.MethodDesc {
	return grpc.MethodDesc{
		MethodName: "Ping",
		Handler: func(_ any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
			in := new(emptypb.Empty)
			if err := dec(in); err != nil {
				return nil, err
			}
			handler := func(context.Context, any) (any, error) { return &emptypb.Empty{}, nil }
			if interceptor == nil {
				return handler(ctx, in)
			}
			return interceptor(ctx, in, &grpc.UnaryServerInfo{FullMethod: "/gst.test.Echo/Ping"}, handler)
		},
	}
}

// startServer runs the server on a free port of the loopback interface and
// returns its address; the server stops when the test ends.
func startServer(t *testing.T) string {
	t.Helper()
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr, ok := probe.Addr().(*net.TCPAddr)
	require.True(t, ok)
	require.NoError(t, probe.Close())
	saved := config.App.GRPC
	config.App.GRPC = config.GRPC{Listen: "127.0.0.1", Port: addr.Port}
	t.Cleanup(func() { config.App.GRPC = saved })
	errs := make(chan error, 1)
	go func() { errs <- grpcserver.Run() }()
	t.Cleanup(func() {
		grpcserver.Stop(context.Background())
		require.NoError(t, <-errs)
	})
	return addr.String()
}

// dial connects to addr in plaintext.
func dial(t *testing.T, addr string) *grpc.ClientConn {
	t.Helper()
	conn, err := grpcclient.New(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}
