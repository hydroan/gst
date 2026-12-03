package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
)

// TestBreakerDropsAsTheServerFailsMore pins the arithmetic of the breaker: a
// request is dropped with the probability (requests − 1.5·accepts) /
// (requests + 1) over the last ten seconds, and none below five requests; a
// dropped request counts as one the server did not accept; an answer under
// 500 is accepted and one of 500 or more is not, as is a request that got no
// answer; and a request its caller canceled counts for nothing.
func TestBreakerDropsAsTheServerFailsMore(t *testing.T) {
	// answer counts in b a request its server answered with status.
	answer := func(b *breaker, status int) { b.record(&http.Response{StatusCode: status}, nil) }
	unanswered := &url.Error{Op: http.MethodGet, URL: "http://sample.internal/api/samples", Err: errors.New("connection refused")}
	canceled := &url.Error{Op: http.MethodGet, URL: "http://sample.internal/api/samples", Err: context.Canceled}

	t.Run("drops_none_below_five_requests", func(t *testing.T) {
		stubBreaker(t)
		b := new(breaker)
		for range breakerMinRequests - 1 {
			answer(b, http.StatusServiceUnavailable)
		}
		require.True(t, b.allow())
	})

	t.Run("drops_with_the_probability_the_accepts_fall_short_by", func(t *testing.T) {
		_, draw := stubBreaker(t)
		b := new(breaker)
		for _, status := range []int{http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable} {
			answer(b, status)
		}
		b.record(nil, unanswered)
		b.record(nil, context.DeadlineExceeded)

		// Five requests, none accepted: 5/6.
		*draw = 0.83
		require.False(t, b.allow())
		// The drop is a sixth request: 6/7.
		*draw = 0.85
		require.False(t, b.allow())
		// And the second a seventh: 7/8.
		*draw = 0.876
		require.True(t, b.allow())
	})

	t.Run("accepts_count_one_and_a_half_times", func(t *testing.T) {
		_, draw := stubBreaker(t)
		b := new(breaker)
		for range 6 {
			answer(b, http.StatusOK)
		}
		for range 4 {
			answer(b, http.StatusServiceUnavailable)
		}
		// Ten requests, six accepted: 1/11. A request let through is
		// counted once it is answered, so the one let through first leaves
		// the probability as it was for the one dropped after it.
		*draw = 0.091
		require.True(t, b.allow())
		*draw = 0.09
		require.False(t, b.allow())

		b = new(breaker)
		for _, status := range []int{http.StatusOK, http.StatusCreated, http.StatusNotFound, http.StatusTooManyRequests, http.StatusOK, http.StatusOK, http.StatusOK} {
			answer(b, status)
		}
		for range 3 {
			answer(b, http.StatusServiceUnavailable)
		}
		// Ten requests, seven accepted, the refusals under 500 among them:
		// accepted more than one in one and a half, nothing is dropped.
		*draw = 0
		require.True(t, b.allow())
	})

	t.Run("a_canceled_request_counts_for_nothing", func(t *testing.T) {
		stubBreaker(t)
		b := new(breaker)
		for range 2 * breakerMinRequests {
			b.record(nil, canceled)
		}
		require.True(t, b.allow())
	})

	t.Run("forgets_what_is_older_than_ten_seconds", func(t *testing.T) {
		clock, _ := stubBreaker(t)
		b := new(breaker)
		for range 2 * breakerMinRequests {
			answer(b, http.StatusServiceUnavailable)
		}
		*clock = clock.Add(breakerWindow - breakerBucketSpan)
		require.False(t, b.allow(), "the failures are still in the window")
		*clock = clock.Add(breakerBucketSpan)
		require.True(t, b.allow(), "the failures aged out of the window")
	})
}

// TestBreakerTakesConcurrentRequests has many goroutines ask the breaker and
// count their requests at once, for the race detector to see the breaker
// shared the way the requests of one client share it.
func TestBreakerTakesConcurrentRequests(t *testing.T) {
	b := new(breaker)
	var wg sync.WaitGroup
	for worker := range 8 {
		wg.Go(func() {
			for i := range 100 {
				status := http.StatusOK
				if (worker+i)%2 == 0 {
					status = http.StatusServiceUnavailable
				}
				if b.allow() {
					b.record(&http.Response{StatusCode: status}, nil)
				}
			}
		})
	}
	wg.Wait()
}

