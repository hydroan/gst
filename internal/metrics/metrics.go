// Package metrics holds what the metrics of more than one package share.
//
// A package of the framework declares the metrics of what it does in a file of
// its own, beside the code that records them, on the default Prometheus
// registry, the one the metrics endpoint serves: a metric registers there as
// it is built (see promauto), so a registration that cannot stand — a name
// taken twice — ends the process as it starts. What two packages have to
// write the same lives here, so that neither owns it: the labels they share
// and what the values of those are read from (see HTTPRequestMethod,
// NetworkProtocolVersion and ErrorType), what every histogram is built with
// and how a request is observed in one (see NewHistogramVec and
// ObserveWithExemplar), and the metrics more than one of them records — the
// streams the server holds (see StreamOpened), the panics it recovered from
// (see PanicRecovered) and the operations it runs against a database, an SQL
// one or Redis (see DBClientOperationDuration).
//
// The metrics of what the OpenTelemetry semantic conventions name — an HTTP
// request served or sent, a gRPC call served, a database operation run —
// carry the names and the attributes the conventions give them, written the
// way Prometheus writes a name: the dots are underscores, and the unit
// follows the name. The metrics of what only the framework has are named
// gst_<area>_<name>.
package metrics

import (
	"context"
	"net"

	"github.com/cockroachdb/errors"
)

// The labels the metrics of operations of more than one kind carry, the
// attributes of the conventions written the way Prometheus writes a name.
const (
	// LabelErrorType labels a series with the class of error the operations
	// it counts ended with, the conventions' error.type. What the class is
	// named by is each operation's own — the status code of a response, the
	// status of a call, the class ErrorType reads from an error — and the
	// label is empty on the series of the operations that ended with none.
	LabelErrorType = "error_type"
	// LabelServerAddress labels a series with the address of the server the
	// operations it counts were sent to, the conventions' server.address.
	LabelServerAddress = "server_address"
	// LabelServerPort labels a series with the port of the server the
	// operations it counts were sent to, the conventions' server.port.
	LabelServerPort = "server_port"
)

// LabelTransport labels a series with the transport the operations it counts
// went over: http or grpc for the requests a listener served or a client
// sent, the kind of connection for the long-lived ones. The conventions know
// no such attribute; the framework's own metrics carry it.
const LabelTransport = "transport"

// The values LabelTransport takes: the HTTP and the gRPC requests and calls,
// a gRPC stream counted under gRPC as well, and the two kinds of connection
// the other streams travel on, an event stream and a WebSocket connection,
// named the way the OpenTelemetry semantic conventions name the two for
// SignalR.
const (
	TransportHTTP             = "http"
	TransportGRPC             = "grpc"
	TransportServerSentEvents = "server_sent_events"
	TransportWebSockets       = "web_sockets"
)

// valueOther is the value the conventions give an attribute whose value is
// none of those they know: a method that is no method of theirs, a failure of
// no class they name.
const valueOther = "_OTHER"

// The classes of error an operation failed with when what it was sent to
// answered it no status code, the values error_type takes then beside
// valueOther: the operation ran out of time, on its context's deadline or on
// a deadline of the connection, and the context of the operation was
// canceled.
const (
	errorTypeTimeout  = "timeout"
	errorTypeCanceled = "canceled"
)

// ErrorType returns the value error_type takes for an operation that failed
// with err and with no status code to name the failure by, the class of the
// failure: timeout, canceled, or _OTHER for a failure of neither class. It
// returns nothing for a nil err, an operation that did not fail.
func ErrorType(err error) string {
	// A context past its deadline fails with an error that is a timeout of
	// the net package's kind, so the one question covers it and the deadlines
	// of a connection.
	var network net.Error
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.Canceled):
		return errorTypeCanceled
	case errors.As(err, &network) && network.Timeout():
		return errorTypeTimeout
	}
	return valueOther
}
