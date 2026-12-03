package redis_test

import (
	"context"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/internal/testutil/tracingtest"
	gstredis "github.com/hydroan/gst/redis"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// TestHealthReportsReachableServer asserts the readiness answer a connected
// process gives.
func TestHealthReportsReachableServer(t *testing.T) {
	if err := gstredis.Health(t.Context()); err != nil {
		t.Fatalf("want a healthy connection, got %v", err)
	}
}

// TestNewRefusesHalfOfAKeyPair pins that a client, standalone or cluster,
// configured with one file of its certificate's key pair and not the other
// is refused as it is built, naming the file that is missing, rather than
// dialed without the certificate.
func TestNewRefusesHalfOfAKeyPair(t *testing.T) {
	cfg := config.Redis{Addr: "127.0.0.1:6379", Addrs: []string{"127.0.0.1:6379"}, TLSEnabled: true, CertFile: "client.crt"}
	const want = "failed to build TLS config: cert_file is set without key_file: a client certificate takes both"

	_, err := gstredis.New(cfg)
	require.EqualError(t, err, want)

	_, err = gstredis.NewCluster(cfg)
	require.EqualError(t, err, want)
}

// TestACommandWaitsNoLongerThanTheDeadlineOfItsContext pins that a client,
// standalone or cluster, holds a command to the deadline of the context it
// runs under: against a server that takes the connection and never answers,
// and with a minute of its own to read an answer, the command returns as the
// context ends, with the error of a deadline: the context's own from the
// standalone client, that of the connection from the cluster client, which
// meets the deadline while it reads the layout of the cluster.
func TestACommandWaitsNoLongerThanTheDeadlineOfItsContext(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, closed := listener.Accept()
			if closed != nil {
				return
			}
			t.Cleanup(func() { _ = conn.Close() })
		}
	}()
	silent := listener.Addr().String()
	cfg := config.Redis{Addr: silent, Addrs: []string{silent}, ReadTimeout: time.Minute}
	standalone, err := gstredis.New(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = standalone.Close() })
	cluster, err := gstredis.NewCluster(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = cluster.Close() })

	for name, client := range map[string]redis.Cmdable{"standalone": standalone, "cluster": cluster} {
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		asked := time.Now()
		err := client.Get(ctx, "sample").Err()
		waited := time.Since(asked)
		cancel()

		require.True(t, errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded), "%s: %v", name, err)
		require.Less(t, waited, 10*time.Second, name)
	}
}

// TestInitInstrumentsTracingWithoutCallerAttributes pins how Init instruments
// the client: every command still exports a span carrying the raw statement,
// which is what a trace is read for, but none of the code.* caller
// attributes, which redisotel would resolve to the framework's own redis
// helpers rather than to the caller, at the cost of a stack walk per command.
func TestInitInstrumentsTracingWithoutCallerAttributes(t *testing.T) {
	// The client TestMain connected carries no instrumentation, the suite
	// running with tracing configured off; reconnecting once this test has
	// turned tracing on installs it, bound to the provider the test
	// installed. Registered before Enable so that it runs after Enable's own
	// cleanup has turned tracing off again, the reconnect below hands the
	// suite back a bare client instead of one whose hook points at a
	// provider that is gone.
	t.Cleanup(func() {
		require.NoError(t, gstredis.Close())
		require.NoError(t, gstredis.Init())
	})
	tracingtest.Enable(t)
	recorder := tracingtest.Record(t)
	require.NoError(t, gstredis.Close())
	require.NoError(t, gstredis.Init())

	key := "redis_test:tracing:" + t.Name()
	require.NoError(t, gstredis.Set(t.Context(), key, "value", time.Minute))
	t.Cleanup(func() { _ = gstredis.Del(t.Context(), key) })

	span := tracingtest.EndedNamed(t, recorder, "set")
	keys := make([]string, 0, len(span.Attributes()))
	for _, kv := range span.Attributes() {
		keys = append(keys, string(kv.Key))
	}
	require.Contains(t, keys, "db.statement", "the statement is what a redis span is read for")
	for _, key := range keys {
		require.False(t, strings.HasPrefix(key, "code."), "caller attribute %q must not be recorded", key)
	}
}

// TestInitLeavesCommandsBareWhenTracingIsOff pins the other side of the
// gate: with tracing configured off, a command on the client Init connected
// costs exactly what it costs on a client fresh from New, which carries the
// hook that records the command and nothing of tracing, because no hook
// formats the statement or opens a span for nobody.
func TestInitLeavesCommandsBareWhenTracingIsOff(t *testing.T) {
	require.False(t, config.App.OTEL.Enabled, "the suite runs with tracing configured off")
	connected, err := gstredis.Client()
	require.NoError(t, err)
	bare, err := gstredis.New(config.App.Redis)
	require.NoError(t, err)
	t.Cleanup(func() { _ = bare.Close() })

	key := gstredis.Key("redis_test:bare:" + t.Name())
	t.Cleanup(func() { _ = connected.Del(context.Background(), key).Err() })
	allocsPerSet := func(client redis.UniversalClient) int {
		ctx := context.Background()
		// The first command dials the connection; keep it out of the count.
		require.NoError(t, client.Set(ctx, key, "value", time.Minute).Err())
		// AllocsPerRun averages over whole allocations, so the count is an
		// integer already.
		return int(testing.AllocsPerRun(200, func() {
			if err := client.Set(ctx, key, "value", time.Minute).Err(); err != nil {
				t.Error(err)
			}
		}))
	}
	require.Equal(t, allocsPerSet(bare), allocsPerSet(connected), "a command on the connected client must cost what it costs on a client fresh from New")
}

// BenchmarkCommandInstrumentation prices what Init's instrumentation adds to
// one command: the same SET runs on the client Init connected and on a client
// fresh from New, which carries no tracing hook. The gap between the two is
// the tracing hook's share; with tracing configured off there is none to pay.
func BenchmarkCommandInstrumentation(b *testing.B) {
	instrumented, err := gstredis.Client()
	require.NoError(b, err)
	bare, err := gstredis.New(config.App.Redis)
	require.NoError(b, err)
	b.Cleanup(func() { _ = bare.Close() })

	key := gstredis.Key("redis_test:bench:" + b.Name())
	b.Cleanup(func() { _ = instrumented.Del(context.Background(), key).Err() })

	clients := []struct {
		name   string
		client redis.UniversalClient
	}{
		{name: "instrumented", client: instrumented},
		{name: "bare", client: bare},
	}
	for _, c := range clients {
		b.Run(c.name, func(b *testing.B) {
			ctx := context.Background()
			// The first command dials the connection; keep it out of the loop.
			require.NoError(b, c.client.Set(ctx, key, "value", time.Minute).Err())
			for b.Loop() {
				if err := c.client.Set(ctx, key, "value", time.Minute).Err(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
