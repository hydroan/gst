package controller

import (
	"context"
	"net/http"
	"reflect"
	"slices"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/audit"
	"github.com/hydroan/gst/internal/dbruntime"
	"github.com/hydroan/gst/internal/execctx"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/i18n"
	"github.com/hydroan/gst/internal/logger"
	"github.com/hydroan/gst/internal/model"
	"github.com/hydroan/gst/internal/modelschema"
	"github.com/hydroan/gst/internal/requestctx"
	"github.com/hydroan/gst/internal/tenant"
	"go.uber.org/zap"
)

// This file holds what the flows of the standard actions share, and the
// recording of an operation every action shares with them. A flow is the half
// of a handler that does not depend on the transport the request arrived on:
// the service hooks, the database access and the operation log, in the order
// the action defines. It runs on a context carrying the request metadata (see
// requestctx) and the controller span, and builds the service contexts of its
// hooks through a function the transport supplies, which is all a transport
// contributes to it. The HTTP handlers of this package bind the request, run
// the flow and write its answer; the gRPC calls do the same with the request
// message (see call_grpc.go). A flow's failure is the error of errors.go, which
// the transport renders, and a flow records its operation in the operation log
// however it ends (see recordOperation), as does every action a service serves
// with no flow of the framework's.

// serviceContextFunc builds the service context of one hook or service call
// from the context of that call and its phase. Only the transport knows what
// else the service context should carry — the HTTP handler's gin context,
// nothing at all for a transport without one — so the transport supplies it.
type serviceContextFunc func(ctx context.Context, phase apiaction.Phase) *gst.ServiceContext

// writeFieldsOf reads off typ, the struct type of M, what the framework's
// own write flows go by: readOnly, the index paths of the fields M declares
// read-only (see patchFieldsOf); unwritten, the index paths of the columns
// an update leaves alone, those gorm writes on insert only or never (see
// modelschema.Column.Updatable) and the read-only ones, every column of a
// read-only field stored in several, a struct gorm embeds; and writable, the
// columns an update writes of a model declaring a read-only column, every
// column of the model's own but the unwritten ones. The columns of the
// framework's base are none of the model's own: the write names them itself,
// whatever columns it is narrowed to (see database.WithSelect). writable is
// nil for a model declaring no read-only column, whose update writes the
// full row, and empty for one declaring every column of its own read-only.
//
// For a model embedding model.Base beside Name, Stage `binding:"readonly"`
// and Tally, a struct of Seen and Passed tagged `gorm:"embedded"
// binding:"readonly"`, readOnly is the paths of Stage and Tally, unwritten
// the paths of the columns created_at, created_by, stage, seen and passed,
// and writable the column name.
func writeFieldsOf[M gst.Model](typ reflect.Type) (readOnly, unwritten [][]int, writable []gst.AnyColumnRef) {
	readOnly = patchFieldsOf(typ).readOnly
	columns, err := modelschema.Columns(typ)
	if err != nil {
		return readOnly, nil, nil
	}
	ofFrameworkBase := func(index []int) bool {
		holder := typ
		for _, i := range index[:len(index)-1] {
			step := holder.Field(i)
			holder = step.Type
			for holder.Kind() == reflect.Pointer {
				holder = holder.Elem()
			}
			if step.Anonymous && model.IsFrameworkBase(holder) {
				return true
			}
		}
		return false
	}
	narrowed := false
	own := make([]gst.AnyColumnRef, 0, len(columns))
	for _, col := range columns {
		// The path of a read-only field is the one its column is read by,
		// or, stored in several columns, the one each of them begins with.
		declared := slices.ContainsFunc(readOnly, func(index []int) bool {
			return len(index) <= len(col.Index) && slices.Equal(index, col.Index[:len(index)])
		})
		narrowed = narrowed || declared
		switch {
		case declared || !col.Updatable:
			unwritten = append(unwritten, col.Index)
		case !ofFrameworkBase(col.Index):
			own = append(own, gst.NewColumn[M, any](col.DBName))
		}
	}
	if narrowed {
		writable = own
	}
	return readOnly, unwritten, writable
}

