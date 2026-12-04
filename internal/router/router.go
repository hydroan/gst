// Package router builds the HTTP server a gst process serves: the engine
// carrying the framework's middleware chain and operational endpoints, the
// route groups registered routes attach to, the routes-ready hooks, and the
// server's start and shutdown. The public router package forwards the part a
// project registers routes and hooks through.
package router

import (
	"context"
	"fmt"
	"maps"
	"net"
	"net/http"
	"path"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/cockroachdb/errors"
	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/controller"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/lifecycle"
	"github.com/hydroan/gst/internal/logfield"
	"github.com/hydroan/gst/internal/middleware"
	"github.com/hydroan/gst/internal/openapigen"
	"github.com/hydroan/gst/internal/requestctx"
	"github.com/hydroan/gst/internal/response"
	"github.com/hydroan/gst/internal/service"
	"github.com/hydroan/gst/internal/transport/streamctx"
	"github.com/hydroan/gst/internal/websocket"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	swaggerFiles "github.com/swaggo/files"
	ginSwagger "github.com/swaggo/gin-swagger"
	"go.uber.org/zap"
)

var (
	root   *gin.Engine
	auth   *gin.RouterGroup
	public *gin.RouterGroup

	server *http.Server

	registerMu sync.Mutex
	routeMu    sync.RWMutex
	routes     = make(map[string][]string)
	// authRoutes are the endpoints registered on a group other than Public,
	// the ones the auth middleware guards, or would (see
	// warnUnguardedRoutes); authGuarded reports whether an auth middleware
	// was ever mounted on the authenticated group (see Init).
	authRoutes  = make(map[string]bool)
	authGuarded atomic.Bool

	routesReadyMu    sync.Mutex
	routesReadyHooks []func(ctx context.Context, routes map[string][]string) error
	// routesReadyRan is set as RunRoutesReadyHooks takes the hooks: one
	// registering afterwards would never run.
	routesReadyRan bool

	ginParamPattern = regexp.MustCompile(`:([a-zA-Z0-9_]+)`)
)

