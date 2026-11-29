package controller

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cockroachdb/errors"
	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/model"
	"github.com/hydroan/gst/internal/service"
	"github.com/hydroan/gst/internal/testutil/tracingtest"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/trace"
)

// The services of the route-dispatch test register here: the registry is closed
// once the framework bootstraps, the way it is for a project, whose generated
// code registers its services from an init function too.
func init() {
	service.RegisterInstance[*handlerRouteModel, *handlerRouteReq, *handlerRouteRsp](apiaction.Create, "samples/:id/start", &handlerStartService{})
	service.RegisterInstance[*handlerRouteModel, *handlerRouteReq, *handlerRouteRsp](apiaction.Create, "samples/:id/stop", &handlerStopService{})
}

// handlerRouteModel is the model fixture the handler tests share:
// the route-dispatch and hook-tracing tests here, and the SSE test.
type handlerRouteModel struct {
	model.Base
}

// handlerRouteReq and handlerRouteRsp are shared by both action services
// below, mirroring how type aliases collapse distinct request and response
// declarations into one type.
type handlerRouteReq struct {
	Name string `json:"name"`
}

type handlerRouteRsp struct {
	Source string `json:"source"`
}

type handlerStartService struct {
	service.Base[*handlerRouteModel, *handlerRouteReq, *handlerRouteRsp]
}

func (s *handlerStartService) Create(*gst.ServiceContext, *handlerRouteReq) (*handlerRouteRsp, error) {
	return &handlerRouteRsp{Source: "start"}, nil
}

type handlerStopService struct {
	service.Base[*handlerRouteModel, *handlerRouteReq, *handlerRouteRsp]
}

func (s *handlerStopService) Create(*gst.ServiceContext, *handlerRouteReq) (*handlerRouteRsp, error) {
	return &handlerRouteRsp{Source: "stop"}, nil
}

// TestCreateHandlerDispatchesActionServiceByRoute guards the route-derived
// dispatch: two action services sharing one model/request/response type tuple
// must each receive the requests of their own route.
func TestCreateHandlerDispatchesActionServiceByRoute(t *testing.T) {
	gin.SetMode(gin.TestMode)

	engine := gin.New()
	engine.POST("/samples/:id/start", CreateHandler[*handlerRouteModel, *handlerRouteReq, *handlerRouteRsp](&gst.ControllerConfig[*handlerRouteModel]{Route: "samples/:id/start"}))
	engine.POST("/samples/:id/stop", CreateHandler[*handlerRouteModel, *handlerRouteReq, *handlerRouteRsp](&gst.ControllerConfig[*handlerRouteModel]{Route: "samples/:id/stop"}))

	for route, want := range map[string]string{
		"/samples/1/start": "start",
		"/samples/1/stop":  "stop",
	} {
		recorder := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, route, strings.NewReader(`{"name":"sample"}`))
		req.Header.Set("Content-Type", "application/json")
		engine.ServeHTTP(recorder, req)

		require.Equal(t, http.StatusOK, recorder.Code, "route %s", route)
		require.Contains(t, recorder.Body.String(), want, "route %s must dispatch to its own service", route)
	}
}

// handlerListBeforeService overrides one list hook and leaves the other to the
// framework base.
type handlerListBeforeService struct {
	service.Base[*handlerRouteModel, *handlerRouteModel, *handlerRouteModel]
}

func (*handlerListBeforeService) ListBefore(*gst.ServiceContext, *[]*handlerRouteModel) error {
	return nil
}

// TestNewActionPrecomputesTheSpansOfThePhasesItsActionRuns pins which spans
// an action builds once, as its route registers, instead of once a request:
// the action's own and those of the hooks it runs, which for Export are the
// hooks of List, and for an action running none, the action's alone.
func TestNewActionPrecomputesTheSpansOfThePhasesItsActionRuns(t *testing.T) {
	for _, tt := range []struct {
		action apiaction.Phase
		want   []apiaction.Phase
	}{
		{apiaction.Create, []apiaction.Phase{apiaction.Create, apiaction.CreateBefore, apiaction.CreateAfter}},
		{apiaction.PatchMany, []apiaction.Phase{apiaction.PatchMany, apiaction.PatchManyBefore, apiaction.PatchManyAfter}},
		{apiaction.Export, []apiaction.Phase{apiaction.Export, apiaction.ListBefore, apiaction.ListAfter}},
		{apiaction.Import, []apiaction.Phase{apiaction.Import}},
	} {
		a := newAction[*handlerRouteModel, *handlerRouteModel, *handlerRouteModel]("samples", tt.action)

		require.Len(t, a.serviceSpans, len(tt.want), tt.action)
		for _, phase := range tt.want {
			require.Contains(t, a.serviceSpans, phase, tt.action)
		}
	}
}

