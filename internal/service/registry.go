package service

import (
	"fmt"
	"reflect"
	"strings"
	"sync"

	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/gst"
)

// services holds the registered services under their keys (see Key).
// initialized is set by Init, which closes the registry: the controllers
// take the service of an action once, so one registering afterwards would
// never be run.
var (
	mu          sync.RWMutex
	services    = make(map[string]any)
	initialized bool
)

// RegisterInstance registers a concrete service instance for the route and
// phase.
//
// The route names the one the HTTP layer registers the matching handler
// under, spelled either way apiaction.APIPath accepts, because Key derives the
// registry key from the path the route is served at and the controller
// handlers resolve services through that key. An empty route panics.
//
// Registering a second service under one route and phase panics: a silent
// overwrite would dispatch requests to the wrong service, which is exactly
// the failure mode the route-derived key exists to prevent.
//
// RegisterInstance preserves any preconfigured fields on svc. If svc is a
// non-pointer value, the registry stores a pointer copy so controller lookups
// always work with pointer service instances.
//
// A package init function calls it, through Register for the services of a
// project and through module.Use for a module's. Once Init has run the
// registry is closed, and a registration panics, as does one under a phase
// that is no action: a hook phase is served by the service of its action.
func RegisterInstance[M gst.Model, REQ gst.Request, RSP gst.Response](phase apiaction.Phase, route string, svc gst.Service[M, REQ, RSP]) {
	if svc == nil {
		return
	}
	route = strings.TrimSpace(route)
	if len(route) == 0 {
		panic("service: register requires a non-empty route")
	}
	// A service is looked up under the action of a route and under nothing
	// else: under a hook phase, or a value that is no phase, it would be
	// stored where no request ever looks.
	if phase.HTTPMethod() == "" {
		panic(fmt.Sprintf("service: register of route %q: no service is registered under the phase %s; a hook phase is served by the service of its action", route, phase.Name()))
	}

	val := reflect.ValueOf(svc)
	if !val.IsValid() {
		return
	}
	var stored any = svc
	if val.Kind() == reflect.Pointer && val.IsNil() {
		stored = reflect.New(val.Type().Elem()).Interface()
	} else if val.Kind() != reflect.Pointer {
		ptr := reflect.New(val.Type())
		ptr.Elem().Set(val)
		stored = ptr.Interface()
	}

	mu.Lock()
	defer mu.Unlock()

	if initialized {
		panic(fmt.Sprintf("service: register of route %q phase %q after Init; register services in package init functions", route, phase))
	}
	key := Key(phase, route)
	if existing, ok := services[key]; ok {
		panic(fmt.Sprintf("service: duplicate service registration for route %q phase %q: %T is already registered, cannot register %T", route, phase, existing, stored))
	}

	services[key] = stored
}

// Register registers the service type S for the route and phase, the
// registration service.Register forwards to: S is normally a pointer to a
// struct type embedding Base, and a fresh pointer instance of it is stored.
// A pointer to any concrete type that satisfies the constraint implements the
// service interface, so only an interface type argument fails, with a panic:
// it names no service to dispatch to, and registering nothing in its place
// would leave the route on the built-in handling without a word.
func Register[S gst.Service[M, REQ, RSP], M gst.Model, REQ gst.Request, RSP gst.Response](phase apiaction.Phase, route string) {
	typ := reflect.TypeFor[S]()
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	svc, ok := reflect.TypeAssert[gst.Service[M, REQ, RSP]](reflect.New(typ))
	if !ok {
		panic(fmt.Sprintf("service: register of route %q phase %q requires a concrete service type, not the interface %s", route, phase, typ))
	}
	RegisterInstance[M, REQ, RSP](phase, route, svc)
}

// Key returns the registry key of the route and phase: the path the route
// is served at (see apiaction.APIPath) and the phase, so registration and
// resolution agree however either side spells the route, with or without
// the prefix or stray whitespace. A blank route, which RegisterInstance
// refuses, keys no service, not even one registered on the root of the
// prefix: the key of a handler built without a route resolves none.
//
// The key deliberately carries no type information: Go type aliases collapse
// distinct request/response declarations into one type, so a type-derived key
// cannot tell two actions apart. The route is unique per action by HTTP
// routing rules, which makes route plus phase a collision-free identity.
func Key(phase apiaction.Phase, route string) string {
	if route = strings.TrimSpace(route); route != "" {
		route = apiaction.APIPath(route)
	}
	return route + "|" + string(phase)
}
