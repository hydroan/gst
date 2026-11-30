package controller

import (
	"context"
	"net/http"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/database"
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/model"
	"github.com/hydroan/gst/internal/requestctx"
	"github.com/hydroan/gst/internal/service"
	"github.com/hydroan/gst/internal/tenant"
	"github.com/stretchr/testify/require"
)

// flowSample is the table model the flow tests read and write. It is
// registered as the package initializes, before the TestMain of the handler
// tests brings the framework up, so its table exists beside the fixture
// tables.
type flowSample struct {
	Name string `json:"name"`

	model.Base
}

func (flowSample) TableName() string { return "controller_flow_samples" }

// sealedFlowSample carries a column gorm writes on insert only, which an
// update leaves as stored whatever the request carries.
type sealedFlowSample struct {
	Name string `json:"name"`
	Code string `json:"code" gorm:"size:191;<-:create"`

	model.Base
}

func (sealedFlowSample) TableName() string { return "controller_sealed_flow_samples" }

// stagedFlowSample declares its stage read-only beside the name a client
// writes, and its tally, one field gorm stores in two columns. It is read
// for its fields alone and has no table.
type stagedFlowSample struct {
	Name  string    `json:"name"`
	Stage string    `json:"stage" binding:"readonly"`
	Tally flowTally `json:"tally" gorm:"embedded" binding:"readonly"`

	model.Base
}

func (stagedFlowSample) TableName() string { return "controller_staged_flow_samples" }

// flowTally is the tally of a staged flow sample.
type flowTally struct {
	Seen   int `json:"seen"`
	Passed int `json:"passed"`
}

// lockedFlowSample declares every column of its own read-only. It is read
// for its fields alone and has no table.
type lockedFlowSample struct {
	Stage string `json:"stage" binding:"readonly"`

	model.Base
}

func (lockedFlowSample) TableName() string { return "controller_locked_flow_samples" }

// replicaFlowSample is flowSample with its reads preferring a replica (see
// model.PrefersReplica). Its tables are where useReplica puts them,
// not on the default database.
type replicaFlowSample struct {
	Name string `json:"name"`

	model.Base
}

func (replicaFlowSample) TableName() string { return "controller_replica_flow_samples" }

func (replicaFlowSample) PreferReplica() bool { return true }

// sealedAfterHook records the code the hook after an update reads. sealedAfter
// is its one instance, registered once for the process, so a rerun of the
// test clears it and reads its own call.
type sealedAfterHook struct {
	service.Base[*sealedFlowSample, *sealedFlowSample, *sealedFlowSample]
	seen string
}

func (h *sealedAfterHook) UpdateAfter(_ *gst.ServiceContext, m *sealedFlowSample) error {
	h.seen = m.Code
	return nil
}

var sealedAfter = &sealedAfterHook{}

func init() {
	model.Register[*flowSample]()
	model.Register[*sealedFlowSample]()
	service.RegisterInstance[*sealedFlowSample, *sealedFlowSample, *sealedFlowSample](apiaction.Update, "sealed-flow-samples", sealedAfter)
}

// plainServiceContext builds the service contexts of a flow run outside any
// HTTP request, the way a call does (see call.serviceContext).
func plainServiceContext(ctx context.Context, phase apiaction.Phase) *gst.ServiceContext {
	return gst.NewServiceContext(nil, ctx, phase)
}

// TestCreateFlowRunsOnRequestMetadataAlone pins that a flow needs no HTTP
// request: the create flow runs on a context carrying the request metadata
// alone, and takes the audit identity of the record from that metadata.
func TestCreateFlowRunsOnRequestMetadataAlone(t *testing.T) {
	a := newAction[*flowSample, *flowSample, *flowSample]("flow-samples", apiaction.Create)
	ctx := requestctx.WithMetadata(context.Background(), requestctx.New(requestctx.Fields{Username: "flow-user", UserID: "u-flow"}))
	record := &flowSample{Name: "created by the flow"}

	require.NoError(t, a.createFlow(ctx, plainServiceContext, record))

	require.NotEmpty(t, record.GetID())
	require.Equal(t, "u-flow", record.GetCreatedBy())
	require.Equal(t, "u-flow", record.GetUpdatedBy())
}