// Init builds the engine: gin in release mode with the configured trusted
// proxies, the framework's middleware chain, the envelope answers for an
// unmatched path or method, the operational endpoints, and the Auth and Public
// route groups along with the handlers middleware.Register and
// middleware.RegisterAuth mount through. It fails on a server.trusted_proxies
// entry that cannot be read and on a server.websocket_origins pattern that is
// malformed, which would otherwise show only as the refusal of the first
// handshake from another origin.
func Init() error {
	if err := websocket.ValidateOrigins(config.App.Server.WebSocketOrigins); err != nil {
		return errors.Wrap(err, "invalid server.websocket_origins")
	}
	gin.SetMode(gin.ReleaseMode)
	root = gin.New()
	if err := requestctx.ApplyTrustedProxies(root, config.App.Server.TrustedProxies); err != nil {
		return err
	}

	root.Use(middleware.Builtin()...)
	// A request matching no route is answered in the envelope like every other
	// refusal, instead of gin's plain-text default — which carries no trace id
	// and none of the envelope's fields, so a client parsing the documented
	// shape cannot tell it from a malformed response.
	root.NoRoute(func(c *gin.Context) {
		response.Abort(c, gst.NewError(http.StatusNotFound, notFoundMsg))
	})

	// A path this server does serve, asked for with a method it does not, is
	// answered as method not allowed rather than folded into not found. gin
	// fills in the Allow header naming the methods that path accepts, which is
	// what turns the caller's mistake into something it can read: a PUT sent to
	// a route that only takes POST says exactly that, instead of looking like a
	// mistyped path and sending someone to re-check the route table.
	//
	// Separating the two discloses nothing. /openapi.json is served on this
	// same port without credentials and lists every route registered here, so
	// the path a method-not-allowed confirms is already published; withholding
	// the distinction would cost the caller its diagnosis and keep no secret.
	//
	// The extra lookup gin does to find those methods runs only on requests
	// that matched nothing, never on a request that reached a handler.
	root.HandleMethodNotAllowed = true
	root.NoMethod(func(c *gin.Context) {
		response.Abort(c, gst.NewError(http.StatusMethodNotAllowed, methodNotAllowedMsg))
	})

	// A request is matched against its path exactly as sent. gin can loosen
	// that three ways, and all three stay off — set here explicitly rather than
	// left to gin's defaults, so the reason sits beside the setting and an
	// upgrade to gin cannot quietly change what a request resolves to.
	//
	// RedirectTrailingSlash would answer "/items/" with a redirect to "/items".
	// gin writes that redirect from its router, before any handler is chosen,
	// and never runs the middleware chain for it: the redirect goes out with no
	// access log line, no metrics, no trace id and no CORS headers. A
	// cross-origin browser request therefore receives a redirect lacking
	// Access-Control-Allow-Origin and the browser refuses it, so the
	// convenience fails exactly the clients most likely to send such a path.
	// With it off the request is not found, answered through the whole chain
	// with everything a refusal carries.
	//
	// RedirectFixedPath would correct letter case and stray path segments and
	// redirect to the result. It takes the same redirect branch with the same
	// blind spot, and it would match paths case-insensitively where URLs are
	// defined to be case-sensitive.
	//
	// RemoveExtraSlash differs in kind: it cleans the path before matching and
	// then serves the request, so "//items//1" would be answered as "/items/1"
	// rather than redirected there. That serves one route under several
	// spellings, and a rule a proxy or gateway applies to the path as written
	// does not match the other spellings the application would still answer.
	root.RedirectTrailingSlash = false
	root.RedirectFixedPath = false
	root.RemoveExtraSlash = false

	// The build the metrics endpoint reports is the one the configuration
	// describes, which is read by now.
	buildInfo.WithLabelValues(
		config.App.AppInfo.Version, config.App.AppInfo.GitCommit, config.App.AppInfo.GitBranch,
		runtime.Version(), runtime.GOOS, runtime.GOARCH, strings.Join(config.App.AppInfo.BuildTags, ","),
	).Set(1)

	// The operational endpoints, in one class: they are not business API, they
	// carry no authentication, and what protects them is the network rather
	// than this process. This is deliberate — reviewers reaching for the
	// missing auth check should read the rest of this comment first.
	//
	// Everything registered under the API prefix below answers only an
	// authenticated caller. These do not, because their readers hold no account
	// here: an orchestrator deciding whether to route traffic to this instance,
	// a metrics scraper, and people integrating against this service. An
	// authentication this server enforced would be one every such reader has to
	// be handed credentials for, and a credential the framework ships a default
	// for is worse than none at all — it protects nothing while reading, to
	// anyone reviewing this file, as though it did.
	//
	// The boundary is the deployment's. Under Kubernetes it falls out of the
	// topology rather than out of configuration: a scraper reaches the pod's
	// port directly, while the Ingress routes only the paths it is given, and
	// these are not among them — route just the API prefix and this class is
	// unreachable from outside the cluster without anyone having to remember a
	// rule. A deployment that instead publishes this whole port at a public
	// address publishes everything below with it.
	//
	// So that the decision can be made knowingly, what each one discloses:
	//
	//   /-/healthz, /-/readyz  Whether this process is alive, and whether it is
	//                          draining. Nothing else; the readiness body is
	//                          fixed text precisely because this is unguarded.
	//   /metrics               The routes that have actually been served, as
	//                          gin route patterns, and the gRPC methods, with
	//                          their request counts and latencies by status;
	//                          how many requests are being answered, how many
	//                          were refused for the limit on those, and how
	//                          many streams are open; the panics the servers
	//                          recovered from; the events the hubs published
	//                          and lost; the authorization decisions by
	//                          outcome, and whether the policy in memory
	//                          still agrees with storage; the audit events
	//                          that never reached the sink; the statements
	//                          run against the database and the commands
	//                          run against Redis, with their counts and
	//                          latencies by database, table, operation,
	//                          status and server address; the connection
	//                          pools of both; the in-memory caches, by the
	//                          name of their value type, with their hits,
	//                          misses, evictions and sizes, and the events
	//                          a replicated cache lost; the cronjobs, the
	//                          work led and the locks, by name, with the
	//                          rounds run, whether this process leads, the
	//                          tries at each lock and the leases lost; the
	//                          requests the framework's client sent, by
	//                          server and status; the log entries written,
	//                          by level; process memory and CPU, the Go
	//                          runtime, and the build: the module the
	//                          binary was built from and the version,
	//                          revision and branch of the application. The
	//                          durations of the sampled requests and calls
	//                          carry their trace ids as exemplars. A scraper
	//                          is answered in the format it accepts:
	//                          OpenMetrics and protobuf hold the exemplars,
	//                          the text format of Prometheus none, and
	//                          protobuf the native histograms.
	//   /openapi.json          Every route this server registers, with the
	//                          request and response models of each.
	//   /docs                  Swagger UI rendering that same document, and
	//                          nothing beyond it.
	root.GET("/metrics", gin.WrapH(promhttp.InstrumentMetricHandler(
		prometheus.DefaultRegisterer,
		promhttp.HandlerFor(prometheus.DefaultGatherer, promhttp.HandlerOpts{EnableOpenMetrics: true}),
	)))
	root.GET("/-/healthz", healthz)
	root.GET("/-/readyz", readyz)
	root.GET("/openapi.json", gin.WrapH(openapigen.DocumentHandler()))
	// The document has one rendering, and it is this one because its assets are
	// compiled into the binary. It therefore renders in a cluster with no
	// egress, and it runs no script fetched at page load from a third party — a
	// page served without credentials is the last place to run code a CDN can
	// change underneath it.
	root.GET("/docs/*any", ginSwagger.WrapHandler(swaggerFiles.Handler, ginSwagger.URL("/openapi.json")))

	// The groups hang off the root: a route registers by the path it is
	// served at, prefix included (see apiaction.APIPath), so no group adds
	// one. Auth runs the authentication middleware the project registers,
	// Public does not.
	auth = root.Group("")
	public = root.Group("")
	// What the framework mounts on the groups itself, the mark of a route
	// requiring authentication and the limit on the requests answered at
	// once, and the middleware the project registered go on the groups
	// before any route does: gin fixes the chain of a route as the route
	// registers. What Attach reports, whether the project registered a
	// middleware for the authenticated group, is what warnUnguardedRoutes
	// goes by.
	authGuarded.Store(middleware.Attach(
		func(mid gin.HandlerFunc) {
			auth.Use(mid)
			public.Use(mid)
		},
		func(mid gin.HandlerFunc) { auth.Use(mid) },
	))

	return nil
}

