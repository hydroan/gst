package middleware

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/metrics"
	"github.com/hydroan/gst/internal/response"
	"github.com/hydroan/gst/internal/transport/inflight"
)

// What the 503 of inFlightLimit tells its client about coming back: the
// Retry-After header, and the second it names, the pause the Kubernetes API
// server names for the requests it refuses at its own limit.
const (
	headerRetryAfter  = "Retry-After"
	retryAfterSeconds = "1"
)

// errOverloaded is the refusal of inFlightLimit, built once: the server
// refuses the most when it has the least to spare, and a refusal that built
// its error would capture a stack for each.
var errOverloaded = gst.NewError(http.StatusServiceUnavailable, inflight.OverloadedMsg)

// inFlightLimit returns the middleware that holds the requests of the API
// routes to the slots the server has, server.max_in_flight_requests of them for
// the HTTP listener and the gRPC server together (see inflight.TryAcquire). A
// request that finds every slot taken is answered 503, with
// inflight.OverloadedMsg and a Retry-After of one second, at once and ahead of
// everything a project mounts; one that got a slot gives it back when the rest
// of the chain returns, on a panic as well.
//
// Attach mounts it on the groups the API routes register on and nowhere else,
// so what the listener serves of its own — the probes, the metrics and the
// documentation — is answered whatever the load. A streaming route takes no
// slot either (see isStreamingRequest): a stream stays open for as long as its
// client does, and counted among the requests it would leave them none.
func inFlightLimit() gin.HandlerFunc {
	return func(c *gin.Context) {
		if isStreamingRequest(c) {
			return
		}
		if !inflight.TryAcquire(metrics.TransportHTTP) {
			c.Header(headerRetryAfter, retryAfterSeconds)
			response.Abort(c, errOverloaded)
			return
		}
		defer inflight.Release()
		c.Next()
	}
}
