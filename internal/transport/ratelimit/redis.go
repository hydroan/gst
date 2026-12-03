package ratelimit

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/internal/lifecycle"
	gstredis "github.com/hydroan/gst/redis"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

// This file keeps the buckets of a limiter in Redis, for the replicas of a
// deployment to spend together: the script spending a token there, the call
// it runs in, and what the limiters do while Redis does not spend them.

// redisKeyPrefix opens the key of every bucket kept in Redis, under the
// namespace the keys of the process share: a bucket is kept at
// "<namespace>:ratelimit:<name>:<key>".
const redisKeyPrefix = "ratelimit:"

// redisProbeKey is the bucket the limiters spend to learn whether Redis
// spends buckets again (see fallBack). The key of a limiter's bucket holds a
// colon behind the name, so none is this one.
const redisProbeKey = redisKeyPrefix + "probe"

const (
	// redisTimeout is how long a request waits for Redis to decide it before
	// the buckets of the process do. A limiter stands in front of everything
	// else a request is served by, so the wait stays under what a client
	// would notice of a single request.
	redisTimeout = 250 * time.Millisecond
	// redisProbeInterval is how often the limiters ask whether Redis spends a
	// bucket again while they decide from the buckets of the process.
	redisProbeInterval = 200 * time.Millisecond
)

// probeArguments are the arguments of bucketScript for the bucket of
// redisProbeKey: one that has refilled by the next probe, so that every probe
// spends a token and writes the bucket, as a request let through does.
var probeArguments = scriptArguments(Bucket{Capacity: 1, RefillEvery: time.Nanosecond})

// bucketScript spends one token of the bucket kept at KEYS[1]: a hash of the
// tokens the bucket held and of the instant, in microseconds, it held them
// at. ARGV[1] is the capacity of the bucket and ARGV[2] the microseconds one
// token takes to come back. It answers the whole tokens left and the
// milliseconds until the bucket holds a token again: zero for a request let
// through, positive for one refused.
//
// The arithmetic is that of the buckets kept in the process: the tokens grow
// by the time passed over the refill interval, up to the capacity, and a
// request is let through when a whole one is there to spend. The clock is
// the one of Redis, so replicas whose clocks disagree still count one time;
// reading it ahead of a write takes Redis 7, whose scripts replicate what
// they wrote rather than themselves. A request refused writes nothing, and a
// bucket expires the moment it is full again, when keeping it and building a
// new one come to the same.
//
// The script is the framework's own because go-redis has no rate limiter,
// and redis_rate, the one written for it, opens its scripts with
// redis.replicate_commands, which Redis documents up to version 7.0, and
// keeps its buckets under a prefix of its own ahead of the namespace.
var bucketScript = redis.NewScript(`
local capacity, refill = tonumber(ARGV[1]), tonumber(ARGV[2])
local clock = redis.call('TIME')
local now = clock[1] * 1000000 + clock[2]
local bucket = redis.call('HMGET', KEYS[1], 'tokens', 'at')
local tokens = capacity
if bucket[1] then
	tokens = math.min(capacity, bucket[1] + math.max(0, now - bucket[2]) / refill)
end
if tokens < 1 then
	return {0, math.max(1, math.ceil((1 - tokens) * refill / 1000))}
end
tokens = tokens - 1
redis.call('HSET', KEYS[1], 'tokens', string.format('%.17g', tokens), 'at', string.format('%.0f', now))
redis.call('PEXPIRE', KEYS[1], math.max(1, math.ceil((capacity - tokens) * refill / 1000)))
return {math.floor(tokens), 0}
`)

// redisBuckets is what a limiter keeping its buckets in Redis holds of them.
type redisBuckets struct {
	// keyPrefix opens the keys of the limiter, redisKeyPrefix and its name:
	// what sets its buckets apart from those of every other limiter, in
	// every replica alike.
	keyPrefix string
	// arguments are the arguments of bucketScript, the capacity and the
	// refill interval of the limiter.
	arguments []any
	// fellBack counts the requests decided from the buckets of the process.
	fellBack prometheus.Counter
}

// redisNames holds the names the limiters keep their buckets in Redis under.
var (
	redisNames   = map[string]struct{}{}
	redisNamesMu sync.Mutex
)

func init() {
	// A limiter keeping its buckets in Redis declares that the deployment
	// has one: a process configured without is refused as it starts, before
	// its listeners open, rather than left to limit every replica on its
	// own from the first request on.
	lifecycle.Register(lifecycle.Component{
		Name:    "ratelimit",
		Stage:   lifecycle.StageComponent,
		Enabled: func() bool { return len(namesInRedis()) > 0 },
		Start: func(context.Context) error {
			if _, err := gstredis.Client(); err != nil {
				return errors.Wrapf(err, "ratelimiter: the limiters %q keep their buckets in redis", namesInRedis())
			}
			return nil
		},
	})
}

// namesInRedis returns the names the limiters keep their buckets in Redis
// under, sorted.
func namesInRedis() []string {
	redisNamesMu.Lock()
	defer redisNamesMu.Unlock()
	return slices.Sorted(maps.Keys(redisNames))
}

