package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/response"
	"github.com/hydroan/gst/internal/testutil/tracingtest"
	"github.com/hydroan/gst/middleware/ratelimiter"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// wrapperStampKey keys the value a test middleware attaches to the request
// context, standing in for the session or tenant a real middleware attaches.
type wrapperStampKey struct{}

// TestMiddlewareWrapperKeepsContextOfMiddlewareThatReturns pins the contract a
// middleware that only acts before the handler relies on: it attaches values
// to the request context and returns without calling c.Next(), and the
// handler still sees those values while running under the request root span
// rather than under the finished middleware span.
func TestMiddlewareWrapperKeepsContextOfMiddlewareThatReturns(t *testing.T) {
	setupTracingTest(t)

	var rootSpanID, handlerSpanID trace.SpanID
	var handlerStamp any

	router := gin.New()
	router.Use(requestTrace())
	router.Use(func(c *gin.Context) {
		rootSpanID = trace.SpanFromContext(c.Request.Context()).SpanContext().SpanID()
	})
	router.Use(middlewareWrapper("stamp", func(c *gin.Context) {
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), wrapperStampKey{}, "stamped"))
	}))
	router.GET("/api/ping", func(c *gin.Context) {
		handlerStamp = c.Request.Context().Value(wrapperStampKey{})
		handlerSpanID = trace.SpanFromContext(c.Request.Context()).SpanContext().SpanID()
		c.Status(http.StatusNoContent)
	})

	w := performWrapperRequest(router)

	require.Equal(t, http.StatusNoContent, w.Code)
	require.Equal(t, "stamped", handlerStamp, "values the middleware attached must reach the handler")
	require.Equal(t, rootSpanID, handlerSpanID, "the handler must run under the request root, not under the finished middleware span")
}

// TestMiddlewareWrapperEndsSpanBeforeHandlerWhenMiddlewareReturns verifies that
// a middleware which returns without calling c.Next() has its span closed by
// the time the handler runs, so the span measures the middleware alone. The
// rate limiter is the framework middleware of that shape.
func TestMiddlewareWrapperEndsSpanBeforeHandlerWhenMiddlewareReturns(t *testing.T) {
	setupTracingTest(t)
	recorder := tracingtest.Record(t)

	var endedBeforeHandler []string

	router := gin.New()
	router.Use(requestTrace())
	router.Use(middlewareWrapper("RateLimiter", ratelimiter.RateLimiter(ratelimiter.Bucket{Capacity: 1, RefillEvery: time.Second})))
	router.GET("/api/ping", func(c *gin.Context) {
		endedBeforeHandler = tracingtest.EndedNames(recorder)
		c.Status(http.StatusNoContent)
	})

	w := performWrapperRequest(router)

	require.Equal(t, http.StatusNoContent, w.Code)
	require.Contains(t, endedBeforeHandler, "middleware.RateLimiter")
}

// TestMiddlewareWrapperCoversDownstreamOfMiddlewareThatCallsNext verifies the
// other middleware shape: one that calls c.Next() to observe the response
// keeps its span open across the handler and still hands its context values
// down.
func TestMiddlewareWrapperCoversDownstreamOfMiddlewareThatCallsNext(t *testing.T) {
	setupTracingTest(t)
	recorder := tracingtest.Record(t)

	var endedBeforeHandler []string
	var handlerStamp any

	router := gin.New()
	router.Use(requestTrace())
	router.Use(middlewareWrapper("observe", func(c *gin.Context) {
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), wrapperStampKey{}, "stamped"))
		c.Next()
	}))
	router.GET("/api/ping", func(c *gin.Context) {
		endedBeforeHandler = tracingtest.EndedNames(recorder)
		handlerStamp = c.Request.Context().Value(wrapperStampKey{})
		c.Status(http.StatusNoContent)
	})

	w := performWrapperRequest(router)

	require.Equal(t, http.StatusNoContent, w.Code)
	require.Equal(t, "stamped", handlerStamp)
	require.False(t, slices.Contains(endedBeforeHandler, "middleware.Observe"), "a middleware that calls Next keeps its span open over the handler")
	require.Contains(t, tracingtest.EndedNames(recorder), "middleware.Observe")
}

func TestMiddlewareWrapperKeepsMiddlewareSpanWhenSamplerDrops(t *testing.T) {
	setupTracingTest(t, tracingtest.WithSampler(config.TracesSamplerAlwaysOff))

	var rootSpanContext trace.SpanContext
	var middlewareSpanContext trace.SpanContext

	router := gin.New()
	router.Use(requestTrace())
	router.Use(middlewareWrapper("test", func(c *gin.Context) {
		rootSpan, exists := c.Get("otel_span")
		require.True(t, exists)

		root, ok := rootSpan.(trace.Span)
		require.True(t, ok)
		rootSpanContext = root.SpanContext()

		currentSpan := trace.SpanFromContext(c.Request.Context())
		middlewareSpanContext = currentSpan.SpanContext()
		require.False(t, currentSpan.IsRecording())
	}))
	router.GET("/api/ping", func(c *gin.Context) {
		currentSpanContext := trace.SpanFromContext(c.Request.Context()).SpanContext()
		require.Equal(t, rootSpanContext.SpanID(), currentSpanContext.SpanID())
		c.Status(http.StatusNoContent)
	})

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/ping", nil)
	router.ServeHTTP(w, req)

	require.Equal(t, http.StatusNoContent, w.Code)
	require.True(t, rootSpanContext.HasTraceID())
	require.True(t, middlewareSpanContext.HasTraceID())
	require.Equal(t, rootSpanContext.TraceID(), middlewareSpanContext.TraceID())
	require.NotEqual(t, rootSpanContext.SpanID(), middlewareSpanContext.SpanID())
}

