package controller

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/cockroachdb/errors"
	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/database"
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/audit"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/logger"
	"github.com/hydroan/gst/internal/requestctx"
	"github.com/hydroan/gst/internal/service"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// These tests pin what the operation log keeps of an operation: how it ended,
// whatever that was, and what it had read and written by then.

// refusingHooks is the service of the creates on the route
// refusing-flow-samples: its hooks answer what a test sets, so a create fails
// before its write or after it, or panics, and its CreateBefore runs tell on
// its service context first, so a test tells the operation log of the create
// from where a hook would. refusing is its one instance, registered once for
// the process, so a test clears what it set.
type refusingHooks struct {
	service.Base[*flowSample, *flowSample, *flowSample]
	tell   func(ctx *gst.ServiceContext)
	before func() error
	after  func() error
}

func (h *refusingHooks) CreateBefore(ctx *gst.ServiceContext, _ *flowSample) error {
	if h.tell != nil {
		h.tell(ctx)
	}
	if h.before != nil {
		return h.before()
	}
	return nil
}

func (h *refusingHooks) CreateAfter(*gst.ServiceContext, *flowSample) error {
	if h.after != nil {
		return h.after()
	}
	return nil
}

var refusing = &refusingHooks{}

func init() {
	service.RegisterInstance[*flowSample, *flowSample, *flowSample](apiaction.Create, "refusing-flow-samples", refusing)
}

// actingAs returns the context of a request by a user no other test names,
// and the name: the events of the user are the request's alone.
func actingAs(prefix string) (context.Context, string) {
	username := uniqueFlowName(prefix)
	return requestctx.WithMetadata(context.Background(), requestctx.New(requestctx.Fields{Username: username})), username
}

// operationLogEventsBy returns the events the sink of useAudit was handed of
// the operations username ran.
func operationLogEventsBy(username string) []audit.Event {
	recordedMu.Lock()
	defer recordedMu.Unlock()
	var events []audit.Event
	for _, event := range recorded {
		if event.Username == username {
			events = append(events, event)
		}
	}
	return events
}

// TestFlowRecordsAnOperationHoweverItEnds pins the outcome an event carries:
// 200 and no message for a success, and for a failure the status and the
// message the request is answered with, those of the service error the flow
// failed with or, for any other error, of the server's own failure. An event
// carries what the operation had read and written by the time it ended: a
// create a hook refused before the write names no record, and one a hook
// failed after the write names the record written and carries it.
func TestFlowRecordsAnOperationHoweverItEnds(t *testing.T) {
	useAudit(t, config.Audit{Enabled: true})
	t.Cleanup(func() { refusing.before, refusing.after = nil, nil })
	refused := newAction[*flowSample, *flowSample, *flowSample]("refusing-flow-samples", apiaction.Create)

	t.Run("a success", func(t *testing.T) {
		refusing.before, refusing.after = nil, nil
		ctx, username := actingAs("succeeding")
		record := &flowSample{Name: uniqueFlowName("created")}

		require.NoError(t, refused.createFlow(ctx, plainServiceContext, record))

		events := operationLogEventsBy(username)
		require.Len(t, events, 1)
		require.Equal(t, http.StatusOK, events[0].Status)
		require.Empty(t, events[0].Message)
		require.Equal(t, record.GetID(), events[0].RecordID)
		require.Empty(t, events[0].Before)
		requireLoggedAs(t, record, events[0].After)
	})
	t.Run("a hook refusing before the write", func(t *testing.T) {
		refusing.before, refusing.after = func() error { return gst.NewError(http.StatusForbidden, "samples are closed") }, nil
		ctx, username := actingAs("refused")

		err := refused.createFlow(ctx, plainServiceContext, &flowSample{Name: uniqueFlowName("refused")})
		require.Error(t, err)

		events := operationLogEventsBy(username)
		require.Len(t, events, 1)
		require.Equal(t, apiaction.Create, events[0].Operation)
		require.Equal(t, flowSample{}.TableName(), events[0].Table)
		require.Equal(t, http.StatusForbidden, events[0].Status)
		require.Equal(t, "samples are closed", events[0].Message)
		require.Empty(t, events[0].RecordID, "nothing was written")
		require.Empty(t, events[0].After)
	})
	t.Run("a failure carrying no service error", func(t *testing.T) {
		refusing.before, refusing.after = func() error { return errors.New("the store is away") }, nil
		ctx, username := actingAs("failed")

		err := refused.createFlow(ctx, plainServiceContext, &flowSample{Name: uniqueFlowName("failed")})
		require.Error(t, err)

		events := operationLogEventsBy(username)
		require.Len(t, events, 1)
		require.Equal(t, http.StatusInternalServerError, events[0].Status)
		require.Equal(t, gst.FailureMsg, events[0].Message, "the text of the error stays out of the event, as it stays out of the answer")
	})
	t.Run("a hook failing after the write", func(t *testing.T) {
		refusing.before, refusing.after = nil, func() error { return gst.NewError(http.StatusConflict, "sample is taken") }
		ctx, username := actingAs("written")
		record := &flowSample{Name: uniqueFlowName("written")}

		err := refused.createFlow(ctx, plainServiceContext, record)
		require.Error(t, err)

		events := operationLogEventsBy(username)
		require.Len(t, events, 1)
		require.Equal(t, http.StatusConflict, events[0].Status)
		require.Equal(t, "sample is taken", events[0].Message)
		require.Equal(t, record.GetID(), events[0].RecordID, "the record is written by the time the hook fails")
		requireLoggedAs(t, record, events[0].After)
		require.NoError(t, database.Database[*flowSample](ctx).Get(&flowSample{}, record.GetID()))
	})
	t.Run("a record that does not exist", func(t *testing.T) {
		a := newAction[*flowSample, *flowSample, *flowSample]("flow-samples", apiaction.Update)
		ctx, username := actingAs("missing")

		err := a.updateFlow(ctx, plainServiceContext, "missing", &flowSample{Name: "updated"})
		require.Error(t, err)

		events := operationLogEventsBy(username)
		require.Len(t, events, 1)
		require.Equal(t, http.StatusNotFound, events[0].Status)
		require.Equal(t, notFoundMsg, events[0].Message)
		require.Equal(t, "missing", events[0].RecordID, "the event names the record the request asked for")
		require.Empty(t, events[0].Before)
		require.Empty(t, events[0].After)
	})
	t.Run("a batch refused before anything is written", func(t *testing.T) {
		a := newAction[*flowSample, *flowSample, *flowSample]("flow-samples", apiaction.CreateMany)
		ctx, username := actingAs("empty batch")

		err := a.createManyFlow(ctx, plainServiceContext, &batch[*flowSample]{})
		require.Error(t, err)

		events := operationLogEventsBy(username)
		require.Len(t, events, 1)
		require.Equal(t, http.StatusBadRequest, events[0].Status)
		require.Equal(t, missingItemsMsg, events[0].Message)
	})
}

