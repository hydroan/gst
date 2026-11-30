package audit_test

import (
	"context"
	"testing"

	"github.com/hydroan/gst/audit"
	internalaudit "github.com/hydroan/gst/internal/audit"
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
