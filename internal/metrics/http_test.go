package metrics_test

import (
	"net/http"
	"testing"

	"github.com/hydroan/gst/internal/metrics"
	"github.com/stretchr/testify/require"
)

// TestHTTPRequestMethodKeepsTheMethodsTheConventionsKnow pins the value
// http_request_method takes: the method itself for the methods of RFC 9110,
// PATCH and QUERY, and _OTHER for anything else a client wrote, a known
// method in another case among it.
func TestHTTPRequestMethodKeepsTheMethodsTheConventionsKnow(t *testing.T) {
	for _, method := range []string{
		http.MethodConnect, http.MethodDelete, http.MethodGet, http.MethodHead, http.MethodOptions,
		http.MethodPatch, http.MethodPost, http.MethodPut, http.MethodTrace, "QUERY",
	} {
		require.Equal(t, method, metrics.HTTPRequestMethod(method))
	}
	for _, method := range []string{"PURGE", "get", ""} {
		require.Equal(t, "_OTHER", metrics.HTTPRequestMethod(method), "%q", method)
	}
}

// TestNetworkProtocolVersionWritesTheVersionTheWayTheConventionsDo pins the
// value network_protocol_version takes for each version of HTTP: 1.0, 1.1, 2
// and 3, and nothing for a version that is none of them.
func TestNetworkProtocolVersionWritesTheVersionTheWayTheConventionsDo(t *testing.T) {
	for _, tt := range []struct {
		major, minor int
		want         string
	}{
		{major: 1, minor: 0, want: "1.0"},
		{major: 1, minor: 1, want: "1.1"},
		{major: 2, minor: 0, want: "2"},
		{major: 3, minor: 0, want: "3"},
		{major: 0, minor: 9, want: ""},
	} {
		require.Equal(t, tt.want, metrics.NetworkProtocolVersion(tt.major, tt.minor), "HTTP/%d.%d", tt.major, tt.minor)
	}
}
