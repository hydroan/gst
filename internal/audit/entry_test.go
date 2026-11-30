package audit_test

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/audit"
	"github.com/hydroan/gst/internal/model"
	"github.com/stretchr/testify/require"
)

// entrySample is the record the entries of these tests are told about.
type entrySample struct {
	Name string `json:"name"`

	model.Base
}

func (entrySample) TableName() string { return "audit_entry_samples" }

// TestEntryCarriesWhatItIsTold pins what the code serving an operation tells
// its entry, and the event the sink is handed of it: the table and the id of
// the record named, the documents serialized as they were when told, and the
// annotations, the value an annotation was given last.
func TestEntryCarriesWhatItIsTold(t *testing.T) {
	sink, stored := keepingSink()
	recorder := newRecorder(t, &config.Audit{Enabled: true}, sink)
	ctx, entry := begun(context.Background(), audit.Event{Operation: apiaction.Update, Table: "the_table_of_the_action"})
	record := &entrySample{Name: "before"}
	record.SetID("s-1")

	entry.SetRecord(record)
	entry.SetBefore(record)
	storedBefore := encoded(t, record)
	record.Name = "after"
	entry.SetAfter(record)
	entry.Annotate("reason", "first")
	entry.Annotate("reason", "second")
	entry.Annotate("source", "upload")

	require.NoError(t, recorder.RecordOperation(ctx, entry, 200, ""))
	require.Len(t, *stored, 1)
	event := (*stored)[0]
	require.Equal(t, "audit_entry_samples", event.Table, "the record names its own table")
	require.Equal(t, "s-1", event.RecordID)
	require.JSONEq(t, storedBefore, string(event.Before), "a document is the record as it was when told, whatever became of it since")
	require.JSONEq(t, encoded(t, record), string(event.After))
	require.Equal(t, map[string]string{"reason": "second", "source": "upload"}, event.Annotations)
}

// TestPackageFunctionsTellTheEntryOfTheContext pins the functions a service
// calls: each tells the entry its context carries, and does nothing on a
// context carrying none, the context of an operation the log does not record,
// or on no context at all.
func TestPackageFunctionsTellTheEntryOfTheContext(t *testing.T) {
	sink, stored := keepingSink()
	recorder := newRecorder(t, &config.Audit{Enabled: true}, sink)
	ctx, entry := begun(context.Background(), audit.Event{Operation: apiaction.Create})
	record := &entrySample{Name: "created"}
	record.SetID("s-2")

	audit.SetRecord(ctx, record)
	audit.SetBefore(ctx, map[string]string{"state": "draft"})
	audit.SetAfter(ctx, record)
	audit.Annotate(ctx, "reason", "requested")

	require.NoError(t, recorder.RecordOperation(ctx, entry, 200, ""))
	require.Len(t, *stored, 1)
	event := (*stored)[0]
	require.Equal(t, "s-2", event.RecordID)
	require.JSONEq(t, `{"state":"draft"}`, string(event.Before))
	require.JSONEq(t, encoded(t, record), string(event.After))
	require.Equal(t, map[string]string{"reason": "requested"}, event.Annotations)

	var none context.Context
	for name, unrecorded := range map[string]context.Context{"a context carrying no entry": context.Background(), "no context": none} {
		t.Run(name, func(t *testing.T) {
			require.Nil(t, audit.FromContext(unrecorded))
			require.NotPanics(t, func() {
				audit.SetRecord(unrecorded, record)
				audit.SetBefore(unrecorded, record)
				audit.SetAfter(unrecorded, record)
				audit.Annotate(unrecorded, "reason", "requested")
			})
		})
	}
}

// TestEntryKeepsWhatItHoldsWhenToldNothing pins what tells an entry nothing:
// no record and no document, a nil one of either included — a nil pointer, a
// nil slice, a nil map, each of which would serialize as null — and a
// document that does not serialize. The entry keeps what it held.
func TestEntryKeepsWhatItHoldsWhenToldNothing(t *testing.T) {
	sink, stored := keepingSink()
	recorder := newRecorder(t, &config.Audit{Enabled: true}, sink)
	ctx, entry := begun(context.Background(), audit.Event{Operation: apiaction.Patch, Table: "audit_entry_samples", RecordID: "s-3"})
	entry.SetBefore(map[string]string{"name": "before"})
	entry.SetAfter(map[string]string{"name": "after"})

	var (
		missing *entrySample
		none    []*entrySample
		unset   map[string]string
	)
	entry.SetRecord(nil)
	entry.SetRecord(missing)
	entry.SetBefore(nil)
	entry.SetBefore(missing)
	entry.SetBefore(none)
	entry.SetAfter(missing)
	entry.SetAfter(unset)
	entry.SetAfter(make(chan int))

	require.NoError(t, recorder.RecordOperation(ctx, entry, 200, ""))
	event := (*stored)[0]
	require.Equal(t, "audit_entry_samples", event.Table)
	require.Equal(t, "s-3", event.RecordID)
	require.JSONEq(t, `{"name":"before"}`, string(event.Before))
	require.JSONEq(t, `{"name":"after"}`, string(event.After))
}

