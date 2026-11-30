package audit

import (
	"context"
	"slices"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/internal/apiaction"
	prommetrics "github.com/hydroan/gst/internal/metrics"
)

// writeTimeout bounds the call that stores one event. The event is stored
// where the operation happened, so this bound is what keeps a sink that
// stopped answering from holding the response back, while staying wide
// enough that a loaded one still records the operation.
const writeTimeout = 5 * time.Second

// Recorder records the operation log: one event per operation the controller
// asks it to record and the configuration does not exclude, handed to the
// sink in the request that ran the operation, once the operation ended. It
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
// excluded. The controller asks it before it begins an entry, so an operation
// the log does not record costs no entry, and no read or serialization only
// the entry needs.
func (r *Recorder) Enabled(op apiaction.Phase) bool {
	return r.config.Enabled && !slices.Contains(r.config.ExcludeOperations, op)
}

// RecordOperation records the operation of entry in the log, ended with
// status and message: the event of the entry as the code serving the
// operation told it, with that outcome and how long the operation ran since
// the entry began. It leaves out what the configuration excludes, an event of
// an operation the log does not record reaching no sink, and an operation
// with no entry, a nil one. The controller asks Enabled first all the same,
// and begins an entry for an operation the log records alone: filling one
// serializes records, which a disabled audit, the default, must not pay for.
//
// The sink runs on a context derived from ctx, which keeps what the request
// carries and leaves its cancellation behind, as Sink describes; writeTimeout
// bounds it instead. A failure is counted and returned to the caller, which
// logs it beside the request.
func (r *Recorder) RecordOperation(ctx context.Context, entry *Entry, status int, message string) error {
	if entry == nil {
		return nil
	}
	event := entry.ended(status, message)
	if !r.Enabled(event.Operation) {
		return nil
	}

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
