// Package audit is where the operation log of the framework is given its
// sink.
//
// With the audit switched on, audit.enabled in the configuration, the framework
// records what its handlers do to a model on behalf of a request — a create, an
// update, a patch, a delete, of one record or of a batch, and a read when the
// configuration does not exclude it — as events, and hands each to the one sink
// the process registered, in the request that ran the operation, whether the
// operation succeeded or failed: an event carries when the operation began and
// how long it ran, the status and the message it ended with, the record it
// names, and what was stored before it and after. An action a service serves
// through a payload or a result type of its own is not among them, nor is an
// import, an export or a stream: what such an action did is the service's to
// record. What a sink does with an event is its own: write a row, append to a
// file, send it on.
//
//	func init() {
//		audit.Register(storeOperation)
//	}
//
//	func storeOperation(ctx context.Context, event audit.Event) error {
//		return database.Database[*model.Entry](ctx).Create(&model.Entry{
//			Action: string(event.Operation),
//			Actor:  event.Username,
//		})
//	}
//
// A process that switches the audit on and registers no sink fails to start.
//
// The implementation lives in internal/audit; this package forwards the part
// a project uses.
package audit

import "github.com/hydroan/gst/internal/audit"

type (
	// Event is one operation a framework handler ran, as the operation log
	// records it: what was asked, of which record, how it ended, by whom,
	// on which request.
	Event = audit.Event

	// Sink stores the events of the operation log. It is called in the
	// request that ran the operation, once the operation ended, a success
	// or a failure, and before the request answers, on a context that keeps
	// what the request carries and not its cancellation, bounded by a
	// deadline of its own. An error it returns is counted and logged, and
	// never changes what the request answers.
	Sink = audit.Sink
)

// Register names the sink the operation log is stored through. A process has
// one. A package calls Register from an init function, and it panics on what
// only a mistake of the calling code brings about: a nil sink, a second
// sink, or a sink registered once the framework has started.
func Register(sink Sink) {
	audit.Register(sink)
}
