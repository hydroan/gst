package controller

import (
	"context"
	"reflect"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/database"
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/audit"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/logger"
	"github.com/hydroan/gst/internal/tracing"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
)

// updateManyFlow runs the batch update flow on the items of req: it refuses a
// batch carrying no item (see missingItemsMsg), a batch naming one record twice
// (see repeatedID) and an item naming no record (see itemWithoutID) with 400,
// clears the creator, the updater and the read-only fields every item carries
// (see clearServerFields), runs the batch update hooks around the write, which
// names the caller the request carries as the updater and, like an update of
// one record, leaves the read-only columns as stored (see updateFlow), reads
// the records as stored first, in one statement, when the operation log records
// batch updates, and records the operation. The items are req's own, as the
// write and the hooks left them, with the columns an update leaves alone, the
// creation audit and the read-only ones among them, as stored (see
// backfillUnwrittenColumns).
func (a *action[M, REQ, RSP]) updateManyFlow(ctx context.Context, newServiceContext serviceContextFunc, req *batch[M]) error {
	return a.recordOperation(ctx, "", func(ctx context.Context, entry *audit.Entry) error {
		log := logger.Controller.WithContext(ctx, apiaction.UpdateMany)
		svc := a.service()

		if len(req.Items) == 0 {
			return failWith(ctx, log, "batch update without items", nil, badRequest(missingItemsMsg))
		}
		if err := req.repeatedID(); err != nil {
			return failWith(ctx, log, "batch update naming a record twice", err, invalidArgument(err))
		}
		// An item without an id names no record: a defective request, refused
		// before anything is written with the sentence a batch patch refuses it
		// with (see itemWithoutID); the write would refuse it as well (see
		// database.ErrIDRequired), without naming the item.
		for i, m := range req.Items {
			if len(m.GetID()) == 0 {
				err := errors.Wrapf(database.ErrIDRequired, "update many %s item %d", a.name, i)
				return failWith(ctx, log, "batch update item without its id", err, itemWithoutID(i))
			}
		}
		a.clearServerFields(req.Items...)
		// 1.Perform business logic processing before batch update resource.
		if err := a.traceServiceHook(ctx, apiaction.UpdateManyBefore, svc, newServiceContext, func(sc *gst.ServiceContext) error {
			return svc.UpdateManyBefore(sc, req.Items...)
		}); err != nil {
			return failService(ctx, log, err)
		}
		// The records as stored, for the operation log: read before the write,
		// since afterwards there is nothing of them to read; in one statement
		// for the batch; only for a batch update the log records, so that any
		// other reads nothing ahead of its write; and from the primary the
		// update runs on, since a replica may not have caught up on the
		// records. A record the read does not find is the write's to refuse.
		if entry != nil {
			stored, err := a.recordsByID(database.Database[M](ctx).WithReplica(false), req.itemIDs())
			if err != nil {
				log.Errorz("database operation failed", zap.Error(err))
				tracing.RecordError(trace.SpanFromContext(ctx), err)
			} else {
				before := make([]M, 0, len(req.Items))
				for _, m := range req.Items {
					if record, ok := stored[m.GetID()]; ok {
						before = append(before, record)
					}
				}
				entry.SetBefore(before)
			}
		}
		// 2.Batch update resource in database. Pure UPDATE with one transaction
		// around the batch: an item without a live row renders 404 and rolls the
		// batch back, so the batch endpoint can never insert rows. WithSelect
		// given no column narrows nothing: the write is the full row.
		if err := database.Database[M](ctx).WithSelect(a.writable...).Update(req.Items...); err != nil {
			return failDatabase(ctx, log, err)
		}
		// The columns the update left alone hold whatever the client sent or a
		// hook set; they are read back as stored, in one statement from the
		// primary, before the hook after the write sees them (see
		// backfillUnwrittenColumns). On a reload failure the items stay as they
		// are: the update itself already committed.
		if stored, reloadErr := a.recordsByID(database.Database[M](ctx).WithReplica(false), req.itemIDs()); reloadErr != nil {
			log.Warnz("reload the columns the update leaves alone failed", zap.Error(reloadErr))
		} else {
			for _, m := range req.Items {
				if record, ok := stored[m.GetID()]; ok {
					backfillUnwrittenColumns(a.unwritten, reflect.ValueOf(m).Elem(), reflect.ValueOf(record).Elem())
				}
			}
		}
		// 3.Perform business logic processing after batch update resource. The
		// operation log takes the items as the write and the hook left them,
		// whether the hook failed or not: the batch is stored by now.
		err := a.traceServiceHook(ctx, apiaction.UpdateManyAfter, svc, newServiceContext, func(sc *gst.ServiceContext) error {
			return svc.UpdateManyAfter(sc, req.Items...)
		})
		// Asked first: handing a slice over boxes it, which a batch the log does
		// not record does not pay for.
		if entry != nil {
			entry.SetAfter(req.Items)
		}
		if err != nil {
			return failService(ctx, log, err)
		}
		return nil
	})
}
