package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/database"
	gstsqlite "github.com/hydroan/gst/database/sqlite"
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/audit"
	"github.com/hydroan/gst/internal/dbruntime"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/requestctx"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// These tests pin how a flow reads: a batch reads its records in one
// statement, and an update and a delete read the record as stored only for
// the operation log, so an operation the log does not record costs no query,
// and from the primary, so a record a replica has not caught up on is
// written and logged all the same.

// captureSelects records the SELECT statements run against table from now
// until the test ends, through a query callback on the shared handle, and
// returns the function that reads them.
func captureSelects(t *testing.T, table string) func() []string {
	t.Helper()
	var (
		mu         sync.Mutex
		statements []string
	)
	db := database.DB()
	name := "test:capture-" + table
	require.NoError(t, db.Callback().Query().After("gorm:query").Register(name, func(tx *gorm.DB) {
		sql := tx.Statement.SQL.String()
		if !strings.Contains(sql, table) {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		statements = append(statements, sql)
	}))
	t.Cleanup(func() { require.NoError(t, db.Callback().Query().Remove(name)) })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(statements)
	}
}

// recorded keeps the events the sink of useAudit is handed, guarded by
// recordedMu.
var (
	recordedMu sync.Mutex
	recorded   []audit.Event
)

// useAudit swaps the package's recorder of the operation log for one built
// from cfg until the test ends, over a sink that keeps the events it is
// handed.
func useAudit(t *testing.T, cfg config.Audit) {
	t.Helper()
	recorder, err := audit.New(&cfg, func(_ context.Context, event audit.Event) error {
		recordedMu.Lock()
		defer recordedMu.Unlock()
		recorded = append(recorded, event)
		return nil
	})
	require.NoError(t, err)
	previous := auditLog
	auditLog = recorder
	t.Cleanup(func() { auditLog = previous })
}

// useReplica points the database layer at a primary with a replica behind
// it until the test ends, each a database file of its own: the primary
// holds the table of replicaFlowSample, and the replica the same table
// without a row, a replica that has not caught up on anything the test
// stores.
func useReplica(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	replica, err := gstsqlite.New(config.Sqlite{Path: filepath.Join(dir, "replica.db")})
	require.NoError(t, err)
	require.NoError(t, replica.AutoMigrate(&replicaFlowSample{}))
	primary, err := gstsqlite.New(config.Sqlite{Path: filepath.Join(dir, "primary.db")})
	require.NoError(t, err)
	handle, err := dbruntime.AttachResolver(primary, []gorm.Dialector{replica.Dialector})
	require.NoError(t, err)
	require.NoError(t, handle.AutoMigrate(&replicaFlowSample{}))
	previous := dbruntime.DB
	dbruntime.DB = handle
	t.Cleanup(func() {
		dbruntime.DB = previous
		for _, node := range dbruntime.NodesFor(handle) {
			require.NoError(t, node.DB.Close())
		}
		dbruntime.AttachNodes(handle, nil)
		replicaPool, err := replica.DB()
		require.NoError(t, err)
		require.NoError(t, replicaPool.Close())
	})
}

// createFlowSamples stores n flow samples named after prefix and returns
// them with their ids.
func createFlowSamples(ctx context.Context, t *testing.T, prefix string, n int) []*flowSample {
	t.Helper()
	records := make([]*flowSample, 0, n)
	for i := range n {
		record := &flowSample{Name: prefix + " " + strconv.Itoa(i)}
		require.NoError(t, database.Database[*flowSample](ctx).Create(record))
		records = append(records, record)
	}
	return records
}

// flowItem returns the item of a batch naming the record id, with name as
// the value it carries.
func flowItem(id, name string) *flowSample {
	item := &flowSample{Name: name}
	item.SetID(id)
	return item
}

// uniqueFlowName returns a name no other test run used.
func uniqueFlowName(prefix string) string {
	return prefix + " " + strconv.FormatInt(time.Now().UnixNano(), 36)
}

// operationLogEvents returns the events of a's operation on its table the
// sink of useAudit was handed whose Before or After mentions text.
func operationLogEvents[M gst.Model, REQ gst.Request, RSP gst.Response](a *action[M, REQ, RSP], text string) []audit.Event {
	table := a.newModel().TableName()
	recordedMu.Lock()
	defer recordedMu.Unlock()
	var events []audit.Event
	for _, event := range recorded {
		if event.Table == table && event.Operation == a.phase && (strings.Contains(string(event.Before), text) || strings.Contains(string(event.After), text)) {
			events = append(events, event)
		}
	}
	return events
}

