package middleware

import (
	"net/http"
	"net/http/httputil"
	"strings"

	"github.com/cockroachdb/errors"
	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/internal/execctx"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/lifecycle"
	"github.com/hydroan/gst/internal/logfield"
	"github.com/hydroan/gst/internal/logger"
	"github.com/hydroan/gst/internal/metrics"
	"github.com/hydroan/gst/internal/response"
	"github.com/hydroan/gst/internal/tracing"
	"go.uber.org/zap"
)

// keyRecoveredRequest is the field of a recovery-log entry holding the
// request the panic came in: its request line and its headers.
const keyRecoveredRequest = "request"

// keyResponseInterrupted is the key recovery marks on the gin context a
// request whose response a panic cut short, for abortInterrupted to end its
// connection.
const keyResponseInterrupted = "response_interrupted"

// recovery returns the middleware that recovers a panic of the rest of the
// chain, the handler among it, the way every place the framework runs the
// code of a project recovers one: the panic is counted (see
// metrics.PanicRecovered), recorded on the span of the request (see
// tracing.RecordPanic) and logged to logger.Recovery, the recovery log the
// gRPC server's panics go to as well, as the error describing it, with the
// stack of the line that panicked (see lifecycle.PanicError), beside the
// trace id of the request, so one search of the file finds the panic that
// explains a response, and the request itself.
//
// A request whose response has not begun is answered 500 in the envelope
// every other response carries, so one reader can parse them all and quote
// back the trace id that explains this one; what the panic was stays in the
// log. A response that has begun, its headers and part of its body sent, a
// stream most likely, cannot take the envelope, which a client would read as
// more of the body: the panic is reported on the context, for the access log
// and the root span to carry, and the response is marked interrupted (see
// abortInterrupted), so that the connection ends there and the client reads a
// response cut short rather than one that looks complete.
//
// It is built on gin's recovery, which keeps to itself the panic that is the
// connection breaking under the handler, a broken pipe or a reset by the
// peer, and http.ErrAbortHandler, the panic a handler aborts its own response
// with: gin reports those on the context and writes nothing, so none of them
// is logged or counted here.
func recovery() gin.HandlerFunc {
	return gin.CustomRecoveryWithWriter(nil, func(c *gin.Context, recovered any) {
		// The panic goes on the request's span; the error describing it is
		// what a response that has begun reports on the context below.
		reported := tracing.RecordPanic(requestSpan(c), recovered)
		metrics.PanicRecovered(metrics.KindHTTP)

		if log := logger.Recovery; log != nil {
			httpRequest, _ := httputil.DumpRequest(c.Request, false)
			headers := strings.Split(string(httpRequest), "\r\n")
			for idx, header := range headers {
				current := strings.Split(header, ":")
				if current[0] == "Authorization" {
					headers[idx] = current[0] + ": *"
				}
			}
			log.Error("http request panicked",
				zap.Error(lifecycle.PanicError(recovered)),
				logfield.TraceID(c.GetString(execctx.KeyTraceID)),
				zap.String(keyRecoveredRequest, strings.Join(headers, "\r\n")),
			)
		}

		if c.Writer.Written() {
			_ = c.Error(reported)
			c.Set(keyResponseInterrupted, true)
			c.Abort()
			return
		}
		response.Abort(c, gst.NewError(http.StatusInternalServerError, gst.FailureMsg))
	})
}

// abortInterrupted returns the first middleware of the chain, which ends the
// connection of a request whose response was interrupted, the way net/http
// ends the connection of a handler that panics. It lets the rest of the
// chain run to its end, the access log written and the request timed like
// any other, and then panics with http.ErrAbortHandler itself, which the
// HTTP server takes for closing the connection, or resetting the stream over
// HTTP/2, without logging a stack.
//
// A response was interrupted when recovery marked it so, a panic having come
// after the response had begun, and when the errors the chain reported on
// the context include http.ErrAbortHandler, the panic a handler aborts its
// own response with, which gin's recovery reports there.
func abortInterrupted() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Next()
		interrupted := c.GetBool(keyResponseInterrupted)
		for _, reported := range c.Errors {
			interrupted = interrupted || errors.Is(reported.Err, http.ErrAbortHandler)
		}
		if interrupted {
			panic(http.ErrAbortHandler)
		}
	}
}
