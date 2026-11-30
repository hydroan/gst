package module

import (
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/model"
	"github.com/hydroan/gst/internal/service"
	"github.com/stretchr/testify/require"
)

// TestResourceRoute pins the phase-to-route layout shared by service
// registration and router registration: both derive the registry key from this
// route, so a drift between them would silently detach services from their
// handlers. It is the layout gg gen registers a generated project's routes by
// (see apiaction.RouteSuffix), Import, Export and SSE included.
func TestResourceRoute(t *testing.T) {
	cases := []struct {
		phase apiaction.Phase
		want  string
	}{
		{apiaction.Create, "samples"},
		{apiaction.List, "samples"},
		{apiaction.SSE, "samples"},
		{apiaction.Delete, "samples/:id"},
		{apiaction.Update, "samples/:id"},
		{apiaction.Patch, "samples/:id"},
		{apiaction.Get, "samples/:id"},
		{apiaction.CreateMany, "samples/batch"},
		{apiaction.DeleteMany, "samples/batch"},
		{apiaction.UpdateMany, "samples/batch"},
		{apiaction.PatchMany, "samples/batch"},
		{apiaction.Import, "samples/import"},
		{apiaction.Export, "samples/export"},
	}
	for _, c := range cases {
		require.Equal(t, c.want, resourceRoute("samples", "id", c.phase), "phase %s", c.phase)
	}
}

// TestResourceAndExactRefuseAPhaseWithoutAnHTTPRoute pins that a phase no HTTP
// route serves, a hook phase, is refused where the module declares it, by
// name, instead of registering a service that no route reaches, and that
// every action is taken, the Stream among them.
func TestResourceAndExactRefuseAPhaseWithoutAnHTTPRoute(t *testing.T) {
	require.PanicsWithValue(t, "module.Resource: phase delete_after has no HTTP route", func() { Resource(apiaction.List, apiaction.DeleteAfter) })
	require.PanicsWithValue(t, "module.Exact: phase create_before has no HTTP route", func() { Exact(apiaction.CreateBefore) })
	require.NotPanics(t, func() { Resource(apiaction.Import, apiaction.Export, apiaction.SSE) })
	require.NotPanics(t, func() { Exact(apiaction.Stream) })
}

// useSample is the service of the module the tests of Use register.
type useSample struct {
	service.Base[*model.Empty, *model.Empty, *model.Empty]
}

// useRoutes numbers the routes the tests of Use register: the service
// registry refuses a second service under one route and phase, and a test
// run again in one process registers again.
var useRoutes atomic.Int64

func nextUseRoute() string {
	return fmt.Sprintf("module-use/%d", useRoutes.Add(1))
}

// keepRegistration puts the queued routes and the closed registration back
// as the test found them.
func keepRegistration(t *testing.T) {
	t.Helper()
	queued, closed := mounts, initialized
	t.Cleanup(func() { mounts, initialized = queued, closed })
}

// TestUseRegistersTheServiceAtOnceAndQueuesTheRouteForInit pins when a module
// registers what: its service, and its model, as Use is called, from the
// package init function the registration belongs in, and its routes, one a
// phase, when Init runs, the router groups a route mounts on being built only
// then.
func TestUseRegistersTheServiceAtOnceAndQueuesTheRouteForInit(t *testing.T) {
	keepRegistration(t)
	mounts = nil
	route := nextUseRoute()

	Use(NewWrapper[*model.Empty, *model.Empty, *model.Empty](route, "id", true, &useSample{}), Exact(apiaction.Create, apiaction.Delete))

	for _, phase := range []apiaction.Phase{apiaction.Create, apiaction.Delete} {
		svc, err := service.Lookup[*model.Empty, *model.Empty, *model.Empty](service.Key(phase, route))
		require.NoError(t, err)
		require.IsType(t, &useSample{}, svc)
	}
	require.Len(t, mounts, 2)
}

// TestInitMountsTheQueuedRoutesInOrderAndClosesTheRegistration pins what Init
// does with what Use queued: the routes mount in the order the modules
// registered, and a module registering afterwards panics, registering
// nothing, where its routes would never be mounted.
func TestInitMountsTheQueuedRoutesInOrderAndClosesTheRegistration(t *testing.T) {
	keepRegistration(t)
	var mounted []string
	mounts = []func(){
		func() { mounted = append(mounted, "first") },
		func() { mounted = append(mounted, "second") },
	}

	require.NoError(t, Init())

	require.Equal(t, []string{"first", "second"}, mounted)
	route := nextUseRoute()
	require.PanicsWithValue(t, fmt.Sprintf("module: Use of route %q after Init; register modules in package init functions", apiaction.APIPath(route)), func() {
		Use(NewWrapper[*model.Empty, *model.Empty, *model.Empty](route, "id", true, &useSample{}), Exact(apiaction.Create))
	})
	_, err := service.Lookup[*model.Empty, *model.Empty, *model.Empty](service.Key(apiaction.Create, route))
	require.Error(t, err)
	require.Empty(t, mounts)
}
