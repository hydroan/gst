// Package router registers a project's HTTP routes and the hooks that run
// once they are ready. The generated route registrations call Register on the
// Auth or Public group, a project seeds its data from OnRoutesReady, Routes
// lists what was registered and Route tells a middleware what the request
// in hand was registered as. The server itself — building the engine,
// serving, shutting down — is the framework's to run.
//
// This package forwards to the framework-internal implementation and adds no
// behavior of its own.
package router

import (
	"context"

	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/router"
)

// APIPath returns the path a route is served at, the route under the API
// prefix: /api/records/:id for records/:id, and for /records/:id,
// api/records/:id and /api/records/:id alike, since a leading or trailing
// slash and a prefix already written are dropped first; a blank route, or
// the prefix alone, names the root of the prefix, /api/. It is the one rule
// of the path of a route: gg gen writes every route by it, the router
// registers, the service registry keys and the modules register routes by
// it, and the gg commands list routes as it spells them. A route may thus
// be written with or without the prefix and names the same path either way.
func APIPath(route string) string {
	return apiaction.APIPath(route)
}

// Register registers route on group for each of phases, the actions to
// serve on it. group is the route group the route belongs to: Auth, whose
// routes run the middleware registered with middleware.RegisterAuth, or Public,
// whose routes do not. Each phase is served by the framework's handler for
// it, under its HTTP method (see service.Phase.HTTPMethod):
//
//   - POST: Create, CreateMany, Import
//   - DELETE: Delete, DeleteMany
//   - PUT: Update, UpdateMany
//   - PATCH: Patch, PatchMany
//   - GET: List, Get, Export, SSE, and Stream, whose GET opens the
//     WebSocket connection of the stream
//
// The route is served at the path APIPath spells for it:
// /api/records/:rec whether written as /api/records/:rec, the way generated
// code writes it, or as records/:rec. A handler finds its service by that
// path and the phase, so the matching service.Register call names the same
// route; generated code derives both from one design. cfg may be nil, and it
// is copied, so one config can serve several routes. A cfg whose Service is
// set, the way generated code sets it for an action declaring a service of
// its own, requires that service registered under the route for the types
// of the route. A blank route, no phases, a phase no HTTP route serves, a
// hook phase such as CreateBefore, or a declared service that is missing or
// registered for other types, panics: the mistake stops the start instead of
// leaving an endpoint that answers 404, answers without its service, or
// registering nothing in silence.
func Register[M gst.Model, REQ gst.Request, RSP gst.Response](group *gin.RouterGroup, route string, cfg *gst.ControllerConfig[M], phases ...apiaction.Phase) {
	router.Register[M, REQ, RSP](group, route, cfg, phases...)
}

// Auth returns the route group whose routes run the middleware registered
// with middleware.RegisterAuth. A route registers on it by the path it is
// served at, /api/records: Register spells the path for a route, and a
// handler put on the group directly names it itself. It is nil until the
// framework has bootstrapped.
func Auth() *gin.RouterGroup {
	return router.Auth()
}

// Public returns the route group of the public routes, the ones the middleware
// registered with middleware.RegisterAuth does not run on; routes register
// on it by their path the way they do on Auth. It is nil until the
// framework has bootstrapped.
func Public() *gin.RouterGroup {
	return router.Public()
}

// OnRoutesReady registers a hook that runs after all routes are registered
// and every table exists, before the components that run alongside the
// server start and before the server starts — the place for seeding the
// data the first round of a job and the first request both count on. Across
// a deployment the hooks run one process at a time, so a hook that reads
// before it writes never races another replica's; the others wait for as
// long as the hooks take, and the orchestrator's startup probe is what
// bounds a process stuck in them. A hook is therefore for the database:
// work that reaches other systems — a client to connect, a topic to
// create — holds every other replica's start for as long as that system
// takes to answer, and belongs elsewhere or behind a deadline of its own;
// work that runs for the life of the process — a consumer loop — is a
// component, see component.Register.
//
// The hook runs on the context of the start: the seeding's statements and
// transactions run on it, and a termination signal during the start ends
// it, so a hook cut short returns and the process stops cleanly. The
// context ends once the hooks have run, so nothing started on it outlives
// them. The hook also receives a route snapshot; mutating it does not
// change the router registry.
//
// Call it from an init function: once the hooks have run, a registration
// panics rather than be dropped.
func OnRoutesReady(fn func(ctx context.Context, routes map[string][]string) error) {
	router.OnRoutesReady(fn)
}

// Routes returns a read-only snapshot of registered business API routes.
//
// Route parameters are converted from Gin's ":id" format to "{id}" so the
// returned paths can be reused as authorization policy objects and menu route
// bindings; "{id}" is the placeholder the RBAC matcher reads as one path
// segment. A route is listed with the methods serving it, and the route of a
// Stream action with "STREAM" in place of the GET that opens its connection:
// the word Route answers for a request to it and the gRPC listener judges
// the call of the same action by, so a policy written from the list grants
// the stream however it is reached. Mutating the returned map or method
// slices does not affect router state.
func Routes() map[string][]string {
	return router.Routes()
}

// Route returns the method and the route the request's action is registered
// under, for a middleware that decides by them: the HTTP method of the
// request and the route pattern, "GET" and "/api/records/:id". For a request
// to the route of a Stream action the method is "STREAM" in place of the
// GET that opens its connection, the word Routes lists the route under and
// grpc.Route answers for a call of the same action. It goes by the route the
// request matched, never by what the request says of itself: a handshake
// spelled to pass for a plain GET is still the opening of a stream. The
// route is empty for a request no route matched.
func Route(c *gin.Context) (method, route string) {
	return router.Route(c)
}
