package controller

import (
	"context"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/database"
	"github.com/hydroan/gst/filetype"
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/audit"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/logger"
	"github.com/hydroan/gst/internal/model"
	"github.com/hydroan/gst/internal/requestctx"
	"github.com/hydroan/gst/internal/response"
	"github.com/hydroan/gst/internal/urlquery"
)

// Export format identifiers accepted via the gst.QueryFormat parameter.
const (
	exportFormatXLSX = "xlsx"
	exportFormatCSV  = "csv"
)

// Download file names and MIME types for each export format.
const (
	exportFileXLSX = "exported.xlsx"
	exportFileCSV  = "exported.csv"

	exportMIMEXLSX = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	exportMIMECSV  = "text/csv; charset=utf-8"
)

// resolveExportFormat decides the export format from the query parameter,
// honoring an explicit valid value and otherwise sniffing the produced bytes
// so the response never relies solely on the client-supplied format. Bytes
// detected as an xlsx workbook resolve to xlsx; anything else resolves to
// csv.
func resolveExportFormat(queryFormat string, data []byte) string {
	switch queryFormat {
	case exportFormatXLSX, exportFormatCSV:
		return queryFormat
	}
	if ft, _ := filetype.DetectBytes(data); ft == filetype.FiletypeXLSX {
		return exportFormatXLSX
	}
	return exportFormatCSV
}

// exportAttachment returns the download file name and MIME type for the given
// export format, defaulting to xlsx for empty or unknown formats.
func exportAttachment(format string) (filename, contentType string) {
	switch format {
	case exportFormatCSV:
		return exportFileCSV, exportMIMECSV
	default:
		return exportFileXLSX, exportMIMEXLSX
	}
}

