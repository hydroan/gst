package httpclient_test

import (
	"context"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/hydroan/gst/httpclient"
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/execctx"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/model"
	"github.com/hydroan/gst/internal/router"
	"github.com/hydroan/gst/internal/testutil"
	"github.com/stretchr/testify/require"
)

var baseURL = testutil.BaseURL()

const recordPath = "/api/test-record"

// TestRecord is the neutral fixture model the client end-to-end tests run
// against; the routes below expose every standard action for it.
type TestRecord struct {
	Name string `json:"name,omitempty"`
	Note string `json:"note,omitempty"`
	Tag  string `json:"tag,omitempty"`

	model.Query
	model.Base
}

func (r *TestRecord) TableName() string {
	return "test_records"
}

func (r *TestRecord) Purge() bool { return true }

func TestMain(m *testing.M) {
	testutil.Run(m, testutil.Server{
		Register: func() { model.Register[*TestRecord]() },
		Routes: func() error {
			router.Register[*TestRecord, *TestRecord, *TestRecord](router.Auth(), "test-record", nil, apiaction.Create)
			router.Register[*TestRecord, *TestRecord, *TestRecord](router.Auth(), "test-record/:id", &gst.ControllerConfig[*TestRecord]{ParamName: "id"}, apiaction.Delete)
			router.Register[*TestRecord, *TestRecord, *TestRecord](router.Auth(), "test-record/:id", &gst.ControllerConfig[*TestRecord]{ParamName: "id"}, apiaction.Update)
			router.Register[*TestRecord, *TestRecord, *TestRecord](router.Auth(), "test-record/:id", &gst.ControllerConfig[*TestRecord]{ParamName: "id"}, apiaction.Patch)
			router.Register[*TestRecord, *TestRecord, *TestRecord](router.Auth(), "test-record", nil, apiaction.List)
			router.Register[*TestRecord, *TestRecord, *TestRecord](router.Auth(), "test-record/:id", &gst.ControllerConfig[*TestRecord]{ParamName: "id"}, apiaction.Get)
			router.Register[*TestRecord, *TestRecord, *TestRecord](router.Auth(), "test-record/batch", nil, apiaction.CreateMany)
			router.Register[*TestRecord, *TestRecord, *TestRecord](router.Auth(), "test-record/batch", nil, apiaction.DeleteMany)
			router.Register[*TestRecord, *TestRecord, *TestRecord](router.Auth(), "test-record/batch", nil, apiaction.UpdateMany)
			router.Register[*TestRecord, *TestRecord, *TestRecord](router.Auth(), "test-record/batch", nil, apiaction.PatchMany)

			return nil
		},
	})
}

// newRecordID returns an id unique to this test binary run.
func newRecordID(prefix string) string {
	return prefix + "_" + strconv.FormatInt(time.Now().UnixNano(), 36)
}

func TestClientStandardActionsRoundTrip(t *testing.T) {
	cli, err := httpclient.New(baseURL)
	require.NoError(t, err)

	id := newRecordID("standard")
	record := &TestRecord{Name: "sample-a", Note: "note-1", ID: id}

	created, err := cli.Post[TestRecord](t.Context(), recordPath, record)
	require.NoError(t, err)
	require.Equal(t, id, created.ID)
	require.Equal(t, "sample-a", created.Name)

	got, err := cli.Get[TestRecord](t.Context(), recordPath+"/"+id)
	require.NoError(t, err)
	require.Equal(t, "sample-a", got.Name)
	require.Equal(t, "note-1", got.Note)

	_, err = cli.Put[TestRecord](t.Context(), recordPath+"/"+id, &TestRecord{Name: "sample-b", ID: id})
	require.NoError(t, err)

	got, err = cli.Get[TestRecord](t.Context(), recordPath+"/"+id)
	require.NoError(t, err)
	require.Equal(t, "sample-b", got.Name)
	// A full update replaces the row, so the note written at create is gone.
	require.Empty(t, got.Note)

	patched, err := cli.Patch[TestRecord](t.Context(), recordPath+"/"+id, &TestRecord{Tag: "tag-1", ID: id})
	require.NoError(t, err)
	require.Equal(t, "tag-1", patched.Tag)
	// A partial update keeps the fields it does not name.
	require.Equal(t, "sample-b", patched.Name)

	_, err = cli.Delete[struct{}](t.Context(), recordPath+"/"+id, nil)
	require.NoError(t, err)

	// The database layer answers existence, so a vanished record renders the
	// framework's 404 with its fixed message instead of the driver's own text.
	_, err = cli.Get[TestRecord](t.Context(), recordPath+"/"+id)
	testutil.RequireError(t, err, http.StatusNotFound, "The requested resource was not found.")
}

