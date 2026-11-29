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
func auditOperation(ctx context.Context, event audit.Event) error {
	row := &model.Audit{Action: string(event.Operation) + "_" + event.Table, Actor: event.Username}
	return database.Database[*model.Audit](ctx).Create(row)
}
