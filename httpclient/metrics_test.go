package httpclient_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/hydroan/gst/httpclient"
	"github.com/hydroan/gst/internal/websocket"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
)

// TestRequestsAreTimedInTheRequestDuration pins
// http_client_request_duration_seconds, the conventions'
// http.client.request.duration: every request a call of the client makes is
// one observation, in the buckets the conventions advise, labeled by its
// method, by the address and the port of the server it was sent to, by the
// status it was answered with and by the version of HTTP the answer spoke. A
// method the conventions do not know is _OTHER; a status of 400 or above is
// the request's error type as well; a request that got no answer carries the
// class of its failure and neither a status nor a version; the redirects a
// request follows are part of it; and the timing ends at the headers of the
// answer, whatever the body goes on to carry. Each way a call sends its
// request is recorded: Do, Download, SSE and the handshake of a stream.
func TestRequestsAreTimedInTheRequestDuration(t *testing.T) {
	hanging := make(chan struct{}, 1)
	srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/samples/refused":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]string{"msg": "permission denied"})
		case "/api/samples/moved":
			http.Redirect(w, r, "/api/samples/s-1", http.StatusFound)
		case "/api/samples/hanging":
			hanging <- struct{}{}
			<-r.Context().Done()
		case "/api/samples/events":
			endlessEvents(w, r)
		case "/api/samples/export":
			w.Header().Set("Content-Type", "text/csv")
			_, _ = w.Write([]byte("id\ns-1\n"))
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"msg":"ok"}`))
		}
	}))
	srv.Start()
	cli, err := httpclient.New(srv.URL)
	require.NoError(t, err)
	hurried, err := httpclient.New(srv.URL, httpclient.WithTimeout(50*time.Millisecond))
	require.NoError(t, err)
	// A server that is gone answers no request sent to its address.
	gone := httptest.NewServer(http.NotFoundHandler())
	goneURL := gone.URL
	gone.Close()
	nobody, err := httpclient.New(goneURL)
	require.NoError(t, err)

	before := requestsTimed(t, srv.URL)
	added := func() map[string]uint64 {
		now := requestsTimed(t, srv.URL)
		for key, count := range before {
			if now[key] -= count; now[key] == 0 {
				delete(now, key)
			}
		}
		return now
	}

	_, err = cli.Do(t.Context(), http.MethodGet, "/api/samples/s-1", nil)
	require.NoError(t, err)
	require.Equal(t, map[string]uint64{"GET|200||1.1": 1}, added())

	t.Run("a_rejection_carries_its_status_as_its_error_type", func(t *testing.T) {
		_, err = cli.Do(t.Context(), http.MethodPost, "/api/samples/refused", nil)
		require.Error(t, err)
		require.Equal(t, uint64(1), added()["POST|403|403|1.1"])
	})

	t.Run("a_method_the_conventions_do_not_know_is_other", func(t *testing.T) {
		_, err = cli.Do(t.Context(), "PURGE", "/api/samples/s-1", nil)
		require.NoError(t, err)
		require.Equal(t, uint64(1), added()["_OTHER|200||1.1"])
	})

	t.Run("the_redirects_a_request_follows_are_part_of_it", func(t *testing.T) {
		answered := added()["GET|200||1.1"]
		_, err = cli.Do(t.Context(), http.MethodGet, "/api/samples/moved", nil)
		require.NoError(t, err)
		require.Equal(t, answered+1, added()["GET|200||1.1"])
		require.Zero(t, added()["GET|302||1.1"])
	})

	t.Run("a_download_is_a_request", func(t *testing.T) {
		answered := added()["GET|200||1.1"]
		_, err = cli.Download(t.Context(), "/api/samples/export")
		require.NoError(t, err)
		require.Equal(t, answered+1, added()["GET|200||1.1"])
	})

	t.Run("the_headers_of_the_answer_end_the_timing", func(t *testing.T) {
		answered := added()["GET|200||1.1"]
		var events *httpclient.EventStream
		events, err = cli.SSE(t.Context(), http.MethodGet, "/api/samples/events", nil)
		require.NoError(t, err)
		defer events.Close()
		require.Equal(t, answered+1, added()["GET|200||1.1"], "the stream is recorded while it is open")
	})

	t.Run("a_request_that_got_no_answer_carries_the_class_of_its_failure", func(t *testing.T) {
		_, err = hurried.Do(t.Context(), http.MethodGet, "/api/samples/hanging", nil)
		require.Error(t, err)
		<-hanging
		require.Equal(t, uint64(1), added()["GET||timeout|"])

		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			<-hanging
			cancel()
		}()
		_, err = cli.Do(ctx, http.MethodGet, "/api/samples/hanging", nil)
		require.ErrorIs(t, err, context.Canceled)
		require.Equal(t, uint64(1), added()["GET||canceled|"])

		unanswered := requestsTimed(t, goneURL)["GET||_OTHER|"]
		_, err = nobody.Do(t.Context(), http.MethodGet, "/api/samples/s-1", nil)
		require.Error(t, err)
		require.Equal(t, unanswered+1, requestsTimed(t, goneURL)["GET||_OTHER|"])
	})

	problems, err := testutil.GatherAndLint(prometheus.DefaultGatherer, "http_client_request_duration_seconds")
	require.NoError(t, err)
	require.Empty(t, problems, "the metric is named and described the way Prometheus asks")
}

// TestTheHandshakeOfAStreamIsTimedInTheRequestDuration pins that the
// handshake a stream opens with is a request of the client like any other in
// http_client_request_duration_seconds: one the server accepts is answered
// with 101, and one it refuses with the status of its refusal, which is its
// error type as well.
func TestTheHandshakeOfAStreamIsTimedInTheRequestDuration(t *testing.T) {
	srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/refused") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]string{"msg": "permission denied"})
			return
		}
		conn, err := websocket.Accept(w, r, nil, time.Second)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		conn.Close(nil)
	}))
	srv.Start()
	cli, err := httpclient.New(srv.URL)
	require.NoError(t, err)
	before := requestsTimed(t, srv.URL)

	stream, err := cli.BidiStream[sampleNote, sampleNote](streamContext(t), "/api/samples/chat")
	require.NoError(t, err)
	defer stream.Close()
	require.Equal(t, before["GET|101||1.1"]+1, requestsTimed(t, srv.URL)["GET|101||1.1"])

	_, err = cli.BidiStream[sampleNote, sampleNote](streamContext(t), "/api/samples/refused")
	require.Error(t, err)
	require.Equal(t, before["GET|403|403|1.1"]+1, requestsTimed(t, srv.URL)["GET|403|403|1.1"])
}

// requestsTimed returns how many requests sent to the server at serverURL
// http_client_request_duration_seconds holds under each combination of
// method, status, error type and version of HTTP, the four written with bars
// between them, having checked that each series has the buckets the
// conventions advise for the metric and is a native histogram as well.
func requestsTimed(t *testing.T, serverURL string) map[string]uint64 {
	t.Helper()

	server, err := url.Parse(serverURL)
	require.NoError(t, err)
	families, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	timed := map[string]uint64{}
	for _, family := range families {
		if family.GetName() != "http_client_request_duration_seconds" {
			continue
		}
		for _, series := range family.GetMetric() {
			labels := map[string]string{}
			for _, label := range series.GetLabel() {
				labels[label.GetName()] = label.GetValue()
			}
			if labels["server_address"] != server.Hostname() || labels["server_port"] != server.Port() {
				continue
			}
			bounds := make([]float64, 0, len(series.GetHistogram().GetBucket()))
			for _, bucket := range series.GetHistogram().GetBucket() {
				bounds = append(bounds, bucket.GetUpperBound())
			}
			require.Equal(t, []float64{0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.25, 0.5, 0.75, 1, 2.5, 5, 7.5, 10}, bounds)
			require.NotNil(t, series.GetHistogram().Schema, "the histogram is a native one as well")
			key := strings.Join([]string{
				labels["http_request_method"], labels["http_response_status_code"], labels["error_type"], labels["network_protocol_version"],
			}, "|")
			timed[key] += series.GetHistogram().GetSampleCount()
		}
	}
	return timed
}