// TestUpdateFlowsAnswerTheColumnsAnUpdateLeavesAsStored pins what the update
// flows answer for a column gorm writes on insert only: the value stored, not
// the one the request carried, which the database did not take. The hook
// after the write reads the stored value too, and a patch never applies the
// column at all.
func TestUpdateFlowsAnswerTheColumnsAnUpdateLeavesAsStored(t *testing.T) {
	ctx := requestctx.WithMetadata(context.Background(), requestctx.New(requestctx.Fields{Username: "flow-user", UserID: "u-flow"}))
	stored := func(t *testing.T) *sealedFlowSample {
		t.Helper()
		record := &sealedFlowSample{Name: uniqueFlowName("sealed"), Code: "original"}
		require.NoError(t, database.Database[*sealedFlowSample](ctx).Create(record))
		return record
	}
	forged := func(id, name string) *sealedFlowSample {
		item := &sealedFlowSample{Name: name, Code: "forged"}
		item.SetID(id)
		return item
	}

	t.Run("Update", func(t *testing.T) {
		sealedAfter.seen = ""
		a := newAction[*sealedFlowSample, *sealedFlowSample, *sealedFlowSample]("sealed-flow-samples", apiaction.Update)
		record := stored(t)
		req := &sealedFlowSample{Name: "updated", Code: "forged"}

		require.NoError(t, a.updateFlow(ctx, plainServiceContext, record.GetID(), req))
		require.Equal(t, "updated", req.Name)
		require.Equal(t, "original", req.Code, "the update left the code as stored, and the answer says so")
		require.Equal(t, "original", sealedAfter.seen, "the hook after the write reads the stored code")
		require.True(t, req.GetCreatedAt().Equal(record.GetCreatedAt()))
	})

	t.Run("UpdateMany", func(t *testing.T) {
		a := newAction[*sealedFlowSample, *sealedFlowSample, *sealedFlowSample]("sealed-flow-samples", apiaction.UpdateMany)
		record := stored(t)
		req := batch[*sealedFlowSample]{Items: []*sealedFlowSample{forged(record.GetID(), "updated")}}

		require.NoError(t, a.updateManyFlow(ctx, plainServiceContext, &req))
		require.Equal(t, "updated", req.Items[0].Name)
		require.Equal(t, "original", req.Items[0].Code)
	})

	t.Run("Patch", func(t *testing.T) {
		a := newAction[*sealedFlowSample, *sealedFlowSample, *sealedFlowSample]("sealed-flow-samples", apiaction.Patch)
		record := stored(t)

		patched, err := a.patchFlow(ctx, plainServiceContext, record.GetID(), forged("", "patched"), patchFieldSet{"Name": {}, "Code": {}})
		require.NoError(t, err)
		require.Equal(t, "patched", patched.Name)
		require.Equal(t, "original", patched.Code)
	})

	t.Run("PatchMany", func(t *testing.T) {
		a := newAction[*sealedFlowSample, *sealedFlowSample, *sealedFlowSample]("sealed-flow-samples", apiaction.PatchMany)
		record := stored(t)
		req := batch[*sealedFlowSample]{Items: []*sealedFlowSample{forged(record.GetID(), "patched")}}

		rsp, err := a.patchManyFlow(ctx, plainServiceContext, &req, []patchFieldSet{{"Name": {}, "Code": {}}})
		require.NoError(t, err)
		require.Equal(t, "patched", rsp.Items[0].Name)
		require.Equal(t, "original", rsp.Items[0].Code)
	})
}

