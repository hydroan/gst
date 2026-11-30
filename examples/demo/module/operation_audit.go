package module

import (
	"context"

	"demo/model"

	"github.com/hydroan/gst/audit"
	"github.com/hydroan/gst/database"
)

// auditOperation writes an audit row for every operation the framework
// records: with audit.enabled on, each create, update, patch and delete its
// own handlers perform on a model, of one record or of a batch. An action a
// service serves through a payload type of its own, filing a ticket for one,
// is not recorded by the framework: its service writes its own row. This is
// the sink of the framework's operation log, and the framework calls it in
// the request that performed the operation, so the row is written the way a
// service writes one. An error it returns is counted and logged by the
// framework, and the request is answered all the same.
//
// The event names the operation and the table, create and tickets, which the
// row keeps as one action, create_tickets, and tells the rest of the row as
// well: the record, the user, the address the request came from and its
// trace.
func auditOperation(ctx context.Context, event audit.Event) error {
	return database.Database[*model.Audit](ctx).Create(&model.Audit{
		Action:   string(event.Operation) + "_" + event.Table,
		RecordID: event.RecordID,
		Actor:    event.Username,
		ClientIP: event.ClientIP,
		TraceID:  event.TraceID,
	})
}