// Auth returns the authenticated route group Init built; the public router.Auth
// forwards to it and documents the contract.
func Auth() *gin.RouterGroup { return auth }

// Public returns the public route group Init built; the public router.Public
// forwards to it and documents the contract.
func Public() *gin.RouterGroup { return public }

// Register registers route on the router group for each of phases, each served
// by the controller handler of that phase, records it for Routes and the
// OpenAPI document, and marks it in the streaming route registry when an SSE
// or Stream phase serves it; the public router.Register forwards to it and
// documents the contract.
//
// The path the route is served at, apiaction.APIPath of it, is what registers
// on the group, and it is stamped into the controller config so the
// handlers resolve the matching phase service through the registry key the
// path makes; the corresponding service.Register call names the same route.
// The config is shallow-copied first, keeping a caller-shared config safe
// for reuse across routes.
func Register[M gst.Model, REQ gst.Request, RSP gst.Response](router *gin.RouterGroup, route string, cfg *gst.ControllerConfig[M], phases ...apiaction.Phase) {
	// A registration that can register nothing is a mistake in the
	// declaration: it panics as the process starts, the way the service
	// registry does for a blank route, instead of leaving an endpoint that
	// answers 404.
	if strings.TrimSpace(route) == "" {
		panic("router: register requires a non-empty route")
	}
	if len(phases) == 0 {
		panic(fmt.Sprintf("router: register of route %q requires at least one phase", route))
	}
	routed := gst.ControllerConfig[M]{}
	if cfg != nil {
		routed = *cfg
	}
	// A phase no HTTP route serves, a hook phase such as CreateBefore, is a
	// mistake in the declaration: it panics before anything registers, so a
	// process, or a test, is never left with the route half registered.
	var unserved []string
	for _, phase := range phases {
		if phase.HTTPMethod() == "" {
			unserved = append(unserved, phase.Name())
		}
	}
	if len(unserved) > 0 {
		sort.Strings(unserved)
		panic(fmt.Sprintf("router: register of route %q: no HTTP route serves the phase %s; a hook phase runs inside its action", apiaction.APIPath(route), strings.Join(unserved, ", ")))
	}
	routed.Route = apiaction.APIPath(route)
	// A route whose action declares a service is served by that service and
	// by nothing else. Left unchecked, one missing from the registry, or
	// registered for other types, has its requests answered by the default
	// flow as though the action declared none, so the declaration is held
	// to it here, as the process starts.
	if routed.Service {
		for _, phase := range phases {
			if _, err := service.Lookup[M, REQ, RSP](service.Key(phase, routed.Route)); err != nil {
				panic(fmt.Sprintf("router: register of route %q: the %s action declares a service, and %v; run gg gen, which writes the two registrations together", routed.Route, phase.Name(), err))
			}
		}
	}
	set := make(map[apiaction.Phase]bool, len(phases))
	for _, phase := range phases {
		set[phase] = true
	}
	register[M, REQ, RSP](router, routed.Route, set, &routed)
}