// ExportHandler returns a Gin handler that exports resources.
//
// The handler decodes query parameters into M, applies service filters, runs
// list hooks, queries the configured database handler with export-oriented
// limit and query options, delegates byte generation to the phase service's
// Export method, and writes the result as an attachment.
//
// The export is recorded in the operation log however it ends, from its
// first hook on (see recordOperation): that it happened and how it ended,
// with none of the rows exported. A query the parsers refuse ran no
// operation and leaves no event.
func ExportHandler[M gst.Model, REQ gst.Request, RSP gst.Response](cfg ...*gst.ControllerConfig[M]) gin.HandlerFunc {
	a := newAction[M, REQ, RSP](routeFromConfig(cfg...), apiaction.Export)
	return func(c *gin.Context) {
		// The span context lives on in the request context the span start
		// rebinds, which requestContext reads for the operation.
		_, span, ok := a.beginRequest(c)
		defer span.End()
		if !ok {
			return
		}

		log := logger.Controller.WithContext(c.Request.Context(), apiaction.Export)

		// An export lists every record the query matches, capped by its own
		// _limit alone, so the paging and cursor parameters a List of the
		// model takes are read by nothing here, a virtual resource's service
		// included, and are refused rather than ignored.
		query := requestctx.GinQuery(c)
		paging := matchQueryKeys(query, listPagingQueryKeys)
		paging = append(paging, matchQueryKeys(query, listCursorQueryKeys)...)
		if len(paging) > 0 {
			err := urlquery.UnsupportedParameterError(paging)
			response.Error(c, reportFailure(log, span, "parse query parameter failed", err, invalidArgument(err)))
			return
		}

		m := a.newModel()
		svc := a.service()

		// A virtual resource has no table behind it, so the controller-side
		// listing below would query a table that does not exist. Its service
		// owns the whole request — mirroring how a List action with a custom
		// result takes over — so the exporter receives no rows and parses the
		// query parameters itself.
		virtual := model.IsVirtual(m)
		var (
			limit   int
			filters []gst.Filter
			present map[string]struct{}
			orders  []gst.Order
			expands []string
		)
		if !virtual {
			// gst.QueryLimit caps the records exported, none or a value of
			// zero or less exporting every record. A value that is no integer
			// is refused rather than read as no cap.
			if raw := c.Query(gst.QueryLimit); raw != "" {
				var err error
				if limit, err = strconv.Atoi(raw); err != nil {
					err = urlquery.NotNumericError(gst.QueryLimit, raw)
					response.Error(c, reportFailure(log, span, "parse query parameter failed", err, invalidArgument(err)))
					return
				}
			}
			// The parsers below read the request's query without the export's
			// own gst.QueryFormat, resolved after the export bytes exist, and
			// gst.QueryLimit, read above: they refuse both from any other
			// action. A virtual resource's service parsing on its own gets them
			// taken off the same way (see service.Base.QueryModel).
			query = urlquery.WithoutExportKeys(query)

			var err error
			// A query that cannot decode is a client error, same as on the List
			// path: rejecting it keeps the export from running with a silently
			// dropped condition set.
			if err = urlquery.Decode(query, m); err != nil {
				response.Error(c, reportFailure(log, span, "parse query parameter failed", err, invalidArgument(err)))
				return
			}
			if filters, err = urlquery.Filters(query, m); err != nil {
				response.Error(c, reportFailure(log, span, "parse query parameter failed", err, invalidArgument(err)))
				return
			}
			present = urlquery.PresentFields(query)

			if orders, err = urlquery.Orders(query, m); err != nil {
				response.Error(c, reportFailure(log, span, "parse query parameter failed", err, invalidArgument(err)))
				return
			}

			if expands, err = parseExpandQuery(query, m); err != nil {
				response.Error(c, reportFailure(log, span, "parse query parameter failed", err, invalidArgument(err)))
				return
			}
		}

		var exported []byte
		failure := a.recordOperation(requestContext(c), "", func(ctx context.Context, _ *audit.Entry) error {
			data := make([]M, 0)
			if !virtual {
				svcCtx := gst.NewServiceContext(c, ctx, apiaction.Export)
				// The list hooks of an export run on contexts of the Export
				// phase, the phase of the action they serve.
				exportServiceContext := func(ctx context.Context, _ apiaction.Phase) *gst.ServiceContext {
					return gst.NewServiceContext(c, ctx, apiaction.Export)
				}
				// 1.Perform business logic processing before list resources.
				if err := a.traceServiceHook(ctx, apiaction.ListBefore, svc, exportServiceContext, func(sc *gst.ServiceContext) error {
					return svc.ListBefore(sc, &data)
				}); err != nil {
					return failService(ctx, log, err)
				}
				// 2.Let the service rewrite the query condition and options;
				// the typical use is row-level data scoping, sharing the exact
				// List semantics so an export can never see rows the list
				// hides.
				queryOpts := gst.QueryOptions{
					AllowEmpty:    true,
					PresentFields: present,
					Filters:       filters,
				}
				var err error
				if m, queryOpts, err = svc.Filter(svcCtx, m, queryOpts); err != nil {
					return failService(ctx, log, err)
				}
				// 3.List resources from database. An export is bounded by the
				// limit alone and never paginated.
				if err = database.Database[M](ctx).
					WithLimit(limit).
					WithQuery(m, queryOpts).
					WithExpand(expands, orders...).
					WithOrder(orders...).
					List(&data); err != nil {
					return failDatabase(ctx, log, err)
				}
				// 4.Perform business logic processing after list resources.
				if err = a.traceServiceHook(ctx, apiaction.ListAfter, svc, exportServiceContext, func(sc *gst.ServiceContext) error {
					return svc.ListAfter(sc, &data)
				}); err != nil {
					return failService(ctx, log, err)
				}
			}
			// 5.Export
			var err error
			exported, err = traceServiceCall(ctx, a.serviceSpan(apiaction.Export), a.name, func(spanCtx context.Context) ([]byte, error) {
				return svc.Export(gst.NewServiceContext(c, spanCtx, apiaction.Export), data...)
			})
			if err != nil {
				return failService(ctx, log, err)
			}
			return nil
		})
		if failure != nil {
			response.Error(c, failure)
			return
		}
		format := resolveExportFormat(c.Query(gst.QueryFormat), exported)
		filename, contentType := exportAttachment(format)
		response.Attachment(c, exported, filename, contentType)
	}
}
