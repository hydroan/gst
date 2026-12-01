// Package metrics holds what the metrics of more than one package share.
//
// A package of the framework declares the metrics of what it does in a file of
// its own, beside the code that records them, on the default Prometheus
// registry, the one the metrics endpoint serves: a metric registers there as
// it is built (see promauto), so a registration that cannot stand — a name
// taken twice — ends the process as it starts. What two packages have to
// write the same lives here, so that neither owns it: a label they share, and
// the metrics more than one of them records — the streams the server holds
// (see StreamOpened), the panics it recovered from (see PanicRecovered) and
// the operations it runs against a database, an SQL one or Redis (see
// DBClientOperationDuration).
//
// The metrics of what the OpenTelemetry semantic conventions name — an HTTP
// request served, a gRPC call served, a database operation run — carry the
// names and the attributes the conventions give them, written the way
// Prometheus writes a name: the dots are underscores, and the unit follows
// the name. The metrics of what only the framework has are named
// gst_<area>_<name>.
package metrics

// LabelErrorType labels a series with the class of error the operations it
// counts ended with, the conventions' error.type. What the class is named by
// is each operation's own — the status code of a response, the status of a
// call — and the label is empty on the series of the operations that ended
// with none.
const LabelErrorType = "error_type"
