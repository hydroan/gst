package audit_test

import (
	"context"
	"testing"

	"github.com/hydroan/gst/audit"
	"github.com/hydroan/gst/config"
	internalaudit "github.com/hydroan/gst/internal/audit" //gst:import the test holds what the public package forwards against the internal original
	"github.com/hydroan/gst/internal/model"
	"github.com/stretchr/testify/require"
)

// forwarded keeps the events the sink registered below is handed.
var forwarded []audit.Event

// The sink registers from an init function, the way a project's own does:
// the registration is closed once the framework starts.
func init() {
	audit.Register(func(_ context.Context, event audit.Event) error {
		forwarded = append(forwarded, event)
		return nil
	})
}

// TestRegisterForwardsToTheSinkOfTheOperationLog pins the public package as
// a forwarder: the sink a project registers through it is the one the
// framework builds its recorder over, and the event it is handed is the
// framework's own type.
func TestRegisterForwardsToTheSinkOfTheOperationLog(t *testing.T) {
	sink := internalaudit.CloseRegistration()
	require.NotNil(t, sink)

	require.NoError(t, sink(context.Background(), internalaudit.Event{Table: "samples"}))
	require.Equal(t, []audit.Event{{Table: "samples"}}, forwarded)
}

// forwardSample is the record the functions below tell the log about.
type forwardSample struct {
	Name string `json:"name"`

	model.Base
}

func (forwardSample) TableName() string { return "audit_forward_samples" }

// TestTellingFunctionsForwardToTheEntryOfTheOperation pins the four functions
// a service tells the operation log through as forwarders: what each tells
// on a context is in the event of the operation the context belongs to, and
// on a context of no recorded operation each does nothing.
func TestTellingFunctionsForwardToTheEntryOfTheOperation(t *testing.T) {
	var stored []audit.Event
	recorder, err := internalaudit.New(&config.Audit{Enabled: true}, func(_ context.Context, event audit.Event) error {
		stored = append(stored, event)
		return nil
	})
	require.NoError(t, err)
	ctx := internalaudit.NewContext(context.Background(), internalaudit.Event{})
	record := &forwardSample{Name: "told"}
	record.SetID("f-1")

	audit.SetRecord(ctx, record)
	audit.SetBefore(ctx, map[string]string{"name": "before"})
	audit.SetAfter(ctx, map[string]string{"name": "after"})
	audit.Annotate(ctx, "reason", "requested")

	require.NoError(t, recorder.RecordOperation(ctx, internalaudit.FromContext(ctx), 200, ""))
	require.Len(t, stored, 1)
	require.Equal(t, "audit_forward_samples", stored[0].Table)
	require.Equal(t, "f-1", stored[0].RecordID)
	require.JSONEq(t, `{"name":"before"}`, string(stored[0].Before))
	require.JSONEq(t, `{"name":"after"}`, string(stored[0].After))
	require.Equal(t, map[string]string{"reason": "requested"}, stored[0].Annotations)

	require.NotPanics(t, func() {
		audit.SetRecord(context.Background(), record)
		audit.SetBefore(context.Background(), record)
		audit.SetAfter(context.Background(), record)
		audit.Annotate(context.Background(), "reason", "requested")
	})
}