func TestClientListQueryOptions(t *testing.T) {
	cli, err := httpclient.New(baseURL)
	require.NoError(t, err)

	ids := make([]string, 0, 3)
	for i := range 3 {
		id := newRecordID("list" + strconv.Itoa(i))
		_, createErr := cli.Post[TestRecord](t.Context(), recordPath, &TestRecord{Name: "list-sample", ID: id})
		require.NoError(t, createErr)
		ids = append(ids, id)
	}
	t.Cleanup(func() {
		_, cleanupErr := cli.Delete[struct{}](context.Background(), recordPath+"/batch", httpclient.BatchIDs(ids))
		require.NoError(t, cleanupErr)
	})

	list, err := cli.Get[httpclient.ListResult[*TestRecord]](t.Context(), recordPath,
		httpclient.WithPage(1, 2), httpclient.WithSortBy("created_at desc"))
	require.NoError(t, err)
	require.Len(t, list.Items, 2)
	require.GreaterOrEqual(t, list.Total, 3)
}

func TestClientBatchRoundTrip(t *testing.T) {
	cli, err := httpclient.New(baseURL)
	require.NoError(t, err)

	id1 := newRecordID("batch_a")
	id2 := newRecordID("batch_b")
	records := []*TestRecord{
		{Name: "batch-sample", ID: id1},
		{Name: "batch-sample", ID: id2},
	}

	_, err = cli.Post[struct{}](t.Context(), recordPath+"/batch", httpclient.BatchItems(records))
	require.NoError(t, err)

	got, err := cli.Get[TestRecord](t.Context(), recordPath+"/"+id1)
	require.NoError(t, err)
	require.Equal(t, "batch-sample", got.Name)

	records[0].Note = "batch-note"
	records[1].Note = "batch-note"
	_, err = cli.Put[struct{}](t.Context(), recordPath+"/batch", httpclient.BatchItems(records))
	require.NoError(t, err)

	got, err = cli.Get[TestRecord](t.Context(), recordPath+"/"+id2)
	require.NoError(t, err)
	require.Equal(t, "batch-note", got.Note)

	_, err = cli.Delete[struct{}](t.Context(), recordPath+"/batch", httpclient.BatchIDs([]string{id1, id2}))
	require.NoError(t, err)

	_, err = cli.Get[TestRecord](t.Context(), recordPath+"/"+id1)
	testutil.RequireError(t, err, http.StatusNotFound, "The requested resource was not found.")
}

func TestClientRejectionCarriesEnvelope(t *testing.T) {
	cli, err := httpclient.New(baseURL)
	require.NoError(t, err)

	_, err = cli.Get[TestRecord](t.Context(), recordPath+"/absent-record-id")
	var respErr *httpclient.Error
	require.ErrorAs(t, err, &respErr)
	require.Equal(t, http.StatusNotFound, respErr.StatusCode)
	require.NotEmpty(t, respErr.Msg)
	require.NotEmpty(t, respErr.TraceID)
}

func TestClientEnvelopeCompleteness(t *testing.T) {
	// The one place asserting envelope integrity (TraceID present on success)
	// so the module tests do not have to repeat it per case.
	cli, err := httpclient.New(baseURL)
	require.NoError(t, err)

	resp, err := cli.Do(t.Context(), http.MethodGet, recordPath, nil)
	require.NoError(t, err)
	require.NotEmpty(t, resp.TraceID)

	// The server continues the trace the call belongs to: the trace id
	// stamped on the context, a W3C trace id, is the trace id of the answer.
	const traceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	resp, err = cli.Do(execctx.WithTraceID(t.Context(), traceID), http.MethodGet, recordPath, nil)
	require.NoError(t, err)
	require.Equal(t, traceID, resp.TraceID)
}
