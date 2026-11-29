package sse_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/sse"
	"github.com/stretchr/testify/require"
)

// TestServe_StreamsOnTheResponseTheContextCarries pins the entry the service
// of an SSE action opens its stream through: the events it sends travel on
// the response of the request its context serves.
func TestServe_StreamsOnTheResponseTheContextCarries(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.GET("/events", func(c *gin.Context) {
		ctx := gst.NewServiceContext(c, c.Request.Context(), apiaction.SSE)
		if err := sse.Serve(ctx, func(conn *sse.Conn) error {
			return conn.Send(sse.Event{Event: "greeting", Data: "hello"})
		}); err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
	srv := httptest.NewServer(engine)
	t.Cleanup(srv.Close)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/events", nil)
	require.NoError(t, err)
	rsp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer rsp.Body.Close()
	body, err := io.ReadAll(rsp.Body)
	require.NoError(t, err)

	require.Contains(t, rsp.Header.Get("Content-Type"), "text/event-stream")
	require.Contains(t, string(body), "event: greeting\n")
	require.Contains(t, string(body), "hello")
}

// TestServe_RefusesAContextCarryingNoHTTPResponse pins what a stream opened
// where there is nothing to stream on comes to: the callback never runs, the
// error says why, and the context records the attempt for the transport to
// refuse the request by, a nil context having nothing to record on.
func TestServe_RefusesAContextCarryingNoHTTPResponse(t *testing.T) {
	for name, ctx := range map[string]*gst.ServiceContext{
		"a context served over no HTTP exchange": gst.NewServiceContext(nil, nil, ""),
		"a nil context":                          nil,
	} {
		t.Run(name, func(t *testing.T) {
			called := false
			err := sse.Serve(ctx, func(*sse.Conn) error {
				called = true
				return nil
			})

			require.EqualError(t, err, "service context carries no HTTP response to stream on")
			require.False(t, called)
			require.Equal(t, ctx != nil, gst.HTTPOnlyMethodCalled(ctx))
		})
	}
}

// TestServe_RefusesTheContextOfAnotherAction pins who opens a stream: the
// service of an SSE action alone, whose route is the one the server treats
// as a stream. In the context of another action the callback never runs, the
// error names the phase, and the response is left for the action to answer.
func TestServe_RefusesTheContextOfAnotherAction(t *testing.T) {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	var called atomic.Bool
	served := make(chan error, 1)
	engine.POST("/records", func(c *gin.Context) {
		ctx := gst.NewServiceContext(c, c.Request.Context(), apiaction.Create)
		served <- sse.Serve(ctx, func(*sse.Conn) error {
			called.Store(true)
			return nil
		})
		c.Status(http.StatusNoContent)
	})
	srv := httptest.NewServer(engine)
	t.Cleanup(srv.Close)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/records", nil)
	require.NoError(t, err)
	rsp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer rsp.Body.Close()

	require.EqualError(t, <-served, "sse: Serve is called in the Create phase; only the service of an SSE action opens an event stream")
	require.False(t, called.Load())
	require.Equal(t, http.StatusNoContent, rsp.StatusCode)
	require.Empty(t, rsp.Header.Get("Content-Type"))
}
