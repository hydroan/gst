package audit

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestRegisterTakesOneSink pins what Register refuses while the registration
// is open: a nil sink, which would store nothing, and a second sink, which
// would make two records of the one log.
func TestRegisterTakesOneSink(t *testing.T) {
	openRegistration(t)

	require.PanicsWithValue(t, "audit: Register of a nil sink", func() { Register(nil) })

	Register(func(context.Context, Event) error { return nil })
	require.PanicsWithValue(t, "audit: Register of a second sink; the operation log is stored through one", func() {
		Register(func(context.Context, Event) error { return nil })
	})
}

// TestCloseRegistrationHandsOutTheSinkAndRefusesTheNext pins the moment the
// recorder is built: it is handed the registered sink, or none, and a sink
// registered afterwards, which it would never call, is refused.
func TestCloseRegistrationHandsOutTheSinkAndRefusesTheNext(t *testing.T) {
	t.Run("the registered sink", func(t *testing.T) {
		openRegistration(t)
		var stored []Event
		Register(func(_ context.Context, event Event) error {
			stored = append(stored, event)
			return nil
		})

		sink := CloseRegistration()

		require.NotNil(t, sink)
		require.NoError(t, sink(context.Background(), Event{Table: "samples"}))
		require.Equal(t, []Event{{Table: "samples"}}, stored, "the sink handed out is the one registered")
		require.PanicsWithValue(t, "audit: Register after the recorder was built; register the sink in a package init function", func() {
			Register(func(context.Context, Event) error { return nil })
		})
	})
	t.Run("no sink", func(t *testing.T) {
		openRegistration(t)

		require.Nil(t, CloseRegistration())
	})
}

// openRegistration empties and opens the registration until the test ends,
// when what the process had registered is back.
func openRegistration(t *testing.T) {
	t.Helper()

	mu.Lock()
	previous, wasClosed := registered, closed
	registered, closed = nil, false
	mu.Unlock()

	t.Cleanup(func() {
		mu.Lock()
		registered, closed = previous, wasClosed
		mu.Unlock()
	})
}