func TestUpdateManyFlowBackfillsTheCreationAuditInOneStatement(t *testing.T) {
	a := newAction[*flowSample, *flowSample, *flowSample]("flow-samples", apiaction.UpdateMany)
	ctx := requestctx.WithMetadata(context.Background(), requestctx.New(requestctx.Fields{Username: "flow-user", UserID: "u-flow"}))
	stored := createFlowSamples(ctx, t, uniqueFlowName("update many"), 3)
	req := batch[*flowSample]{}
	for _, record := range stored {
		req.Items = append(req.Items, flowItem(record.GetID(), record.Name+" updated"))
	}

	selects := captureSelects(t, flowSample{}.TableName())
	require.NoError(t, a.updateManyFlow(ctx, plainServiceContext, &req))

	require.Len(t, selects(), 1, "the batch reads its rows back in one statement")
	for i, item := range req.Items {
		require.Equal(t, "u-flow", item.GetUpdatedBy())
		require.True(t, item.GetCreatedAt().Equal(stored[i].GetCreatedAt()), "the creation audit is backfilled as stored")
	}
}

func TestPatchManyFlowReadsTheBatchInOneStatement(t *testing.T) {
	a := newAction[*flowSample, *flowSample, *flowSample]("flow-samples", apiaction.PatchMany)
	ctx := requestctx.WithMetadata(context.Background(), requestctx.New(requestctx.Fields{Username: "flow-user", UserID: "u-flow"}))
	stored := createFlowSamples(ctx, t, uniqueFlowName("patch many"), 3)
	req := batch[*flowSample]{}
	fieldSets := make([]patchFieldSet, 0, len(stored))
	for _, record := range stored {
		req.Items = append(req.Items, flowItem(record.GetID(), record.Name+" patched"))
		fieldSets = append(fieldSets, patchFieldSet{"Name": {}})
	}

	selects := captureSelects(t, flowSample{}.TableName())
	rsp, err := a.patchManyFlow(ctx, plainServiceContext, &req, fieldSets)
	require.NoError(t, err)

	require.Len(t, selects(), 1, "the batch reads its records in one statement")
	require.Len(t, rsp.Items, 3)
	for i, item := range rsp.Items {
		require.Equal(t, stored[i].Name+" patched", item.Name)
		require.Equal(t, "u-flow", item.GetUpdatedBy())
	}
}

func TestPatchManyFlowRefusesAnItemWithoutAnIDBeforeReading(t *testing.T) {
	a := newAction[*flowSample, *flowSample, *flowSample]("flow-samples", apiaction.PatchMany)
	ctx := requestctx.WithMetadata(context.Background(), requestctx.New(requestctx.Fields{Username: "flow-user", UserID: "u-flow"}))
	stored := createFlowSamples(ctx, t, uniqueFlowName("patch many without id"), 1)
	req := batch[*flowSample]{Items: []*flowSample{
		flowItem(stored[0].GetID(), "renamed"),
		{Name: "no id"},
	}}

	selects := captureSelects(t, flowSample{}.TableName())
	_, err := a.patchManyFlow(ctx, plainServiceContext, &req, []patchFieldSet{{"Name": {}}, {"Name": {}}})

	var serviceErr *gst.Error
	require.ErrorAs(t, err, &serviceErr)
	require.Equal(t, http.StatusBadRequest, serviceErr.Status())
	require.Empty(t, selects(), "a defective batch is refused before any record is read")
}

