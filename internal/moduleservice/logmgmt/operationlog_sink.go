package servicelogmgmt

import (
	"context"

	"github.com/hydroan/gst/audit"
	"github.com/hydroan/gst/database"
	modellogmgmt "github.com/hydroan/gst/internal/modulemodel/logmgmt"
)

// RecordOperation persists one operation event as an OperationLog row. It is
// the sink registered through audit.Register: module/logmgmt registers it on
// the add path, and project-owned assembly code registers it on the copy
// path. Nothing here registers itself, so operation logging is never started
// by a package import alone.
//
// The framework calls it in the request that performed the operation, on a
// context that outlives the request's cancellation, so the row is written
// the way a service writes one. A failed insert is returned: the framework
// counts it and logs it beside the request, whose answer it never changes.
func RecordOperation(ctx context.Context, event audit.Event) error {
	return database.Database[*modellogmgmt.OperationLog](ctx).Create(&modellogmgmt.OperationLog{
		User:      event.Username,
		IP:        event.ClientIP,
		OP:        event.Operation,
		Table:     event.Table,
		Model:     event.Model,
		RecordID:  event.RecordID,
		Record:    event.Record,
		Request:   event.Request,
		Response:  event.Response,
		Method:    event.Method,
		URI:       event.RequestURI,
		UserAgent: event.UserAgent,
		TraceID:   event.TraceID,
	})
}
