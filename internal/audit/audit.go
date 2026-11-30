// Package audit records the operation log: an event for each operation a
// request has an action run, whichever serves the action — a flow of the
// framework, a service through request and response types of its own, an
// import, an export, a stream — unless the audit configuration excludes the
// action, however the operation ended, handed to the registered sink in the
// request that ran it, once the operation ended. A request refused before its
// action ran, one that could not be read or failed validation, ran no
// operation and leaves no event. Where an event ends up is the sink's
// concern: the framework builds the event and knows nothing of the table, the
// file or the service that stores it.
//
// The controller begins the entry of an operation (see Entry), the code
// serving the operation tells the entry what it was about (see SetRecord,
// SetBefore, SetAfter and Annotate), and the Recorder hands the event of the
// entry to the sink. A sink is registered through Register, from an init
// function.
package audit

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/hydroan/gst/internal/apiaction"
)

// Event is one operation an action ran for a request, as the operation log
// records it: what was asked, of which record, how it ended, by whom, on
// which request.
//
// An operation that failed is recorded like one that succeeded, with what it
// had read and written by the time it failed. The event of a stream is the
// one event of its whole life, recorded once the stream is over.
type Event struct {
	// Time is the instant the operation began, in UTC, and Duration how
	// long it ran, up to its handing over to the sink.
	Time     time.Time
	Duration time.Duration
	// Operation is the operation asked for: the action, such as Create,
	// PatchMany or Export.
	Operation apiaction.Phase
	// Route is the route the action is registered under, as the transport
	// of the request names it, its parameters unfilled: /api/samples/:id.
	Route string
	// Table is the table of the model the action is declared on, empty for
	// a model with none, or the table of the record the code serving the
	// operation named (see SetRecord).
	Table string
	// RecordID is the id of the record an operation on one record names: the
	// one the route of a get, an update, a patch or a delete names, the one
	// a create of the framework's own flow wrote, or the one the code
	// serving the operation named (see SetRecord). It is empty where the
	// operation names none: a create that wrote nothing, a list, an
	// operation on a batch.
	RecordID string

	// Before and After hold what the operation changed, as JSON documents: a
	// record, or, for a batch, the array of its records. A flow of the
	// framework tells both: Before is what was stored before an update, a
	// patch or a delete, and After what a create, an update or a patch left,
	// the record the request is answered with. An action a service serves
	// through types of its own carries those the service told (see SetBefore
	// and SetAfter). Each is empty where the operation has none, both for a
	// read, an import, an export and a stream.
	Before json.RawMessage
	After  json.RawMessage
	// Truncated reports that Before and After were left out for their size:
	// together they held more than an event holds of what an operation
	// changed, 100 KiB. The operation is recorded all the same, without
	// them.
	Truncated bool
	// Annotations hold what the code serving the operation told of it beside
	// the rest, by key (see Annotate); nil when it told nothing.
	Annotations map[string]string

	// Status is the HTTP status the operation answered with: 200 for a
	// success, and for a failure the status of the error it answered, the
	// one a gRPC call maps its code from. A stream that opened and that its
	// client left, or the server shutting down ended, is over the way streams
	// are: a success.
	Status int
	// Message is the message a failure answered with, in the language the
	// process answers in; empty for a success.
	Message string

	// UserID and Username name the user who acted, both empty for an
	// anonymous request.
	UserID   string
	Username string
	// TenantID is the tenant the request acted in, empty for a request
	// naming none.
	TenantID string
	// CrossTenant reports whether the operation ran on a context spanning
	// every tenant (see tenant.NewCrossTenantContext). TenantID is then the
	// tenant the request arrived in, where such a caller writes a row naming
	// no tenant of its own.
	CrossTenant bool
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
// request that ran the operation, once the operation ended, a success or a
// failure, and before the framework writes the answer of the request — an
// operation whose service wrote the response itself, a file or a stream, has
// it on the wire by then — on a context that keeps what the request carries —
// the trace a statement is annotated with, the identity a log line takes —
// and leaves its cancellation behind: the operation has ended, and a client
// that went away must not take the record of it with it. A deadline bounds
// the context instead.
//
// An error the sink returns never changes what the request answers: the
// Recorder counts it, and the controller logs it beside the request.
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
