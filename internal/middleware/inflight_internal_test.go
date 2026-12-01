package middleware

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/internal/transport/inflight"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
)

// inFlightReleaseKey keys, on the context of a request of
// TestInFlightLimitHoldsTheAPIRoutesToTheSlots, the channel its handler waits
// on before it answers.
type inFlightReleaseKey struct{}

// TestInFlightLimitHoldsTheAPIRoutesToTheSlots pins the limit on the requests
// answered at once, with one slot: a request that finds it taken is answered
// 503 at once, told to come back in a second and why, and counted as refused
// over HTTP; the slot is the next request's once the one holding it is
// answered, or panicked; and a stream neither takes the slot nor is refused
// for it.
func TestInFlightLimitHoldsTheAPIRoutesToTheSlots(t *testing.T) {
	gin.SetMode(gin.TestMode)
	original := config.App.Server.MaxInFlightRequests
	config.App.Server.MaxInFlightRequests = 1
	t.Cleanup(func() { config.App.Server.MaxInFlightRequests = original })
	MarkStreamingRoute(http.MethodGet, "/api/in-flight/stream")

	entered := make(chan struct{})
	held := func(c *gin.Context) {
		entered <- struct{}{}
		release, _ := c.Request.Context().Value(inFlightReleaseKey{}).(chan struct{})
		<-release
		c.Status(http.StatusNoContent)
	}
	router := gin.New()
	router.Use(gin.Recovery(), inFlightLimit())
	router.GET("/api/in-flight/held", held)
	router.GET("/api/in-flight/stream", held)
	router.GET("/api/in-flight/prompt", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	router.GET("/api/in-flight/panic", func(*gin.Context) { panic("handler failed") })
	serve := func(ctx context.Context, path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil))
		return w
	}
	// holding sends a request to path and returns once its handler runs; the
	// request is answered when the function it returns is called, which
	// returns the status it was answered with, or as the test ends.
	holding := func(t *testing.T, path string) (answered func() int) {
		t.Helper()
		held := make(chan struct{})
		release := sync.OnceFunc(func() { close(held) })
		t.Cleanup(release)
		code := make(chan int, 1)
		go func() {
			code <- serve(context.WithValue(t.Context(), inFlightReleaseKey{}, held), path).Code
		}()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatalf("the request to %s was not served", path)
		}
		return func() int {
			release()
			return <-code
		}
	}
	refused := func() float64 {
		families, err := prometheus.DefaultGatherer.Gather()
		require.NoError(t, err)
		for _, family := range families {
			if family.GetName() != "gst_requests_rejected_total" {
				continue
			}
			for _, series := range family.GetMetric() {
				if series.GetLabel()[0].GetValue() == inflight.TransportHTTP {
					return series.GetCounter().GetValue()
				}
			}
		}
		require.Fail(t, "gst_requests_rejected_total has no series of the HTTP listener on the default registry")
		return 0
	}

	t.Run("a request past the limit is refused", func(t *testing.T) {
		answered := holding(t, "/api/in-flight/held")
		before := refused()

		w := serve(t.Context(), "/api/in-flight/prompt")

		require.Equal(t, http.StatusServiceUnavailable, w.Code)
		require.Equal(t, "1", w.Header().Get("Retry-After"))
		var envelope struct {
			Msg string `json:"msg"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &envelope), w.Body.String())
		require.Equal(t, "the server is overloaded", envelope.Msg)
		require.InDelta(t, before+1, refused(), 0)

		require.Equal(t, http.StatusNoContent, answered())
		require.Equal(t, http.StatusNoContent, serve(t.Context(), "/api/in-flight/prompt").Code, "the slot of a request answered is the next one's")
	})

	t.Run("a panic gives the slot back", func(t *testing.T) {
		require.Equal(t, http.StatusInternalServerError, serve(t.Context(), "/api/in-flight/panic").Code)

		require.Equal(t, http.StatusNoContent, serve(t.Context(), "/api/in-flight/prompt").Code)
	})

	t.Run("a stream takes no slot and is refused for none", func(t *testing.T) {
		open := holding(t, "/api/in-flight/stream")
		answered := holding(t, "/api/in-flight/held")
		opened := holding(t, "/api/in-flight/stream")

		require.Equal(t, http.StatusNoContent, opened(), "a stream opens while every slot is taken")
		require.Equal(t, http.StatusNoContent, answered(), "the slot was free while a stream was open")
		require.Equal(t, http.StatusNoContent, open())
	})
}
