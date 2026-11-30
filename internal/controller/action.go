package controller

import (
	"context"
	"fmt"
	"iter"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/model"
	"github.com/hydroan/gst/internal/modelschema"
	"github.com/hydroan/gst/internal/service"
	"github.com/hydroan/gst/internal/tracing"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// action is one action of a model on a route as the framework serves it,
// over HTTP and over gRPC alike: the type-derived values a handler or call
// needs on every request — reflection results, canonical span names, the
// service registry key — and, as its methods, the flows the action runs and
// the glue of each transport around them. Every XxxHandler builds one
// instance at route-registration time and every XxxCall one as the call
// function is built, each shared with all requests through the returned
// closure. All fields are read-only after construction, so concurrent
// requests can safely share one instance; request-scoped mutable state
// (model and request instances) is still created per request via newModel
// and newRequest.
type action[M gst.Model, REQ gst.Request, RSP gst.Response] struct {
	typ        reflect.Type    // struct type underlying M
	name       string          // struct name of M, recorded in span attributes and logs
	typesEqual bool            // whether M, REQ, and RSP are the same type
	phase      apiaction.Phase // the primary phase, the one the handler or call serves
	// service returns the phase service: the one registered under the route
	// and the phase, asked of the registry once, on the first request, and
	// kept. The registry is closed by then (see service.Init). Asking as the
	// action is built would be too early: a gRPC action is built from a
	// package init function, which may run ahead of the one registering its
	// service.
	service func() gst.Service[M, REQ, RSP]

	reqKind reflect.Kind // original kind of REQ before pointer dereferencing
	reqTyp  reflect.Type // struct type underlying REQ, used to build zero requests

	controllerSpan phaseSpan                     // controller span of the action's primary phase
	serviceSpans   map[apiaction.Phase]phaseSpan // service span names keyed by phase

	idColumn gst.Column[string] // the id column of M, the reference the batch flows read records by

	// What the framework's own write flows read off M (see writeFieldsOf);
	// empty for an action a service of its own serves. readOnly are the index
	// paths of the fields a client may not write, which the create and update
	// flows clear before any hook runs (see clearServerFields). unwritten are
	// the index paths of the columns an update leaves alone, which it answers
	// as stored (see backfillUnwrittenColumns). writable are the columns an
	// update writes of a model declaring read-only columns, every column of
	// the model's own but those; nil for a model declaring none, whose update
	// writes the full row.
	readOnly  [][]int
	unwritten [][]int
	writable  []gst.AnyColumnRef

	// itemParam is the route parameter carrying the id of a standard item
	// action, a Get, Update, Patch or Delete of the model itself: the last
	// parameter segment of its route (see apiaction.LastRouteParam), the one
	// the generated gRPC handler fills from the id field of the message and
	// the HTTP handler reads the id from, so beginCall and beginRequest leave
	// an empty one to the action, which refuses the id it lacks; "" for any
	// other action, a custom one on an item route included, which refuses no
	// empty id of its own and so exempts no parameter.
	itemParam string
	// idParam is the route parameter the operation log reads the record of
	// an item action from, whichever serves the action, a flow of the
	// framework or a service through types of its own: the last parameter
	// segment of the route of a Get, Update, Patch or Delete, and "" for any
	// other action. It is itemParam for a standard item action.
	idParam string
}

// newAction builds the action of the primary phase on route, the one the
// handler or call is registered under, whose served path keys the service
// registry lookup together with the phase (see service.Key); an
// empty route resolves no service, degrading to the no-op default service.
// The hooks the action runs (see Phase.Before and Phase.After) are traced as
// phases of their own, so their span names are precomputed as well. It
// panics, naming route, when REQ is an interface with methods or a pointer
// to one, a request type no request body decodes into, and when the action
// is the framework's own update of a model declaring every column of its own
// read-only, an update with nothing to write.
func newAction[M gst.Model, REQ gst.Request, RSP gst.Response](route string, phase apiaction.Phase) *action[M, REQ, RSP] {
	typ := reflect.TypeOf(*new(M)).Elem()
	name := typ.Name()

	reqTyp := reflect.TypeFor[REQ]()
	reqKind := reqTyp.Kind()
	for reqTyp.Kind() == reflect.Pointer {
		reqTyp = reqTyp.Elem()
	}
	// The request type is what a request body decodes into, and an interface
	// with methods admits no JSON value, pointed to or not: every request to
	// the route would fail to bind, so the declaration is refused as the route
	// registers.
	if reqTyp.Kind() == reflect.Interface && reqTyp.NumMethod() > 0 {
		panic(fmt.Sprintf("controller: route %q: request type %s is an interface with methods or a pointer to one, which no request body decodes into; declare a concrete type, or any", route, reflect.TypeFor[REQ]()))
	}

	// An action running no hooks answers itself for both, the phase the map
	// holds already.
	serviceSpans := make(map[apiaction.Phase]phaseSpan)
	for _, served := range []apiaction.Phase{phase, phase.Before(), phase.After()} {
		serviceSpans[served] = newPhaseSpan("service", name, served)
	}
	typesEqual := model.AreTypesEqual[M, REQ, RSP]()
	idParam, itemParam := "", ""
	if itemPhases[phase] {
		idParam = apiaction.LastRouteParam(route)
	}
	if typesEqual {
		itemParam = idParam
	}
	var readOnly, unwritten [][]int
	var writable []gst.AnyColumnRef
	if typesEqual {
		readOnly, unwritten, writable = writeFieldsOf[M](typ)
		// An update of a model declaring read-only columns writes the columns
		// left writable alone (see updateFlow), so one declaring every column
		// of its own read-only has nothing to write: the declaration is
		// refused as the route registers.
		if (phase == apiaction.Update || phase == apiaction.UpdateMany) && writable != nil && len(writable) == 0 {
			panic(fmt.Sprintf("controller: route %q: %s declares every column of its own read-only, which leaves its update nothing to write; leave a column writable, or do not declare the update", route, name))
		}
	}

	serviceKey := service.Key(phase, route)
	return &action[M, REQ, RSP]{
		typ:            typ,
		name:           name,
		typesEqual:     typesEqual,
		phase:          phase,
		service:        sync.OnceValue(func() gst.Service[M, REQ, RSP] { return service.Resolve[M, REQ, RSP](serviceKey) }),
		reqKind:        reqKind,
		reqTyp:         reqTyp,
		controllerSpan: newPhaseSpan("controller", name, phase),
		serviceSpans:   serviceSpans,
		idColumn:       gst.NewColumn[M, string](modelschema.IDColumn),
		readOnly:       readOnly,
		unwritten:      unwritten,
		writable:       writable,
		itemParam:      itemParam,
		idParam:        idParam,
	}
}

// itemPhases are the phases of the item actions, whose route ends in the
// parameter carrying the record's id.
var itemPhases = map[apiaction.Phase]bool{apiaction.Get: true, apiaction.Update: true, apiaction.Patch: true, apiaction.Delete: true}

// phaseSpan carries the precomputed span name and operation label of one phase.
type phaseSpan struct {
	name      string // canonical gst span name
	operation string // phase method name recorded in span attributes
}

// newPhaseSpan returns the span of phase for component, "controller" or
// "service", on the model named modelName: its canonical gst span name and
// the phase's method name as its operation.
func newPhaseSpan(component, modelName string, phase apiaction.Phase) phaseSpan {
	return phaseSpan{
		name:      tracing.ResourceSpanName(component, modelName, phase.Name()),
		operation: phase.Name(),
	}
}

// serviceSpan returns the precomputed service span of the phase, falling back
// to on-the-fly construction for phases not declared when the action was
// built, so a missing declaration degrades to building the span per request
// instead of a wrong span name.
func (a *action[M, REQ, RSP]) serviceSpan(phase apiaction.Phase) phaseSpan {
	if span, ok := a.serviceSpans[phase]; ok {
		return span
	}
	return newPhaseSpan("service", a.name, phase)
}

// newModel returns a fresh model instance for one request. The instance is
// request-scoped mutable state and must never be cached on the action.
func (a *action[M, REQ, RSP]) newModel() M {
	return reflect.New(a.typ).Interface().(M) //nolint:errcheck
}

// newRequest returns the zero request value the delegation branch binds the
// request body into, preserving the construction rules for struct and pointer
// request types. Types that are neither struct nor pointer keep the plain zero
// value.
func (a *action[M, REQ, RSP]) newRequest() REQ {
	var req REQ
	switch a.reqKind {
	case reflect.Struct:
		req = reflect.New(a.reqTyp).Elem().Interface().(REQ) //nolint:errcheck
	case reflect.Pointer:
		req = reflect.New(a.reqTyp).Interface().(REQ) //nolint:errcheck
	}
	return req
}

// serviceMethod returns the method of a service serving phase, the one the
// handler and the call of an action with a payload or result of its own
// dispatch to. The HTTP-only actions Import, Export and SSE, served by
// handlers of their own, and the hook phases have no such method, so it
// panics; only a gRPC ServiceCall can name one of them here, the HTTP
// handler being built for actions with a payload or result alone.
func serviceMethod[M gst.Model, REQ gst.Request, RSP gst.Response](phase apiaction.Phase) func(svc gst.Service[M, REQ, RSP], sc *gst.ServiceContext, req REQ) (RSP, error) {
	switch phase {
	case apiaction.Create:
		return gst.Service[M, REQ, RSP].Create
	case apiaction.Delete:
		return gst.Service[M, REQ, RSP].Delete
	case apiaction.Update:
		return gst.Service[M, REQ, RSP].Update
	case apiaction.Patch:
		return gst.Service[M, REQ, RSP].Patch
	case apiaction.List:
		return gst.Service[M, REQ, RSP].List
	case apiaction.Get:
		return gst.Service[M, REQ, RSP].Get
	case apiaction.CreateMany:
		return gst.Service[M, REQ, RSP].CreateMany
	case apiaction.DeleteMany:
		return gst.Service[M, REQ, RSP].DeleteMany
	case apiaction.UpdateMany:
		return gst.Service[M, REQ, RSP].UpdateMany
	case apiaction.PatchMany:
		return gst.Service[M, REQ, RSP].PatchMany
	}
	panic(fmt.Sprintf("controller: phase %q has no rpc; ServiceCall serves the actions of a model's gRPC service", phase))
}

// routeParamError reports the route parameter a request or a call may not
// carry, the first of them by name: one left empty, unless it is exempt, the
// parameter carrying the id of a standard item action (see
// action.itemParam), or one carrying a slash. A message may carry either,
// and a path carries an empty one as an empty segment, /records//items; a
// service scoping its work by such a parameter would scope it by nothing,
// or by a path of its own.
func routeParamError(params iter.Seq2[string, string], exempt string) error {
	var name, problem string
	for key, value := range params {
		var found string
		switch {
		case value == "" && key != exempt:
			found = "is required"
		case strings.Contains(value, "/"):
			found = `must not contain "/"`
		default:
			continue
		}
		if problem == "" || key < name {
			name, problem = key, found
		}
	}
	if problem == "" {
		return nil
	}
	return errors.Newf("route parameter %q %s", name, problem)
}

// startSpan starts the span for the controller operation under the request
// root span ctx carries, described by the method and route the action is
// served at, the same two for a request and for a call, as the registration
// described the call's action. The caller ends the span.
func (a *action[M, REQ, RSP]) startSpan(ctx context.Context, method, path string) (context.Context, trace.Span) {
	spanCtx, span := tracing.StartSpan(tracing.RequestRootContext(ctx), a.controllerSpan.name)

	// Attributes are built as typed values and submitted in one call, the same
	// shape the tracing middleware uses. Passing them as map[string]any instead
	// allocates the map, boxes every value into an interface, and then costs a
	// type switch to arrive back at these very attributes — per request, on the
	// sampled path.
	if tracing.IsSpanRecording(span) {
		span.SetAttributes(
			attribute.String("component", "controller"),
			attribute.String("controller.operation", a.controllerSpan.operation),
			attribute.String("controller.model", a.name),
			attribute.String("controller.method", method),
			attribute.String("controller.path", path),
		)
	}

	return spanCtx, span
}

// traceServiceHook runs a service hook that returns only an error, on the
// service context newServiceContext builds for phase, and refuses, right
// after the hook returns, a hook that called a method of its context only an
// HTTP request can serve (see httpOnlyMethodCalled), so that the flow stops
// before what follows the hook, above all a record written after a before
// hook. A hook the service does not override is the framework base's no-op:
// it still runs, so the hook sequence stays the same for every service, but
// it has nothing worth timing and gets no span.
func (a *action[M, REQ, RSP]) traceServiceHook(parentCtx context.Context, phase apiaction.Phase, svc gst.Service[M, REQ, RSP], newServiceContext serviceContextFunc, fn func(*gst.ServiceContext) error) error {
	run := func(ctx context.Context) error {
		sc := newServiceContext(ctx, phase)
		if err := fn(sc); err != nil {
			return err
		}
		return httpOnlyMethodCalled(sc)
	}
	span := a.serviceSpan(phase)
	if !tracing.IsEnabled() || !service.OverridesHook(svc, span.operation) {
		return run(parentCtx)
	}
	_, err := traceServiceCall[struct{}](parentCtx, span, a.name, func(spanCtx context.Context) (struct{}, error) {
		return struct{}{}, run(spanCtx)
	})
	return err
}

// httpOnlyMethodCalled returns the error of a service that called a method
// of sc only an HTTP request can serve — wrote a body, a stream or a cookie
// it believes answered, read a cookie, a form value or a file that was never
// there — while sc carried no HTTP request (see gst.HTTPOnlyMethodCalled),
// naming the methods, and nil when it called none. A call answers Internal
// for it, right after the hook that called it (see traceServiceHook) or
// once its service method returned (see finish); gg check reports the call
// at generation time, this is the transport's own refusal. A context of an
// HTTP request carries the request, so its hooks never trip it.
func httpOnlyMethodCalled(sc *gst.ServiceContext) error {
	if !gst.HTTPOnlyMethodCalled(sc) {
		return nil
	}
	return errors.Newf("the service called a method of its context only an HTTP request can serve: an action served over gRPC must not call %s", strings.Join(gst.HTTPOnlyMethods, ", "))
}

// traceServiceOperation traces a delegated service operation returning RSP.
func (a *action[M, REQ, RSP]) traceServiceOperation(parentCtx context.Context, phase apiaction.Phase, fn func(context.Context) (RSP, error)) (RSP, error) {
	return traceServiceCall(parentCtx, a.serviceSpan(phase), a.name, fn)
}

// traceServiceCall runs fn inside a service span and records its duration
// and whether it succeeded, and, when it failed as the server's own failure
// (see gst.ServerFailure), the error: a refusal the client brought on
// itself leaves the span's status unset. It is the shared core of the
// traceService* methods; the duration and success attribute keys carry the
// "hook." prefix for every service call, the keys dashboards and queries
// select on.
func traceServiceCall[T any](parentCtx context.Context, span phaseSpan, modelName string, fn func(context.Context) (T, error)) (T, error) {
	spanCtx, s := tracing.StartSpan(parentCtx, span.name)
	defer s.End()

	recording := tracing.IsSpanRecording(s)
	if recording {
		s.SetAttributes(
			attribute.String("component", "service"),
			attribute.String("service.operation", span.operation),
			attribute.String("service.model", modelName),
		)
	}

	// Declare result variables for use in defer
	var err error
	var result T

	var startTime time.Time
	if recording {
		// Record start time and ensure duration + success recorded at the end
		startTime = time.Now()
	}
	defer func() {
		if recording {
			duration := time.Since(startTime)
			s.SetAttributes(
				attribute.Int64("hook.duration_ms", duration.Milliseconds()),
				attribute.Bool("hook.success", err == nil),
			)
			// Marked failed for the server's failures alone, like the
			// controller span the call runs in (see reportFailure).
			if err != nil && gst.ServerFailure(err) {
				tracing.RecordError(s, err)
			}
		}
	}()

	result, err = fn(spanCtx)
	return result, err
}