// TestUpdateFlowReadsTheStoredRecordOnlyForTheOperationLog pins when an
// update reads ahead of its write: never, unless the operation log records
// updates, and then once, for the record as it was stored. Any other update
// runs the one read it always ran, the reload after the write.
func TestUpdateFlowReadsTheStoredRecordOnlyForTheOperationLog(t *testing.T) {
	a := newAction[*flowSample, *flowSample, *flowSample]("flow-samples", apiaction.Update)
	ctx := requestctx.WithMetadata(context.Background(), requestctx.New(requestctx.Fields{Username: "flow-user", UserID: "u-flow"}))

	for _, unrecorded := range []struct {
		name string
		cfg  config.Audit
	}{
		{"a disabled audit reads nothing ahead of the write", config.Audit{}},
		{"an audit excluding updates reads nothing ahead of the write", config.Audit{Enabled: true, ExcludeOperations: []apiaction.Phase{apiaction.Update}}},
	} {
		t.Run(unrecorded.name, func(t *testing.T) {
			useAudit(t, unrecorded.cfg)
			record := createFlowSamples(ctx, t, uniqueFlowName("update unaudited"), 1)[0]

			selects := captureSelects(t, flowSample{}.TableName())
			require.NoError(t, a.updateFlow(ctx, plainServiceContext, record.GetID(), &flowSample{Name: record.Name + " updated"}))

			require.Len(t, selects(), 1, "the one read is the reload after the write")
		})
	}
	t.Run("an enabled audit reads the record once more and logs it before and after", func(t *testing.T) {
		useAudit(t, config.Audit{Enabled: true})
		name := uniqueFlowName("update audited")
		record := createFlowSamples(ctx, t, name, 1)[0]
		req := &flowSample{Name: record.Name + " updated"}

		selects := captureSelects(t, flowSample{}.TableName())
		require.NoError(t, a.updateFlow(ctx, plainServiceContext, record.GetID(), req))

		require.Len(t, selects(), 2, "the record as stored, then the reload after the write")
		events := operationLogEvents(a, name)
		require.Len(t, events, 1)
		require.Equal(t, record.GetID(), events[0].RecordID)
		requireLoggedAs(t, record, events[0].Before)
		requireLoggedAs(t, req, events[0].After)
	})
	t.Run("a record preferring replicas is read from the primary", func(t *testing.T) {
		useReplica(t)
		useAudit(t, config.Audit{Enabled: true})
		ra := newAction[*replicaFlowSample, *replicaFlowSample, *replicaFlowSample]("replica-flow-samples", apiaction.Update)
		name := uniqueFlowName("update from the primary")
		record := &replicaFlowSample{Name: name}
		require.NoError(t, database.Database[*replicaFlowSample](ctx).Create(record))

		require.NoError(t, ra.updateFlow(ctx, plainServiceContext, record.GetID(), &replicaFlowSample{Name: name + " updated"}), "a record the replica has not caught up on is the primary's to update")

		events := operationLogEvents(ra, name)
		require.Len(t, events, 1, "the log carries the record as the primary held it")
		requireLoggedAs(t, record, events[0].Before)
	})
}

// TestUpdateManyFlowReadsTheStoredRecordsOnlyForTheOperationLog pins when a
// batch update reads ahead of its write: never, unless the operation log
// records batch updates, and then in one statement for the batch. Any other
// batch update runs the one read it always ran, the reload after the write.
func TestUpdateManyFlowReadsTheStoredRecordsOnlyForTheOperationLog(t *testing.T) {
	a := newAction[*flowSample, *flowSample, *flowSample]("flow-samples", apiaction.UpdateMany)
	ctx := requestctx.WithMetadata(context.Background(), requestctx.New(requestctx.Fields{Username: "flow-user", UserID: "u-flow"}))
	updating := func(t *testing.T, prefix string) *batch[*flowSample] {
		t.Helper()
		req := &batch[*flowSample]{}
		for _, record := range createFlowSamples(ctx, t, uniqueFlowName(prefix), 2) {
			req.Items = append(req.Items, flowItem(record.GetID(), record.Name+" updated"))
		}
		return req
	}

	for _, unrecorded := range []struct {
		name string
		cfg  config.Audit
	}{
		{"a disabled audit reads nothing ahead of the write", config.Audit{}},
		{"an audit excluding batch updates reads nothing ahead of the write", config.Audit{Enabled: true, ExcludeOperations: []apiaction.Phase{apiaction.UpdateMany}}},
	} {
		t.Run(unrecorded.name, func(t *testing.T) {
			useAudit(t, unrecorded.cfg)
			req := updating(t, "update many unaudited")

			selects := captureSelects(t, flowSample{}.TableName())
			require.NoError(t, a.updateManyFlow(ctx, plainServiceContext, req))

			require.Len(t, selects(), 1, "the one read is the reload after the write")
		})
	}
	t.Run("an enabled audit reads the batch once more", func(t *testing.T) {
		useAudit(t, config.Audit{Enabled: true})
		req := updating(t, "update many audited")

		selects := captureSelects(t, flowSample{}.TableName())
		require.NoError(t, a.updateManyFlow(ctx, plainServiceContext, req))

		require.Len(t, selects(), 2, "the records as stored in one statement, then the reload after the write")
	})
}

