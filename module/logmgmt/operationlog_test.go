package logmgmt_test

import (
	"net/http"
	"testing"
	"uuid"

	"github.com/hydroan/gst/database"
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/audit"
	servicelogmgmt "github.com/hydroan/gst/internal/moduleservice/logmgmt"
	"github.com/hydroan/gst/module/logmgmt"
	"github.com/stretchr/testify/require"
)

// TestRecordOperation pins the sink the module registers for the operation
// log: every field of an event the framework hands it lands in its own
// column of one row.
func TestRecordOperation(t *testing.T) {
	event := audit.Event{
		Operation:  apiaction.PatchMany,
		Model:      "Sample",
		Table:      "samples",
		RecordID:   uuid.NewV7().String(),
		Record:     `{"name":"record"}`,
		Request:    `{"name":"request"}`,
		Response:   `{"name":"response"}`,
		Username:   "operator",
		ClientIP:   "192.0.2.7",
		Method:     http.MethodPatch,
		RequestURI: "/api/samples/batch",
		UserAgent:  "sample-agent/1.0",
		TraceID:    "4bf92f3577b34da6a3ce929d0e0e4736",
	}

	require.NoError(t, servicelogmgmt.RecordOperation(t.Context(), event))

	rows := make([]*logmgmt.OperationLog, 0, 1)
	require.NoError(t, database.Database[*logmgmt.OperationLog](t.Context()).
		WithQuery(&logmgmt.OperationLog{RecordID: event.RecordID}).List(&rows))
	require.Len(t, rows, 1)
	require.Equal(t, logmgmt.OperationLog{
		User:      "operator",
		IP:        "192.0.2.7",
		OP:        apiaction.PatchMany,
		Table:     "samples",
		Model:     "Sample",
		RecordID:  event.RecordID,
		Record:    `{"name":"record"}`,
		Request:   `{"name":"request"}`,
		Response:  `{"name":"response"}`,
		Method:    http.MethodPatch,
		URI:       "/api/samples/batch",
		UserAgent: "sample-agent/1.0",
		TraceID:   "4bf92f3577b34da6a3ce929d0e0e4736",
		Base:      rows[0].Base,
	}, *rows[0])
}
