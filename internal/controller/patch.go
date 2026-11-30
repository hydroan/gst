package controller

import (
	"context"
	"reflect"

	"github.com/hydroan/gst/database"
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/audit"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/logger"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/zap"
)

// patchFlow runs the patch flow on the record id names: it loads the record,
// copies the fields of req present in the request (fields) into it, clears
// the updater it was stored with, runs the patch hooks around the write,
// which names the caller the request carries as the updater, records the
// operation, and returns the patched record. id must not be empty (see
// setID); an id the model rejects, and one naming no record, both answer 404
// (see notFound).
//
// The write is the whole record loaded, not only the fields the request
// carried. Concurrent patches of one record therefore resolve as last writer
// wins: a later patch puts back the fields an earlier one changed, even when
// the two touched different fields, and both answer success. That is the
// default contract of every framework update, not a defect; a model that
// needs the stale write refused instead declares model.Version.
func (a *action[M, REQ, RSP]) patchFlow(ctx context.Context, newServiceContext serviceContextFunc, id string, req M, fields patchFieldSet) (M, error) {
	var patched M
	err := a.recordOperation(ctx, id, func(ctx context.Context, entry *audit.Entry) error {
		log := logger.Controller.WithContext(ctx, apiaction.Patch)
		svc := a.service()

		data := make([]M, 0)
		m := a.newModel()
		if !setID(m, id) {
			// An id the model rejects cannot match any row; answer 404 without
			// relying on the empty-query safety net below.
			return reportFailure(log, trace.SpanFromContext(ctx), "route id rejected by model", nil, notFound(nil), zap.String("id", id))
		}

		// Make sure the record already exists. The read is pinned to the
		// primary because what it reads is written straight back: the patch
		// merges onto this row, so a replica still catching up would have the
		// fields the request does not touch written back stale.
		if err := database.Database[M](ctx).WithReplica(false).WithLimit(1).WithQuery(m).List(&data); err != nil {
			return failDatabase(ctx, log, err)
		}
		if len(data) != 1 {
			return reportFailure(log, trace.SpanFromContext(ctx), "records matched by id is not exactly one", nil, notFound(nil), zap.Int("count", len(data)), zap.String("id", id))
		}
		// The operation log takes the record as stored, before the patch is
		// applied onto it.
		entry.SetBefore(data[0])
		newVal := reflect.ValueOf(req).Elem()
		oldVal := reflect.ValueOf(data[0]).Elem()
		applyPatch(log, a.typ, oldVal, newVal, fields)
		cur := oldVal.Addr().Interface().(M) //nolint:errcheck
		// The updater is the write's to name, the caller or, for an anonymous
		// request, none, as on an update (see clearServerFields): the one stored
		// before did not make this change. The creator stays as stored, the
		// record being answered whole.
		cur.SetUpdatedBy("")

		// 1.Perform business logic processing before partial update resource.
		if err := a.traceServiceHook(ctx, apiaction.PatchBefore, svc, newServiceContext, func(sc *gst.ServiceContext) error {
			return svc.PatchBefore(sc, cur)
		}); err != nil {
			return failService(ctx, log, err)
		}
		// 2.Partial update resource in database. The record was loaded above, so
		// ErrRecordNotFound only fires when it vanished in between; unique-key
		// collisions from the patched values render 409, naming the fields of
		// the key.
		if err := database.Database[M](ctx).Update(cur); err != nil {
			return failDatabase(ctx, log, err, duplicatedKeyFields[M](err)...)
		}
		// 3.Perform business logic processing after partial update resource.
		// The operation log takes the record as the write and the hook left
		// it, whether the hook failed or not: the patch is stored by now.
		err := a.traceServiceHook(ctx, apiaction.PatchAfter, svc, newServiceContext, func(sc *gst.ServiceContext) error {
			return svc.PatchAfter(sc, cur)
		})
		entry.SetAfter(cur)
		if err != nil {
			return failService(ctx, log, err)
		}
		patched = cur
		return nil
	})
	return patched, err
}
