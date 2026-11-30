package audit_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/audit"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
)

// TestRecordOperationLeavesOutWhatTheConfigurationExcludes pins what the
// recorder keeps from the sink whatever its caller began: the event of any
// operation while the audit is disabled, the default, and the event of an
// excluded operation while it is enabled.
func TestRecordOperationLeavesOutWhatTheConfigurationExcludes(t *testing.T) {
	t.Run("a disabled audit", func(t *testing.T) {
		sink, stored := keepingSink()
		recorder := newRecorder(t, &config.Audit{Enabled: false}, sink)

		ctx, entry := begun(context.Background(), audit.Event{Operation: apiaction.Create})
		require.NoError(t, recorder.RecordOperation(ctx, entry, 200, ""))

		require.Empty(t, *stored, "a disabled audit hands the sink nothing")
	})
	t.Run("an excluded operation", func(t *testing.T) {
		sink, stored := keepingSink()
		recorder := newRecorder(t, &config.Audit{
			Enabled:           true,
			ExcludeOperations: []apiaction.Phase{apiaction.List},
		}, sink)

		ctx, entry := begun(context.Background(), audit.Event{Operation: apiaction.List})
		require.NoError(t, recorder.RecordOperation(ctx, entry, 200, ""))

		require.Empty(t, *stored, "an excluded operation hands the sink nothing")
	})
}

// TestEnabledFollowsTheSwitchAndTheExclusions pins the question a flow asks
// before it reads anything only the operation log wants: whether the log
// records this operation, which is the audit switch and the exclusions.
func TestEnabledFollowsTheSwitchAndTheExclusions(t *testing.T) {
	sink, _ := keepingSink()
	require.False(t, newRecorder(t, &config.Audit{}, sink).Enabled(apiaction.Delete), "a disabled audit records nothing")

	recorder := newRecorder(t, &config.Audit{Enabled: true, ExcludeOperations: []apiaction.Phase{apiaction.List}}, sink)
	require.True(t, recorder.Enabled(apiaction.Delete))
	require.False(t, recorder.Enabled(apiaction.List), "an excluded operation is not recorded")
}

// TestRecordOperationHandsTheSinkTheEventOfTheEntry pins that the recorder
// takes nothing from the event an entry began with and adds the ending alone,
// the outcome and the duration (see TestRecordOperationEndsTheEvent): what
// the controller described of the request is what the sink stores.
func TestRecordOperationHandsTheSinkTheEventOfTheEntry(t *testing.T) {
	sink, stored := keepingSink()
	recorder := newRecorder(t, &config.Audit{Enabled: true}, sink)
	event := audit.Event{
		Operation:   apiaction.Update,
		Route:       "/api/samples/:id",
		Table:       "audit_samples",
		RecordID:    "s-1",
		Time:        time.Date(2026, time.November, 30, 8, 0, 0, 0, time.UTC),
		Before:      json.RawMessage(`{"name":"before"}`),
		UserID:      "u-1",
		Username:    "operator",
		TenantID:    "t-1",
		CrossTenant: true,
	}

	ctx, entry := begun(context.Background(), event)
	require.NoError(t, recorder.RecordOperation(ctx, entry, 409, "name is taken"))

	require.Len(t, *stored, 1)
	event.Status, event.Message, event.Duration = 409, "name is taken", (*stored)[0].Duration
	require.Equal(t, event, (*stored)[0])
}

