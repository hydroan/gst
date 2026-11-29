// Package audit records the operation log: an event for each operation the
// controller flows perform on a model — a create, an update, a patch or a
// delete, of one record or of a batch, and a read — unless the audit
// configuration excludes it, handed to the registered sink by the handler
// that performed the operation, before the request answers. An action that
// runs none of the flows records nothing: an import, an export, a stream, or
// an action served through request and response types of its own. Where an
// event ends up is the sink's concern: the framework builds the event and
// knows nothing of the table, the file or the service that stores it.
//
// A sink is registered through Register, from an init function. The
// controller flows are the one caller of the Recorder.
package audit

import (
	"context"
	"sync"

	"github.com/hydroan/gst/internal/apiaction"
)

// Event is one operation a framework handler performed, as the operation log
// records it: what was done, to which record, by whom, on which request.
//
// Record, Request and Response hold JSON documents, each empty where the
// operation has none: a read records no document, and a delete records the
// record as it was and neither a request nor a response.
type Event struct {
	// Operation is the operation performed: the action of the flow, such as
	// Create or PatchMany.
	Operation apiaction.Phase
	// Model is the type name of the model operated on.
	Model string
	// Table is the table of that model.
	Table string
	// RecordID is the id of the record a create, an update, a patch or a
	// delete operated on, and empty for a read and for an operation on a
	// batch.
	RecordID string

	// Record is the record, or the batch, the operation was about.
	Record string
	// Request is the document the request carried.
	Request string
	// Response is the document the request was answered with.
	Response string

	// Username is the name of the user who acted, empty for an anonymous
	// request.
	Username string
	// ClientIP is the address the request came from.
	ClientIP string
	// Method and RequestURI name the request as its transport saw it: over
	// gRPC, the HTTP method of the action and the full method of the call.
	Method     string
	RequestURI string
	// UserAgent is the user agent the request named.
	UserAgent string
	// TraceID is the trace the request ran in.
	TraceID string
}

// Sink stores the events of the operation log. The Recorder calls it in the
// request that performed the operation, once the operation succeeded and
// before the request answers, on a context that keeps what the request
// carries — the trace a statement is annotated with, the identity a log line
// takes — and leaves its cancellation behind: the operation has happened,
// and a client that went away must not take the record of it with it. A
// deadline bounds the context instead.
//
// An error the sink returns never changes what the request answers: the
// Recorder counts it, and the flow logs it beside the request.
type Sink func(ctx context.Context, event Event) error

var (
	// mu guards registered and closed.
	mu sync.Mutex
	// registered is the sink Register was given, nil until it is called.
	registered Sink
	// closed records that CloseRegistration handed the sink out: the
	// Recorder is built over it, so a sink registered afterwards would
	// never be called.
	closed bool
)

// Register names the sink the operation log is stored through. A process has
// one: the log is a single record of what happened, and two sinks storing it
// would be two records to keep alike. A package calls Register from an init
// function, and it panics on what only a mistake of the calling code brings
// about: a nil sink, a second sink, or a sink registered once the Recorder
// was built.
func Register(sink Sink) {
	mu.Lock()
	defer mu.Unlock()

	switch {
	case sink == nil:
		panic("audit: Register of a nil sink")
	case closed:
		panic("audit: Register after the recorder was built; register the sink in a package init function")
	case registered != nil:
		panic("audit: Register of a second sink; the operation log is stored through one")
	}
	registered = sink
}

// CloseRegistration hands out the registered sink, nil when there is none,
// and closes the registration: a Register that follows panics.
func CloseRegistration() Sink {
	mu.Lock()
	defer mu.Unlock()

	closed = true
	return registered
}
