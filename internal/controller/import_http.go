package controller

import (
	"bytes"
	"context"
	"io"

	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/database"
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/audit"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/logger"
	"github.com/hydroan/gst/internal/response"
)

// maxImportSize is the largest upload an import accepts, 5 MiB.
const maxImportSize = 5 * 1024 * 1024

// ImportHandler returns a Gin handler that imports resources from an
// uploaded file.
//
// The handler reads the multipart form file named "file", rejects files larger
// than maxImportSize, passes the file content to the phase service's Import
// method, and fills creator/updater fields on the returned models. Rows are
// then written by explicit intent instead of an upsert: a row carrying an ID
// replaces that existing record (missing IDs fail with 404), and a row without
// an ID is created (unique-key collisions fail with 409). Both writes share
// one transaction, so an import is all-or-nothing.
//
// The import is recorded in the operation log however it ends, from the
// service's Import on (see recordOperation): that it happened and how it
// ended, with none of the rows, which are the upload of the client.
func ImportHandler[M gst.Model, REQ gst.Request, RSP gst.Response](cfg ...*gst.ControllerConfig[M]) gin.HandlerFunc {
	a := newAction[M, REQ, RSP](routeFromConfig(cfg...), apiaction.Import)
	return func(c *gin.Context) {
		// The span context lives on in the request context the span start
		// rebinds, which requestContext reads for the operation.
		_, span, ok := a.beginRequest(c)
		defer span.End()
		if !ok {
			return
		}

		log := logger.Controller.WithContext(c.Request.Context(), apiaction.Import)
		// NOTE: the form field name is "file", it must be agreed on with the
		// frontend.
		file, err := c.FormFile("file")
		if err != nil {
			response.Error(c, reportFailure(log, span, "read upload file failed", err, badRequest(missingUploadFileMsg)))
			return
		}
		// check file size.
		if file.Size > int64(maxImportSize) {
			response.Error(c, reportFailure(log, span, tooLargeFileMsg, nil, badRequest(tooLargeFileMsg)))
			return
		}
		fd, err := file.Open()
		if err != nil {
			response.Error(c, reportFailure(log, span, "read upload file failed", err, err))
			return
		}
		defer fd.Close()

		buf := new(bytes.Buffer)
		if _, err = io.Copy(buf, fd); err != nil {
			response.Error(c, reportFailure(log, span, "read upload file failed", err, err))
			return
		}
		failure := a.recordOperation(requestContext(c), "", func(ctx context.Context, _ *audit.Entry) error {
			ml, err := traceServiceCall(ctx, a.serviceSpan(apiaction.Import), a.name, func(spanCtx context.Context) ([]M, error) {
				return a.service().
					Import(gst.NewServiceContext(c, spanCtx, apiaction.Import), buf)
			})
			if err != nil {
				return failService(ctx, log, err)
			}

			// The service's Import only parses the file into models; the
			// controller owns persistence and splits the rows by intent: an ID
			// marks a replacement of that record, no ID marks a creation. The
			// rows are the service's own work, unlike a body the client sends
			// (see clearServerFields), so their creator, updater and read-only
			// fields stay as its Import set them; the write still names the
			// caller the request carries, when it carries one.
			toCreate := make([]M, 0, len(ml))
			toUpdate := make([]M, 0, len(ml))
			for i := range ml {
				if len(ml[i].GetID()) > 0 {
					toUpdate = append(toUpdate, ml[i])
				} else {
					toCreate = append(toCreate, ml[i])
				}
			}
			// One transaction for the whole import: a duplicate on the create
			// side or a missing ID on the update side rolls everything back.
			//
			// TODO: the controller opens this transaction, and with it decides
			// how an import persists: rows with an id replace their records,
			// the rest are created, and all of it rolls back together. Decide
			// whether the service's Import should persist the rows and make
			// that choice.
			if err := database.Transaction(ctx, func(txCtx context.Context) error {
				if err := database.Database[M](txCtx).Create(toCreate...); err != nil {
					return err
				}
				return database.Database[M](txCtx).Update(toUpdate...)
			}); err != nil {
				return failDatabase(ctx, log, err)
			}
			return nil
		})
		if failure != nil {
			response.Error(c, failure)
			return
		}
		response.JSON(c)
	}
}
