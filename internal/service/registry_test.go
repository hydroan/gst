package service_test

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/model"
	"github.com/hydroan/gst/internal/service"
	"github.com/stretchr/testify/require"
)

// testRecord is a second fixture model so type-mismatch tests can resolve a
// registered service with different type parameters.
type testRecord struct {
	Name string
	model.Base
}

func TestRegisterAndResolve(t *testing.T) {
	type svc struct {
		service.Base[*testUser, *testUser, *testUser]
	}

	registered := &svc{}
	route := newRoute("register-and-resolve")

	service.RegisterInstance[*testUser, *testUser, *testUser](apiaction.Create, route, registered)
	resolved := service.Resolve[*testUser, *testUser, *testUser](service.Key(apiaction.Create, route))

	require.Same(t, registered, resolved)
}

// TestKeyOfABlankRouteResolvesNoService pins what the controller relies on
// for a handler built without a route: its key names no service, not even
// one registered on the root of the API prefix, the path a blank route
// would otherwise be served at.
func TestKeyOfABlankRouteResolvesNoService(t *testing.T) {
	type svc struct {
		service.Base[*testUser, *testUser, *testUser]
	}

	// The root has one route, so a repeated run registers on it once.
	rootRegistered.Do(func() {
		service.RegisterInstance[*testUser, *testUser, *testUser](apiaction.Create, "/", &svc{})
	})
	resolved := service.Resolve[*testUser, *testUser, *testUser](service.Key(apiaction.Create, ""))

	_, ok := resolved.(*service.Base[*testUser, *testUser, *testUser])
	require.True(t, ok)
}

func TestResolveReturnsBaseWhenServiceMissing(t *testing.T) {
	key := service.Key(apiaction.Create, newRoute("missing-service"))
	resolved := service.Resolve[*testUser, *testUser, *testUser](key)

	_, ok := resolved.(*service.Base[*testUser, *testUser, *testUser])
	require.True(t, ok)
}

// TestRegisterKeysByRoute guards against silent overwrites: two services
// sharing one model/request/response type tuple (as type aliases collapse
// distinct declarations into one type) must dispatch independently when they
// are registered under different routes.
func TestRegisterKeysByRoute(t *testing.T) {
	type startSvc struct {
		service.Base[*testUser, *testUser, *testUser]
	}
	type stopSvc struct {
		service.Base[*testUser, *testUser, *testUser]
	}

	route := newRoute("keys-by-route")
	start := &startSvc{}
	stop := &stopSvc{}

	service.RegisterInstance[*testUser, *testUser, *testUser](apiaction.Create, route+"/:id/start", start)
	service.RegisterInstance[*testUser, *testUser, *testUser](apiaction.Create, route+"/:id/stop", stop)

	require.Same(t, start, service.Resolve[*testUser, *testUser, *testUser](service.Key(apiaction.Create, route+"/:id/start")))
	require.Same(t, stop, service.Resolve[*testUser, *testUser, *testUser](service.Key(apiaction.Create, route+"/:id/stop")))
}

// TestRegisterPanicsOnDuplicateRouteAndPhase pins the fail-fast contract: a
// second registration under one route and phase must panic at startup instead
// of silently overwriting the first service.
func TestRegisterPanicsOnDuplicateRouteAndPhase(t *testing.T) {
	type svc struct {
		service.Base[*testUser, *testUser, *testUser]
	}

	route := newRoute("duplicate")
	service.RegisterInstance[*testUser, *testUser, *testUser](apiaction.Create, route, &svc{})

	require.Panics(t, func() {
		service.RegisterInstance[*testUser, *testUser, *testUser](apiaction.Create, route, &svc{})
	})
}

func TestRegisterPanicsOnEmptyRoute(t *testing.T) {
	type svc struct {
		service.Base[*testUser, *testUser, *testUser]
	}

	require.Panics(t, func() {
		service.RegisterInstance[*testUser, *testUser, *testUser](apiaction.Create, "  ", &svc{})
	})
}

// TestRegisterPanicsOnAPhaseThatIsNoAction pins that a service is registered
// under an action and nothing else: under a hook phase, which is a method of
// the service of its action, or under a value that is no phase, the service
// would be stored where no request ever looks, so the registration panics.
func TestRegisterPanicsOnAPhaseThatIsNoAction(t *testing.T) {
	type svc struct {
		service.Base[*testUser, *testUser, *testUser]
	}

	for _, tt := range []struct {
		phase apiaction.Phase
		name  string
	}{
		{apiaction.CreateBefore, "CreateBefore"},
		{apiaction.Phase("sample"), "Sample"},
	} {
		require.PanicsWithValue(t,
			`service: register of route "no-action-samples": no service is registered under the phase `+tt.name+`; a hook phase is served by the service of its action`,
			func() {
				service.RegisterInstance[*testUser, *testUser, *testUser](tt.phase, "no-action-samples", &svc{})
			})
	}
}

// TestResolveReturnsBaseOnTypeMismatch covers the wiring-bug path opened by
// the type-free key: a hand-written registration can disagree with the
// resolving handler's type parameters, and the mismatch must degrade to the
// no-op Base instead of panicking mid-request.
func TestResolveReturnsBaseOnTypeMismatch(t *testing.T) {
	type svc struct {
		service.Base[*testUser, *testUser, *testUser]
	}

	route := newRoute("resolve-type-mismatch")
	service.RegisterInstance[*testUser, *testUser, *testUser](apiaction.Create, route, &svc{})

	var resolved any
	require.NotPanics(t, func() {
		resolved = service.Resolve[*testRecord, *testRecord, *testRecord](service.Key(apiaction.Create, route))
	})
	_, ok := resolved.(*service.Base[*testRecord, *testRecord, *testRecord])
	require.True(t, ok, "type mismatch should degrade to the no-op Base")
}

// TestLookupAnswersWhatIsRegisteredForTheTypes pins Lookup: the service
// registered under the key when it serves the types asked for, and an error
// telling which of the two went wrong otherwise, none registered or one
// registered for other types.
func TestLookupAnswersWhatIsRegisteredForTheTypes(t *testing.T) {
	type svc struct {
		service.Base[*testUser, *testUser, *testUser]
	}

	route := newRoute("lookup")
	registered := &svc{}
	service.RegisterInstance[*testUser, *testUser, *testUser](apiaction.Create, route, registered)

	found, err := service.Lookup[*testUser, *testUser, *testUser](service.Key(apiaction.Create, route))
	require.NoError(t, err)
	require.Same(t, registered, found)

	_, err = service.Lookup[*testUser, *testUser, *testUser](service.Key(apiaction.Create, newRoute("lookup-others")))
	require.EqualError(t, err, "no service is registered for it")

	_, err = service.Lookup[*testRecord, *testRecord, *testRecord](service.Key(apiaction.Create, route))
	require.ErrorContains(t, err, "the one registered, *service_test.svc")
	require.ErrorContains(t, err, "serves other types than the route's")
}

// routeSeq numbers the routes the tests register under. The registry refuses
// a second registration of one route and phase and lives as long as the
// process, so a repeated run (go test -count) registers under routes of its
// own.
var routeSeq atomic.Int64

// newRoute returns a route named after name that no earlier registration of
// the process used.
func newRoute(name string) string {
	return fmt.Sprintf("%s-%d", name, routeSeq.Add(1))
}

// rootRegistered registers the one service of the root route once a process.
var rootRegistered sync.Once
