package model

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// closedFirst, closedSecond and closedLate keep tables; closedEmpty keeps
// none.
type (
	closedFirst  struct{ Base }
	closedSecond struct{ Base }
	closedLate   struct{ Base }
	closedEmpty  struct{ Empty }
)

func (*closedFirst) TableName() string  { return "closed_firsts" }
func (*closedSecond) TableName() string { return "closed_seconds" }
func (*closedLate) TableName() string   { return "closed_lates" }

// TestCloseRegistrationHandsOutTheModelsAndRefusesTheNext pins the end of the
// registration: CloseRegistration returns the registered models in the order
// they registered, for their tables to be prepared, and a model keeping a
// table that registers afterwards panics, recorded nowhere, since nothing
// would prepare its table. A model keeping no table has none to miss.
func TestCloseRegistrationHandsOutTheModelsAndRefusesTheNext(t *testing.T) {
	registeredMu.Lock()
	models, closed := registeredModels, registrationClosed
	registeredModels, registrationClosed = nil, false
	registeredMu.Unlock()
	t.Cleanup(func() {
		registeredMu.Lock()
		defer registeredMu.Unlock()
		registeredModels, registrationClosed = models, closed
	})

	Register[*closedFirst]()
	Register[*closedSecond]()

	got := CloseRegistration()
	require.Len(t, got, 2)
	require.IsType(t, &closedFirst{}, got[0])
	require.IsType(t, &closedSecond{}, got[1])

	require.PanicsWithValue(t, "model: Register[*model.closedLate] after the tables of the registered models were prepared; register models in package init functions", func() {
		Register[*closedLate]()
	})
	require.NotPanics(t, func() { Register[*closedEmpty]() })
	require.Len(t, RegisteredModels(), 2)
}
