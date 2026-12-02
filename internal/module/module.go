// Package module registers a module with the framework: its model, its service
// and the HTTP routes of its actions.
//
// A module is a model, the service holding its business logic, and the route
// its actions are served at. A module package registers each of its
// resources from its Register function:
//
//	module.Use(
//	    module.NewWrapper("/samples", false, &SampleService{}),
//	    module.Resource(apiaction.Create, apiaction.List, apiaction.Get),
//	)
//
// NewWrapper names the route, whether it is served without authentication,
// and the service, a service.Base when none is given; Resource and Exact
// name the actions served and the layout of their routes.
//
// Route paths are normalized (leading slashes and "api/" prefix are removed).
package module

import (
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/model"
	"github.com/hydroan/gst/internal/router" //nolint:depguard // Registering the routes of a module is the router's work.
	"github.com/hydroan/gst/internal/service"
)

var (
	// mu guards mounts and initialized.
	mu sync.Mutex
	// mounts holds the route registrations Use queued for Init, in the order
	// the modules registered.
	mounts []func()
	// initialized is set by Init: a module registering once the queued routes
	// are mounted would be left without its routes.
	initialized bool
)

type useRouteMode int

const (
	useRouteModeResource useRouteMode = iota
	useRouteModeExact
)

// UseOption configures how module.Use registers routes for one or more phases.
type UseOption struct {
	mode   useRouteMode
	phases []apiaction.Phase
}

// Resource registers phases under the resource layout, the one gg gen lays the
// routes of a model out by (see resourceRoute): the module route for an action
// on the collection, the route with its parameter for an action on one record,
// and the segment the layout appends for the others. A module registering a
// phase this way registers its model as well. A phase no HTTP route serves is
// refused by name, the way Exact refuses it.
func Resource(phases ...apiaction.Phase) UseOption {
	return UseOption{
		mode:   useRouteModeResource,
		phases: servedPhases("Resource", phases),
	}
}

// Exact registers phases against the module route exactly as declared. A
// phase no HTTP route serves is refused by name.
func Exact(phases ...apiaction.Phase) UseOption {
	return UseOption{
		mode:   useRouteModeExact,
		phases: servedPhases("Exact", phases),
	}
}

// servedPhases returns phases once every one of them is an action an HTTP
// route serves, panicking with the name of the first that is not, under the
// name of the declaring call: a hook phase is no action. A module declares
// its phases at registration, where a wrong one is a defect of the module
// to fail on, not a route to go missing without a word.
func servedPhases(call string, phases []apiaction.Phase) []apiaction.Phase {
	for _, p := range phases {
		if p.HTTPMethod() == "" {
			panic(fmt.Sprintf("module.%s: phase %s has no HTTP route", call, p))
		}
	}
	return phases
}

// Init mounts the routes of the modules registered so far, in the order they
// registered, and closes the registration. Bootstrap runs it once the router
// groups a route mounts on are built.
func Init() error {
	mu.Lock()
	queued := mounts
	mounts, initialized = nil, true
	mu.Unlock()
	for _, mount := range queued {
		mount()
	}
	return nil
}

// Module describes a registered API module: route metadata, auth exposure,
// resource parameter name, and the service implementation used by controllers.
//
// Type Parameters:
//   - M: Model type that implements gst.Model
//   - REQ: Request type for API operations
//   - RSP: Response type for API operations
type Module[M gst.Model, REQ gst.Request, RSP gst.Response] interface {
	// Service returns the service instance that handles business logic for this
	// module.
	Service() gst.Service[M, REQ, RSP]

	// Route returns the base API path for this module's endpoints.
	Route() string

	// Public determines whether the API endpoints are public or require
	// authentication.
	Public() bool

	// Param returns the URL parameter name used for resource identification.
	Param() string
}

// Use registers a module with the framework: its model and its service at
// once, and its routes, one for every phase of the route options, when Init
// runs, the router groups they mount on being built only then.
//
// Type Parameters:
//   - M: Model type implementing gst.Model
//   - REQ: Request type for API operations
//   - RSP: Response type for API operations
//
// Parameters:
//   - mod: The module to register.
//   - options: Route options created by Resource or Exact.
//
// Routes are registered based on mod.Route() and mod.Param().
// Authentication is determined by mod.Public().
//
// A package init function calls it, typically through the Register function
// of the module. A call once Init has run panics: nothing is left to mount
// the routes of the module.
func Use[M gst.Model, REQ gst.Request, RSP gst.Response](mod Module[M, REQ, RSP], options ...UseOption) {
	// The route registers by the path it is served at, however the module
	// spells it; see apiaction.APIPath.
	route := apiaction.APIPath(mod.Route())
	param := mod.Param()
	param = strings.TrimFunc(param, func(r rune) bool {
		return r == ' ' || r == '{' || r == '}' || r == '[' || r == ']' || r == ':'
	})
	if len(param) == 0 {
		param = apiaction.ParamID
	}

	mu.Lock()
	defer mu.Unlock()
	if initialized {
		panic(fmt.Sprintf("module: Use of route %q after Init; register modules in package init functions", route))
	}
	// A module serving a phase under the resource layout registers its model
	// as well.
	if slices.ContainsFunc(options, func(option UseOption) bool { return option.mode == useRouteModeResource }) {
		model.Register[M]()
	}
	for _, option := range options {
		for _, p := range option.phases {
			// The service registers under the same path the router handler
			// is registered at, because the registry keys services by path
			// and phase.
			switch option.mode {
			case useRouteModeResource:
				service.RegisterInstance[M, REQ, RSP](p, resourceRoute(route, param, p), mod.Service())
				mounts = append(mounts, func() { registerResourceRouter(mod, route, param, p) })
			case useRouteModeExact:
				service.RegisterInstance[M, REQ, RSP](p, route, mod.Service())
				mounts = append(mounts, func() { registerRouter(mod, route, nil, p) })
			}
		}
	}
}

// resourceRoute returns the raw route string of the phase under the resource
// layout, the layout gg gen registers a generated project's routes by (see
// apiaction.RouteSuffix). Service registration and router registration both
// derive the registry key from this route, so they must share this single
// mapping.
func resourceRoute(route, param string, phase apiaction.Phase) string {
	if suffix := apiaction.RouteSuffix(phase, ":"+param); suffix != "" {
		return route + "/" + suffix
	}
	return route
}

// registerResourceRouter registers the route of phase under the resource
// layout; an action on one row reads the row's id from the route's parameter.
func registerResourceRouter[M gst.Model, REQ gst.Request, RSP gst.Response](mod Module[M, REQ, RSP], route, param string, phase apiaction.Phase) {
	var cfg *gst.ControllerConfig[M]
	if item := ":" + param; apiaction.RouteSuffix(phase, item) == item {
		cfg = &gst.ControllerConfig[M]{ParamName: param}
	}
	registerRouter(mod, resourceRoute(route, param, phase), cfg, phase)
}

// registerRouter registers an HTTP route with the appropriate router based on
// mod.Public(). If mod.Public() returns true, registers with public router;
// otherwise with authenticated router.
func registerRouter[M gst.Model, REQ gst.Request, RSP gst.Response](mod Module[M, REQ, RSP], route string, cfg *gst.ControllerConfig[M], phase apiaction.Phase) {
	if mod.Public() {
		// Register with public router - no authentication required
		router.Register[M, REQ, RSP](router.Public(), route, cfg, phase)
	} else {
		// Register with authenticated router - authentication/authorization required
		router.Register[M, REQ, RSP](router.Auth(), route, cfg, phase)
	}
}
