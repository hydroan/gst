package middleware

import (
	"time"

	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/internal/execctx"
	"github.com/hydroan/gst/internal/logfield"
	"github.com/hydroan/gst/internal/logger"
	"github.com/hydroan/gst/internal/metrics"
	"github.com/hydroan/gst/internal/requestctx"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// accessLogFieldCap is the most fields one access-log entry carries: the
// twelve every request has — status, method, username, user id, tenant id,
// trace id, route, path, query, ip, user agent and the duration, whose two
// keys logfield.Duration renders from one inlined field — plus the span id of
// a request a recording span traces, plus the status the WebSocket connection
// of a stream closed with, plus the error of a request that reported one. The
// logger runs on every request and sizes its field slice to it once, so the
// hot path never regrows it; a field added to accessLogger bumps it, which
// the worst-case test enforces.
const accessLogFieldCap = 15

func accessLogger() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		path := c.Request.URL.Path
		query := c.Request.URL.RawQuery
		// The request counts as one in flight from here until the entry is
		// written, whatever ends it.
		method, scheme := metrics.HTTPRequestMethod(c.Request.Method), requestScheme(c)
		active := activeRequests.WithLabelValues(method, scheme)
		active.Inc()
		defer active.Dec()
		c.Next()

		// The duration the metric records is the one the entry logs, and the
		// trace it names the one the entry does.
		elapsed := time.Since(start)
		span := requestSpan(c)
		observeRequest(c, method, scheme, elapsed, span.SpanContext())

		// Add tracing information to logs.
		traceID := c.GetString(execctx.KeyTraceID)
		var spanID string
		if span != nil && span.IsRecording() {
			spanContext := span.SpanContext()
			if spanContext.HasTraceID() {
				if traceID == "" {
					traceID = spanContext.TraceID().String()
				}
				spanID = spanContext.SpanID().String()
			}
		}

		fields := make([]zapcore.Field, 0, accessLogFieldCap)
		fields = append(
			fields,
			logfield.Status(c.Writer.Status()),
			logfield.Method(c.Request.Method),
			logfield.Username(c.GetString(requestctx.KeyUsername)),
			logfield.UserID(c.GetString(requestctx.KeyUserID)),
			logfield.TenantID(c.GetString(requestctx.KeyTenantID)),
			logfield.TraceID(traceID),
			logfield.Route(c.FullPath()),
			logfield.Path(path),
			logfield.Query(query),
			zap.String("ip", requestctx.GinClientIP(c)),
			zap.String("user_agent", c.Request.UserAgent()),
			logfield.Duration(elapsed),
		)
		if spanID != "" {
			fields = append(fields, zap.String("span_id", spanID))
		}
		if closeCode := c.GetInt(requestctx.KeyCloseCode); closeCode != 0 {
			fields = append(fields, logfield.CloseCode(closeCode))
		}

		if len(c.Errors) > 0 {
			// A request that reported errors logs one entry per error, the
			// error in a field of its own, like the gRPC access log's: the
			// encoder of logger.HTTP drops the message. The field takes the
			// last slot of the capacity, so each entry overwrites the
			// previous one's.
			for _, e := range c.Errors.Errors() {
				logger.HTTP.Error(e, append(fields, zap.String("error", e))...)
			}
		} else {
			logger.HTTP.Info(path, fields...)
		}
	}
}
