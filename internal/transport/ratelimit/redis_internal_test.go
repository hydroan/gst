package ratelimit

import (
	"context"
	"io"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/internal/lifecycle"
	"github.com/hydroan/gst/internal/transport/inflight"
	gstredis "github.com/hydroan/gst/redis"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// The lines the limiters log as they leave Redis and as they return to it.
const (
	lostRedisMsg    = "rate limiters lost redis, every replica limiting on its own"
	reachedRedisMsg = "rate limiters reached redis again, the replicas sharing their buckets"
)

// TestTheReplicasOfADeploymentSpendOneBucketInRedis pins what keeping the
// buckets in Redis is for: the limiters two replicas build under one name
// spend one bucket per key between them.
func TestTheReplicasOfADeploymentSpendOneBucketInRedis(t *testing.T) {
	bucket := Bucket{Capacity: 3, RefillEvery: time.Hour}
	name := redisName(t)
	one := New(inflight.TransportHTTP, bucket, false, &name)
	// A process refuses a second limiter under the name; the one of another
	// replica is built by a process that never saw the first.
	redisNamesMu.Lock()
	delete(redisNames, name)
	redisNamesMu.Unlock()
	other := New(inflight.TransportHTTP, bucket, false, &name)

	for i, step := range []struct {
		replica       *Limiter
		wantRemaining int
		wantRefused   bool
	}{{one, 2, false}, {other, 1, false}, {other, 0, false}, {one, 0, true}, {other, 0, true}} {
		remaining, wait, err := step.replica.Take(t.Context(), "sample")
		require.NoError(t, err)
		require.Equal(t, step.wantRemaining, remaining, "request %d", i)
		require.Equal(t, step.wantRefused, wait > 0, "request %d", i)
	}
}

// TestALimiterInRedisFallsBackToTheProcessWhileRedisIsGone pins what a
// limiter keeping its buckets in Redis does when Redis cannot be reached: the
// request that found it gone, and every one after it, is decided from a
// bucket of the process, counted in gst_ratelimit_fallback_total, and logged
// once; and once Redis is back the limiter returns to the bucket it left
// there, logging that once too.
func TestALimiterInRedisFallsBackToTheProcessWhileRedisIsGone(t *testing.T) {
	logs := observeLogs(t)
	proxy := throughProxy(t, 0)
	limiter := New(inflight.TransportHTTP, Bucket{Capacity: 3, RefillEvery: time.Hour}, false, new(redisName(t)))
	fallenBack := func() float64 { return testutil.ToFloat64(fellBack.WithLabelValues(inflight.TransportHTTP)) }
	before := fallenBack()
	take := func() int {
		remaining, wait, err := limiter.Take(t.Context(), "sample")
		require.NoError(t, err)
		require.Zero(t, wait)
		return remaining
	}

	require.Equal(t, 2, take())
	require.InDelta(t, 0, fallenBack()-before, 0)

	proxy.cut()
	require.Equal(t, 2, take(), "the process keeps a bucket of its own, still full")
	require.Equal(t, 1, take())
	require.InDelta(t, 2, fallenBack()-before, 0)
	require.Equal(t, 1, logs.FilterMessage(lostRedisMsg).Len())
	require.Zero(t, logs.FilterMessage(reachedRedisMsg).Len())

	proxy.restore()
	require.Eventually(t, func() bool { return logs.FilterMessage(reachedRedisMsg).Len() == 1 }, 10*time.Second, 10*time.Millisecond)
	require.Equal(t, 1, take(), "the bucket in redis still holds what the first request left it")
	require.InDelta(t, 2, fallenBack()-before, 0)
	require.Equal(t, 1, logs.FilterMessage(lostRedisMsg).Len())
}

// TestALimiterInRedisWaitsNoLongerThanItsTimeoutForAnAnswer pins that a
// Redis taking requests and answering none holds a request up for
// redisTimeout and no longer, whatever its client would wait on its own: the
// client here is given a minute to read an answer, and the request is
// decided from the bucket of the process within a fraction of it. The
// requests after it are held up by nothing: they are not put to Redis until
// it spends a bucket again.
func TestALimiterInRedisWaitsNoLongerThanItsTimeoutForAnAnswer(t *testing.T) {
	proxy := throughProxy(t, time.Minute)
	limiter := New(inflight.TransportHTTP, Bucket{Capacity: 3, RefillEvery: time.Hour}, false, new(redisName(t)))
	_, _, err := limiter.Take(t.Context(), "sample")
	require.NoError(t, err)

	proxy.freeze()
	asked := time.Now()
	remaining, wait, err := limiter.Take(t.Context(), "sample")
	waited := time.Since(asked)

	require.NoError(t, err)
	require.Zero(t, wait)
	require.Equal(t, 2, remaining, "the process keeps a bucket of its own, still full")
	require.GreaterOrEqual(t, waited, redisTimeout)
	require.Less(t, waited, 10*time.Second)
	require.True(t, redisDown.Load())

	asked = time.Now()
	remaining, _, err = limiter.Take(t.Context(), "sample")
	require.NoError(t, err)
	require.Equal(t, 1, remaining)
	require.Less(t, time.Since(asked), redisTimeout)
}

// TestTheLimitersStayOnTheProcessUntilRedisSpendsABucketAgain pins what
// brings the limiters back to Redis: Redis spending a bucket with the script
// the requests run, not Redis answering. With Redis reachable again, and
// answering a ping, but the bucket the probes spend holding a value no
// script can spend, the limiters stay on the buckets of the process; they
// return once that bucket can be spent.
func TestTheLimitersStayOnTheProcessUntilRedisSpendsABucketAgain(t *testing.T) {
	proxy := throughProxy(t, 0)
	direct := redis.NewClient(&redis.Options{Addr: proxy.upstream, DB: config.App.Redis.DB})
	t.Cleanup(func() { _ = direct.Close() })
	probeKey := gstredis.Key(redisProbeKey)
	t.Cleanup(func() { _ = direct.Del(context.Background(), probeKey).Err() })
	limiter := New(inflight.TransportHTTP, Bucket{Capacity: 3, RefillEvery: time.Hour}, false, new(redisName(t)))

	proxy.cut()
	_, _, err := limiter.Take(t.Context(), "sample")
	require.NoError(t, err)
	require.True(t, redisDown.Load())
	require.NoError(t, direct.Set(t.Context(), probeKey, "sample", 0).Err())
	proxy.restore()

	require.Never(t, func() bool { return !redisDown.Load() }, 5*redisProbeInterval, 10*time.Millisecond)
	require.NoError(t, gstredis.Health(t.Context()), "redis answers a ping all the while")

	require.NoError(t, direct.Del(t.Context(), probeKey).Err())
	require.Eventually(t, func() bool { return !redisDown.Load() }, 10*time.Second, 10*time.Millisecond)
}

// TestALimiterInRedisDecidesARequestWhoseClientIsGone pins that a request
// canceled before it is decided is no failure of Redis: its bucket there is
// spent all the same, and the limiters stay on Redis.
func TestALimiterInRedisDecidesARequestWhoseClientIsGone(t *testing.T) {
	limiter := New(inflight.TransportHTTP, Bucket{Capacity: 3, RefillEvery: time.Hour}, false, new(redisName(t)))
	fallenBack := func() float64 { return testutil.ToFloat64(fellBack.WithLabelValues(inflight.TransportHTTP)) }
	before := fallenBack()
	gone, cancel := context.WithCancel(t.Context())
	cancel()

	for _, want := range []int{2, 1} {
		remaining, _, err := limiter.Take(gone, "sample")
		require.NoError(t, err)
		require.Equal(t, want, remaining)
	}
	remaining, _, err := limiter.Take(t.Context(), "sample")
	require.NoError(t, err)
	require.Zero(t, remaining, "the bucket in redis is the one the canceled requests spent")
	require.False(t, redisDown.Load())
	require.InDelta(t, 0, fallenBack()-before, 0)
}

// TestAProcessWithoutRedisRefusesToStartWithALimiterKeepingItsBucketsThere
// pins the check a process runs before its listeners open: the component the
// package registers is left out while no limiter keeps its buckets in Redis,
// starts when one does and Redis is there, and fails, naming the limiters,
// when the process holds no Redis client.
func TestAProcessWithoutRedisRefusesToStartWithALimiterKeepingItsBucketsThere(t *testing.T) {
	redisNamesMu.Lock()
	saved := redisNames
	redisNames = map[string]struct{}{}
	redisNamesMu.Unlock()
	t.Cleanup(func() {
		redisNamesMu.Lock()
		redisNames = saved
		redisNamesMu.Unlock()
	})
	var component lifecycle.Component
	for _, c := range lifecycle.Components(lifecycle.StageComponent) {
		if c.Name == "ratelimit" {
			component = c
		}
	}
	require.NotNil(t, component.Start, "the package registers its component")

	require.False(t, component.Enabled())
	New(inflight.TransportGRPC, Bucket{Capacity: 1, RefillEvery: time.Hour}, false, new("items"))
	New(inflight.TransportHTTP, Bucket{Capacity: 1, RefillEvery: time.Hour}, false, new("login"))
	require.True(t, component.Enabled())
	require.NoError(t, component.Start(t.Context()))

	require.NoError(t, gstredis.Close())
	t.Cleanup(func() { require.NoError(t, gstredis.Init()) })
	err := component.Start(t.Context())
	require.ErrorIs(t, err, gstredis.ErrDisabled)
	require.EqualError(t, err, `ratelimiter: the limiters ["items" "login"] keep their buckets in redis: redis is disabled`)
}

// redisName returns a name for a limiter of t to keep its buckets in Redis
// under that no other limiter has had: the names are taken for the life of
// the process, and the buckets outlive in Redis the test that spent them.
func redisName(t *testing.T) string {
	t.Helper()
	return t.Name() + "/" + strconv.FormatInt(time.Now().UnixNano(), 36)
}

// observeLogs captures what the framework logs for the rest of the test.
func observeLogs(t *testing.T) *observer.ObservedLogs {
	t.Helper()

	core, logs := observer.New(zapcore.InfoLevel)
	t.Cleanup(zap.ReplaceGlobals(zap.New(core)))
	return logs
}

// throughProxy reconnects the Redis client of the process through a proxy
// the test can take away and hand back, for the rest of the test; a positive
// readTimeout is how long the client waits for an answer. When the test ends
// the proxy is handed back, the limiters are awaited back on Redis and the
// client reconnects the way it was.
func throughProxy(t *testing.T, readTimeout time.Duration) *redisProxy {
	t.Helper()

	saved := config.App.Redis
	proxy := &redisProxy{t: t, upstream: saved.Addr, addr: "127.0.0.1:0"}
	proxy.restore()
	require.NoError(t, gstredis.Close())
	config.App.Redis.Addr = proxy.addr
	config.App.Redis.ReadTimeout = readTimeout
	require.NoError(t, gstredis.Init())
	t.Cleanup(func() {
		proxy.restore()
		require.Eventually(t, func() bool { return !redisDown.Load() }, 10*time.Second, 10*time.Millisecond)
		require.NoError(t, gstredis.Close())
		config.App.Redis = saved
		require.NoError(t, gstredis.Init())
		proxy.cut()
	})
	return proxy
}

// redisProxy stands between the Redis client of the process and the Redis of
// the test run, passing the bytes of every connection both ways until the
// test takes Redis away: cut closes the proxy, so that nothing connects, and
// freeze keeps it taking connections and answering none of them.
type redisProxy struct {
	t        *testing.T
	upstream string
	// addr is where the proxy listens, the same over every restore.
	addr string

	mu       sync.Mutex
	listener net.Listener
	conns    []net.Conn
	frozen   bool
}

// restore hands Redis back: the proxy listens, when it does not, and passes
// on what connects from now on.
func (p *redisProxy) restore() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.frozen = false
	p.dropLocked()
	if p.listener != nil {
		return
	}
	listener, err := net.Listen("tcp", p.addr)
	require.NoError(p.t, err)
	p.listener, p.addr = listener, listener.Addr().String()
	go p.serve(listener)
}

