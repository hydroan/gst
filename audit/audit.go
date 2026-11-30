// Package audit is where a project stores the operation log of the framework
// and tells it of its own operations.
//
// With the audit switched on, audit.enabled in the configuration, the
// framework records each operation a request has an action run — whichever
// serves the action: the framework's own create, update, patch, delete and
// read of a model, a service through a payload or a result type of its own,
// an import, an export, a stream — as one event, and hands it to the one sink
// the process registered, in the request that ran the operation and once it
// ended, whether it succeeded or failed. audit.exclude_operations names the
// actions left out, by default the reads of records and the server-sent
// events. A request refused before its action ran, one that could not be
// read or failed validation, leaves no event.
//
// An event carries when the operation began and how long it ran, the action
// and its route, the status and the message it ended with, who asked and from
// where, and what the operation was about: the record it names, what was
// stored before it and what it left. The framework's own operations on a
// model tell all of that themselves. A service tells of its own operation,
// from its method or a hook, on the context it is handed:
//
//	func (s *Approver) Create(ctx *gst.ServiceContext, req *model.ApproveReq) (*model.ApproveRsp, error) {
//		// ... load the record, change it, store it ...
//		audit.SetRecord(ctx, record)
//		audit.SetAfter(ctx, record)
//		audit.Annotate(ctx, "reason", req.Reason)
//		return &model.ApproveRsp{}, nil
//	}
//
// These functions do nothing when the log does not record the operation, so a
// service calls them whatever the configuration. The payload and the result
// of a service's action are no part of its event, nor are the rows of an
// import or an export: an event holds what its service told, and no more.
// What was stored before an operation and what it left are held up to 100 KiB
// together: past that both are left out, and the event says so, Truncated.
//
// What a sink does with an event is its own: write a row, append to a file,
// send it on, or leave out the events of a route it does not keep.
//
//	func init() {
//		audit.Register(storeOperation)
//	}
//
//	func storeOperation(ctx context.Context, event audit.Event) error {
//		return database.Database[*model.Entry](ctx).Create(&model.Entry{
//			Action: string(event.Operation),
//			Route:  event.Route,
//			Actor:  event.Username,
//		})
//	}
//
// A process that switches the audit on and registers no sink fails to start.
//
// The implementation lives in internal/audit; this package forwards the part
// a project uses.
package audit

import (
	"context"

	"github.com/hydroan/gst/internal/audit"
	"github.com/hydroan/gst/internal/gst"
)

type (
	// Event is one operation an action ran for a request, as the operation
	// log records it: what was asked, of which record, how it ended, by
	// whom, on which request.
	Event = audit.Event

	// Sink stores the events of the operation log. It is called in the
	// request that ran the operation, once the operation ended, a success
	// or a failure, and before the framework writes the answer of the
	// request, on a context that keeps what the request carries and not its
	// cancellation, bounded by a deadline of its own. An error it returns
	// is counted and logged, and never changes what the request answers.
	Sink = audit.Sink
)

// Register names the sink the operation log is stored through. A process has
// one. A package calls Register from an init function, and it panics on what
// only a mistake of the calling code brings about: a nil sink, a second
// sink, or a sink registered once the framework has started.
func Register(sink Sink) {
	audit.Register(sink)
}

// SetRecord tells the operation log the record the operation ctx belongs to
// is about: the table and the id of record take the place of the table of the
// action's model and of the id the route named. It does nothing when the log
// does not record the operation, and for no record, a nil one included.
func SetRecord(ctx context.Context, record gst.Model) { audit.SetRecord(ctx, record) }

// SetBefore tells the operation log what was stored before the operation ctx
// belongs to, a record or the records of a batch, serialized as JSON the way
// it is now. It does nothing when the log does not record the operation, for
// no value, a nil pointer, slice or map included, and for one that does not
// serialize.
func SetBefore(ctx context.Context, stored any) { audit.SetBefore(ctx, stored) }

// SetAfter tells the operation log what the operation ctx belongs to left, a
// record or the records of a batch, serialized as JSON the way it is now. It
// does nothing when the log does not record the operation, for no value, a
// nil pointer, slice or map included, and for one that does not serialize.
func SetAfter(ctx context.Context, left any) { audit.SetAfter(ctx, left) }

// Annotate tells the operation log one more thing of the operation ctx
// belongs to, value under key; a key annotated again holds the value it was
// given last. It does nothing when the log does not record the operation.
func Annotate(ctx context.Context, key, value string) { audit.Annotate(ctx, key, value) }
