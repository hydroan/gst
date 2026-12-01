package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/audit"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/requestctx"
	"github.com/hydroan/gst/internal/service"
	"github.com/hydroan/gst/internal/transport/streamctx"
	"github.com/hydroan/gst/internal/websocket"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// These tests pin the operation log of the actions no flow of the framework
// serves: an action of request and response types of its own, an import, an
// export and a stream each leave one event once they ended, however they
// ended, carrying what their service told the log.

// toldReq and toldRsp are the payload and the result of the actions of
// toldService.
type (
	toldReq struct {
		Name string `json:"name"`
	}
	toldRsp struct {
		Name string `json:"name"`
	}
)

// The routes toldService serves an action on.
const (
	toldRoute       = "told-flow-samples"
	toldItemRoute   = "told-flow-samples/:id"
	toldImportRoute = "told-flow-samples/import"
	toldExportRoute = "told-flow-samples/export"
	toldEventsRoute = "told-flow-samples/events"
	toldWatchRoute  = "told-flow-samples/watch"
	toldUploadRoute = "told-flow-samples/upload"
	toldChatRoute   = "told-flow-samples/chat"
)

// toldService serves the actions on the told routes with types of its own:
// each runs serve, what a test sets, on its service context first, so a test
// tells the operation log of the operation from where a service would, and
// has the action fail or panic. told is its one instance, registered once for
// the process, so a test clears what it set. Its Stream sends one response.
type toldService struct {
	service.Base[*flowSample, *toldReq, *toldRsp]
	serve func(ctx *gst.ServiceContext) error
}

func (s *toldService) run(ctx *gst.ServiceContext) error {
	if s.serve == nil {
		return nil
	}
	return s.serve(ctx)
}

func (s *toldService) Create(ctx *gst.ServiceContext, req *toldReq) (*toldRsp, error) {
	if err := s.run(ctx); err != nil {
		return nil, err
	}
	return &toldRsp{Name: req.Name}, nil
}

func (s *toldService) Update(ctx *gst.ServiceContext, req *toldReq) (*toldRsp, error) {
	return s.Create(ctx, req)
}

func (s *toldService) Import(ctx *gst.ServiceContext, file io.Reader) ([]*flowSample, error) {
	if err := s.run(ctx); err != nil {
		return nil, err
	}
	name, err := io.ReadAll(file)
	if err != nil {
		return nil, err
	}
	return []*flowSample{{Name: string(name)}}, nil
}

func (s *toldService) Export(ctx *gst.ServiceContext, _ ...*flowSample) ([]byte, error) {
	if err := s.run(ctx); err != nil {
		return nil, err
	}
	return []byte("name\n"), nil
}

func (s *toldService) SSE(ctx *gst.ServiceContext) error { return s.run(ctx) }

func (s *toldService) Stream(ctx *gst.ServiceContext, _ *toldReq, stream *gst.ServerStream[*toldRsp]) error {
	if err := s.run(ctx); err != nil {
		return err
	}
	return stream.Send(&toldRsp{Name: "sent"})
}

// toldUpload and toldChat serve the streams of requests and the streams both
// ways of the told routes, each running what told runs.
type (
	toldUpload struct {
		service.Base[*flowSample, *toldReq, *toldRsp]
	}
	toldChat struct {
		service.Base[*flowSample, *toldReq, *toldRsp]
	}
)

func (*toldUpload) Stream(ctx *gst.ServiceContext, _ *gst.ClientStream[*toldReq]) (*toldRsp, error) {
	if err := told.run(ctx); err != nil {
		return nil, err
	}
	return &toldRsp{Name: "received"}, nil
}

func (*toldChat) Stream(ctx *gst.ServiceContext, _ *gst.BidiStream[*toldReq, *toldRsp]) error {
	return told.run(ctx)
}

var told = &toldService{}

func init() {
	for phase, route := range map[apiaction.Phase]string{
		apiaction.Create: toldRoute,
		apiaction.Update: toldItemRoute,
		apiaction.Import: toldImportRoute,
		apiaction.Export: toldExportRoute,
		apiaction.SSE:    toldEventsRoute,
		apiaction.Stream: toldWatchRoute,
	} {
		service.RegisterInstance[*flowSample, *toldReq, *toldRsp](phase, route, told)
	}
	service.RegisterInstance[*flowSample, *toldReq, *toldRsp](apiaction.Stream, toldUploadRoute, &toldUpload{})
	service.RegisterInstance[*flowSample, *toldReq, *toldRsp](apiaction.Stream, toldChatRoute, &toldChat{})
}

