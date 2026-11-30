package module

import (
	"context"

	"demo/model"

	"github.com/hydroan/gst/audit"
	"github.com/hydroan/gst/database"
	"github.com/hydroan/gst/datatypes"
)

// auditOperation writes an audit row for every operation the framework
// records: with audit.enabled on, each action a request has run, whichever
// serves it — the framework's own create, update, patch and delete of a
// model, a service through types of its own, an import, an export, a stream —
// whether it succeeded or failed. The actions audit.exclude_operations names
// are left out, by default the reads of records and the server-sent events.
// This is the sink of the framework's operation log, and the framework calls
// it in the request that ran the operation, so the row is written the way a
// service writes one. An error it returns is counted and logged by the
// framework, and the request is answered all the same.
//
// The event names the action, which the row keeps, and tells the rest of the
// row as well: the route, the record, how the operation ended, the record as
// stored before it and as it left it, or that the two were left out for their
// size, what the service told of it beside, the user, the address the request
// came from and its trace. The framework's own operations on a model tell the
// record and its documents themselves; of an action with types of its own the
// event holds what its service told (see the services of ticket and of
// preference). The event tells more than the row keeps: the table, when the
// operation began and how long it ran, the user's id and tenant, whether the
// request acted across tenants, and the method, the URI and the user agent of
// the request.
func auditOperation(ctx context.Context, event audit.Event) error {
	return database.Database[*model.Audit](ctx).Create(&model.Audit{
		Action:      string(event.Operation),
		Route:       event.Route,
		RecordID:    event.RecordID,
		Status:      event.Status,
		Message:     event.Message,
		Before:      string(event.Before),
		After:       string(event.After),
		Truncated:   event.Truncated,
		Annotations: datatypes.NewJSON(event.Annotations),
		Actor:       event.Username,
		ClientIP:    event.ClientIP,
		TraceID:     event.TraceID,
	})
}