// cut takes Redis away: the proxy stops listening and closes what connected.
func (p *redisProxy) cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.listener != nil {
		require.NoError(p.t, p.listener.Close())
		p.listener = nil
	}
	p.dropLocked()
}

// freeze keeps Redis from answering: the proxy closes what connected, and
// leaves what connects from now on without an answer.
func (p *redisProxy) freeze() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.frozen = true
	p.dropLocked()
}

// dropLocked closes every connection through the proxy; the caller holds mu.
func (p *redisProxy) dropLocked() {
	for _, conn := range p.conns {
		_ = conn.Close()
	}
	p.conns = nil
}

// serve passes what connects to listener on to Redis, or holds it without an
// answer while the proxy is frozen, until listener closes.
func (p *redisProxy) serve(listener net.Listener) {
	for {
		client, err := listener.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		p.conns = append(p.conns, client)
		frozen := p.frozen
		p.mu.Unlock()
		if frozen {
			continue
		}

		server, err := net.Dial("tcp", p.upstream)
		if err != nil {
			_ = client.Close()
			continue
		}
		p.mu.Lock()
		p.conns = append(p.conns, server)
		p.mu.Unlock()
		go func() {
			_, _ = io.Copy(server, client)
			_ = server.Close()
		}()
		go func() {
			_, _ = io.Copy(client, server)
			_ = client.Close()
		}()
	}
}