// TestFlowRecordsAPanicAsTheServersOwnFailure pins what the log keeps of a
// flow that panicked: the panic goes on to whoever recovers it, as it was,
// and the event says the server failed, with the record the create had
// written by then, which the hook that panicked left no answer of.
func TestFlowRecordsAPanicAsTheServersOwnFailure(t *testing.T) {
	useAudit(t, config.Audit{Enabled: true})
	t.Cleanup(func() { refusing.before, refusing.after = nil, nil })
	refusing.before, refusing.after = nil, func() error { panic("the hook panicked") }
	a := newAction[*flowSample, *flowSample, *flowSample]("refusing-flow-samples", apiaction.Create)
	ctx, username := actingAs("panicking")
	record := &flowSample{Name: uniqueFlowName("panicked")}

	require.PanicsWithValue(t, "the hook panicked", func() { _ = a.createFlow(ctx, plainServiceContext, record) })

	events := operationLogEventsBy(username)
	require.Len(t, events, 1)
	require.Equal(t, http.StatusInternalServerError, events[0].Status)
	require.Equal(t, gst.FailureMsg, events[0].Message)
	require.Equal(t, record.GetID(), events[0].RecordID)
	require.Empty(t, events[0].After)
}

// TestTransportsRecordTheSameOperation pins that an operation is recorded
// alike whichever transport ran it: a create its hook fails once the record
// is written leaves the same event over the HTTP handler and over the gRPC
// call, the outcome the framework's error names, 409 with its message, which
// the call answers as the code it maps to, and the record written.
func TestTransportsRecordTheSameOperation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	useAudit(t, config.Audit{Enabled: true})
	t.Cleanup(func() { refusing.before, refusing.after = nil, nil })
	refusing.before, refusing.after = nil, func() error { return gst.NewError(http.StatusConflict, "sample is taken") }
	const route = "refusing-flow-samples"
	a := newAction[*flowSample, *flowSample, *flowSample](route, apiaction.Create)

	overHTTP := uniqueFlowName("over http")
	engine := gin.New()
	engine.POST("/"+route, CreateHandler[*flowSample, *flowSample, *flowSample](&gst.ControllerConfig[*flowSample]{Route: route}))
	recorder := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/"+route, strings.NewReader(`{"name":"`+overHTTP+`"}`))
	req.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(recorder, req)
	require.Equal(t, http.StatusConflict, recorder.Code)

	overGRPC := uniqueFlowName("over grpc")
	_, err := CreateCall[*flowSample](route)(context.Background(), nil, &flowSample{Name: overGRPC})
	require.Equal(t, codes.Aborted, status.Code(err))

	fromHTTP, fromGRPC := operationLogEvents(a, overHTTP), operationLogEvents(a, overGRPC)
	require.Len(t, fromHTTP, 1)
	require.Len(t, fromGRPC, 1)
	for _, event := range []audit.Event{fromHTTP[0], fromGRPC[0]} {
		require.Equal(t, apiaction.Create, event.Operation)
		require.Equal(t, flowSample{}.TableName(), event.Table)
		require.Equal(t, http.StatusConflict, event.Status)
		require.Equal(t, "sample is taken", event.Message)
		require.NotEmpty(t, event.RecordID)
		require.Empty(t, event.Before)
	}
}