// TestWriteFieldsOfReadsWhatTheWriteFlowsGoBy pins the example of
// writeFieldsOf: a model declaring read-only fields names them among the
// fields to clear and their columns among the ones an update leaves alone,
// beside the creation audit, every column of a field stored in several, and
// has its update write the columns of its own left, the framework's base
// columns being the write's to name. A model declaring none narrows nothing,
// and one declaring every column of its own read-only leaves an empty list,
// not a missing one.
func TestWriteFieldsOfReadsWhatTheWriteFlowsGoBy(t *testing.T) {
	fieldNames := func(typ reflect.Type, indexes [][]int) []string {
		names := make([]string, 0, len(indexes))
		for _, index := range indexes {
			names = append(names, typ.FieldByIndex(index).Name)
		}
		return names
	}
	columnNames := func(columns []gst.AnyColumnRef) []string {
		names := make([]string, 0, len(columns))
		for _, column := range columns {
			names = append(names, column.Name())
		}
		return names
	}

	staged := reflect.TypeFor[stagedFlowSample]()
	readOnly, unwritten, writable := writeFieldsOf[*stagedFlowSample](staged)
	require.Equal(t, []string{"Stage", "Tally"}, fieldNames(staged, readOnly))
	require.ElementsMatch(t, []string{"CreatedAt", "CreatedBy", "Stage", "Seen", "Passed"}, fieldNames(staged, unwritten))
	require.Equal(t, []string{"name"}, columnNames(writable))
	for _, column := range writable {
		require.Equal(t, "controller_staged_flow_samples", column.Table())
	}

	plain := reflect.TypeFor[flowSample]()
	readOnly, unwritten, writable = writeFieldsOf[*flowSample](plain)
	require.Empty(t, readOnly)
	require.ElementsMatch(t, []string{"CreatedAt", "CreatedBy"}, fieldNames(plain, unwritten))
	require.Nil(t, writable, "an update of a model declaring no read-only column writes the full row")

	_, _, writable = writeFieldsOf[*lockedFlowSample](reflect.TypeFor[lockedFlowSample]())
	require.NotNil(t, writable)
	require.Empty(t, writable)
}

// TestGetFlowAnswersNotFoundAsAServiceError pins how a flow reports a
// request it cannot serve: the error carries the service error the transport
// answers with, 404 with the not-found message here for an id naming no
// record.
func TestGetFlowAnswersNotFoundAsAServiceError(t *testing.T) {
	a := newAction[*flowSample, *flowSample, *flowSample]("flow-samples", apiaction.Get)
	ctx := requestctx.WithMetadata(context.Background(), requestctx.New(requestctx.Fields{}))

	_, err := a.getFlow(ctx, plainServiceContext, "missing")

	var serviceErr *gst.Error
	require.ErrorAs(t, err, &serviceErr)
	require.Equal(t, http.StatusNotFound, serviceErr.Status())
	require.Equal(t, notFoundMsg, serviceErr.Msg())
}

// TestFlowRecordsTheRequestAndItsCallerInTheOperationLog pins that the
// operation log event of a flow names the request and its caller by the request
// metadata as the transport filled it: the route, the method and the URI — over
// gRPC the action's HTTP method and the full method of the call, PATCH and
// /app.FlowSampleService/PatchFlowSample for a patch — the user, the tenant,
// the client address and the user agent, so an event reads the same whichever
// listener served the action; and that it tells a request acting across tenants
// from one acting in its own.
func TestFlowRecordsTheRequestAndItsCallerInTheOperationLog(t *testing.T) {
	useAudit(t, config.Audit{Enabled: true})

	a := newAction[*flowSample, *flowSample, *flowSample]("flow-samples", apiaction.Patch)
	ctx := requestctx.WithMetadata(context.Background(), requestctx.New(requestctx.Fields{
		Route: "/api/flow-samples/:id", Method: http.MethodPatch, RequestURI: "/app.FlowSampleService/PatchFlowSample",
		Username: "flow-user", UserID: "u-flow", TenantID: "t-flow", ClientIP: "192.0.2.7", UserAgent: "sample-agent/1.0",
	}))
	record := &flowSample{Name: "before the logged patch"}
	require.NoError(t, database.Database[*flowSample](ctx).Create(record))

	name := "after the logged patch " + strconv.FormatInt(time.Now().UnixNano(), 36)
	began := time.Now().Truncate(time.Millisecond)
	patched, err := a.patchFlow(ctx, plainServiceContext, record.GetID(), &flowSample{Name: name}, patchFieldSet{"Name": {}})
	require.NoError(t, err)

	events := operationLogEvents(a, name)
	require.Len(t, events, 1)
	require.Equal(t, time.UTC, events[0].Time.Location())
	require.False(t, events[0].Time.Before(began), "the event is timed no earlier than the flow began")
	require.False(t, events[0].Time.After(patched.GetUpdatedAt()), "the event is timed when the operation began, ahead of its write")
	require.Positive(t, events[0].Duration)
	require.LessOrEqual(t, events[0].Duration, time.Since(began), "the duration is the time the operation ran, no longer than the time since it began")
	require.Equal(t, apiaction.Patch, events[0].Operation)
	require.Equal(t, flowSample{}.TableName(), events[0].Table)
	require.Equal(t, "/api/flow-samples/:id", events[0].Route)
	require.Equal(t, http.MethodPatch, events[0].Method)
	require.Equal(t, "/app.FlowSampleService/PatchFlowSample", events[0].RequestURI)
	require.Equal(t, "flow-user", events[0].Username)
	require.Equal(t, "u-flow", events[0].UserID)
	require.Equal(t, "t-flow", events[0].TenantID)
	require.False(t, events[0].CrossTenant, "the request acts in its own tenant")
	require.Equal(t, "192.0.2.7", events[0].ClientIP)
	require.Equal(t, "sample-agent/1.0", events[0].UserAgent)

	across := "across tenants " + strconv.FormatInt(time.Now().UnixNano(), 36)
	_, err = a.patchFlow(tenant.NewCrossTenantContext(ctx), plainServiceContext, record.GetID(), &flowSample{Name: across}, patchFieldSet{"Name": {}})
	require.NoError(t, err)

	events = operationLogEvents(a, across)
	require.Len(t, events, 1)
	require.True(t, events[0].CrossTenant, "the request acts across tenants")
	require.Equal(t, "t-flow", events[0].TenantID, "the tenant the request arrived in stays named")
}

