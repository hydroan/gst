package middleware

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"syscall"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/internal/errorstack"
	"github.com/hydroan/gst/internal/execctx"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/logger"
	"github.com/hydroan/gst/internal/testutil/tracingtest"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// TestRecoveryAnswersInTheEnvelope pins that a recovered panic is answered in
// the API envelope.
//
// Aborting with a bare 500 and no body at all would leave a client reading the
// documented shape unable to tell the refusal from a malformed response, and
// the one answer whose reader most needs the trace id that explains it would
// carry none.
func TestRecoveryAnswersInTheEnvelope(t *testing.T) {
	gin.SetMode(gin.TestMode)

	engine := gin.New()
	engine.Use(recovery())
	engine.GET("/panic", func(*gin.Context) { panic("boom") })

	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/panic", nil))

	require.Equal(t, http.StatusInternalServerError, recorder.Code)
	require.Contains(t, recorder.Header().Get("Content-Type"), "application/json")

	var envelope struct {
		Msg     string           `json:"msg"`
		Data    *json.RawMessage `json:"data"`
		TraceID *string          `json:"trace_id"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &envelope),
		"response body: %s", recorder.Body.String())
	require.Equal(t, gst.FailureMsg, envelope.Msg)
	require.NotNil(t, envelope.TraceID, "a refusal has to carry the trace that explains it")
}

// TestRecoveryReportsAPanicInAStartedResponseAsAnInterruption pins what a
// panic does to a response that has begun, a stream whose headers and first
// events are out: nothing is appended to it, since the envelope would be read
// as part of the stream, and the panic is reported on the context instead,
// for the access log and the span to carry, as the interruption
// abortInterrupted ends the connection for.
func TestRecoveryReportsAPanicInAStartedResponseAsAnInterruption(t *testing.T) {
	gin.SetMode(gin.TestMode)

	var (
		reported    []error
		interrupted bool
	)
	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		c.Next()
		for _, err := range c.Errors {
			reported = append(reported, err.Err)
		}
		interrupted = c.GetBool(keyResponseInterrupted)
	})
	engine.Use(recovery())
	engine.GET("/events", func(c *gin.Context) {
		c.Header("Content-Type", "text/event-stream")
		c.Status(http.StatusOK)
		_, _ = c.Writer.WriteString("data: one\n\n")
		c.Writer.Flush()
		panic("boom")
	})

	recorder := httptest.NewRecorder()
	engine.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/events", nil))

	require.Equal(t, http.StatusOK, recorder.Code)
	require.Equal(t, "data: one\n\n", recorder.Body.String(), "a response that has begun must end where it is")
	require.Len(t, reported, 1)
	require.ErrorContains(t, reported[0], "boom")
	require.True(t, interrupted)
}

// TestAnInterruptedResponseEndsItsConnection pins, over a real connection,
// what the chain does with a response cut short: a panic in a response that
// has begun and the http.ErrAbortHandler a handler aborts its own response
// with both end the connection, so the client reads a failure and not a
// short body that looks complete. The first is logged as the panic it is,
// the second is not; a response served to its end is read whole.
func TestAnInterruptedResponseEndsItsConnection(t *testing.T) {
	gin.SetMode(gin.TestMode)
	core, logs := observer.New(zapcore.DebugLevel)
	saved := logger.Recovery
	logger.Recovery = zap.New(core)
	t.Cleanup(func() { logger.Recovery = saved })

	engine := gin.New()
	engine.Use(abortInterrupted(), recovery())
	engine.GET("/events", func(c *gin.Context) {
		c.Header("Content-Type", "text/event-stream")
		c.Status(http.StatusOK)
		_, _ = c.Writer.WriteString("data: one\n\n")
		c.Writer.Flush()
		panic("boom")
	})
	engine.GET("/aborted", func(*gin.Context) { panic(http.ErrAbortHandler) })
	engine.GET("/whole", func(c *gin.Context) { c.String(http.StatusOK, "whole") })
	server := httptest.NewServer(engine)
	t.Cleanup(server.Close)
	get := func(path string) (string, error) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+path, nil)
		if err != nil {
			return "", err
		}
		rsp, err := server.Client().Do(req)
		if err != nil {
			return "", err
		}
		defer rsp.Body.Close()
		body, err := io.ReadAll(rsp.Body)
		return string(body), err
	}

	body, err := get("/events")
	require.Error(t, err, "a response cut short must not read as one that ended")
	require.Equal(t, "data: one\n\n", body)
	require.Len(t, logs.FilterMessage("http request panicked").All(), 1)

	_, err = get("/aborted")
	require.Error(t, err)
	require.Len(t, logs.All(), 1, "a handler aborting its own response is no panic to log")

	body, err = get("/whole")
	require.NoError(t, err)
	require.Equal(t, "whole", body)
}

// TestRecoveryLogsThePanicToTheRecoveryLogger pins where the chain's
// recovery writes: logger.Recovery, the logger the gRPC server's panics go to
// as well, one entry with the panic as its error, the stack of the line that
// panicked on that error, the trace id of the request, so one search of the
// file finds the panic that explains a response, and the request with its
// Authorization header masked. A panic that is the connection breaking under
// the handler is gin's recovery's to end: it is reported on the context, and
// nothing is logged and nothing written for it.
func TestRecoveryLogsThePanicToTheRecoveryLogger(t *testing.T) {
	gin.SetMode(gin.TestMode)
	core, logs := observer.New(zapcore.DebugLevel)
	saved := logger.Recovery
	logger.Recovery = zap.New(core)
	t.Cleanup(func() { logger.Recovery = saved })

	engine := gin.New()
	// reported is what the request's context carries as errors once the
	// recovery is done with it.
	var reported []string
	engine.Use(func(c *gin.Context) {
		c.Set(execctx.KeyTraceID, "trace-panic")
		c.Next()
		reported = c.Errors.Errors()
	}, recovery())
	engine.GET("/panic", func(*gin.Context) { panic("boom") })
	engine.GET("/gone", func(*gin.Context) {
		panic(&net.OpError{Op: "write", Err: os.NewSyscallError("write", syscall.EPIPE)})
	})
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/panic", nil)
	request.Header.Set("Authorization", "Bearer sample-token")
	engine.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusInternalServerError, recorder.Code)
	entries := logs.All()
	require.Len(t, entries, 1)
	require.Equal(t, "http request panicked", entries[0].Message)
	fields := entries[0].ContextMap()
	require.Equal(t, "boom", fields["error"])
	require.Equal(t, "trace-panic", fields[execctx.KeyTraceID])
	require.Contains(t, fields["request"], "GET /panic")
	require.Contains(t, fields["request"], "Authorization: *")
	require.NotContains(t, fields["request"], "sample-token")
	var panicked error
	for _, field := range entries[0].Context {
		if field.Key == "error" {
			panicked, _ = field.Interface.(error)
		}
	}
	require.Contains(t, errorstack.Origin(panicked), "recovery_internal_test.go", "the stack must locate the line that panicked")

	gone := httptest.NewRecorder()
	engine.ServeHTTP(gone, httptest.NewRequest(http.MethodGet, "/gone", nil))
	require.Len(t, logs.All(), 1, "a broken connection is not logged as a panic")
	require.Empty(t, gone.Body.String(), "nothing is written to a connection that is gone")
	require.Len(t, reported, 1)
	require.Contains(t, reported[0], "broken pipe")
}

// TestRecoveryRecordsThePanicOnTheRequestSpan pins what a recovered panic
// leaves on the span of its request: the exception event of the error
// describing it, the Error status, and the attributes that tell a panic from
// any other failure, the way the gRPC listener's recovery leaves them on the
// span of a call.
func TestRecoveryRecordsThePanicOnTheRequestSpan(t *testing.T) {
	setupTracingTest(t)
	recorder := tracingtest.Record(t)

	engine := gin.New()
	engine.Use(requestTrace(), recovery())
	engine.GET("/panic", func(*gin.Context) { panic("boom") })
	engine.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/panic", nil))

	span := tracingtest.EndedNamed(t, recorder, "GET /panic")
	require.Equal(t, codes.Error, span.Status().Code)
	attrs := make(map[attribute.Key]any, len(span.Attributes()))
	for _, attr := range span.Attributes() {
		attrs[attr.Key] = attr.Value.AsInterface()
	}
	require.Equal(t, true, attrs["error.panic"])
	require.Equal(t, "boom", attrs["error.recovered"])
	events := span.Events()
	require.Len(t, events, 1)
	require.Equal(t, semconv.ExceptionEventName, events[0].Name, "the panic is recorded as the span's exception event")
	message := ""
	for _, attr := range events[0].Attributes {
		if attr.Key == semconv.ExceptionMessageKey {
			message = attr.Value.AsString()
		}
	}
	require.Equal(t, "panic recovered: boom", message)
}