// register serves relativePath on router for each phase in phases, under the
// phase's HTTP method and through its controller handler, records the route
// for Routes and the OpenAPI document, and marks it in the streaming route
// registry when an SSE or Stream phase serves it. Registrations run one at a
// time under registerMu.
func register[M gst.Model, REQ gst.Request, RSP gst.Response](router *gin.RouterGroup, relativePath string, phases map[apiaction.Phase]bool, cfg ...*gst.ControllerConfig[M]) {
	registerMu.Lock()
	defer registerMu.Unlock()

	endpoint := path.Join(router.BasePath(), relativePath)

	// Everything except the public route group is documented as requiring
	// authentication, which is the safe default for custom sub groups.
	authRequired := router != public

	// handle serves a phase's controller under the method the phase maps to,
	// apiaction.Phase.HTTPMethod: the one table gg routes and gg gen's route
	// ignore rules read the method from as well.
	handle := func(phase apiaction.Phase, handler gin.HandlerFunc) {
		method := phase.HTTPMethod()
		router.Handle(method, relativePath, handler)
		// The route of a Stream action is listed, and answered by Route,
		// under the stream word rather than the GET opening its connection.
		listed := method
		if phase == apiaction.Stream {
			listed = apiaction.MethodStream
		}
		registerRoute(endpoint, listed, authRequired)
		openapigen.Set[M, REQ, RSP](endpoint, authRequired, phase)
	}

	if phases[apiaction.Create] {
		handle(apiaction.Create, controller.CreateHandler[M, REQ, RSP](cfg...))
	}
	if phases[apiaction.Delete] {
		handle(apiaction.Delete, controller.DeleteHandler[M, REQ, RSP](cfg...))
	}
	if phases[apiaction.Update] {
		handle(apiaction.Update, controller.UpdateHandler[M, REQ, RSP](cfg...))
	}
	if phases[apiaction.Patch] {
		handle(apiaction.Patch, controller.PatchHandler[M, REQ, RSP](cfg...))
	}
	if phases[apiaction.List] {
		handle(apiaction.List, controller.ListHandler[M, REQ, RSP](cfg...))
	}
	if phases[apiaction.Get] {
		handle(apiaction.Get, controller.GetHandler[M, REQ, RSP](cfg...))
	}

	if phases[apiaction.CreateMany] {
		handle(apiaction.CreateMany, controller.CreateManyHandler[M, REQ, RSP](cfg...))
	}
	if phases[apiaction.DeleteMany] {
		handle(apiaction.DeleteMany, controller.DeleteManyHandler[M, REQ, RSP](cfg...))
	}
	if phases[apiaction.UpdateMany] {
		handle(apiaction.UpdateMany, controller.UpdateManyHandler[M, REQ, RSP](cfg...))
	}
	if phases[apiaction.PatchMany] {
		handle(apiaction.PatchMany, controller.PatchManyHandler[M, REQ, RSP](cfg...))
	}

	if phases[apiaction.Import] {
		handle(apiaction.Import, controller.ImportHandler[M, REQ, RSP](cfg...))
	}
	if phases[apiaction.Export] {
		handle(apiaction.Export, controller.ExportHandler[M, REQ, RSP](cfg...))
	}

	// A long-lived stream, the events of an SSE action or the WebSocket
	// connection of a Stream action, is exempt from the request-scoped
	// treatment of a response (body capture, request timeouts); the registry
	// is how the middlewares concerned recognize one.
	if phases[apiaction.SSE] {
		handle(apiaction.SSE, controller.SSEHandler[M, REQ, RSP](cfg...))
		middleware.MarkStreamingRoute(apiaction.SSE.HTTPMethod(), endpoint)
	}
	if phases[apiaction.Stream] {
		handle(apiaction.Stream, controller.StreamHandler[M, REQ, RSP](cfg...))
		middleware.MarkStreamingRoute(apiaction.Stream.HTTPMethod(), endpoint)
	}
}

// registerRoute records the route for Routes and, when it requires
// authentication, for warnUnguardedRoutes.
func registerRoute(endpoint, method string, authRequired bool) {
	routeMu.Lock()
	defer routeMu.Unlock()

	routes[endpoint] = append(routes[endpoint], method)
	if authRequired {
		authRoutes[endpoint] = true
	}
}

