package grpcclient_test

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/internal/grpcclient"
	"github.com/hydroan/gst/internal/transport/circuitbreaker"
	"github.com/hydroan/gst/internal/transport/inflight"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
)

// TestWithCircuitBreakerSparesAFailingServer covers the breaker in front of
// the unary calls of a connection: once its server failed enough calls of a
// method, a call of that method fails before it is sent, with the status
// Unavailable and an error circuitbreaker.ErrOpen is found in, is counted by
// the server it was meant for and is not timed; the breaker is the method's
// own, so the calls of another method and the streams go on; and the server
// gets calls again once its failures age out of the window.
func TestWithCircuitBreakerSparesAFailingServer(t *testing.T) {
	clock, _ := stubBreakers(t)
	p := new(probe)
	p.answers(status.Error(codes.Unavailable, "sample unavailable"))
	addr := serve(t, p)
	health := grpc_health_v1.NewHealthClient(dial(t, addr, grpcclient.WithCircuitBreaker()))
	check := func() error {
		_, err := health.Check(t.Context(), &grpc_health_v1.HealthCheckRequest{})
		return err
	}

	failUntilDropped(t, check)
	sent := p.reached.Load()
	dropped := callsDropped(t, addr)
	timed := callsTimed(t, addr)

	err := check()
	require.Equal(t, codes.Unavailable, status.Code(err))
	require.ErrorIs(t, err, circuitbreaker.ErrOpen)
	require.Equal(t, sent, p.reached.Load(), "a dropped call never reaches the server")
	require.InDelta(t, dropped+1, callsDropped(t, addr), 0)
	require.Equal(t, timed, callsTimed(t, addr), "a dropped call is not timed")

	p.answers(nil)
	require.ErrorIs(t, check(), circuitbreaker.ErrOpen, "the failures are still in the window")
	_, err = health.List(t.Context(), &grpc_health_v1.HealthListRequest{})
	require.NoError(t, err, "another method has a breaker of its own")
	stream, err := health.Watch(t.Context(), &grpc_health_v1.HealthCheckRequest{})
	require.NoError(t, err)
	_, err = stream.Recv()
	require.NoError(t, err, "a stream goes through no breaker")

	*clock = clock.Add(time.Minute)
	require.NoError(t, check(), "the failures aged out of the window")
}

// TestOneBreakerOptionKeepsTheServersOfItsConnectionsApart pins that the
// breakers an option holds are those of one server each: the option handed
// to two connections drops the calls to the server that fails them, and none
// of the calls to the other.
func TestOneBreakerOptionKeepsTheServersOfItsConnectionsApart(t *testing.T) {
	stubBreakers(t)
	failing, healthy := new(probe), new(probe)
	failing.answers(status.Error(codes.Unavailable, "sample unavailable"))
	option := grpcclient.WithCircuitBreaker()
	toFailing := grpc_health_v1.NewHealthClient(dial(t, serve(t, failing), option))
	toHealthy := grpc_health_v1.NewHealthClient(dial(t, serve(t, healthy), option))

	failUntilDropped(t, func() error {
		_, err := toFailing.Check(t.Context(), &grpc_health_v1.HealthCheckRequest{})
		return err
	})
	for range 20 {
		_, err := toHealthy.Check(t.Context(), &grpc_health_v1.HealthCheckRequest{})
		require.NoError(t, err)
	}
	require.Equal(t, int64(20), healthy.reached.Load())
}