// toldEngine serves the actions of the told routes over HTTP, the parameter
// of the item route named the way the router names the parameters of a route.
func toldEngine() *gin.Engine {
	gin.SetMode(gin.TestMode)
	configFor := func(route string) *gst.ControllerConfig[*flowSample] {
		return &gst.ControllerConfig[*flowSample]{Route: route}
	}
	engine := gin.New()
	engine.POST("/"+toldRoute, CreateHandler[*flowSample, *toldReq, *toldRsp](configFor(toldRoute)))
	engine.PUT("/"+toldItemRoute, func(c *gin.Context) { c.Set(requestctx.KeyParams, []string{"id"}) },
		UpdateHandler[*flowSample, *toldReq, *toldRsp](configFor(toldItemRoute)))
	engine.POST("/"+toldImportRoute, ImportHandler[*flowSample, *toldReq, *toldRsp](configFor(toldImportRoute)))
	engine.GET("/"+toldExportRoute, ExportHandler[*flowSample, *toldReq, *toldRsp](configFor(toldExportRoute)))
	engine.GET("/"+toldEventsRoute, SSEHandler[*flowSample, *toldReq, *toldRsp](configFor(toldEventsRoute)))
	engine.GET("/"+toldWatchRoute, StreamHandler[*flowSample, *toldReq, *toldRsp](configFor(toldWatchRoute)))
	return engine
}

// serveTold serves a request of method to target, carrying body as JSON when
// it is not empty, on engine and returns the answer.
func serveTold(engine *gin.Engine, method, target, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	return rec
}

// operationLogMark returns where the events the sink of useAudit was handed
// end by now, and operationLogSince the events it was handed since a mark.
func operationLogMark() int {
	recordedMu.Lock()
	defer recordedMu.Unlock()
	return len(recorded)
}

func operationLogSince(mark int) []audit.Event {
	recordedMu.Lock()
	defer recordedMu.Unlock()
	return append([]audit.Event(nil), recorded[mark:]...)
}

// tellOfTheSample returns what told runs to tell the operation log of record:
// the record, what was stored before the operation and what it left, and an
// annotation.
func tellOfTheSample(record *flowSample) func(*gst.ServiceContext) error {
	return func(ctx *gst.ServiceContext) error {
		audit.SetRecord(ctx, record)
		audit.SetBefore(ctx, map[string]string{"name": "before"})
		audit.SetAfter(ctx, record)
		audit.Annotate(ctx, "reason", "requested")
		return nil
	}
}

