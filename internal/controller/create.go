package controller

import (
	"context"

	"github.com/hydroan/gst/database"
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/audit"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/logger"
)

// createFlow runs the create flow on req: it clears the creator, the updater
// and the read-only fields req carries (see clearServerFields), runs the
// create hooks around the write, which names the caller the request carries
// as creator and updater, and records the operation. The created model is
// req itself, filled by the write.
func (a *action[M, REQ, RSP]) createFlow(ctx context.Context, newServiceContext serviceContextFunc, req M) error {
	return a.recordOperation(ctx, "", func(ctx context.Context, entry *audit.Entry) error {
		log := logger.Controller.WithContext(ctx, apiaction.Create)
		svc := a.service()
		a.clearServerFields(req)

		// 1.Perform business logic processing before create resource.
		if err := a.traceServiceHook(ctx, apiaction.CreateBefore, svc, newServiceContext, func(sc *gst.ServiceContext) error {
			return svc.CreateBefore(sc, req)
		}); err != nil {
			return failService(ctx, log, err)
		}
		// 2.Create resource in database. Create is a pure INSERT: a collision on
		// the primary key, a soft-deleted row's included, or on a unique key
		// surfaces as ErrDuplicatedKey and renders 409, naming the fields of the
		// key.
		if err := database.Database[M](ctx).Create(req); err != nil {
			return failDatabase(ctx, log, err, duplicatedKeyFields[M](err)...)
		}
		entry.SetRecord(req)
		// 3.Perform business logic processing after create resource. The
		// operation log takes the record as the write and the hook left it,
		// whether the hook failed or not: the record is stored by now.
		err := a.traceServiceHook(ctx, apiaction.CreateAfter, svc, newServiceContext, func(sc *gst.ServiceContext) error {
			return svc.CreateAfter(sc, req)
		})
		entry.SetAfter(req)
		if err != nil {
			return failService(ctx, log, err)
		}
		return nil
	})
}