// routesSnapshot copies the route table under its read lock, so Routes rewrites
// the copy without holding the lock.
func routesSnapshot() map[string][]string {
	routeMu.RLock()
	defer routeMu.RUnlock()

	snapshot := make(map[string][]string, len(routes))
	for endpoint, methods := range routes {
		snapshot[endpoint] = append([]string(nil), methods...)
	}
	return snapshot
}

// Routes returns a snapshot of the registered API routes, keyed by path with
// parameters written "{id}", each with the methods it is listed under, the
// route of a Stream action under apiaction.MethodStream; the public
// router.Routes forwards to it and documents the contract.
func Routes() map[string][]string {
	snapshot := routesSnapshot()
	result := make(map[string][]string, len(snapshot))
	for endpoint, methods := range snapshot {
		template := ginParamPattern.ReplaceAllString(endpoint, `{$1}`)
		result[template] = sortedHTTPMethods(methods)
	}
	return result
}

// Route returns the method and the route the request's action is registered
// under: the HTTP method of the request and the route pattern gin matched,
// "GET" and "/api/records/:id", and apiaction.MethodStream in place of the
// GET for a request to the route of a Stream action, whatever the request
// says of itself. The route is empty for a request no route matched. The
// public router.Route forwards to it and documents the contract.
func Route(c *gin.Context) (method, route string) {
	method, route = c.Request.Method, c.FullPath()
	if method != http.MethodGet || route == "" {
		return method, route
	}
	routeMu.RLock()
	defer routeMu.RUnlock()
	if slices.Contains(routes[route], apiaction.MethodStream) {
		method = apiaction.MethodStream
	}
	return method, route
}

// sortedHTTPMethods returns methods upper-cased and trimmed, blanks and repeats
// dropped, in the order httpMethodRank gives and any other method after them
// alphabetically.
func sortedHTTPMethods(methods []string) []string {
	seen := make(map[string]struct{}, len(methods))
	result := make([]string, 0, len(methods))
	for _, method := range methods {
		method = strings.ToUpper(strings.TrimSpace(method))
		if len(method) == 0 {
			continue
		}
		if _, ok := seen[method]; ok {
			continue
		}
		seen[method] = struct{}{}
		result = append(result, method)
	}
	sort.Slice(result, func(i int, j int) bool {
		left, leftOK := httpMethodRank(result[i])
		right, rightOK := httpMethodRank(result[j])
		if leftOK && rightOK {
			return left < right
		}
		if leftOK {
			return true
		}
		if rightOK {
			return false
		}
		return result[i] < result[j]
	})
	return result
}

// httpMethodRank returns the place of method among GET, POST, PUT, PATCH and
// DELETE, and false for any other method.
func httpMethodRank(method string) (int, bool) {
	switch method {
	case http.MethodGet:
		return 0, true
	case http.MethodPost:
		return 1, true
	case http.MethodPut:
		return 2, true
	case http.MethodPatch:
		return 3, true
	case http.MethodDelete:
		return 4, true
	default:
		return 0, false
	}
}

// OnRoutesReady registers fn to run by RunRoutesReadyHooks; a nil fn is
// ignored. A package init function calls it: once the hooks have run it
// panics, nothing being left to run fn. The public router.OnRoutesReady
// forwards to it and documents the contract a hook runs under.
func OnRoutesReady(fn func(ctx context.Context, routes map[string][]string) error) {
	if fn == nil {
		return
	}

	routesReadyMu.Lock()
	defer routesReadyMu.Unlock()
	if routesReadyRan {
		panic("router: OnRoutesReady after the hooks ran; register hooks in package init functions")
	}
	routesReadyHooks = append(routesReadyHooks, fn)
}

// RunRoutesReadyHooks runs the hooks OnRoutesReady registered, in registration
// order, on ctx, and returns the first error — ctx ending between two hooks
// included, reported as its cause, so a stop reaches a hook before it starts as
// well as during one. Bootstrap's Run calls it once every route is registered
// and every table exists, before the components that run alongside the server
// start and before the listener opens: what the hooks seed is there for the
// first round of a job and for the first request alike.
func RunRoutesReadyHooks(ctx context.Context) error {
	routesReadyMu.Lock()
	hooks := append([]func(context.Context, map[string][]string) error(nil), routesReadyHooks...)
	routesReadyRan = true
	routesReadyMu.Unlock()

	for _, hook := range hooks {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if err := hook(ctx, Routes()); err != nil {
			// A hook cut short by the context ending is the stop's doing,
			// not a failure of the hook.
			if ctx.Err() == nil {
				zap.S().Errorw("failed to run routes ready hooks", "err", err)
			}
			return err
		}
	}
	return nil
}

