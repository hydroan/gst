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

// updateFlow runs the update flow, replacing the record id names with req: it
// clears the creator, the updater and the read-only fields req carries (see
// clearServerFields), runs the update hooks around the write, which names the
// caller the request carries as the updater, and records the operation. The
// write is the full row, or, for a model declaring read-only columns, every
// column but those (see writeFieldsOf): a read-only column keeps what is
// stored, whatever the request carried and whatever a hook set. Existence is
// enforced by the database layer instead of a pre-read: a missing or
// soft-deleted record surfaces as database.ErrRecordNotFound and renders 404,
// and a unique-key collision renders 409. The UpdateBefore service hook
// therefore runs before existence is known. An update the operation log records
// reads the record as stored ahead of its write, after that hook and for the
// log alone; a record that read does not find answers the same 404. After a
// successful write, and before the hook after it, the flow reads the record
// back from the primary and backfills the columns the update left alone, the
// creation audit and the read-only ones among them (see
// backfillUnwrittenColumns), keeping the rest of req intact so hook-populated
// fields survive; req is the replacement answered. The id req carries is
// replaced by id, which must not be empty (see setID): SetID keeps an id
// already set, so the one the body carries is cleared first, or the replacement
// would land on the record it names; an id the model rejects answers 404 (see
// notFound) without touching the database.
func (a *action[M, REQ, RSP]) updateFlow(ctx context.Context, newServiceContext serviceContextFunc, id string, req M) error {
	return a.recordOperation(ctx, id, func(ctx context.Context, entry *audit.Entry) error {
		log := logger.Controller.WithContext(ctx, apiaction.Update)
		svc := a.service()

		m := a.newModel()
		if !setID(m, id) {
			// An id the model rejects cannot match any row; answer 404 without
			// touching the database.
			return reportFailure(log, trace.SpanFromContext(ctx), "route id rejected by model", nil, notFound(nil), zap.String("id", id))
		}
		req.ClearID()
		req.SetID(id)
		a.clearServerFields(req)

		// 1.Perform business logic processing before update resource.
		if err := a.traceServiceHook(ctx, apiaction.UpdateBefore, svc, newServiceContext, func(sc *gst.ServiceContext) error {
			return svc.UpdateBefore(sc, req)
		}); err != nil {
			return failService(ctx, log, err)
		}
		// The record as stored, for the operation log: read before the write,
		// since afterwards there is nothing of it to read; only for an update
		// the log records, so that any other update reads nothing ahead of its
		// write; and from the primary the update runs on, since a replica may
		// not have caught up on the record.
		if entry != nil {
			stored := a.newModel()
			if err := database.Database[M](ctx).WithReplica(false).Get(stored, id); err != nil {
				// The read has answered existence: a record that is gone is
				// the 404 the update below would answer.
				if errors.Is(err, database.ErrRecordNotFound) {
					return failDatabase(ctx, log, err)
				}
				log.Errorz("database operation failed", zap.Error(err))
				tracing.RecordError(trace.SpanFromContext(ctx), err)
			} else {
				entry.SetBefore(stored)
			}
		}
		// 2.Update resource in database. The database layer answers existence:
		// ErrRecordNotFound renders 404, ErrDuplicatedKey renders 409, naming the
		// fields of the key. WithSelect given no column narrows nothing: the
		// write is the full row.
		if err := database.Database[M](ctx).WithSelect(a.writable...).Update(req); err != nil {
			return failDatabase(ctx, log, err, duplicatedKeyFields[M](err)...)
		}
		// The columns the update left alone hold whatever the client sent or a
		// hook set; they are read back as stored, from the primary, before the
		// hook after the write sees them (see backfillUnwrittenColumns). On a
		// reload failure keep req as is: the update itself already committed.
		reloaded := a.newModel()
		if reloadErr := database.Database[M](ctx).WithReplica(false).Get(reloaded, id); reloadErr != nil {
			log.Warnz("reload the columns the update leaves alone failed", zap.Error(reloadErr))
		} else {
			backfillUnwrittenColumns(a.unwritten, reflect.ValueOf(req).Elem(), reflect.ValueOf(reloaded).Elem())
		}
		// 3.Perform business logic processing after update resource. The
		// operation log takes the record as the write and the hook left it,
		// whether the hook failed or not: the update is stored by now.
		err := a.traceServiceHook(ctx, apiaction.UpdateAfter, svc, newServiceContext, func(sc *gst.ServiceContext) error {
			return svc.UpdateAfter(sc, req)
		})
		entry.SetAfter(req)
		if err != nil {
			return failService(ctx, log, err)
		}
		return nil
	})
}

// backfillUnwrittenColumns copies onto dst, from stored, the columns an
// update leaves alone, unwritten naming them by index path (see
// writeFieldsOf): those gorm writes on insert only or never, the creation
// audit among them, and the ones the model declares read-only. dst holds
// what the request carried or a hook set for them, which the database did
// not take, and an update answers what is stored. The columns an update
// writes keep dst's values, so what a hook set on them stands, and so do the
// fields no column stores.
func backfillUnwrittenColumns(unwritten [][]int, dst, stored reflect.Value) {
	for _, index := range unwritten {
		value, err := stored.FieldByIndexErr(index)
		if err != nil {
			continue
		}
		if target := fieldByIndexAllocating(dst, index); target.IsValid() && target.CanSet() {
			target.Set(value)
		}
	}
}