// TestTraceServiceHookSpansOnlyOverriddenHooks verifies that a service hook
// gets a span of its own only when the service overrides it: the framework
// base's no-op still runs, but there is nothing to time, so it must not
// export a span.
func TestTraceServiceHookSpansOnlyOverriddenHooks(t *testing.T) {
	tracingtest.Enable(t)
	recorder := tracingtest.Record(t)
	a := newAction[*handlerRouteModel, *handlerRouteModel, *handlerRouteModel]("samples", apiaction.List)

	t.Run("the_default_service_exports_no_hook_span", func(t *testing.T) {
		svc := service.Resolve[*handlerRouteModel, *handlerRouteModel, *handlerRouteModel]("samples/unregistered")
		data := make([]*handlerRouteModel, 0)
		require.NoError(t, a.traceServiceHook(context.Background(), apiaction.ListBefore, svc, bareServiceContext, func(sc *gst.ServiceContext) error {
			return svc.ListBefore(sc, &data)
		}))
		require.NotContains(t, tracingtest.EndedNames(recorder), "service.HandlerRouteModel.ListBefore")
	})

	t.Run("an_overridden_hook_gets_a_span_and_its_no-op_partner_does_not", func(t *testing.T) {
		svc := &handlerListBeforeService{}
		data := make([]*handlerRouteModel, 0)
		require.NoError(t, a.traceServiceHook(context.Background(), apiaction.ListBefore, svc, bareServiceContext, func(sc *gst.ServiceContext) error {
			return svc.ListBefore(sc, &data)
		}))
		require.NoError(t, a.traceServiceHook(context.Background(), apiaction.ListAfter, svc, bareServiceContext, func(sc *gst.ServiceContext) error {
			return svc.ListAfter(sc, &data)
		}))
		names := tracingtest.EndedNames(recorder)
		require.Contains(t, names, "service.HandlerRouteModel.ListBefore")
		require.NotContains(t, names, "service.HandlerRouteModel.ListAfter")
	})
}

// TestServiceSpanIsMarkedFailedForTheServersFailuresAlone pins the status of
// the span a service hook or operation runs in: an error that is the
// server's own failure is recorded on it and marks it failed, while a
// refusal the client brought on itself, a service error answering below 500,
// leaves the status unset and records nothing; the span reports the hook
// unsuccessful either way.
func TestServiceSpanIsMarkedFailedForTheServersFailuresAlone(t *testing.T) {
	tracingtest.Enable(t)
	recorder := tracingtest.Record(t)
	a := newAction[*handlerRouteModel, *handlerRouteModel, *handlerRouteModel]("samples", apiaction.List)
	unsuccessful := func(span trace.ReadOnlySpan) bool {
		for _, attr := range span.Attributes() {
			if attr.Key == "hook.success" {
				return !attr.Value.AsBool()
			}
		}
		return false
	}

	t.Run("a refusal leaves the status unset", func(t *testing.T) {
		refusal := gst.NewError(http.StatusForbidden, "not yours")
		_, err := traceServiceCall(context.Background(), a.serviceSpan(apiaction.ListBefore), a.name, func(context.Context) (struct{}, error) {
			return struct{}{}, refusal
		})
		require.Same(t, refusal, err)

		span := tracingtest.EndedNamed(t, recorder, "service.HandlerRouteModel.ListBefore")
		require.Equal(t, codes.Unset, span.Status().Code, "what the client brought on itself is no failure of the server")
		require.Empty(t, span.Events())
		require.True(t, unsuccessful(span))
	})

	t.Run("the server's own failure is recorded and marks the span failed", func(t *testing.T) {
		failure := errors.New("dial tcp: connection refused")
		_, err := traceServiceCall(context.Background(), a.serviceSpan(apiaction.ListAfter), a.name, func(context.Context) (struct{}, error) {
			return struct{}{}, failure
		})
		require.Same(t, failure, err)

		span := tracingtest.EndedNamed(t, recorder, "service.HandlerRouteModel.ListAfter")
		require.Equal(t, codes.Error, span.Status().Code)
		require.Len(t, span.Events(), 1, "the error is recorded as one exception event")
		require.True(t, unsuccessful(span))
	})
}

// bareServiceContext builds the service context of a hook run outside any
// transport, carrying no request.
func bareServiceContext(ctx context.Context, phase apiaction.Phase) *gst.ServiceContext {
	return gst.NewServiceContext(nil, ctx, phase)
}