// TestTheBreakerOfAConnectionCountsWhatTheServerAnswered pins what a call
// that ended counts as: a status that says the server failed, and the
// Unavailable of a call that got no answer, are failures; a refusal is
// accepted, so a server that refuses every call is never spared any; and a
// call its caller canceled, and a stream, count for nothing.
func TestTheBreakerOfAConnectionCountsWhatTheServerAnswered(t *testing.T) {
	t.Run("a_status_saying_the_server_failed_is_a_failure", func(t *testing.T) {
		for _, code := range []codes.Code{codes.Unknown, codes.DeadlineExceeded, codes.Unimplemented, codes.Internal, codes.DataLoss} {
			stubBreakers(t)
			p := new(probe)
			p.answers(status.Error(code, "sample failure"))
			health := grpc_health_v1.NewHealthClient(dial(t, serve(t, p), grpcclient.WithCircuitBreaker()))
			failUntilDropped(t, func() error {
				_, err := health.Check(t.Context(), &grpc_health_v1.HealthCheckRequest{})
				return err
			})
		}
	})

	t.Run("a_call_without_an_answer_is_a_failure", func(t *testing.T) {
		stubBreakers(t)
		health := grpc_health_v1.NewHealthClient(dial(t, unreachableAddr(t), grpcclient.WithCircuitBreaker()))
		failUntilDropped(t, func() error {
			_, err := health.Check(t.Context(), &grpc_health_v1.HealthCheckRequest{})
			return err
		})
	})

	t.Run("a_refusal_is_accepted", func(t *testing.T) {
		stubBreakers(t)
		for _, code := range []codes.Code{codes.InvalidArgument, codes.NotFound, codes.PermissionDenied, codes.ResourceExhausted, codes.Unauthenticated} {
			p := new(probe)
			p.answers(status.Error(code, "sample refused"))
			health := grpc_health_v1.NewHealthClient(dial(t, serve(t, p), grpcclient.WithCircuitBreaker()))
			for range 20 {
				_, err := health.Check(t.Context(), &grpc_health_v1.HealthCheckRequest{})
				require.Equal(t, code, status.Code(err))
			}
			require.Equal(t, int64(20), p.reached.Load(), code.String())
		}
	})

	t.Run("a_call_its_caller_canceled_counts_for_nothing", func(t *testing.T) {
		stubBreakers(t)
		fresh := new(probe)
		fresh.answers(status.Error(codes.Unavailable, "sample unavailable"))
		toFresh := grpc_health_v1.NewHealthClient(dial(t, serve(t, fresh), grpcclient.WithCircuitBreaker()))
		failures := failUntilDropped(t, func() error {
			_, err := toFresh.Check(t.Context(), &grpc_health_v1.HealthCheckRequest{})
			return err
		})

		p := new(probe)
		p.answers(status.Error(codes.Unavailable, "sample unavailable"))
		health := grpc_health_v1.NewHealthClient(dial(t, serve(t, p), grpcclient.WithCircuitBreaker()))
		canceled, cancel := context.WithCancel(t.Context())
		cancel()
		for range 20 {
			_, err := health.Check(canceled, &grpc_health_v1.HealthCheckRequest{})
			require.Equal(t, codes.Canceled, status.Code(err))
		}
		require.Equal(t, failures, failUntilDropped(t, func() error {
			_, err := health.Check(t.Context(), &grpc_health_v1.HealthCheckRequest{})
			return err
		}), "the canceled calls counted neither as failures nor as accepted calls")
		require.Equal(t, failures, p.reached.Load(), "a canceled call never reaches the server")
	})

	t.Run("a_stream_counts_for_nothing", func(t *testing.T) {
		stubBreakers(t)
		p := new(probe)
		p.answers(status.Error(codes.Unavailable, "sample unavailable"))
		health := grpc_health_v1.NewHealthClient(dial(t, serve(t, p), grpcclient.WithCircuitBreaker()))
		for range 20 {
			stream, err := health.Watch(t.Context(), &grpc_health_v1.HealthCheckRequest{})
			require.NoError(t, err)
			_, err = stream.Recv()
			require.Equal(t, codes.Unavailable, status.Code(err))
		}
		_, err := health.Check(t.Context(), &grpc_health_v1.HealthCheckRequest{})
		require.Equal(t, codes.Unavailable, status.Code(err))
		require.NotErrorIs(t, err, circuitbreaker.ErrOpen, "the failed streams counted for nothing")
	})
}

// failUntilDropped calls send, each call sending one call its server fails,
// until the breaker drops one, and returns how many it sent before. The
// breakers draw what stubBreakers set, so the drop comes as soon as the
// window holds enough failures.
func failUntilDropped(t *testing.T, send func() error) int64 {
	t.Helper()

	for sent := range int64(50) {
		err := send()
		if errors.Is(err, circuitbreaker.ErrOpen) {
			require.Positive(t, sent, "a failure came before the drop")
			return sent
		}
		require.Error(t, err)
	}
	require.FailNow(t, "the breaker dropped none of the calls its server failed")
	return 0
}

// unreachableAddr returns the address of a port nothing listens on, so a call
// to it gets no answer.
func unreachableAddr(t *testing.T) string {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := listener.Addr().String()
	require.NoError(t, listener.Close())
	return addr
}

// callsDropped returns how many calls the breakers dropped on their way to
// the server at addr, the count gst_client_circuit_breaker_rejected_total
// holds for it under transport grpc.
func callsDropped(t *testing.T, addr string) float64 {
	t.Helper()

	host, port, err := net.SplitHostPort(addr)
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
			if labels["transport"] == inflight.TransportGRPC && labels["server_address"] == host && labels["server_port"] == port {
				dropped += series.GetCounter().GetValue()
			}
		}
	}
	return dropped
}

// stubBreakers has the breakers decide, until the test ends, by the clock and
// the chance it returns (see circuitbreaker.Stub): the clock starts at a
// fixed instant, and the chance at 0, which drops every call the arithmetic
// gives any chance of a drop.
func stubBreakers(t *testing.T) (clock *time.Time, chance *float64) {
	t.Helper()

	clock, chance = new(time.Time), new(float64)
	*clock = time.Unix(1_800_000_000, 0).UTC()
	t.Cleanup(circuitbreaker.Stub(clock, chance))
	return clock, chance
}
