package metrics

import (
	"context"
	"net"
	"strconv"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// The classes of error an operation failed with when the database answered
// it no status code, the values error_type takes then: the operation ran out
// of time, on its context's deadline or on a deadline of the connection; the
// context of the operation was canceled; and anything else, under the
// conventions' fallback value of error.type.
const (
	errorTypeTimeout  = "timeout"
	errorTypeCanceled = "canceled"
	errorTypeOther    = "_OTHER"
)

// dbClientOperationDuration times the operations the process runs against a
// database as a client of it, a statement of an SQL database and a command
// of Redis alike, under the name and the attributes the OpenTelemetry
// semantic conventions give the duration of a database client operation.
// The count of the histogram is the count of the operations, and the series
// of the operations that failed carry error_type, so the throughput and the
// error rate are read off the one metric.
//
// The buckets are the ones the conventions advise for it.
var dbClientOperationDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
	Name:    "db_client_operation_duration_seconds",
	Help:    "Duration of database client operations.",
	Buckets: []float64{0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5, 10},
}, []string{
	"db_system_name", "db_namespace", "db_collection_name", "db_operation_name",
	"db_response_status_code", LabelErrorType, "server_address", "server_port",
})

// DBClientOperationDuration records the operations of one client of a
// database under db_client_operation_duration_seconds. It holds what every
// operation of the client is labeled with, the database system, the database
// and the server the client is configured for (see
// NewDBClientOperationDuration); an operation brings the rest (see Record).
type DBClientOperationDuration struct {
	systemName, namespace, serverAddress, serverPort string
}

// NewDBClientOperationDuration returns the recorder of a client of the
// database system systemName, the conventions' name of the system (mysql,
// postgresql, redis), configured for the database namespace on the server at
// serverAddress and serverPort. Each is left empty where the client has none:
// a database kept in a file has no server, and a client configured with
// several endpoints has no one address.
//
// The port labels the operations only where the conventions ask for it, on a
// client configured for one address, at a port other than defaultPort, the
// one the system listens on by default.
func NewDBClientOperationDuration(systemName, namespace, serverAddress string, serverPort, defaultPort uint) DBClientOperationDuration {
	duration := DBClientOperationDuration{systemName: systemName, namespace: namespace, serverAddress: serverAddress}
	if serverAddress != "" && serverPort != 0 && serverPort != defaultPort {
		duration.serverPort = strconv.FormatUint(uint64(serverPort), 10)
	}
	return duration
}

// Record records an operation that took elapsed: collectionName the table
// it ran on and operationName the operation or the command it ran, each
// empty where the client does not know it without reading the text of the
// statement; responseStatusCode the code the database answered a failure
// with, empty where it answered none; and failure the error the operation
// failed with, nil for one that did not fail. What counts as a failure is
// the client's to say: a read that found no row and a key that is not there
// are answers, and are recorded with a nil failure.
//
// error_type is the status code where the database answered one, as the
// conventions have it, and otherwise the class of the failure: timeout,
// canceled or _OTHER.
func (d DBClientOperationDuration) Record(collectionName, operationName, responseStatusCode string, failure error, elapsed time.Duration) {
	errorType := responseStatusCode
	if errorType == "" && failure != nil {
		// A context past its deadline fails with an error that is a timeout
		// of the net package's kind, so the one question covers it and the
		// deadlines of a connection.
		var network net.Error
		switch {
		case errors.Is(failure, context.Canceled):
			errorType = errorTypeCanceled
		case errors.As(failure, &network) && network.Timeout():
			errorType = errorTypeTimeout
		default:
			errorType = errorTypeOther
		}
	}
	dbClientOperationDuration.WithLabelValues(
		d.systemName, d.namespace, collectionName, operationName,
		responseStatusCode, errorType, d.serverAddress, d.serverPort,
	).Observe(elapsed.Seconds())
}