// TestAClientWithACircuitBreakerSparesAFailingServer covers the breaker in
// front of every way a client sends a request: once its server failed enough
// of them, a call fails with ErrCircuitBreakerOpen and its request never
// reaches the server, whether it is a call of Do, a download, an event stream
// or the handshake of a stream; each drop is counted by the server it was
// for; the server gets requests again once its failures age out of the
// window; and a client built without the breaker sends every request.
func TestAClientWithACircuitBreakerSparesAFailingServer(t *testing.T) {
	clock, _ := stubBreaker(t)
	srv, reached := unavailableServer(t)
	server, err := url.Parse(srv.URL)
	require.NoError(t, err)
	dropped := circuitBreakerRejected.WithLabelValues(server.Hostname(), server.Port())

	cli, err := New(srv.URL, WithCircuitBreaker())
	require.NoError(t, err)
	for range breakerMinRequests {
		_, err = cli.Do(t.Context(), http.MethodGet, "/api/samples", nil)
		var refusal *Error
		require.ErrorAs(t, err, &refusal)
		require.Equal(t, http.StatusServiceUnavailable, refusal.StatusCode)
	}
	require.Equal(t, int64(breakerMinRequests), reached.Load())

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
		require.ErrorIs(t, call(), ErrCircuitBreakerOpen, name)
	}
	require.Equal(t, int64(breakerMinRequests), reached.Load(), "no dropped request reaches the server")
	require.InDelta(t, 4, testutil.ToFloat64(dropped), 0)

	*clock = clock.Add(breakerWindow)
	_, err = cli.Do(t.Context(), http.MethodGet, "/api/samples", nil)
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrCircuitBreakerOpen)
	require.Equal(t, int64(breakerMinRequests+1), reached.Load(), "the failures aged out of the window")

	plain, err := New(srv.URL)
	require.NoError(t, err)
	for range 2 * breakerMinRequests {
		_, err = plain.Do(t.Context(), http.MethodGet, "/api/samples", nil)
		require.NotErrorIs(t, err, ErrCircuitBreakerOpen)
	}
	require.Equal(t, int64(3*breakerMinRequests+1), reached.Load())

	problems, err := testutil.GatherAndLint(prometheus.DefaultGatherer, "gst_client_circuit_breaker_rejected_total")
	require.NoError(t, err)
	require.Empty(t, problems, "the metric is named and described the way Prometheus asks")
}

// TestAStreamHandshakeCountsInTheBreaker pins that the handshake of a stream
// counts in the breaker of its client as any request does: once the server
// failed enough handshakes, the next request of the client is dropped.
func TestAStreamHandshakeCountsInTheBreaker(t *testing.T) {
	stubBreaker(t)
	srv, reached := unavailableServer(t)

	cli, err := New(srv.URL, WithCircuitBreaker())
	require.NoError(t, err)
	for range breakerMinRequests {
		_, err = cli.BidiStream[map[string]any, map[string]any](t.Context(), "/api/samples/chat")
		var refusal *Error
		require.ErrorAs(t, err, &refusal)
		require.Equal(t, http.StatusServiceUnavailable, refusal.StatusCode)
	}

	_, err = cli.Do(t.Context(), http.MethodGet, "/api/samples", nil)
	require.ErrorIs(t, err, ErrCircuitBreakerOpen)
	require.Equal(t, int64(breakerMinRequests), reached.Load())
}

// unavailableServer starts a server that answers every request with 503, for
// the test to stop when it ends, and returns it with the count of the
// requests that reached it.
func unavailableServer(t *testing.T) (*httptest.Server, *atomic.Int64) {
	t.Helper()

	reached := new(atomic.Int64)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]string{"msg": "service unavailable"})
	}))
	t.Cleanup(srv.Close)
	return srv, reached
}

// stubBreaker has the breakers decide, until the test ends, by the clock and
// the draw it returns, both for the test to set: the clock starts at a fixed
// instant, and the draw at 0, which drops every request the arithmetic gives
// any chance of a drop.
func stubBreaker(t *testing.T) (clock *time.Time, draw *float64) {
	t.Helper()

	clock, draw = new(time.Time), new(float64)
	*clock = time.Unix(1_800_000_000, 0).UTC()
	previousNow, previousDraw := breakerNow, breakerDraw
	breakerNow = func() time.Time { return *clock }
	breakerDraw = func() float64 { return *draw }
	t.Cleanup(func() { breakerNow, breakerDraw = previousNow, previousDraw })
	return clock, draw
}
