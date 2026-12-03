package interceptor

import (
	"context"
	"time"

	"github.com/hydroan/gst/interceptor/ratelimiter"
	"google.golang.org/grpc/metadata"
)

// keyCaller is the metadata naming the caller a call is counted against, by
// its API key.
const keyCaller = "x-api-key"

// apiKeyQuota holds the calls carrying an API key to four in a row and one
// more every fifteen seconds after that, per key and across the whole
// deployment, the way the middleware of the same name holds the HTTP
// requests: WithRedis keeps the buckets in Redis, where the replicas spend
// one bucket per key between them. The two limiters keep theirs under names
// of their own, so a key spends one bucket over HTTP and another over gRPC.
// A call carrying no key is left alone.
var apiKeyQuota = ratelimiter.RateLimiter(
	ratelimiter.Bucket{Capacity: 4, RefillEvery: 15 * time.Second},
	ratelimiter.WithRedis("api_key_grpc"),
	ratelimiter.WithKeyFunc(apiKey),
	ratelimiter.WithSkipFunc(func(ctx context.Context) bool { return apiKey(ctx) == "" }),
)

// apiKey returns the API key a call carries, empty when it carries none.
func apiKey(ctx context.Context) string {
	md, _ := metadata.FromIncomingContext(ctx)
	if keys := md.Get(keyCaller); len(keys) > 0 {
		return keys[0]
	}
	return ""
}