func TestDeleteFlowReadsTheRecordOnlyForTheOperationLog(t *testing.T) {
	a := newAction[*flowSample, *flowSample, *flowSample]("flow-samples", apiaction.Delete)
	ctx := requestctx.WithMetadata(context.Background(), requestctx.New(requestctx.Fields{Username: "flow-user", UserID: "u-flow"}))

	t.Run("a disabled audit reads nothing", func(t *testing.T) {
		useAudit(t, config.Audit{})
		record := createFlowSamples(ctx, t, uniqueFlowName("delete unaudited"), 1)[0]

		selects := captureSelects(t, flowSample{}.TableName())
		require.NoError(t, a.deleteFlow(ctx, plainServiceContext, record.GetID()))

		require.Empty(t, selects())
	})
	t.Run("an enabled audit reads the record once and logs it", func(t *testing.T) {
		useAudit(t, config.Audit{Enabled: true})
		name := uniqueFlowName("delete audited")
		record := createFlowSamples(ctx, t, name, 1)[0]

		selects := captureSelects(t, flowSample{}.TableName())
		require.NoError(t, a.deleteFlow(ctx, plainServiceContext, record.GetID()))

		require.Len(t, selects(), 1)
		events := operationLogEvents(a, record.Name)
		require.Len(t, events, 1)
		require.Equal(t, record.GetID(), events[0].RecordID)
	})
	t.Run("a record preferring replicas is read from the primary", func(t *testing.T) {
		useReplica(t)
		useAudit(t, config.Audit{Enabled: true})
		ra := newAction[*replicaFlowSample, *replicaFlowSample, *replicaFlowSample]("replica-flow-samples", apiaction.Delete)
		record := &replicaFlowSample{Name: uniqueFlowName("delete from the primary")}
		require.NoError(t, database.Database[*replicaFlowSample](ctx).Create(record))

		require.NoError(t, ra.deleteFlow(ctx, plainServiceContext, record.GetID()), "a record the replica has not caught up on is the primary's to delete")

		require.ErrorIs(t, database.Database[*replicaFlowSample](ctx).WithReplica(false).Get(&replicaFlowSample{}, record.GetID()), database.ErrRecordNotFound)
		events := operationLogEvents(ra, record.Name)
		require.Len(t, events, 1, "the log carries the record as the primary holds it")
	})
}

func TestDeleteManyFlowRecordsTheDeletedRecordsWhenAudited(t *testing.T) {
	a := newAction[*flowSample, *flowSample, *flowSample]("flow-samples", apiaction.DeleteMany)
	ctx := requestctx.WithMetadata(context.Background(), requestctx.New(requestctx.Fields{Username: "flow-user", UserID: "u-flow"}))

	t.Run("a disabled audit reads nothing", func(t *testing.T) {
		useAudit(t, config.Audit{})
		stored := createFlowSamples(ctx, t, uniqueFlowName("delete many unaudited"), 2)
		req := batch[*flowSample]{IDs: []string{stored[0].GetID(), stored[1].GetID()}}

		selects := captureSelects(t, flowSample{}.TableName())
		require.NoError(t, a.deleteManyFlow(ctx, plainServiceContext, &req))

		require.Empty(t, selects())
	})
	t.Run("an enabled audit reads the batch once and logs the records", func(t *testing.T) {
		useAudit(t, config.Audit{Enabled: true})
		name := uniqueFlowName("delete many audited")
		stored := createFlowSamples(ctx, t, name, 2)
		req := batch[*flowSample]{IDs: []string{stored[0].GetID(), stored[1].GetID()}}

		selects := captureSelects(t, flowSample{}.TableName())
		require.NoError(t, a.deleteManyFlow(ctx, plainServiceContext, &req))

		require.Len(t, selects(), 1, "the batch reads the records it deletes in one statement")
		events := operationLogEvents(a, name)
		require.Len(t, events, 1)
		for _, record := range stored {
			require.Contains(t, string(events[0].Before), record.GetID())
			require.Contains(t, string(events[0].Before), record.Name, "the log carries the records as they were, not only their ids")
		}
		require.Empty(t, events[0].After, "a delete leaves nothing")
	})
	t.Run("records preferring replicas are read from the primary", func(t *testing.T) {
		useReplica(t)
		useAudit(t, config.Audit{Enabled: true})
		ra := newAction[*replicaFlowSample, *replicaFlowSample, *replicaFlowSample]("replica-flow-samples", apiaction.DeleteMany)
		name := uniqueFlowName("delete many from the primary")
		stored := []*replicaFlowSample{{Name: name + " 0"}, {Name: name + " 1"}}
		require.NoError(t, database.Database[*replicaFlowSample](ctx).Create(stored...))
		req := batch[*replicaFlowSample]{IDs: []string{stored[0].GetID(), stored[1].GetID()}}

		require.NoError(t, ra.deleteManyFlow(ctx, plainServiceContext, &req))

		events := operationLogEvents(ra, name)
		require.Len(t, events, 1, "the log carries the records as the primary holds them")
		for _, record := range stored {
			require.Contains(t, string(events[0].Before), record.Name)
		}
	})
}