// TestFlowAnswersTheSameWhenTheOperationLogFailsToStoreTheEvent pins that the
// log failing to store an event changes nothing of the operation: the create
// is written and answers success.
func TestFlowAnswersTheSameWhenTheOperationLogFailsToStoreTheEvent(t *testing.T) {
	recorder, err := audit.New(&config.Audit{Enabled: true}, func(context.Context, audit.Event) error {
		return errors.New("the store is away")
	})
	require.NoError(t, err)
	previous := auditLog
	auditLog = recorder
	t.Cleanup(func() { auditLog = previous })

	a := newAction[*flowSample, *flowSample, *flowSample]("flow-samples", apiaction.Create)
	ctx, _ := actingAs("unlogged")
	record := &flowSample{Name: uniqueFlowName("unlogged")}

	require.NoError(t, a.createFlow(ctx, plainServiceContext, record))
	require.NoError(t, database.Database[*flowSample](ctx).Get(&flowSample{}, record.GetID()))
}

// TestGetFlowNamesTheRecordInTheOperationLog pins the event of a read of one
// record, for a log recording reads: it names the record asked for and carries
// no document, a read changing nothing, whether the record exists or not.
func TestGetFlowNamesTheRecordInTheOperationLog(t *testing.T) {
	useAudit(t, config.Audit{Enabled: true})
	a := newAction[*flowSample, *flowSample, *flowSample]("flow-samples", apiaction.Get)

	t.Run("a record read", func(t *testing.T) {
		ctx, username := actingAs("reading")
		record := createFlowSamples(ctx, t, uniqueFlowName("read"), 1)[0]

		_, err := a.getFlow(ctx, plainServiceContext, record.GetID())
		require.NoError(t, err)

		events := operationLogEventsBy(username)
		require.Len(t, events, 1)
		require.Equal(t, apiaction.Get, events[0].Operation)
		require.Equal(t, record.GetID(), events[0].RecordID)
		require.Equal(t, http.StatusOK, events[0].Status)
		require.Empty(t, events[0].Before)
		require.Empty(t, events[0].After)
	})
	t.Run("a record that does not exist", func(t *testing.T) {
		ctx, username := actingAs("reading nothing")

		_, err := a.getFlow(ctx, plainServiceContext, "missing")
		require.Error(t, err)

		events := operationLogEventsBy(username)
		require.Len(t, events, 1)
		require.Equal(t, "missing", events[0].RecordID)
		require.Equal(t, http.StatusNotFound, events[0].Status)
		require.Equal(t, notFoundMsg, events[0].Message)
	})
}

// infoLog stands in for the controller's logger and keeps the message of each
// entry logged through it at info, the level of a failure the client brought
// on itself.
type infoLog struct {
	gst.Logger
	mu       *sync.Mutex
	messages *[]string
}

func (l infoLog) WithContext(context.Context, apiaction.Phase) gst.Logger { return l }

func (l infoLog) Infoz(msg string, _ ...zap.Field) {
	l.mu.Lock()
	defer l.mu.Unlock()
	*l.messages = append(*l.messages, msg)
}

// TestDeleteFlowReportsAMissingRecordAlikeWhateverTheLogRecords pins that a
// delete of a record that does not exist is reported the same whether the
// operation log records deletes, where its read of the record finds none, or
// not, where the delete itself does: answered 404 and logged as a failure of
// the client's.
func TestDeleteFlowReportsAMissingRecordAlikeWhateverTheLogRecords(t *testing.T) {
	a := newAction[*flowSample, *flowSample, *flowSample]("flow-samples", apiaction.Delete)
	for name, cfg := range map[string]config.Audit{
		"a log recording deletes":   {Enabled: true},
		"a log recording no delete": {},
	} {
		t.Run(name, func(t *testing.T) {
			useAudit(t, cfg)
			var (
				mu       sync.Mutex
				messages []string
			)
			original := logger.Controller
			logger.Controller = infoLog{Logger: original, mu: &mu, messages: &messages}
			t.Cleanup(func() { logger.Controller = original })
			ctx, _ := actingAs("deleting nothing")

			err := a.deleteFlow(ctx, plainServiceContext, "missing")

			var serviceErr *gst.Error
			require.ErrorAs(t, err, &serviceErr)
			require.Equal(t, http.StatusNotFound, serviceErr.Status())
			require.Equal(t, []string{"database operation failed"}, messages)
		})
	}
}
