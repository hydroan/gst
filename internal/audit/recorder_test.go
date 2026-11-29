package audit_test

import (
	"context"
	"testing"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/internal/audit"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/model"
	"github.com/stretchr/testify/require"
)

// auditSample is the resource an event is recorded for.
type auditSample struct {
	model.Base
}

func (auditSample) TableName() string { return "audit_samples" }

// TestRecordOperationSkipsBuildWhenDisabled pins the reason the event is built
// by a callback at all: auditing is disabled by default, and a disabled audit
// must not pay for an event it goes on to discard.
func TestRecordOperationSkipsBuildWhenDisabled(t *testing.T) {
	sink, stored := keepingSink()
	recorder := newRecorder(t, &config.Audit{Enabled: false}, sink)

	var built int
	require.NoError(t, recorder.RecordOperation(context.Background(), &auditSample{}, gst.OperationCreate,
		func() audit.Event {
			built++
			return audit.Event{}
		}))

	require.Zero(t, built, "a disabled audit must not build the event")
	require.Empty(t, *stored, "a disabled audit hands the sink nothing")
}

// TestRecordOperationSkipsBuildWhenOperationExcluded pins that the exclusion
// check runs before the build too, which is why the operation is a parameter
// instead of a field the build would have to produce first.
func TestRecordOperationSkipsBuildWhenOperationExcluded(t *testing.T) {
	sink, stored := keepingSink()
	recorder := newRecorder(t, &config.Audit{
		Enabled:           true,
		ExcludeOperations: []gst.Operation{gst.OperationList},
	}, sink)

	var built int
	require.NoError(t, recorder.RecordOperation(context.Background(), &auditSample{}, gst.OperationList,
		func() audit.Event {
			built++
			return audit.Event{}
		}))

	require.Zero(t, built, "an excluded operation must not build the event")
	require.Empty(t, *stored, "an excluded operation hands the sink nothing")
}

// TestEnabledFollowsTheSwitchAndTheExclusions pins the question a flow asks
// before it reads anything only the operation log wants: whether the log
// records this operation, which is the audit switch and the exclusions.
func TestEnabledFollowsTheSwitchAndTheExclusions(t *testing.T) {
	sink, _ := keepingSink()
	require.False(t, newRecorder(t, &config.Audit{}, sink).Enabled(gst.OperationDelete), "a disabled audit records nothing")

	recorder := newRecorder(t, &config.Audit{Enabled: true, ExcludeOperations: []gst.Operation{gst.OperationList}}, sink)
	require.True(t, recorder.Enabled(gst.OperationDelete))
	require.False(t, recorder.Enabled(gst.OperationList), "an excluded operation is not recorded")
}

// TestRecordOperationHandsTheSinkTheEventStampedWithOperationAndTable pins
// what the recorder fills in itself: the caller names the operation once, in
// the argument, and never names the table.
func TestRecordOperationHandsTheSinkTheEventStampedWithOperationAndTable(t *testing.T) {
	sink, stored := keepingSink()
	recorder := newRecorder(t, &config.Audit{Enabled: true}, sink)

	var built int
	require.NoError(t, recorder.RecordOperation(context.Background(), &auditSample{}, gst.OperationCreate,
		func() audit.Event {
			built++
			return audit.Event{Model: "auditSample", Username: "operator"}
		}))
	require.Equal(t, 1, built, "an enabled audit must build the event exactly once")

	require.Equal(t, []audit.Event{{
		Operation: gst.OperationCreate,
		Table:     "audit_samples",
		Model:     "auditSample",
		Username:  "operator",
	}}, *stored, "the sink is handed the event as built, with the operation and the model's own table stamped on it")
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

	require.NoError(t, recorder.RecordOperation(clientGone, &auditSample{}, gst.OperationDelete,
		func() audit.Event { return audit.Event{} }))

	require.True(t, called, "the event of an operation that happened reaches the sink anyway")
	require.NoError(t, err, "the sink does not run on the cancellation of the request")
	require.Equal(t, "request", carried, "the sink runs on what the request carries")
	require.True(t, hasDeadline, "a deadline bounds the sink")
	require.Positive(t, remaining)
	require.LessOrEqual(t, remaining, 5*time.Second)
}

// TestRecordOperationRefusesNilBuild pins that a missing build is refused
// rather than skipped, and that the refusal does not wait for the audit to be
// enabled: an event asked for and never stored is a gap in a security record.
func TestRecordOperationRefusesNilBuild(t *testing.T) {
	sink, _ := keepingSink()
	for _, enabled := range []bool{true, false} {
		recorder := newRecorder(t, &config.Audit{Enabled: enabled}, sink)

		err := recorder.RecordOperation(context.Background(), &auditSample{}, gst.OperationCreate, nil)
		require.Error(t, err, "a nil build is refused whether the audit is on or off")
	}
}

// TestRecordOperationReturnsTheFailureOfTheSink pins what becomes of an event
// the sink could not store: the caller is told, with the sink's own error, so
// the flow logs the gap beside the request.
func TestRecordOperationReturnsTheFailureOfTheSink(t *testing.T) {
	errStore := errors.New("the store is away")
	recorder := newRecorder(t, &config.Audit{Enabled: true}, func(context.Context, audit.Event) error { return errStore })

	err := recorder.RecordOperation(context.Background(), &auditSample{}, gst.OperationCreate,
		func() audit.Event { return audit.Event{} })

	require.ErrorIs(t, err, errStore)
	require.ErrorContains(t, err, "failed to write audit log")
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
	err = recorder.RecordOperation(context.Background(), &auditSample{}, gst.OperationCreate,
		func() audit.Event { return audit.Event{} })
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
