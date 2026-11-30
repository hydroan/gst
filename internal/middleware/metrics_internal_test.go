package middleware

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/internal/logger"
	"github.com/hydroan/gst/internal/metrics"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	io_prometheus_client "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// TestRequestsAreTimedInTheRequestDuration pins
// http_server_request_duration_seconds, the conventions'
// http.server.request.duration: every request the listener answered is one
// observation, labeled by its method, by the scheme it arrived over, by the
// pattern of the route that served it, by the status it was answered with
// and by the version of HTTP it spoke. A method the conventions do not know
// is _OTHER, a request no route matched has no route, and a status of 500 or
// above is the request's error type as well.
func TestRequestsAreTimedInTheRequestDuration(t *testing.T) {
	gin.SetMode(gin.TestMode)
	originalLogger := logger.HTTP
	logger.HTTP = zap.NewNop()
	t.Cleanup(func() { logger.HTTP = originalLogger })

	router := gin.New()
	router.Use(accessLogger())
	router.Handle(http.MethodGet, "/api/timed-samples/:id", func(c *gin.Context) { c.Status(http.StatusOK) })
	router.Handle(methodQuery, "/api/timed-samples/:id", func(c *gin.Context) { c.Status(http.StatusOK) })
	router.Handle("PURGE", "/api/timed-samples/:id", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	router.Handle(http.MethodPost, "/api/timed-samples", func(c *gin.Context) { c.Status(http.StatusServiceUnavailable) })

	for name, tt := range map[string]struct {
		method, target string
		over           func(r *http.Request)
		want           prometheus.Labels
	}{
		"a request a route served": {
			method: http.MethodGet, target: "/api/timed-samples/7",
			want: prometheus.Labels{
				labelRequestMethod: "GET", labelURLScheme: "http", labelRoute: "/api/timed-samples/:id",
				labelResponseStatusCode: "200", metrics.LabelErrorType: "", labelProtocolVersion: "1.1",
			},
		},
		"the QUERY method, which the conventions know": {
			method: methodQuery, target: "/api/timed-samples/7",
			want: prometheus.Labels{
				labelRequestMethod: "QUERY", labelURLScheme: "http", labelRoute: "/api/timed-samples/:id",
				labelResponseStatusCode: "200", metrics.LabelErrorType: "", labelProtocolVersion: "1.1",
			},
		},
		"a method the conventions do not know": {
			method: "PURGE", target: "/api/timed-samples/7",
			want: prometheus.Labels{
				labelRequestMethod: "_OTHER", labelURLScheme: "http", labelRoute: "/api/timed-samples/:id",
				labelResponseStatusCode: "204", metrics.LabelErrorType: "", labelProtocolVersion: "1.1",
			},
		},
		"a request no route matched": {
			method: http.MethodGet, target: "/api/timed-samples-of-no-route/7",
			want: prometheus.Labels{
				labelRequestMethod: "GET", labelURLScheme: "http", labelRoute: "",
				labelResponseStatusCode: "404", metrics.LabelErrorType: "", labelProtocolVersion: "1.1",
			},
		},
		"a failure of the server's own": {
			method: http.MethodPost, target: "/api/timed-samples",
			want: prometheus.Labels{
				labelRequestMethod: "POST", labelURLScheme: "http", labelRoute: "/api/timed-samples",
				labelResponseStatusCode: "503", metrics.LabelErrorType: "503", labelProtocolVersion: "1.1",
			},
		},
		"a request over TLS speaking HTTP/2": {
			method: http.MethodGet, target: "/api/timed-samples/7",
			over: func(r *http.Request) {
				r.TLS = &tls.ConnectionState{}
				r.Proto, r.ProtoMajor, r.ProtoMinor = "HTTP/2.0", 2, 0
			},
			want: prometheus.Labels{
				labelRequestMethod: "GET", labelURLScheme: "https", labelRoute: "/api/timed-samples/:id",
				labelResponseStatusCode: "200", metrics.LabelErrorType: "", labelProtocolVersion: "2",
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			observed := func() uint64 { return histogramCount(t, requestDuration.With(tt.want)) }
			before := observed()

			r := httptest.NewRequest(tt.method, tt.target, nil)
			if tt.over != nil {
				tt.over(r)
			}
			router.ServeHTTP(httptest.NewRecorder(), r)

			require.Equal(t, before+1, observed())
		})
	}

	problems, err := testutil.CollectAndLint(requestDuration)
	require.NoError(t, err)
	require.Empty(t, problems, "the metric is named and described the way Prometheus asks")
}

// histogramCount returns how many observations the series holds.
func histogramCount(t *testing.T, series prometheus.Observer) uint64 {
	t.Helper()
	histogram, ok := series.(prometheus.Metric)
	require.True(t, ok, "a series of a histogram is a metric")
	var sample io_prometheus_client.Metric
	require.NoError(t, histogram.Write(&sample))
	return sample.GetHistogram().GetSampleCount()
}