// TestRecordOperationReachesTheSinkOnceTheClientWentAway pins the context the
// sink runs on: the operation the event records has already happened, so a
// client that went away — or a write timeout that tripped — must not take
// the record with it. The context keeps what the request carries, and a
// deadline of its own bounds the sink.
func TestRecordOperationReachesTheSinkOnceTheClientWentAway(t *testing.T) {
	type requestKey struct{}

	var (
		called      bool
		err         error
		carried     any
		hasDeadline bool
		remaining   time.Duration
	)
	recorder := newRecorder(t, &config.Audit{Enabled: true}, func(ctx context.Context, _ audit.Event) error {
		called = true
		err = ctx.Err()
		carried = ctx.Value(requestKey{})
		deadline, ok := ctx.Deadline()
		hasDeadline, remaining = ok, time.Until(deadline)
		return nil
	})

	clientGone, goAway := context.WithCancel(context.WithValue(context.Background(), requestKey{}, "request"))
	goAway()

	clientGone, entry := begun(clientGone, audit.Event{Operation: apiaction.Delete})
	require.NoError(t, recorder.RecordOperation(clientGone, entry, 200, ""))

	require.True(t, called, "the event of an operation that happened reaches the sink anyway")
	require.NoError(t, err, "the sink does not run on the cancellation of the request")
	require.Equal(t, "request", carried, "the sink runs on what the request carries")
	require.True(t, hasDeadline, "a deadline bounds the sink")
	require.Positive(t, remaining)
	require.LessOrEqual(t, remaining, 5*time.Second)
}

// TestRecordOperationReturnsTheFailureOfTheSink pins what becomes of an event
// the sink could not store: the caller is told, with the sink's own error, so
// the flow logs the gap beside the request, and the gap is counted in
// gst_audit_write_failures_total on the default registry, the one the metrics
// endpoint serves, which is what an alert watches.
func TestRecordOperationReturnsTheFailureOfTheSink(t *testing.T) {
	errStore := errors.New("the store is away")
	recorder := newRecorder(t, &config.Audit{Enabled: true}, func(context.Context, audit.Event) error { return errStore })
	counted := func() float64 {
		families, err := prometheus.DefaultGatherer.Gather()
		require.NoError(t, err)
		for _, family := range families {
			if family.GetName() == "gst_audit_write_failures_total" {
				return family.GetMetric()[0].GetCounter().GetValue()
			}
		}
		require.Fail(t, "gst_audit_write_failures_total is not on the default registry")
		return 0
	}
	before := counted()

	ctx, entry := begun(context.Background(), audit.Event{Operation: apiaction.Create})
	err := recorder.RecordOperation(ctx, entry, 200, "")

	require.ErrorIs(t, err, errStore)
	require.ErrorContains(t, err, "failed to write audit log")
	require.InDelta(t, before+1, counted(), 0)
}

// TestNewRefusesAnEnabledAuditWithoutASink pins the start a recorder refuses:
// an audit switched on with nothing to store its events through would record
// no operation at all. A disabled audit needs no sink, and should it be
// switched on afterwards, every operation is reported as not recorded.
func TestNewRefusesAnEnabledAuditWithoutASink(t *testing.T) {
	_, err := audit.New(&config.Audit{Enabled: true}, nil)
	require.ErrorContains(t, err, "the audit is enabled and no sink is registered")

	cfg := config.Audit{}
	recorder, err := audit.New(&cfg, nil)
	require.NoError(t, err, "a disabled audit records nothing and needs no sink")

	cfg.Enabled = true
	ctx, entry := begun(context.Background(), audit.Event{Operation: apiaction.Create})
	err = recorder.RecordOperation(ctx, entry, 200, "")
	require.ErrorContains(t, err, "no sink is registered")
}

// newRecorder builds a recorder over cfg and sink, which no test here leaves
// out together with an enabled audit.
func newRecorder(t *testing.T, cfg *config.Audit, sink audit.Sink) *audit.Recorder {
	t.Helper()

	recorder, err := audit.New(cfg, sink)
	require.NoError(t, err)
	return recorder
}

// keepingSink returns a sink that stores nothing and keeps every event it is
// handed, with the events it kept.
func keepingSink() (audit.Sink, *[]audit.Event) {
	stored := new([]audit.Event)
	return func(_ context.Context, event audit.Event) error {
		*stored = append(*stored, event)
		return nil
	}, stored
}
