package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/config"
	"github.com/stretchr/testify/require"
)

func TestStreamingRouteRegistry(t *testing.T) {
	MarkStreamingRoute("get", "/api/registry/events")

	require.True(t, IsStreamingRoute("GET", "/api/registry/events"))
	require.True(t, IsStreamingRoute("get", "/api/registry/events"))
	require.False(t, IsStreamingRoute("POST", "/api/registry/events"))
	require.False(t, IsStreamingRoute("GET", "/api/registry/other"))
}

func TestBodyLoggerLeavesStreamingResponseUnwrapped(t *testing.T) {
	setupHTTPBodyLoggerTest(t, config.HTTPBodyLogger{
		Enabled:     true,
		LogRequest:  config.HTTPBodyLogModeAll,
		LogResponse: config.HTTPBodyLogModeAll,
		MaxBodySize: 64_000,
	})
	MarkStreamingRoute(http.MethodGet, "/api/bodylogger/stream")

	router := gin.New()
	router.Use(bodyLogger())
	var streamWrapped, plainWrapped bool
	router.GET("/api/bodylogger/stream", func(c *gin.Context) {
		_, streamWrapped = c.Writer.(*bodyLogWriter)
		c.Status(http.StatusOK)
	})
	router.GET("/api/bodylogger/plain", func(c *gin.Context) {
		_, plainWrapped = c.Writer.(*bodyLogWriter)
		c.Status(http.StatusOK)
	})

	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/bodylogger/stream", nil))
	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/bodylogger/plain", nil))

	require.False(t, streamWrapped, "a streaming response must not be teed into the body log buffer")
	require.True(t, plainWrapped, "a regular response must still be captured")
}
