package audit

import (
	"context"
	"encoding/json"
	"maps"
	"reflect"
	"sync"
	"time"

	"github.com/hydroan/gst/internal/gst"
)

// maxDocumentsSize is the most an event holds of what an operation changed,
// Before and After together, in bytes. An entry is told whole records, and a
// batch or a service tells as many as it writes: without a bound, an
// operation repeated would grow the log faster than the tables it writes.
// Documents past the bound are left out of the event, which says so (see
// Event.Truncated).
const maxDocumentsSize = 100 << 10

// Entry is the event of an operation that has not ended. The controller
// begins one for an operation the log records (see NewContext), with what
// the request tells of it; the code serving the operation — the flow, its
// hooks, the service — tells it the record the operation is about, what was
// stored before it and what it left, and annotates it; and the Recorder hands
// the event to the sink once the operation ended (see
// Recorder.RecordOperation).
//
// A nil Entry is the entry of an operation the log does not record: every
// method does nothing on it, so the code serving an operation tells the log
// of it the same way whether the log records it or not. An Entry is safe for
// concurrent use: a service may tell it from goroutines of its own.
type Entry struct {
	// began is when the entry began, what the duration of the event is
	// measured from.
	began time.Time

	// mu guards event.
	mu    sync.Mutex
	event Event
}

// entryKey keys the entry a context carries.
type entryKey struct{}

// NewContext returns a context carrying a new entry of the operation event
// describes, begun now: what runs on the context tells the entry of the
// operation through the functions of this package (see Annotate), and
// FromContext returns the entry.
func NewContext(ctx context.Context, event Event) context.Context {
	return context.WithValue(ctx, entryKey{}, &Entry{began: time.Now(), event: event})
}

// FromContext returns the entry ctx carries, and nil when it carries none:
// the context of an operation the log does not record, or of no operation at
// all.
func FromContext(ctx context.Context) *Entry {
	if ctx == nil {
		return nil
	}
	entry, _ := ctx.Value(entryKey{}).(*Entry)
	return entry
}

// SetRecord tells the entry the record the operation is about: the table and
// the id of record, which take the place of the table of the action's model
// and of the id the request named. No record, a nil one included (see
// absent), tells nothing.
func (e *Entry) SetRecord(record gst.Model) {
	if e == nil || absent(record) {
		return
	}
	table, id := record.TableName(), record.GetID()

	e.mu.Lock()
	defer e.mu.Unlock()
	e.event.Table, e.event.RecordID = table, id
}

// SetBefore tells the entry what was stored before the operation, a record or
// the records of a batch, serialized as it is now: what becomes of stored
// afterwards changes nothing of the document. No value, a nil one included
// (see absent), and one that does not serialize, tells nothing. The event
// holds the document as long as it and the one of SetAfter fit what an event
// holds (see maxDocumentsSize).
func (e *Entry) SetBefore(stored any) {
	if data := e.document(stored); data != nil {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.event.Before = data
	}
}

// SetAfter tells the entry what the operation left, a record or the records
// of a batch, serialized as it is now. No value, a nil one included (see
// absent), and one that does not serialize, tells nothing.
func (e *Entry) SetAfter(left any) {
	if data := e.document(left); data != nil {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.event.After = data
	}
}

// document returns value as the JSON document the entry keeps of it, and nil
// for an entry that keeps none, for no value (see absent) and for one that
// does not serialize.
func (e *Entry) document(value any) json.RawMessage {
	if e == nil || absent(value) {
		return nil
	}
	data, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	return data
}

// absent reports whether value is no value: nil, or a nil pointer, slice or
// map, which a variable that was never set hands over and which would
// serialize as null. What the entry is told of an operation is told by a
// value there is: an absent one tells nothing, and leaves what the entry
// holds as it is.
func absent(value any) bool {
	if value == nil {
		return true
	}
	switch reflected := reflect.ValueOf(value); reflected.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Map:
		return reflected.IsNil()
	}
	return false
}

// Annotate tells the entry one more thing of the operation, value under key.
// A key annotated again holds the value it was given last.
func (e *Entry) Annotate(key, value string) {
	if e == nil {
		return
	}

	e.mu.Lock()
	defer e.mu.Unlock()
	if e.event.Annotations == nil {
		e.event.Annotations = make(map[string]string)
	}
	e.event.Annotations[key] = value
}

// ended returns the event of the entry as the operation ended, with status
// and message, having run since the entry began, and without its documents
// when they hold more together than maxDocumentsSize. The event shares
// nothing the entry may still be told: its annotations are a copy, and a
// document told later replaces the one the event holds rather than changing
// it.
func (e *Entry) ended(status int, message string) Event {
	e.mu.Lock()
	defer e.mu.Unlock()

	event := e.event
	event.Duration = time.Since(e.began)
	event.Status, event.Message = status, message
	event.Annotations = maps.Clone(e.event.Annotations)
	if len(event.Before)+len(event.After) > maxDocumentsSize {
		event.Before, event.After, event.Truncated = nil, nil, true
	}
	return event
}

// SetRecord tells the operation log the record the operation ctx belongs to
// is about (see Entry.SetRecord). It does nothing when the log does not
// record the operation.
func SetRecord(ctx context.Context, record gst.Model) { FromContext(ctx).SetRecord(record) }

// SetBefore tells the operation log what was stored before the operation ctx
// belongs to (see Entry.SetBefore). It does nothing when the log does not
// record the operation.
func SetBefore(ctx context.Context, stored any) { FromContext(ctx).SetBefore(stored) }

// SetAfter tells the operation log what the operation ctx belongs to left
// (see Entry.SetAfter). It does nothing when the log does not record the
// operation.
func SetAfter(ctx context.Context, left any) { FromContext(ctx).SetAfter(left) }

// Annotate tells the operation log one more thing of the operation ctx
// belongs to, value under key (see Entry.Annotate). It does nothing when the
// log does not record the operation.
func Annotate(ctx context.Context, key, value string) { FromContext(ctx).Annotate(key, value) }