// TestBatchFlowsRecordTheirItemsWhenAudited pins the operation log of the
// batch writes beside DeleteMany, each document the array of the batch's
// records: CreateMany logs the items as written, with nothing before them,
// and UpdateMany and PatchMany log the records as they were stored and as
// the write left them.
func TestBatchFlowsRecordTheirItemsWhenAudited(t *testing.T) {
	useAudit(t, config.Audit{Enabled: true})
	ctx := requestctx.WithMetadata(context.Background(), requestctx.New(requestctx.Fields{Username: "flow-user", UserID: "u-flow"}))

	t.Run("CreateMany", func(t *testing.T) {
		a := newAction[*flowSample, *flowSample, *flowSample]("flow-samples", apiaction.CreateMany)
		name := uniqueFlowName("create many audited")
		req := batch[*flowSample]{Items: []*flowSample{{Name: name + " 0"}, {Name: name + " 1"}}}

		require.NoError(t, a.createManyFlow(ctx, plainServiceContext, &req))

		events := operationLogEvents(a, name)
		require.Len(t, events, 1)
		require.Empty(t, events[0].Before)
		requireLoggedAs(t, req.Items, events[0].After)
		require.Equal(t, http.StatusOK, events[0].Status)
	})
	t.Run("UpdateMany", func(t *testing.T) {
		a := newAction[*flowSample, *flowSample, *flowSample]("flow-samples", apiaction.UpdateMany)
		name := uniqueFlowName("update many audited")
		req := batch[*flowSample]{}
		stored := createFlowSamples(ctx, t, name, 2)
		for _, record := range stored {
			req.Items = append(req.Items, flowItem(record.GetID(), record.Name+" updated"))
		}

		require.NoError(t, a.updateManyFlow(ctx, plainServiceContext, &req))

		events := operationLogEvents(a, name)
		require.Len(t, events, 1)
		requireLoggedAs(t, stored, events[0].Before)
		requireLoggedAs(t, req.Items, events[0].After)
	})
	t.Run("PatchMany", func(t *testing.T) {
		a := newAction[*flowSample, *flowSample, *flowSample]("flow-samples", apiaction.PatchMany)
		name := uniqueFlowName("patch many audited")
		req := batch[*flowSample]{}
		var fieldSets []patchFieldSet
		stored := createFlowSamples(ctx, t, name, 2)
		for _, record := range stored {
			req.Items = append(req.Items, flowItem(record.GetID(), record.Name+" patched"))
			fieldSets = append(fieldSets, patchFieldSet{"Name": {}})
		}

		patched, err := a.patchManyFlow(ctx, plainServiceContext, &req, fieldSets)
		require.NoError(t, err)

		events := operationLogEvents(a, name)
		require.Len(t, events, 1)
		requireLoggedAs(t, stored, events[0].Before)
		requireLoggedAs(t, patched.Items, events[0].After)
	})
}

// requireLoggedAs requires logged, a document of an event, to hold value as
// JSON.
func requireLoggedAs(t *testing.T, value any, logged json.RawMessage) {
	t.Helper()
	want, err := json.Marshal(value)
	require.NoError(t, err)
	require.JSONEq(t, string(want), string(logged))
}