// TestPatchFlowRecordsTheRecordInTheOperationLog pins what the audit event
// of a patch carries of the record: its id, which the route gave — the body
// of a patch carries the fields to change and need not carry an id, so
// taking the id from the body would leave the event without one — the record
// as it was stored, and the record as patched.
func TestPatchFlowRecordsTheRecordInTheOperationLog(t *testing.T) {
	useAudit(t, config.Audit{Enabled: true})

	a := newAction[*flowSample, *flowSample, *flowSample]("flow-samples", apiaction.Patch)
	ctx := requestctx.WithMetadata(context.Background(), requestctx.New(requestctx.Fields{Username: "flow-user", UserID: "u-flow"}))
	record := &flowSample{Name: "before the patch"}
	require.NoError(t, database.Database[*flowSample](ctx).Create(record))

	name := "after the patch " + strconv.FormatInt(time.Now().UnixNano(), 36)
	patched, err := a.patchFlow(ctx, plainServiceContext, record.GetID(), &flowSample{Name: name}, patchFieldSet{"Name": {}})
	require.NoError(t, err)
	require.Equal(t, name, patched.Name)

	events := operationLogEvents(a, name)
	require.Len(t, events, 1)
	require.Equal(t, record.GetID(), events[0].RecordID)
	require.Contains(t, string(events[0].Before), "before the patch")
	requireLoggedAs(t, patched, events[0].After)
}

// setIDUUIDRecord is keyed by a string id, which takes any value.
type setIDUUIDRecord struct {
	Name string `json:"name"`

	model.Base
}

// setIDIntegerRecord is keyed by an auto-increment integer, whose id takes a
// positive number alone.
type setIDIntegerRecord struct {
	Name string `json:"name"`

	model.AutoBase
}

// TestSetIDAcceptsAnyValueForUUIDKeyedModel pins that a string-keyed model
// takes any non-empty id as it is.
func TestSetIDAcceptsAnyValueForUUIDKeyedModel(t *testing.T) {
	m := new(setIDUUIDRecord)

	require.True(t, setID(m, "custom-id"))
	require.Equal(t, "custom-id", m.GetID())
}

// TestSetIDNormalizesIntegerKeyedModelID pins that an integer-keyed model
// takes an id with leading zeros as the number it names.
func TestSetIDNormalizesIntegerKeyedModelID(t *testing.T) {
	m := new(setIDIntegerRecord)

	require.True(t, setID(m, "007"))
	require.Equal(t, "7", m.GetID())
	require.Equal(t, uint64(7), m.ID)
}

// TestSetIDRejectsUnparsableIntegerKeyedModelID pins that an integer-keyed
// model leaves its id unset for a value naming no positive number it can
// hold, which setID reports.
func TestSetIDRejectsUnparsableIntegerKeyedModelID(t *testing.T) {
	for _, id := range []string{"abc", "7abc", "0", "-1", "18446744073709551616"} {
		m := new(setIDIntegerRecord)

		require.Falsef(t, setID(m, id), "id %q should be rejected", id)
		require.Zero(t, m.ID)
	}
}
