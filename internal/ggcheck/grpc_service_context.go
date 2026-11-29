package ggcheck

import (
	"fmt"
	"go/ast"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hydroan/gst/internal/dsl"
	"github.com/hydroan/gst/internal/gghelper"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/modelsource"
)

// GRPCServiceContext keeps the services of the models served over gRPC to
// what both transports provide.
var GRPCServiceContext = Check{
	Name: "gRPC service context",
	Rule: "the services of models declaring GRPC() must not call the ServiceContext methods only HTTP serves, " + strings.Join(gst.HTTPOnlyMethods, ", ") + "; the services of their Import, Export and SSE actions, served over HTTP alone, may",
	run:  checkGRPCServiceContext,
}

// checkGRPCServiceContext reports, for every model declaring GRPC(), each
// call of a method gst.HTTPOnlyMethods names on a parameter declared
// *gst.ServiceContext that a gRPC call of the model reaches (see
// serviceReachViolations): over gRPC the call has no request to read or
// response to write, so a service serving both transports must do without
// it. Left alone are the services of the actions gRPC does not serve (see
// dsl.HTTPOnlyAction), the helpers only those reach, and the files of models
// served over HTTP alone. A violation names the model whose call reaches it,
// the first of several.
func checkGRPCServiceContext(ignore gghelper.ProjectIgnore) []string {
	reported := make(map[string]bool)
	return serviceReachViolations(ignore,
		func(m *modelsource.Model, act *dsl.Action) bool {
			return m.Design.GRPC && !dsl.HTTPOnlyAction(act.Phase.Name())
		},
		func(scope *errDiscFuncScope, m *modelsource.Model, _ *dsl.Action) []violationAt {
			return httpOnlyCalls(scope, m.ModelName, reported)
		})
}

// httpOnlyCalls lists the calls of the HTTP-only methods on the
// *gst.ServiceContext parameters of the function of scope, each as a
// violation naming the model whose call reaches the function, in source
// order; a call reported already, by an earlier model reaching the function,
// is left out, reported tracking them by position.
func httpOnlyCalls(scope *errDiscFuncScope, model string, reported map[string]bool) []violationAt {
	if len(scope.ctxParams) == 0 {
		return nil
	}
	var found []violationAt
	ast.Inspect(scope.decl.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		ident, ok := sel.X.(*ast.Ident)
		if !ok || !scope.ctxParams[declObj(ident)] || !slices.Contains(gst.HTTPOnlyMethods, sel.Sel.Name) {
			return true
		}
		pos := scope.file.analysis.fset.Position(call.Pos())
		at := fmt.Sprintf("%s:%d", filepath.ToSlash(pos.Filename), pos.Offset)
		if reported[at] {
			return true
		}
		reported[at] = true
		found = append(found, violationAt{pos: pos, message: fmt.Sprintf("%s:%d: calls %s.%s, which only HTTP serves; the model %s is served over gRPC as well, so keep its services to what both transports provide",
			filepath.ToSlash(pos.Filename), pos.Line, ident.Name, sel.Sel.Name, model)})
		return true
	})
	return found
}
