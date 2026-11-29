package audit

import (
	"context"
	"slices"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/gst"
	prommetrics "github.com/hydroan/gst/internal/metrics"
)

// writeTimeout bounds the call that stores one event. The event is stored
// where the operation happened, so this bound is what keeps a sink that
// stopped answering from holding the response back, while staying wide
// enough that a loaded one still records the operation.
const writeTimeout = 5 * time.Second

// Recorder records the operation log: one event per operation a controller
// flow asks it to record and the configuration does not exclude, handed to
// the sink by the handler that performed it, before the request answers. It
// holds the audit configuration and the sink and nothing else — no buffer, no
// goroutine — so an event that was asked for either reaches the sink or is
// reported as failed.
type Recorder struct {
	config *config.Audit
	sink   Sink
}

// New creates a recorder that stores through sink and reads auditConfig on
// every call, so the switch and the exclusions are what the configuration
// holds as the operation happens.
//
// It fails when the audit is enabled and sink is nil: no operation would be
// recorded, which is a start to refuse rather than a failure to report on
// every request. A recorder built over no sink reports any operation it is
// later asked to record as failed.
func New(auditConfig *config.Audit, sink Sink) (*Recorder, error) {
	if sink == nil {
		if auditConfig.Enabled {
			return nil, errors.New("audit: the audit is enabled and no sink is registered; register one with audit.Register, or set audit.enabled to false")
		}
		sink = func(context.Context, Event) error { return errors.New("no sink is registered") }
	}
	return &Recorder{config: auditConfig, sink: sink}, nil
}

// Enabled reports whether the log records op: the audit is on and op is not
// excluded. A flow asks it before reading what only the event needs, so a
// disabled audit costs no query.
func (r *Recorder) Enabled(op apiaction.Phase) bool {
	return r.config.Enabled && !slices.Contains(r.config.ExcludeOperations, op)
}

// RecordOperation records a single operation in the log, leaving out what
// the configuration excludes.
//
// The event is produced by build rather than handed in, because building one
// is the expensive part: it serializes the record and reads the request.
// Auditing is disabled by default, and a call whose argument is already
// built pays that price on every write request only to have it discarded
// here. build runs once the event is known to be wanted, so a disabled audit
// costs this call and nothing else.
//
// op is taken separately for the same reason: it decides whether the
// operation is excluded, so it has to be known before build runs. It is
// stamped onto the event here, with the table of m, which keeps the caller
// from naming the operation twice and from naming the table at all.
//
// A nil build is an error rather than a silent skip: an event that was asked
// for and never stored is a gap in a security record.
//
// The sink runs on a context derived from ctx, which keeps what the request
// carries and leaves its cancellation behind, as Sink describes; writeTimeout
// bounds it instead. A failure is counted and returned to the caller, which
// logs it beside the request.
func (r *Recorder) RecordOperation(ctx context.Context, m gst.Model, op apiaction.Phase, build func() Event) error {
	// A missing build is the caller failing to say what to record, not a
	// request to record nothing. It is refused before the configuration is
	// consulted, so that turning the audit on is not what first surfaces it.
	if build == nil {
		return errors.New("audit: RecordOperation was given no build function")
	}

	if !r.Enabled(op) {
		return nil
	}

	event := build()
	event.Operation = op
	// Every model declares its table name explicitly.
	event.Table = m.TableName()

	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()
	if err := r.sink(writeCtx, event); err != nil {
		// Counted as well as returned: an event that never reached the sink
		// is a gap in a security record, and the count is what an alert can
		// watch. The metric is nil in a process that never initialized them.
		if prommetrics.AuditWriteFailuresTotal != nil {
			prommetrics.AuditWriteFailuresTotal.Inc()
		}
		return errors.Wrap(err, "failed to write audit log")
	}
	return nil
}
