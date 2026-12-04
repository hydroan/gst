package requestctx_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/internal/requestctx"
)

// BenchmarkRequestMetadataWithoutParams measures the per-request metadata cost
// of a route declaring no parameters and receiving no query string — the shape
// of most read endpoints, and the one where every map allocated is an empty
// one.
func BenchmarkRequestMetadataWithoutParams(b *testing.B) {
	benchmarkRequestMetadata(b, "/bench", "/bench")
}

// BenchmarkRequestMetadataWithParams measures the same path for a route that
// does carry a parameter and a query string, where the maps hold something.
func BenchmarkRequestMetadataWithParams(b *testing.B) {
	benchmarkRequestMetadata(b, "/bench/:id", "/bench/42?page=1&size=20")
}

// benchmarkRequestMetadata times WithMetadata(FromGin(c)), the pair every
// request context is built from. The result is discarded: b.Loop keeps call
// arguments and results alive, so the loop body survives the optimizer.
//
// The loop runs inside the handler because gin returns the context to its pool
// once ServeHTTP returns; a context captured and used afterwards is one the
// framework already considers free.
func benchmarkRequestMetadata(b *testing.B, route, target string) {
	b.Helper()
	gin.SetMode(gin.TestMode)

	engine := gin.New()
	engine.GET(route, func(c *gin.Context) {
		base := context.Background()
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			requestctx.WithMetadata(base, requestctx.FromGin(c))
		}
		b.StopTimer()
	})

	engine.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, target, nil))
}

// BenchmarkRequestWithoutRouteParams measures what serving a request on a
// route with no path parameters costs, gin matching the route included, up to
// the metadata built once for the request.
func BenchmarkRequestWithoutRouteParams(b *testing.B) {
	benchmarkRequest(b, "/records", "/records")
}

// BenchmarkRequestWithRouteParams measures the same for a route with two path
// parameters, whose metadata holds the parameters the match leaves on the
// context.
func BenchmarkRequestWithRouteParams(b *testing.B) {
	benchmarkRequest(b, "/records/:id/items/:item", "/records/42/items/7")
}

// benchmarkRequest times serving a request for target on an engine whose
// route builds the request's metadata once.
func benchmarkRequest(b *testing.B, route, target string) {
	b.Helper()
	gin.SetMode(gin.TestMode)

	engine := gin.New()
	engine.GET(route, func(c *gin.Context) {
		requestctx.FromGin(c)
	})
	request := httptest.NewRequest(http.MethodGet, target, nil)
	recorder := httptest.NewRecorder()

	b.ReportAllocs()
	for b.Loop() {
		engine.ServeHTTP(recorder, request)
	}
}