// Run serves the engine on the configured address until Stop shuts the server
// down, returning nil then, or the error the listener failed with. Before it
// listens it logs every route at debug level and warns when routes of the
// authenticated group have no auth middleware; from then on a middleware
// registration panics (see Init).
func Run() error {
	log := zap.S()
	addr := net.JoinHostPort(config.App.Server.Listen, strconv.Itoa(config.App.Server.Port))
	for _, r := range root.Routes() {
		zap.L().Debug("", logfield.Method(r.Method), logfield.Route(r.Path))
	}

	server = newServer(addr, root)
	warnUnguardedRoutes(log)

	log.Infow("backend server started", "addr", addr, "mode", config.App.Mode, "domain", config.App.Domain)

	if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Errorw("failed to start server", "err", err)
		return err
	}
	return nil
}

// unguardedRoutesMsg is the warning warnUnguardedRoutes logs.
const unguardedRoutesMsg = "http server serves routes of the authenticated group with no auth middleware registered"

// warnUnguardedRoutes warns, on log, when routes of the authenticated group
// were registered and no auth middleware was mounted on it, naming the
// routes: each is served to anyone. The gRPC listener warns the same way
// for its non-public methods (see grpcserver.Run), and a project may
// authenticate in a middleware registered for every route (see
// middleware.Register), so this is a warning and not a refusal.
func warnUnguardedRoutes(log *zap.SugaredLogger) {
	if authGuarded.Load() {
		return
	}
	routeMu.RLock()
	unguarded := slices.Sorted(maps.Keys(authRoutes))
	routeMu.RUnlock()
	if len(unguarded) > 0 {
		log.Warnw(unguardedRoutesMsg, "routes", unguarded)
	}
}

// newServer builds the HTTP server Run serves handler on at addr. A
// Server-Sent Events stream on it ends the moment the server begins to shut
// down: Shutdown waits for every active request and cancels none of their
// contexts, so a stream watching only its request would hold the shutdown for
// as long as its client stays, up to the bound Stop gives it. Every request
// context carries the server's shutdown signal for the stream to watch, see
// streamctx.New; ordinary requests do not watch it and run to completion.
//
// The connection is given a tenth more time for its writes than
// server.write_timeout, the time a request is given to be answered in (see
// middleware.Builtin), so that the 504 of a request out of that time still
// reaches its client.
func newServer(addr string, handler http.Handler) *http.Server {
	shutdown, beginShutdown := context.WithCancel(context.Background())
	srv := &http.Server{
		Addr:           addr,
		Handler:        handler,
		ReadTimeout:    config.App.Server.ReadTimeout,
		WriteTimeout:   11 * config.App.Server.WriteTimeout / 10,
		IdleTimeout:    config.App.IdleTimeout,
		MaxHeaderBytes: 1 << 20, // 1 MB
		BaseContext: func(net.Listener) context.Context {
			return streamctx.WithServerShutdown(context.Background(), shutdown)
		},
	}
	srv.RegisterOnShutdown(beginShutdown)
	return srv
}

// drainTimeout bounds how long Stop waits for the requests in flight: the
// window the shutdown stops this listener and the gRPC one within, side by
// side (see bootstrap), the components and the providers getting a window
// of their own after it, so the whole teardown is a budget an orchestrator's
// grace can be set against. A variable so a test can play the bound out in
// milliseconds.
var drainTimeout = lifecycle.StopTimeout

// Stop shuts the server down: it stops accepting connections and waits for
// the requests in flight, then for the WebSocket connections accepted, which
// Shutdown returns without waiting for, for up to drainTimeout in all and no
// longer than abandon lasts — not at all when it has already ended, for a
// process that must not wait on anything, see lifecycle.FailNow. The
// connections a drain cut short leaves open are closed, their requests cut
// off, rather than left to run past the teardown of what they use.
func Stop(abandon context.Context) {
	if server == nil {
		return
	}
	ctx, cancel := context.WithTimeout(abandon, drainTimeout)
	defer cancel()
	lifecycle.ShutdownHTTPServer(ctx, server, "backend server")
	if cut := websocket.Drain(ctx); cut > 0 {
		zap.S().Warnw("backend server closed the WebSocket connections its drain left open", "connections", cut, "reason", context.Cause(ctx))
	}
	server = nil
}
