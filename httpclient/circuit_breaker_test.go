package httpclient_test

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/httpclient"
	"github.com/hydroan/gst/internal/metrics"
	"github.com/hydroan/gst/internal/transport/circuitbreaker"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
)

// TestAClientWithACircuitBreakerSparesAFailingServer covers the breaker in
// front of every way a client sends a request: once its server failed enough
// of them, a call fails with ErrCircuitBreakerOpen and its request never
// reaches the server, whether it is a call of Do, a download, an event stream
// or the handshake of a stream; each drop is counted by the server it was
// for; the server gets requests again once its failures age out of the
// window; and a client built without the breaker sends every request.
func TestAClientWithACircuitBreakerSparesAFailingServer(t *testing.T) {
	clock, _ := stubBreakers(t)
	srv, reached := statusServer(t, http.StatusServiceUnavailable)

	cli, err := httpclient.New(srv.URL, httpclient.WithCircuitBreaker())
	require.NoError(t, err)
	failUntilDropped(t, func() error {
		_, callErr := cli.Do(t.Context(), http.MethodGet, "/api/samples", nil)
		return callErr
	})
	sent := reached.Load()
	dropped := callsDropped(t, srv.URL)

	for name, call := range map[string]func() error{
		"do": func() error {
			_, callErr := cli.Do(t.Context(), http.MethodGet, "/api/samples", nil)
			return callErr
		},
		"download": func() error {
			_, callErr := cli.Download(t.Context(), "/api/samples/export")
			return callErr
		},
		"event_stream": func() error {
			_, callErr := cli.SSE(t.Context(), http.MethodGet, "/api/samples/events", nil)
			return callErr
		},
		"stream": func() error {
			_, callErr := cli.BidiStream[map[string]any, map[string]any](t.Context(), "/api/samples/chat")
			return callErr
		},
	} {
		require.ErrorIs(t, call(), httpclient.ErrCircuitBreakerOpen, name)
	}
	require.Equal(t, sent, reached.Load(), "no dropped request reaches the server")
	require.InDelta(t, dropped+4, callsDropped(t, srv.URL), 0)

	*clock = clock.Add(time.Minute)
	_, err = cli.Do(t.Context(), http.MethodGet, "/api/samples", nil)
	require.Error(t, err)
	require.NotErrorIs(t, err, httpclient.ErrCircuitBreakerOpen)
	require.Equal(t, sent+1, reached.Load(), "the failures aged out of the window")

	plain, err := httpclient.New(srv.URL)
	require.NoError(t, err)
	for range 20 {
		_, err = plain.Do(t.Context(), http.MethodGet, "/api/samples", nil)
		require.NotErrorIs(t, err, httpclient.ErrCircuitBreakerOpen)
	}
	require.Equal(t, sent+21, reached.Load())
}

// TestNewWithACircuitBreakerRefusesAnAddressThatIsNoURL pins that New reads
// the server the breaker counts its drops by from the address, and fails on
// an address that is no URL rather than build a breaker for no server.
func TestNewWithACircuitBreakerRefusesAnAddressThatIsNoURL(t *testing.T) {
	_, err := httpclient.New("http://sample service:8080", httpclient.WithCircuitBreaker())
	require.ErrorContains(t, err, "failed to parse the address")
}

// TestTheBreakerOfAClientCountsWhatTheServerAnswered pins what a request that
// ended counts as: an answer under 500, a refusal among them, is accepted, so
// a server that refuses every request is never spared any; an answer of 500
// or more is a failure, and so is a request that got no answer; and a
// request its caller canceled counts for nothing.
func TestTheBreakerOfAClientCountsWhatTheServerAnswered(t *testing.T) {
	t.Run("an_answer_under_500_is_accepted", func(t *testing.T) {
		stubBreakers(t)
		for _, status := range []int{http.StatusNotFound, http.StatusTooManyRequests} {
			srv, reached := statusServer(t, status)
			cli, err := httpclient.New(srv.URL, httpclient.WithCircuitBreaker())
			require.NoError(t, err)
			for range 20 {
				_, err = cli.Do(t.Context(), http.MethodGet, "/api/samples", nil)
				require.NotErrorIs(t, err, httpclient.ErrCircuitBreakerOpen, status)
			}
			require.Equal(t, int64(20), reached.Load(), status)
		}
	})

	t.Run("a_request_without_an_answer_is_a_failure", func(t *testing.T) {
		stubBreakers(t)
		cli, err := httpclient.New(unreachableURL(t), httpclient.WithCircuitBreaker())
		require.NoError(t, err)
		failUntilDropped(t, func() error {
			_, callErr := cli.Do(t.Context(), http.MethodGet, "/api/samples", nil)
			return callErr
		})
	})

	t.Run("a_request_its_caller_canceled_counts_for_nothing", func(t *testing.T) {
		stubBreakers(t)
		srv, reached := statusServer(t, http.StatusServiceUnavailable)
		cli, err := httpclient.New(srv.URL, httpclient.WithCircuitBreaker())
		require.NoError(t, err)

		canceled, cancel := context.WithCancel(t.Context())
		cancel()
		for range 20 {
			_, err = cli.Do(canceled, http.MethodGet, "/api/samples", nil)
			require.ErrorIs(t, err, context.Canceled)
		}
		_, err = cli.Do(t.Context(), http.MethodGet, "/api/samples", nil)
		require.NotErrorIs(t, err, httpclient.ErrCircuitBreakerOpen, "the canceled requests counted for nothing")
		require.Equal(t, int64(1), reached.Load())
	})
}

