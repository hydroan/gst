package ggcheck

import (
	"fmt"
	"go/ast"
	"path/filepath"

	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/dsl"
	"github.com/hydroan/gst/internal/gghelper"
	"github.com/hydroan/gst/internal/modelsource"
)

// EventStreams keeps the event streams of a project to its SSE actions.
var EventStreams = Check{
	Name: "Event streams",
	Rule: "only the service of an SSE action calls sse.Serve: the server answers every other action once, holding it to server.write_timeout, so the service of another action, and what it reaches, opens no event stream",
	run:  checkEventStreams,
}

// checkEventStreams reports each call of sse.Serve the service of an action
// other than SSE reaches (see serviceReachViolations): the route of an SSE
// action is the one the server treats as a stream, and sse.Serve refuses the
// context of any other action when the request comes. The call is told by
// the name the file imports the framework's sse package under, a dot import
// included; a name the function declares itself is its own, whatever it is
// called. Left alone are the services of the SSE actions and the helpers
// only those reach. A violation names the action and the model whose call
// reaches it, the first of several; a call reported already is left out,
// reported tracking them by position.
func checkEventStreams(ignore gghelper.ProjectIgnore) []string {
	reported := make(map[string]bool)
	return serviceReachViolations(ignore,
		func(_ *modelsource.Model, act *dsl.Action) bool { return act.Phase != apiaction.SSE },
		func(scope *errDiscFuncScope, m *modelsource.Model, act *dsl.Action) []violationAt {
			var found []violationAt
			ast.Inspect(scope.decl.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || !scope.file.sse.Refers(call.Fun, "Serve") {
					return true
				}
				// The name the call goes by: the qualifier of sse.Serve, or the
				// bare Serve of a dot import.
				callee := "Serve"
				var name *ast.Ident
				switch fun := call.Fun.(type) {
				case *ast.SelectorExpr:
					if name, ok = fun.X.(*ast.Ident); ok {
						callee = name.Name + "." + callee
					}
				case *ast.Ident:
					name = fun
				}
				if name == nil || scope.declaresLocally(declObj(name)) {
					return true
				}
				pos := scope.file.analysis.fset.Position(call.Pos())
				at := fmt.Sprintf("%s:%d", filepath.ToSlash(pos.Filename), pos.Offset)
				if reported[at] {
					return true
				}
				reported[at] = true
				found = append(found, violationAt{pos: pos, message: fmt.Sprintf("%s:%d: calls %s from the %s action of the model %s; only the service of an SSE action opens an event stream, so declare the stream as an SSE action",
					filepath.ToSlash(pos.Filename), pos.Line, callee, act.Phase.Name(), m.ModelName)})
				return true
			})
			return found
		})
}
