// Package ratelimiter is a gRPC interceptor limiting the rate of calls per
// key: the counterpart of the middleware package of the same name. A call
// over the limit is refused with ResourceExhausted and told when to come
// back. The buckets are kept in the process or, with WithRedis, in Redis for
// the replicas of a deployment to share.
package ratelimiter

import (
	"context"
	"strconv"
	"time"

	gstgrpc "github.com/hydroan/gst/grpc" //gst:import the signatures name the type a project spells
	"github.com/hydroan/gst/internal/i18n"
	"github.com/hydroan/gst/internal/requestctx"
	"github.com/hydroan/gst/internal/transport/inflight"
	"github.com/hydroan/gst/internal/transport/ratelimit"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// keyRetryPushback is the trailer a refusal tells its client when to come
// back in, the gRPC counterpart of the Retry-After header: the milliseconds
// to wait before a retry, which a client with a retry policy waits out.
const keyRetryPushback = "grpc-retry-pushback-ms"

// Bucket sizes the token bucket every key gets: it holds up to Capacity
// tokens, each call spends one, and one token comes back every RefillEvery.
// A key can therefore burst Capacity calls at once and then keep up one call
// per RefillEvery.
type Bucket = ratelimit.Bucket

// RateLimiter returns an interceptor that holds the calls of every key to a
// bucket sized by bucket, the client IP being the key unless WithKeyFunc
// names another. A call over the limit is refused with ResourceExhausted, in
// the sentence the HTTP middleware refuses with, and a grpc-retry-pushback-ms
// trailer naming the milliseconds until the bucket holds a token again. A
// stream spends one token as it opens, like a unary call, and none for the
// messages it carries.
//
// Every call of RateLimiter builds a limiter with buckets of its own, so two
// limiters never share a bucket even when their key functions return the
// same key, and neither does this one share with a limiter of the HTTP
// middleware. The buckets live in the process, where every replica of a
// deployment limits on its own and the replicas behind one balancer together
// let through as many times the limit as there are replicas, unless
// WithRedis keeps them in Redis for the replicas to share.
//
// It panics when the capacity or the refill interval of bucket is not
// positive, when an empty bucket would take more than a century to refill,
// or when the name given to WithRedis is one it refuses, so a limit that
// cannot be honored fails where it is written instead of quietly limiting
// nothing.
//
// Example, from an init function (see interceptor.Register): a limiter that
// lets each client IP burst 20 calls and then keep up ten a second:
//
//	interceptor.Register(ratelimiter.RateLimiter(
//		ratelimiter.Bucket{Capacity: 20, RefillEvery: 100 * time.Millisecond},
//	))
func RateLimiter(bucket Bucket, opts ...Option) gstgrpc.Interceptor {
	conf := newConfig(opts)
	keyFunc := conf.keyFunc
	if keyFunc == nil {
		keyFunc = func(ctx context.Context) string { return requestctx.FromContext(ctx).ClientIP() }
	}
	limiter := ratelimit.New(inflight.TransportGRPC, bucket, conf.keyFunc == nil, conf.redisName)

	return func(ctx context.Context) (context.Context, error) {
		if conf.skipFunc != nil && conf.skipFunc(ctx) {
			return ctx, nil
		}

		_, retryAfter, err := limiter.Take(ctx, keyFunc(ctx))
		if err != nil {
			return nil, err
		}
		if retryAfter > 0 {
			// The trailer counts whole milliseconds: the wait rounds up, so
			// that a client coming back when told finds a token. A call
			// whose trailer cannot be set is refused all the same.
			wait := (retryAfter + time.Millisecond - 1) / time.Millisecond
			_ = grpc.SetTrailer(ctx, metadata.Pairs(keyRetryPushback, strconv.FormatInt(int64(wait), 10)))
			return nil, status.Error(codes.ResourceExhausted, i18n.Translate(ratelimit.TooManyRequestsMsg))
		}
		return ctx, nil
	}
}