// TestAStreamHandshakeCountsInTheBreaker pins that the handshake of a stream
// counts in the breaker of its client as any request does: a client that
// sends nothing but handshakes its server fails comes to drop them, and the
// dropped one never reaches the server.
func TestAStreamHandshakeCountsInTheBreaker(t *testing.T) {
	stubBreakers(t)
	srv, reached := statusServer(t, http.StatusServiceUnavailable)

	cli, err := httpclient.New(srv.URL, httpclient.WithCircuitBreaker())
	require.NoError(t, err)
	sent := failUntilDropped(t, func() error {
		_, callErr := cli.BidiStream[map[string]any, map[string]any](t.Context(), "/api/samples/chat")
		var refusal *httpclient.Error
		if errors.As(callErr, &refusal) {
			require.Equal(t, http.StatusServiceUnavailable, refusal.StatusCode)
		}
		return callErr
	})
	require.Equal(t, sent, reached.Load())
}

// failUntilDropped calls send, each call sending one request its server
// fails, until the breaker drops one, and returns how many it sent before.
// The breakers draw what stubBreakers set, so the drop comes as soon as the
// window holds enough failures.
func failUntilDropped(t *testing.T, send func() error) int64 {
	t.Helper()

	for sent := range int64(50) {
		err := send()
		if errors.Is(err, httpclient.ErrCircuitBreakerOpen) {
			require.Positive(t, sent, "a failure came before the drop")
			return sent
		}
		require.Error(t, err)
	}
	require.FailNow(t, "the breaker dropped none of the requests its server failed")
	return 0
}

// statusServer starts a server that answers every request with status in the
// envelope of a refusal, for the test to stop when it ends, and returns it
// with the count of the requests that reached it.
func statusServer(t *testing.T, status int) (*httptest.Server, *atomic.Int64) {
	t.Helper()

	reached := new(atomic.Int64)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{"msg": http.StatusText(status)})
	}))
	t.Cleanup(srv.Close)
	return srv, reached
}

// unreachableURL returns the address of a port nothing listens on, so a
// request to it gets no answer.
func unreachableURL(t *testing.T) string {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := listener.Addr().String()
	require.NoError(t, listener.Close())
	return "http://" + addr
}

// callsDropped returns how many requests the breakers of the clients dropped
// on their way to the server at serverURL, the count
// gst_client_circuit_breaker_rejected_total holds for it under transport
// http.
func callsDropped(t *testing.T, serverURL string) float64 {
	t.Helper()

	server, err := url.Parse(serverURL)
	require.NoError(t, err)
	families, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	var dropped float64
	for _, family := range families {
		if family.GetName() != "gst_client_circuit_breaker_rejected_total" {
			continue
		}
		for _, series := range family.GetMetric() {
			labels := map[string]string{}
			for _, label := range series.GetLabel() {
				labels[label.GetName()] = label.GetValue()
			}
			if labels["transport"] == metrics.TransportHTTP && labels["server_address"] == server.Hostname() && labels["server_port"] == server.Port() {
				dropped += series.GetCounter().GetValue()
			}
		}
	}
	return dropped
}

// stubBreakers has the breakers decide, until the test ends, by the clock and
// the chance it returns (see circuitbreaker.Stub): the clock starts at a
// fixed instant, and the chance at 0, which drops every request the
// arithmetic gives any chance of a drop.
func stubBreakers(t *testing.T) (clock *time.Time, chance *float64) {
	t.Helper()

	clock, chance = new(time.Time), new(float64)
	*clock = time.Unix(1_800_000_000, 0).UTC()
	t.Cleanup(circuitbreaker.Stub(clock, chance))
	return clock, chance
}