// clearServerFields clears what a client sent in the fields of records the
// server writes alone: the creator and updater, and the fields the model
// declares read-only (see modelschema.IsReadOnly). Who created or updated a
// record is the write's to name, the caller the context carries as both (see
// database.Create), and with no caller, an anonymous request's, what a hook
// set, never what the client sent. The create and update flows call it
// first, before any hook runs, so a hook reads none of what the client sent
// there, and may set the fields on purpose: a create stores what it set in
// a read-only field, where an update writes no read-only column at all (see
// updateFlow).
func (a *action[M, REQ, RSP]) clearServerFields(records ...M) {
	for _, record := range records {
		record.SetCreatedBy("")
		record.SetUpdatedBy("")
		if len(a.readOnly) == 0 {
			continue
		}
		value := reflect.ValueOf(record).Elem()
		for _, index := range a.readOnly {
			// A field promoted through a nil embedded pointer holds nothing
			// to clear.
			if field, err := value.FieldByIndexErr(index); err == nil {
				field.SetZero()
			}
		}
	}
}

// errOperationPanicked stands for the failure of an operation that panicked,
// where the operation log reads the outcome of an operation from: no service
// error, so the server's own failure.
var errOperationPanicked = errors.New("the operation panicked")

// recordOperation runs run, the operation of a for one request — the body of
// a flow, or the service an action of its own types, an import, an export or
// a stream is served by — and records it in the operation log however it
// ends: with what the error run returned answers, 200 for none, and, when run
// panicked, with the server's own failure, the panic going on untouched. id
// is the record the request names, empty when it names none.
//
// run is handed the context to run on and the entry of the operation (see
// audit.Entry). The context carries the entry, so the hooks and the service
// running on it tell the log of the operation through audit.SetRecord and
// its kind, the way run tells the entry it is handed. An action the log does
// not record runs on ctx itself with no entry, a nil one every method of
// which does nothing: it then costs the caller this call and nothing else,
// no serialization, and no read only the log needs, which a caller makes for
// an entry it was handed alone.
//
// The entry carries when the operation began and how long it ran, who acted
// and whether across tenants, from where, on which request and in which
// trace, read from the request ctx carries. Its outcome is the status and
// the message both transports answer the error with (see response.Error and
// grpcserver.StatusError): those of the service error it carries, and the
// server's own failure for any other error. An entry the log fails to store
// is logged beside the request, whose answer it does not change.
func (a *action[M, REQ, RSP]) recordOperation(ctx context.Context, id string, run func(ctx context.Context, entry *audit.Entry) error) error {
	if !auditLog.Enabled(a.phase) {
		return run(ctx, nil)
	}
	meta := requestctx.FromContext(ctx)
	_, inOneTenant := tenant.FromContext(ctx)
	operationCtx := audit.NewContext(ctx, audit.Event{
		Time:      dbruntime.UTCMillisecond(time.Now()),
		Operation: a.phase,
		Route:     meta.Route(),
		// Every model declares its table name explicitly, and a model with
		// no table declares none.
		Table:       a.newModel().TableName(),
		RecordID:    id,
		UserID:      meta.UserID(),
		Username:    meta.Username(),
		TenantID:    meta.TenantID(),
		CrossTenant: !inOneTenant,
		ClientIP:    meta.ClientIP(),
		Method:      meta.Method(),
		RequestURI:  meta.RequestURI(),
		UserAgent:   meta.UserAgent(),
		TraceID:     execctx.FromContext(ctx).TraceID,
	})
	entry := audit.FromContext(operationCtx)
	record := func(failure error) {
		status, message := http.StatusOK, ""
		if failure != nil {
			// A failure carrying no service error leaves serviceErr nil,
			// which answers as the server's own failure.
			var serviceErr *gst.Error
			errors.As(failure, &serviceErr)
			status, message = serviceErr.Status(), i18n.Translate(serviceErr.Msg())
		}
		if err := auditLog.RecordOperation(operationCtx, entry, status, message); err != nil {
			logger.Controller.WithContext(operationCtx, a.phase).Warnz("record operation log failed", zap.Error(err))
		}
	}
	finished := false
	defer func() {
		if !finished {
			record(errOperationPanicked)
		}
	}()
	err := run(operationCtx, entry)
	finished = true
	record(err)
	return err
}

// setID copies the id the request names a record by — the route parameter
// over HTTP, the id field of the message over gRPC — into the model and
// reports whether the model accepted it. UUID-keyed models (Base) accept any
// non-empty string, so the check never changes their behavior. Integer-keyed
// models (AutoBase) leave the id unset when the raw value does not parse
// into their key type; handlers must answer such requests with "not found"
// before any database access, because an unset id would silently drop the
// intended row filter and passing the raw value to SQL would rely on the
// database's implicit string-to-integer coercion (MySQL matches id=7 for
// '7abc').
//
// The caller must pass a non-empty id: UUID-keyed models generate a fresh id
// when given an empty value.
func setID(m gst.Model, id string) bool {
	m.SetID(id)
	return len(m.GetID()) > 0
}
