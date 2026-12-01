package clickhouse

import (
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/cockroachdb/errors"
	"github.com/stretchr/testify/require"
)

// TestStatusCodeReadsTheExceptionCodeOfTheServer pins what a statement that
// failed is recorded under in the metrics: the code of the exception
// ClickHouse answered, found behind what wraps the driver's error too, and
// no code for an error that is not the server's.
func TestStatusCodeReadsTheExceptionCodeOfTheServer(t *testing.T) {
	exception := &clickhouse.Exception{Code: 60, Name: "UNKNOWN_TABLE", Message: "Table default.records does not exist"}

	require.Equal(t, "60", statusCode(exception))
	require.Equal(t, "60", statusCode(errors.Wrap(exception, "failed to list")))
	require.Empty(t, statusCode(errors.New("read: connection reset by peer")))
}
