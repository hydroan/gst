package service

import (
	"maps"
	"testing"

	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/logger"
	"github.com/hydroan/gst/internal/model"
	"github.com/stretchr/testify/require"
)

// loggerTestRecord is the model of the services these tests register.
type loggerTestRecord struct {
	Name string
	model.Base
}

// pointerBaseService embeds Base by pointer: a shape gg gen never generates
// and rewrites to the value embedding wherever it finds one. The registry does
// not support it either, since logger injection cannot reach a Logger through
// a pointer field. The test below pins where that surfaces: at startup, as
// Init hands out the logger, and never on a request.
type pointerBaseService struct {
	*Base[*loggerTestRecord, *loggerTestRecord, *loggerTestRecord]
}

// TestInitPanicsOnAPointerEmbeddedBase covers a service embedding Base by
// pointer: its registration passes, and the bootstrap pass that hands every
// registered service the logger panics on it.
func TestInitPanicsOnAPointerEmbeddedBase(t *testing.T) {
	openRegistry(t)
	setServiceLogger(t, logger.Fallback("service"))
	RegisterInstance[*loggerTestRecord, *loggerTestRecord, *loggerTestRecord](
		apiaction.Phase("test_pointer_base"), "samples", &pointerBaseService{})

	require.Panics(t, func() { _ = Init() })
}

// TestInitHandsEveryServiceItsLoggerAndClosesTheRegistry pins what Init does
// with the registry: a service registered before it, from an init function,
// gets the service logger there and not as it registers, through both fields
// it is handed to, the Logger of the Base a struct in the generated form
// embeds and the Logger of a Base registered itself; and a service
// registering afterwards panics, registered nowhere, since the controllers
// have taken the services of their actions by then.
func TestInitHandsEveryServiceItsLoggerAndClosesTheRegistry(t *testing.T) {
	openRegistry(t)
	setServiceLogger(t, logger.Fallback("service"))
	phase := apiaction.Phase("test_init_closes_the_registry")
	registered := &valueBaseService{}
	bare := &Base[*loggerTestRecord, *loggerTestRecord, *loggerTestRecord]{}
	RegisterInstance[*loggerTestRecord, *loggerTestRecord, *loggerTestRecord](phase, "samples", registered)
	RegisterInstance[*loggerTestRecord, *loggerTestRecord, *loggerTestRecord](phase, "bare-samples", bare)
	require.Nil(t, registered.Logger)
	require.Nil(t, bare.Logger)

	require.NoError(t, Init())
	require.NotNil(t, registered.Logger)
	require.NotNil(t, bare.Logger)

	require.PanicsWithValue(t, `service: register of route "late" phase "test_init_closes_the_registry" after Init; register services in package init functions`, func() {
		RegisterInstance[*loggerTestRecord, *loggerTestRecord, *loggerTestRecord](phase, "late", &valueBaseService{})
	})
	_, err := Lookup[*loggerTestRecord, *loggerTestRecord, *loggerTestRecord](Key(phase, "late"))
	require.ErrorIs(t, err, errNotRegistered)
	require.NoError(t, Init(), "a second pass does nothing")
}

// openRegistry opens the registry for one test, whatever ran before it, and
// puts the services and the closing back as the test found them.
func openRegistry(t *testing.T) {
	t.Helper()

	mu.Lock()
	kept, closed := maps.Clone(services), initialized
	initialized = false
	mu.Unlock()
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		services, initialized = kept, closed
	})
}

// setServiceLogger sets logger.Service for one test and restores it after.
func setServiceLogger(t *testing.T, l gst.Logger) {
	t.Helper()

	previous := logger.Service
	logger.Service = l
	t.Cleanup(func() { logger.Service = previous })
}

// valueBaseService embeds Base by value, the shape gg gen generates.
type valueBaseService struct {
	Base[*loggerTestRecord, *loggerTestRecord, *loggerTestRecord]
}