// TestServiceActionRecordsItsOperationHoweverItEnds pins the event of an
// action a service serves through types of its own: the action, its route and
// the table of its model, the outcome the request is answered with, a panic
// as the server's own failure, and what the service told the log, the record,
// the documents and the annotations. An item action names the record its
// route names with nothing told, and a request refused before the service
// ran, a body that does not decode, ran no operation and leaves no event.
func TestServiceActionRecordsItsOperationHoweverItEnds(t *testing.T) {
	useAudit(t, config.Audit{Enabled: true})
	t.Cleanup(func() { told.serve = nil })
	engine := toldEngine()

	t.Run("a success the service told of", func(t *testing.T) {
		record := &flowSample{Name: uniqueFlowName("told")}
		record.SetID("told-1")
		told.serve = tellOfTheSample(record)
		mark := operationLogMark()

		rec := serveTold(engine, http.MethodPost, "/"+toldRoute, `{"name":"filed"}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

		events := operationLogSince(mark)
		require.Len(t, events, 1)
		require.Equal(t, apiaction.Create, events[0].Operation)
		require.Equal(t, "/"+toldRoute, events[0].Route)
		require.Equal(t, flowSample{}.TableName(), events[0].Table)
		require.Equal(t, "told-1", events[0].RecordID)
		require.JSONEq(t, `{"name":"before"}`, string(events[0].Before))
		requireLoggedAs(t, record, events[0].After)
		require.Equal(t, map[string]string{"reason": "requested"}, events[0].Annotations)
		require.Equal(t, http.StatusOK, events[0].Status)
		require.Empty(t, events[0].Message)
		require.Equal(t, http.MethodPost, events[0].Method)
		require.False(t, events[0].Time.IsZero())
		require.Positive(t, events[0].Duration)
	})
	t.Run("a service telling nothing", func(t *testing.T) {
		told.serve = nil
		mark := operationLogMark()

		rec := serveTold(engine, http.MethodPost, "/"+toldRoute, `{"name":"filed"}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

		events := operationLogSince(mark)
		require.Len(t, events, 1)
		require.Equal(t, flowSample{}.TableName(), events[0].Table)
		require.Empty(t, events[0].RecordID)
		require.Empty(t, events[0].Before)
		require.Empty(t, events[0].After, "the payload and the result of the action are no part of the event")
		require.Nil(t, events[0].Annotations)
	})
	t.Run("a service refusing", func(t *testing.T) {
		told.serve = func(*gst.ServiceContext) error { return gst.NewError(http.StatusForbidden, "samples are closed") }
		mark := operationLogMark()

		rec := serveTold(engine, http.MethodPost, "/"+toldRoute, `{"name":"filed"}`)
		require.Equal(t, http.StatusForbidden, rec.Code)

		events := operationLogSince(mark)
		require.Len(t, events, 1)
		require.Equal(t, http.StatusForbidden, events[0].Status)
		require.Equal(t, "samples are closed", events[0].Message)
	})
	t.Run("a failure carrying no service error", func(t *testing.T) {
		told.serve = func(ctx *gst.ServiceContext) error {
			audit.Annotate(ctx, "step", "storing")
			return errors.New("the store is away")
		}
		mark := operationLogMark()

		rec := serveTold(engine, http.MethodPost, "/"+toldRoute, `{"name":"filed"}`)
		require.Equal(t, http.StatusInternalServerError, rec.Code)

		events := operationLogSince(mark)
		require.Len(t, events, 1)
		require.Equal(t, http.StatusInternalServerError, events[0].Status)
		require.Equal(t, gst.FailureMsg, events[0].Message)
		require.Equal(t, map[string]string{"step": "storing"}, events[0].Annotations, "an event carries what its service told by the time it failed")
	})
	t.Run("a service that panics", func(t *testing.T) {
		told.serve = func(*gst.ServiceContext) error { panic("the service panicked") }
		mark := operationLogMark()

		require.PanicsWithValue(t, "the service panicked", func() {
			serveTold(engine, http.MethodPost, "/"+toldRoute, `{"name":"filed"}`)
		})

		events := operationLogSince(mark)
		require.Len(t, events, 1)
		require.Equal(t, http.StatusInternalServerError, events[0].Status)
		require.Equal(t, gst.FailureMsg, events[0].Message)
	})
	t.Run("an item action", func(t *testing.T) {
		told.serve = nil
		mark := operationLogMark()

		rec := serveTold(engine, http.MethodPut, "/told-flow-samples/item-7", `{"name":"renamed"}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

		events := operationLogSince(mark)
		require.Len(t, events, 1)
		require.Equal(t, apiaction.Update, events[0].Operation)
		require.Equal(t, "item-7", events[0].RecordID, "the event names the record the route names")
	})
	t.Run("a request refused before the service ran", func(t *testing.T) {
		told.serve = nil
		mark := operationLogMark()

		rec := serveTold(engine, http.MethodPost, "/"+toldRoute, `{"name":`)
		require.Equal(t, http.StatusBadRequest, rec.Code)

		require.Empty(t, operationLogSince(mark))
	})
}

// TestTransportsRecordTheSameServiceOperation pins that an action a service
// serves through types of its own is recorded alike whichever transport ran
// it: the same event over the HTTP handler and over the gRPC call, for a
// success its service told of, for a failure, and for an item action, whose
// record the call's parameters name as the route does. A service calling a
// method of its context only an HTTP request can serve fails the call, and
// is recorded as the server's own failure it is answered as.
func TestTransportsRecordTheSameServiceOperation(t *testing.T) {
	useAudit(t, config.Audit{Enabled: true})
	t.Cleanup(func() { told.serve = nil })
	engine := toldEngine()
	create := ServiceCall[*flowSample, *toldReq, *toldRsp](apiaction.Create, toldRoute)
	// whicheverTransport returns what of an event does not depend on the
	// transport or on the moment: the rest names the request as its
	// transport saw it.
	whicheverTransport := func(event audit.Event) audit.Event {
		return audit.Event{
			Operation:   event.Operation,
			Table:       event.Table,
			RecordID:    event.RecordID,
			Before:      event.Before,
			After:       event.After,
			Annotations: event.Annotations,
			Status:      event.Status,
			Message:     event.Message,
		}
	}

	t.Run("a success the service told of", func(t *testing.T) {
		record := &flowSample{Name: uniqueFlowName("told on both")}
		record.SetID("told-2")
		told.serve = tellOfTheSample(record)
		mark := operationLogMark()

		require.Equal(t, http.StatusOK, serveTold(engine, http.MethodPost, "/"+toldRoute, `{"name":"filed"}`).Code)
		_, err := create(context.Background(), nil, Query{}, &toldReq{Name: "filed"})
		require.NoError(t, err)

		events := operationLogSince(mark)
		require.Len(t, events, 2)
		require.Equal(t, whicheverTransport(events[0]), whicheverTransport(events[1]))
		require.Equal(t, "told-2", events[1].RecordID)
		require.Equal(t, http.StatusOK, events[1].Status)
	})
	t.Run("a failure", func(t *testing.T) {
		told.serve = func(*gst.ServiceContext) error { return gst.NewError(http.StatusConflict, "sample is taken") }
		mark := operationLogMark()

		require.Equal(t, http.StatusConflict, serveTold(engine, http.MethodPost, "/"+toldRoute, `{"name":"filed"}`).Code)
		_, err := create(context.Background(), nil, Query{}, &toldReq{Name: "filed"})
		require.Equal(t, codes.Aborted, status.Code(err))

		events := operationLogSince(mark)
		require.Len(t, events, 2)
		require.Equal(t, whicheverTransport(events[0]), whicheverTransport(events[1]))
		require.Equal(t, http.StatusConflict, events[1].Status)
		require.Equal(t, "sample is taken", events[1].Message)
	})
	t.Run("an item action", func(t *testing.T) {
		told.serve = nil
		mark := operationLogMark()

		require.Equal(t, http.StatusOK, serveTold(engine, http.MethodPut, "/told-flow-samples/item-9", `{"name":"renamed"}`).Code)
		_, err := ServiceCall[*flowSample, *toldReq, *toldRsp](apiaction.Update, toldItemRoute)(context.Background(), map[string]string{"id": "item-9"}, Query{}, &toldReq{Name: "renamed"})
		require.NoError(t, err)

		events := operationLogSince(mark)
		require.Len(t, events, 2)
		require.Equal(t, whicheverTransport(events[0]), whicheverTransport(events[1]))
		require.Equal(t, "item-9", events[1].RecordID)
	})
	t.Run("a service calling a method only an HTTP request can serve", func(t *testing.T) {
		told.serve = func(ctx *gst.ServiceContext) error {
			ctx.SetCookie(&http.Cookie{Name: "sample", Value: "set"})
			return nil
		}
		mark := operationLogMark()

		_, err := create(context.Background(), nil, Query{}, &toldReq{Name: "filed"})
		require.Equal(t, codes.Internal, status.Code(err))

		events := operationLogSince(mark)
		require.Len(t, events, 1)
		require.Equal(t, http.StatusInternalServerError, events[0].Status)
		require.Equal(t, gst.FailureMsg, events[0].Message)
	})
}

// TestFlowHooksTellTheOperationLog pins that the hooks of a flow of the
// framework tell the log of the operation the way a service of its own types
// does: what a hook annotated is in the event of the flow.
func TestFlowHooksTellTheOperationLog(t *testing.T) {
	useAudit(t, config.Audit{Enabled: true})
	t.Cleanup(func() { refusing.before, refusing.after = nil, nil })
	a := newAction[*flowSample, *flowSample, *flowSample]("refusing-flow-samples", apiaction.Create)
	hooked := gst.NewServiceContext(nil, context.Background(), apiaction.CreateBefore)
	refusing.before, refusing.after = nil, nil
	refusing.tell = func(ctx *gst.ServiceContext) {
		hooked = ctx
		audit.Annotate(ctx, "reason", "seeded")
	}
	t.Cleanup(func() { refusing.tell = nil })
	ctx, username := actingAs("hooked")

	require.NoError(t, a.createFlow(ctx, plainServiceContext, &flowSample{Name: uniqueFlowName("hooked")}))

	events := operationLogEventsBy(username)
	require.Len(t, events, 1)
	require.Equal(t, map[string]string{"reason": "seeded"}, events[0].Annotations)
	require.NotNil(t, audit.FromContext(hooked), "the context of a hook carries the entry of its operation")
}

// uploadTo returns the request of an import uploading content to target.
func uploadTo(t *testing.T, target, content string) *http.Request {
	t.Helper()

	body := &bytes.Buffer{}
	form := multipart.NewWriter(body)
	file, err := form.CreateFormFile("file", "samples.csv")
	require.NoError(t, err)
	_, err = file.Write([]byte(content))
	require.NoError(t, err)
	require.NoError(t, form.Close())
	req := httptest.NewRequest(http.MethodPost, target, body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	return req
}

// TestImportRecordsItsOperationWithoutTheRows pins the event of an import:
// that it happened, on which table, how it ended and what its service told
// the log, and none of the rows it wrote, which are the upload of the client
// and may be as large as an upload is. An import refused before its service
// ran, one without its file, leaves no event.
func TestImportRecordsItsOperationWithoutTheRows(t *testing.T) {
	useAudit(t, config.Audit{Enabled: true})
	t.Cleanup(func() { told.serve = nil })
	engine := toldEngine()

	t.Run("an import", func(t *testing.T) {
		name := uniqueFlowName("imported")
		told.serve = func(ctx *gst.ServiceContext) error {
			audit.Annotate(ctx, "rows", "1")
			return nil
		}
		mark := operationLogMark()

		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, uploadTo(t, "/"+toldImportRoute, name))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

		events := operationLogSince(mark)
		require.Len(t, events, 1)
		require.Equal(t, apiaction.Import, events[0].Operation)
		require.Equal(t, flowSample{}.TableName(), events[0].Table)
		require.Equal(t, http.StatusOK, events[0].Status)
		require.Empty(t, events[0].RecordID)
		require.Empty(t, events[0].Before)
		require.Empty(t, events[0].After)
		require.Equal(t, map[string]string{"rows": "1"}, events[0].Annotations)
	})
	t.Run("an import its service refuses", func(t *testing.T) {
		told.serve = func(*gst.ServiceContext) error {
			return gst.NewError(http.StatusBadRequest, "the file names no sample")
		}
		mark := operationLogMark()

		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, uploadTo(t, "/"+toldImportRoute, "refused"))
		require.Equal(t, http.StatusBadRequest, rec.Code)

		events := operationLogSince(mark)
		require.Len(t, events, 1)
		require.Equal(t, http.StatusBadRequest, events[0].Status)
		require.Equal(t, "the file names no sample", events[0].Message)
	})
	t.Run("a request without its file", func(t *testing.T) {
		told.serve = nil
		mark := operationLogMark()

		require.Equal(t, http.StatusBadRequest, serveTold(engine, http.MethodPost, "/"+toldImportRoute, "").Code)

		require.Empty(t, operationLogSince(mark))
	})
}

// TestExportRecordsItsOperationWithoutTheRows pins the event of an export:
// that it happened, on which table, how it ended and what its service told
// the log, and none of the rows it exported. An export refused before
// anything ran, one naming a paging parameter, leaves no event.
func TestExportRecordsItsOperationWithoutTheRows(t *testing.T) {
	useAudit(t, config.Audit{Enabled: true})
	t.Cleanup(func() { told.serve = nil })
	engine := toldEngine()

	t.Run("an export", func(t *testing.T) {
		told.serve = func(ctx *gst.ServiceContext) error {
			audit.Annotate(ctx, "format", "csv")
			return nil
		}
		mark := operationLogMark()

		rec := serveTold(engine, http.MethodGet, "/"+toldExportRoute+"?_limit=1", "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

		events := operationLogSince(mark)
		require.Len(t, events, 1)
		require.Equal(t, apiaction.Export, events[0].Operation)
		require.Equal(t, flowSample{}.TableName(), events[0].Table)
		require.Equal(t, http.StatusOK, events[0].Status)
		require.Empty(t, events[0].Before)
		require.Empty(t, events[0].After)
		require.Equal(t, map[string]string{"format": "csv"}, events[0].Annotations)
	})
	t.Run("an export its service fails", func(t *testing.T) {
		told.serve = func(*gst.ServiceContext) error { return gst.NewError(http.StatusForbidden, "exports are closed") }
		mark := operationLogMark()

		require.Equal(t, http.StatusForbidden, serveTold(engine, http.MethodGet, "/"+toldExportRoute+"?_limit=1", "").Code)

		events := operationLogSince(mark)
		require.Len(t, events, 1)
		require.Equal(t, http.StatusForbidden, events[0].Status)
		require.Equal(t, "exports are closed", events[0].Message)
	})
	t.Run("a request naming a paging parameter", func(t *testing.T) {
		told.serve = nil
		mark := operationLogMark()

		require.Equal(t, http.StatusBadRequest, serveTold(engine, http.MethodGet, "/"+toldExportRoute+"?_page=1", "").Code)

		require.Empty(t, operationLogSince(mark))
	})
}

// TestSSERecordsItsOperationOnceTheStreamIsOver pins the event of an SSE
// action, for a log recording it: one event once the service returned, a
// success for a stream that is over, the failure of the service, and for a
// stream the server shutting down ended before it opened the 503 the request
// is answered with.
func TestSSERecordsItsOperationOnceTheStreamIsOver(t *testing.T) {
	useAudit(t, config.Audit{Enabled: true})
	t.Cleanup(func() { told.serve = nil })
	engine := toldEngine()

	t.Run("a stream that is over", func(t *testing.T) {
		told.serve = func(ctx *gst.ServiceContext) error {
			audit.Annotate(ctx, "events", "0")
			return nil
		}
		mark := operationLogMark()

		require.Equal(t, http.StatusOK, serveTold(engine, http.MethodGet, "/"+toldEventsRoute, "").Code)

		events := operationLogSince(mark)
		require.Len(t, events, 1)
		require.Equal(t, apiaction.SSE, events[0].Operation)
		require.Equal(t, http.StatusOK, events[0].Status)
		require.Equal(t, map[string]string{"events": "0"}, events[0].Annotations)
	})
	t.Run("a service failing", func(t *testing.T) {
		told.serve = func(*gst.ServiceContext) error { return gst.NewError(http.StatusForbidden, "events are closed") }
		mark := operationLogMark()

		require.Equal(t, http.StatusForbidden, serveTold(engine, http.MethodGet, "/"+toldEventsRoute, "").Code)

		events := operationLogSince(mark)
		require.Len(t, events, 1)
		require.Equal(t, http.StatusForbidden, events[0].Status)
		require.Equal(t, "events are closed", events[0].Message)
	})
	t.Run("the server shut down before the stream opened", func(t *testing.T) {
		told.serve = func(ctx *gst.ServiceContext) error {
			<-ctx.Done()
			return errors.Wrap(ctx.Err(), "sample stream")
		}
		mark := operationLogMark()
		shutdown, beginShutdown := context.WithCancel(t.Context())
		req := httptest.NewRequestWithContext(streamctx.WithServerShutdown(t.Context(), shutdown), http.MethodGet, "/"+toldEventsRoute, nil)
		rec := httptest.NewRecorder()
		served := make(chan struct{})
		go func() {
			defer close(served)
			engine.ServeHTTP(rec, req)
		}()
		beginShutdown()
		select {
		case <-served:
		case <-time.After(5 * time.Second):
			t.Fatal("the request must end with its stream")
		}
		require.Equal(t, http.StatusServiceUnavailable, rec.Code)

		events := operationLogSince(mark)
		require.Len(t, events, 1)
		require.Equal(t, http.StatusServiceUnavailable, events[0].Status)
		require.Equal(t, streamctx.ShutdownMsg, events[0].Message)
	})
}

// awaitOperation returns the one event the sink of useAudit was handed since
// mark, waiting for it: the handler of a stream records its operation once
// the stream is over, which its client does not wait for.
func awaitOperation(t *testing.T, mark int) audit.Event {
	t.Helper()

	var events []audit.Event
	require.Eventually(t, func() bool {
		events = operationLogSince(mark)
		return len(events) > 0
	}, 5*time.Second, 5*time.Millisecond)
	require.Len(t, events, 1)
	return events[0]
}

// TestStreamRecordsItsOperationOnceItIsOver pins the event of a Stream action
// over HTTP: one event for the whole stream, once it is over, with what its
// service told the log; a success for a stream its service ended and for one
// its client left, the way streams end, and the failure of the service for
// one it failed. A connection the action never opened, a request that is no
// handshake, ran no operation and leaves no event.
func TestStreamRecordsItsOperationOnceItIsOver(t *testing.T) {
	useAudit(t, config.Audit{Enabled: true})
	t.Cleanup(func() { told.serve = nil })
	engine := toldEngine()
	srv := httptest.NewServer(engine)
	t.Cleanup(srv.Close)
	// open opens the stream of the watch route and sends its request.
	open := func(t *testing.T) *websocket.Conn {
		t.Helper()
		conn, _, err := websocket.Dial(t.Context(), nil, srv.URL+"/"+toldWatchRoute, nil, time.Second)
		require.NoError(t, err)
		t.Cleanup(func() { conn.Close(nil) })
		require.NoError(t, conn.Send([]byte(`{"name":"watched"}`)))
		return conn
	}

	t.Run("a stream its service ended", func(t *testing.T) {
		told.serve = func(ctx *gst.ServiceContext) error {
			audit.Annotate(ctx, "watched", "samples")
			return nil
		}
		mark := operationLogMark()

		conn := open(t)
		_, err := conn.Recv()
		require.NoError(t, err)

		event := awaitOperation(t, mark)
		require.Equal(t, apiaction.Stream, event.Operation)
		require.Equal(t, "/"+toldWatchRoute, event.Route)
		require.Equal(t, http.StatusOK, event.Status)
		require.Equal(t, map[string]string{"watched": "samples"}, event.Annotations)
		require.Positive(t, event.Duration)
	})
	t.Run("a stream its service failed", func(t *testing.T) {
		told.serve = func(*gst.ServiceContext) error { return gst.NewError(http.StatusForbidden, "samples are closed") }
		mark := operationLogMark()

		open(t)

		event := awaitOperation(t, mark)
		require.Equal(t, http.StatusForbidden, event.Status)
		require.Equal(t, "samples are closed", event.Message)
	})
	t.Run("a stream its client left", func(t *testing.T) {
		entered := make(chan struct{})
		told.serve = func(ctx *gst.ServiceContext) error {
			close(entered)
			<-ctx.Done()
			return errors.Wrap(ctx.Err(), "watching samples")
		}
		mark := operationLogMark()

		conn := open(t)
		<-entered
		conn.Close(nil)

		event := awaitOperation(t, mark)
		require.Equal(t, http.StatusOK, event.Status)
		require.Empty(t, event.Message)
	})
	t.Run("a request that is no handshake", func(t *testing.T) {
		told.serve = nil
		mark := operationLogMark()

		require.GreaterOrEqual(t, serveTold(engine, http.MethodGet, "/"+toldWatchRoute, "").Code, http.StatusBadRequest)

		require.Empty(t, operationLogSince(mark))
	})
}

// TestStreamCallsRecordTheirOperationOnceTheyAreOver pins the event of a
// Stream action over gRPC, whichever way it streams: one event once the call
// is over, with what its service told the log, the way the stream of the
// same action is recorded over HTTP; a success for a stream its service
// ended and for one its client ended, and the failure of the service for one
// it failed.
func TestStreamCallsRecordTheirOperationOnceTheyAreOver(t *testing.T) {
	useAudit(t, config.Audit{Enabled: true})
	t.Cleanup(func() { told.serve = nil })
	noRequest := func() (*toldReq, error) { return nil, io.EOF }
	sent := func(*toldRsp) error { return nil }
	calls := map[string]func(ctx context.Context) error{
		"a stream of responses": func(ctx context.Context) error {
			return ServerStreamCall[*flowSample, *toldReq, *toldRsp](toldWatchRoute)(ctx, nil, &toldReq{Name: "watched"}, sent)
		},
		"a stream of requests": func(ctx context.Context) error {
			_, err := ClientStreamCall[*flowSample, *toldReq, *toldRsp](toldUploadRoute)(ctx, nil, noRequest)
			return err
		},
		"a stream both ways": func(ctx context.Context) error {
			return BidiStreamCall[*flowSample, *toldReq, *toldRsp](toldChatRoute)(ctx, nil, noRequest, sent)
		},
	}

	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			t.Run("its service ended", func(t *testing.T) {
				told.serve = func(ctx *gst.ServiceContext) error {
					audit.Annotate(ctx, "watched", "samples")
					return nil
				}
				mark := operationLogMark()

				require.NoError(t, call(context.Background()))

				events := operationLogSince(mark)
				require.Len(t, events, 1)
				require.Equal(t, apiaction.Stream, events[0].Operation)
				require.Equal(t, http.StatusOK, events[0].Status)
				require.Equal(t, map[string]string{"watched": "samples"}, events[0].Annotations)
			})
			t.Run("its service failed", func(t *testing.T) {
				told.serve = func(*gst.ServiceContext) error { return gst.NewError(http.StatusForbidden, "samples are closed") }
				mark := operationLogMark()

				require.Equal(t, codes.PermissionDenied, status.Code(call(context.Background())))

				events := operationLogSince(mark)
				require.Len(t, events, 1)
				require.Equal(t, http.StatusForbidden, events[0].Status)
				require.Equal(t, "samples are closed", events[0].Message)
			})
			t.Run("its client ended", func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				told.serve = func(ctx *gst.ServiceContext) error {
					cancel()
					<-ctx.Done()
					return errors.Wrap(ctx.Err(), "watching samples")
				}
				mark := operationLogMark()

				require.Equal(t, codes.Canceled, status.Code(call(ctx)))

				events := operationLogSince(mark)
				require.Len(t, events, 1)
				require.Equal(t, http.StatusOK, events[0].Status)
				require.Empty(t, events[0].Message)
			})
		})
	}
}

// TestOperationLeavesOutDocumentsPastWhatAnEventHolds pins that an operation
// whose documents hold more together than an event does, 100 KiB, is recorded
// without them and says so, whichever told them: a batch flow of the
// framework, by the records it wrote, and a service, by what it told.
func TestOperationLeavesOutDocumentsPastWhatAnEventHolds(t *testing.T) {
	useAudit(t, config.Audit{Enabled: true})
	t.Cleanup(func() { told.serve = nil })

	t.Run("a batch the framework writes", func(t *testing.T) {
		a := newAction[*flowSample, *flowSample, *flowSample]("flow-samples", apiaction.CreateMany)
		ctx, username := actingAs("writing a large batch")
		items := make([]*flowSample, 600)
		for i := range items {
			items[i] = &flowSample{Name: uniqueFlowName("batched") + " " + strconv.Itoa(i) + " " + strings.Repeat("x", 120)}
		}

		require.NoError(t, a.createManyFlow(ctx, plainServiceContext, &batch[*flowSample]{Items: items}))
		written, err := json.Marshal(items)
		require.NoError(t, err)
		require.Greater(t, len(written), 100<<10, "the batch serializes past what an event holds")

		events := operationLogEventsBy(username)
		require.Len(t, events, 1)
		require.True(t, events[0].Truncated)
		require.Empty(t, events[0].After)
		require.Equal(t, http.StatusOK, events[0].Status)
	})
	t.Run("a service telling a large document", func(t *testing.T) {
		told.serve = func(ctx *gst.ServiceContext) error {
			audit.SetBefore(ctx, map[string]string{"name": "before"})
			audit.SetAfter(ctx, strings.Repeat("a", 100<<10))
			return nil
		}
		mark := operationLogMark()

		require.Equal(t, http.StatusOK, serveTold(toldEngine(), http.MethodPost, "/"+toldRoute, `{"name":"filed"}`).Code)

		events := operationLogSince(mark)
		require.Len(t, events, 1)
		require.True(t, events[0].Truncated)
		require.Empty(t, events[0].Before, "the documents are left out together")
		require.Empty(t, events[0].After)
	})
	t.Run("documents an event holds", func(t *testing.T) {
		record := &flowSample{Name: uniqueFlowName("held")}
		record.SetID("held-1")
		told.serve = tellOfTheSample(record)
		mark := operationLogMark()

		require.Equal(t, http.StatusOK, serveTold(toldEngine(), http.MethodPost, "/"+toldRoute, `{"name":"filed"}`).Code)

		events := operationLogSince(mark)
		require.Len(t, events, 1)
		require.False(t, events[0].Truncated)
		require.NotEmpty(t, events[0].After)
	})
}

// TestActionTheLogDoesNotRecordRunsWithoutAnEntry pins what an action costs
// the operation log while the log does not record it, the audit switched off
// or the action excluded: its service runs on a context carrying no entry,
// what it tells the log goes nowhere, and no event is handed to the sink.
func TestActionTheLogDoesNotRecordRunsWithoutAnEntry(t *testing.T) {
	t.Cleanup(func() { told.serve = nil })
	engine := toldEngine()

	for name, cfg := range map[string]config.Audit{
		"a disabled audit":   {},
		"an excluded action": {Enabled: true, ExcludeOperations: []apiaction.Phase{apiaction.Create}},
	} {
		t.Run(name, func(t *testing.T) {
			useAudit(t, cfg)
			var entry *audit.Entry
			ran := false
			told.serve = func(ctx *gst.ServiceContext) error {
				ran, entry = true, audit.FromContext(ctx)
				audit.Annotate(ctx, "reason", "requested")
				return nil
			}
			mark := operationLogMark()

			require.Equal(t, http.StatusOK, serveTold(engine, http.MethodPost, "/"+toldRoute, `{"name":"filed"}`).Code)

			require.True(t, ran)
			require.Nil(t, entry)
			require.Empty(t, operationLogSince(mark))
		})
	}
}