// newRedisBuckets returns what a limiter of bucket, counted under transport,
// keeps its buckets in Redis with, under name.
//
// It panics when name is empty, holds a colon or is the name of another
// limiter of the process. The name is what the replicas of a deployment find
// one another's buckets by, so it is written rather than numbered, and two
// limiters under one name would spend one bucket for two limits. The colon
// ends the name in a key: a name free of it cannot make the keys of one
// limiter read as those of another, whatever the keys hold.
func newRedisBuckets(transport string, bucket Bucket, name string) *redisBuckets {
	if name == "" {
		panic(errors.New("ratelimiter: the name a limiter keeps its buckets in redis under must not be empty"))
	}
	if strings.Contains(name, ":") {
		panic(errors.Newf("ratelimiter: the name %q a limiter keeps its buckets in redis under must not hold a colon", name))
	}
	redisNamesMu.Lock()
	defer redisNamesMu.Unlock()
	if _, taken := redisNames[name]; taken {
		panic(errors.Newf("ratelimiter: another limiter keeps its buckets in redis under the name %q", name))
	}
	redisNames[name] = struct{}{}

	return &redisBuckets{
		keyPrefix: redisKeyPrefix + name + ":",
		arguments: scriptArguments(bucket),
		fellBack:  fellBack.WithLabelValues(transport),
	}
}

// scriptArguments returns the arguments bucketScript takes for a bucket
// sized by bucket: its capacity, and its refill interval in microseconds.
func scriptArguments(bucket Bucket) []any {
	return []any{bucket.Capacity, float64(bucket.RefillEvery) / float64(time.Microsecond)}
}

// take spends one token of the bucket key has in Redis and reports what the
// bucket says of the request, the way Limiter.Take does. It reports false
// when Redis did not spend the bucket, answering late or with an error, and
// the buckets of the process are to decide.
func (b *redisBuckets) take(ctx context.Context, key string) (remaining int, retryAfter time.Duration, spent bool) {
	if redisDown.Load() {
		return 0, 0, false
	}
	remaining, retryAfter, err := spend(ctx, b.keyPrefix+key, b.arguments)
	if err != nil {
		fallBack(err)
		return 0, 0, false
	}
	return remaining, retryAfter, true
}

// spend runs bucketScript with arguments on the bucket kept at key, under
// the namespace, through the Redis client of the process, and returns what
// the script answered: the whole tokens left and the wait until the bucket
// holds a token again.
//
// It waits for Redis no longer than redisTimeout, which the client holds a
// command to as the deadline of its context, and whatever becomes of ctx: a
// client gone before its request is decided is no failure of Redis.
func spend(ctx context.Context, key string, arguments []any) (remaining int, retryAfter time.Duration, err error) {
	client, err := gstredis.Client()
	if err != nil {
		return 0, 0, err
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), redisTimeout)
	defer cancel()
	answer, err := bucketScript.Run(ctx, client, []string{gstredis.Key(key)}, arguments...).Int64Slice()
	if err != nil {
		return 0, 0, errors.Wrap(err, "redis did not run the bucket script")
	}
	if len(answer) != 2 {
		return 0, 0, errors.Newf("the bucket script answered %d values, want the tokens left and the wait", len(answer))
	}
	return int(answer[0]), time.Duration(answer[1]) * time.Millisecond, nil
}

// redisDown says the limiters keeping their buckets in Redis decide from the
// buckets of the process: Redis failed to spend the bucket of a request, and
// has spent none since. It is one for the process, as the client is: what
// fails for one limiter fails for all of them.
var redisDown atomic.Bool

// fallBack turns the limiters keeping their buckets in Redis to the buckets
// of the process, cause being what Redis failed a request with, until Redis
// spends a bucket again; a call while they are turned already changes
// nothing. In between every replica limits on its own, as a limiter keeping
// its buckets in the process always does, which lets through more than the
// limit across a deployment and still holds every key to one: a limiter
// that failed with Redis would take the routes it guards down with it.
//
// Whether Redis is back is asked off the path of the requests, every
// redisProbeInterval, by spending the bucket of redisProbeKey with the script
// the requests run: Redis counts as back once it does what a request asks of
// it. A ping says less, since a server that only answers reads, or one out
// of memory, answers a ping and refuses the script; the limiters would turn
// back to it and away again at every probe.
func fallBack(cause error) {
	if !redisDown.CompareAndSwap(false, true) {
		return
	}
	zap.S().Warnw("rate limiters lost redis, every replica limiting on its own", "error", cause)
	go func() {
		ticker := time.NewTicker(redisProbeInterval)
		defer ticker.Stop()
		for range ticker.C {
			if _, _, err := spend(context.Background(), redisProbeKey, probeArguments); err == nil {
				break
			}
		}
		redisDown.Store(false)
		zap.S().Infow("rate limiters reached redis again, the replicas sharing their buckets")
	}()
}