// TestMiddlewareWrapperLeavesARefusalUnset pins the status of a middleware
// span to the convention of the request root span (see requestTrace): a
// middleware refusing the request, 4xx, did its job and leaves the status
// Unset, while one answering a server error sets Error.
func TestMiddlewareWrapperLeavesARefusalUnset(t *testing.T) {
	setupTracingTest(t)
	recorder := tracingtest.Record(t)

	router := gin.New()
	router.Use(requestTrace())
	router.Use(middlewareWrapper("refusing", func(c *gin.Context) {
		if c.Request.URL.Path == "/api/refused" {
			response.Abort(c, gst.NewError(http.StatusForbidden, "sample refusal"))
		}
	}))
	router.Use(middlewareWrapper("failing", func(c *gin.Context) {
		if c.Request.URL.Path == "/api/failed" {
			response.Abort(c, gst.NewError(http.StatusInternalServerError, "sample failure"))
		}
	}))
	router.GET("/api/refused", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	router.GET("/api/failed", func(c *gin.Context) { c.Status(http.StatusNoContent) })

	for _, tc := range []struct {
		route, span string
		code        codes.Code
	}{
		{"/api/refused", "middleware.Refusing", codes.Unset},
		{"/api/failed", "middleware.Failing", codes.Error},
	} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.route, nil))

		span := tracingtest.EndedNamed(t, recorder, tc.span)
		require.Equal(t, tc.code, span.Status().Code, tc.route)
	}
}

func TestMiddlewareWrapperStartsMiddlewareSpansFromRequestRoot(t *testing.T) {
	source := readMiddlewareSource(t, "wrapper.go")
	require.Contains(t, source, "parentCtx := tracing.RequestRootContext(originalCtx)")
}

// TestMiddlewareWrapperSpanAttributesFitTheCapacityInTheWorstCase pins
// middlewareOutcomeAttrCap to the outcome batch of a middleware that failed
// the request, on top of the four attributes the span starts with, so an
// attribute added without bumping the capacity fails here instead of
// regrowing the slice on every middleware of every traced request.
func TestMiddlewareWrapperSpanAttributesFitTheCapacityInTheWorstCase(t *testing.T) {
	setupTracingTest(t)
	recorder := tracingtest.Record(t)

	router := gin.New()
	router.Use(requestTrace())
	router.Use(middlewareWrapper("sample", func(c *gin.Context) {
		response.Abort(c, gst.NewError(http.StatusForbidden, "sample refusal"))
	}))
	router.GET("/api/ping", func(c *gin.Context) { c.Status(http.StatusNoContent) })

	w := performWrapperRequest(router)
	require.Equal(t, http.StatusForbidden, w.Code)

	span := tracingtest.EndedNamed(t, recorder, "middleware.Sample")
	// middleware.name, http.request.method, url.path and http.route are set
	// as the span starts; the outcome batch adds the rest.
	require.Len(t, span.Attributes(), middlewareStartAttrCap+middlewareOutcomeAttrCap,
		"the worst case must fill both batches exactly: a new attribute bumps the capacity of its batch")
	require.ElementsMatch(t, []attribute.Key{
		"middleware.name", "http.request.method", "url.path", "http.route",
		"middleware.duration_ms", "middleware.duration_ns", "http.response.status_code", "middleware.error", "service.name",
	}, spanAttributeKeys(span.Attributes()), "what the span says of the request goes by the names of the OpenTelemetry HTTP conventions")
}

// TestMiddlewareWrapperLeavesTheRouteOffARequestNoRouteMatched pins that a
// middleware span describes the request the way the request root span does:
// a request no route matched has no route to name, so the span carries no
// http.route rather than an empty one.
func TestMiddlewareWrapperLeavesTheRouteOffARequestNoRouteMatched(t *testing.T) {
	setupTracingTest(t)
	recorder := tracingtest.Record(t)

	router := gin.New()
	router.Use(requestTrace())
	router.Use(middlewareWrapper("sample", func(*gin.Context) {}))

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/unregistered", nil))
	require.Equal(t, http.StatusNotFound, w.Code)

	span := tracingtest.EndedNamed(t, recorder, "middleware.Sample")
	require.ElementsMatch(t, []attribute.Key{
		"middleware.name", "http.request.method", "url.path",
		"middleware.duration_ms", "middleware.duration_ns", "http.response.status_code", "middleware.error", "service.name",
	}, spanAttributeKeys(span.Attributes()))
}

func performWrapperRequest(router *gin.Engine) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/ping", nil))
	return w
}

// spanAttributeKeys returns the keys of a span's attributes.
func spanAttributeKeys(attrs []attribute.KeyValue) []attribute.Key {
	keys := make([]attribute.Key, 0, len(attrs))
	for _, attr := range attrs {
		keys = append(keys, attr.Key)
	}
	return keys
}