// TestNilEntryIsToldNothing pins the entry of an operation the log does not
// record: the code serving the operation tells it as it tells any, and
// nothing happens.
func TestNilEntryIsToldNothing(t *testing.T) {
	var entry *audit.Entry
	require.NotPanics(t, func() {
		entry.SetRecord(&entrySample{})
		entry.SetBefore("before")
		entry.SetAfter("after")
		entry.Annotate("reason", "requested")
	})

	sink, stored := keepingSink()
	recorder := newRecorder(t, &config.Audit{Enabled: true}, sink)
	require.NoError(t, recorder.RecordOperation(context.Background(), entry, 200, ""))
	require.Empty(t, *stored, "an operation with no entry reaches no sink")
}

// TestEntryIsToldFromSeveralGoroutines pins that a service may tell its entry
// from goroutines of its own: every annotation is kept, and the race detector
// finds no unguarded access.
func TestEntryIsToldFromSeveralGoroutines(t *testing.T) {
	const goroutines = 32
	sink, stored := keepingSink()
	recorder := newRecorder(t, &config.Audit{Enabled: true}, sink)
	ctx, entry := begun(context.Background(), audit.Event{Operation: apiaction.Create})

	var wg sync.WaitGroup
	for i := range goroutines {
		wg.Go(func() {
			audit.Annotate(ctx, "step-"+strconv.Itoa(i), "done")
			audit.SetAfter(ctx, map[string]int{"step": i})
		})
	}
	wg.Wait()

	require.NoError(t, recorder.RecordOperation(ctx, entry, 200, ""))
	require.Len(t, (*stored)[0].Annotations, goroutines)
	require.NotEmpty(t, (*stored)[0].After)
}

// TestRecordOperationEndsTheEvent pins what the recorder adds once the
// operation ended: the status and the message it is given, and how long the
// operation ran since its entry began. What the entry is told afterwards
// reaches no event already handed out.
func TestRecordOperationEndsTheEvent(t *testing.T) {
	sink, stored := keepingSink()
	recorder := newRecorder(t, &config.Audit{Enabled: true}, sink)
	began := time.Date(2026, time.November, 30, 8, 0, 0, 0, time.UTC)
	ctx, entry := begun(context.Background(), audit.Event{Operation: apiaction.Delete, Time: began})
	entry.Annotate("reason", "requested")
	const ran = 5 * time.Millisecond
	time.Sleep(ran)

	require.NoError(t, recorder.RecordOperation(ctx, entry, 409, "sample is in use"))
	entry.Annotate("late", "told once the operation ended")

	event := (*stored)[0]
	require.Equal(t, 409, event.Status)
	require.Equal(t, "sample is in use", event.Message)
	require.Equal(t, began, event.Time, "the instant the operation began is the one its entry began with")
	require.GreaterOrEqual(t, event.Duration, ran)
	require.Equal(t, map[string]string{"reason": "requested"}, event.Annotations)
}

// TestRecordOperationLeavesOutDocumentsPastWhatAnEventHolds pins the most an
// event holds of what an operation changed: Before and After together up to
// 100 KiB, the byte that fills it included. Documents past that are both left
// out, whichever of them is the large one, and the event says so; the rest of
// the event is recorded all the same.
func TestRecordOperationLeavesOutDocumentsPastWhatAnEventHolds(t *testing.T) {
	const held = 100 << 10
	// document returns a JSON document of size bytes, a string.
	document := func(size int) json.RawMessage {
		return json.RawMessage(`"` + strings.Repeat("a", size-2) + `"`)
	}

	for name, tt := range map[string]struct {
		before, after int
		truncated     bool
	}{
		"documents filling what an event holds": {before: held - 40<<10, after: 40 << 10},
		"a byte past it":                        {before: held - 40<<10, after: 40<<10 + 1, truncated: true},
		"one document past it on its own":       {before: 2, after: held + 1, truncated: true},
	} {
		t.Run(name, func(t *testing.T) {
			sink, stored := keepingSink()
			recorder := newRecorder(t, &config.Audit{Enabled: true}, sink)
			ctx, entry := begun(context.Background(), audit.Event{Operation: apiaction.UpdateMany, RecordID: "s-4"})
			entry.SetBefore(document(tt.before))
			entry.SetAfter(document(tt.after))
			entry.Annotate("reason", "requested")

			require.NoError(t, recorder.RecordOperation(ctx, entry, 200, ""))
			event := (*stored)[0]
			require.Equal(t, tt.truncated, event.Truncated)
			if tt.truncated {
				require.Empty(t, event.Before)
				require.Empty(t, event.After)
			} else {
				require.Len(t, event.Before, tt.before)
				require.Len(t, event.After, tt.after)
			}
			require.Equal(t, "s-4", event.RecordID)
			require.Equal(t, map[string]string{"reason": "requested"}, event.Annotations)
		})
	}
}

// begun returns a context carrying the entry of the operation event
// describes, and the entry.
func begun(ctx context.Context, event audit.Event) (context.Context, *audit.Entry) {
	ctx = audit.NewContext(ctx, event)
	return ctx, audit.FromContext(ctx)
}

// encoded returns value as the JSON document an entry keeps of it.
func encoded(t *testing.T, value any) string {
	t.Helper()

	data, err := json.Marshal(value)
	require.NoError(t, err)
	return string(data)
}
