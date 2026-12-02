package middleware

import (
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/internal/requestctx"
)

// The route parameter registry names the path parameters of every route.
// The router records those of a route as the route registers — tests record
// theirs by hand — keyed by the route pattern gin reports as FullPath, and
// routeParams stamps them on a request the route matched.
var (
	routeParamMu        sync.RWMutex
	recordedRouteParams = make(map[string][]string)
)

// routeParams returns the middleware that stamps on the gin context the
// names of the path parameters of the route the request matched.
func routeParams() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Set(requestctx.KeyParams, RouteParamNames(c.FullPath()))
	}
}

// RecordRouteParams records the names of the path parameters of path, a
// route pattern such as /records/:id.
func RecordRouteParams(path string) {
	path = strings.TrimSpace(path)
	if len(path) == 0 {
		return
	}
	names := parseRouteParams(path)
	routeParamMu.Lock()
	recordedRouteParams[path] = names
	routeParamMu.Unlock()
}

// RouteParamNames returns the parameter names RecordRouteParams recorded for
// path, and an empty slice for a path that has none.
func RouteParamNames(path string) []string {
	routeParamMu.RLock()
	defer routeParamMu.RUnlock()
	names := recordedRouteParams[path]
	if len(names) == 0 {
		// A missing key reads as a nil slice, which is not deeply equal to
		// an empty one, so a path with no parameters answers []string{}.
		return []string{}
	}
	return names
}

// parseRouteParams returns the names of the parameters path carries, the
// segments written :id and the ones written {id}, in order.
func parseRouteParams(path string) []string {
	parts := strings.Split(path, "/")
	var params []string

	for _, part := range parts {
		if after, ok := strings.CutPrefix(part, ":"); ok {
			param := after
			if len(param) > 0 {
				params = append(params, param)
			}
		} else if strings.Contains(part, "{") && strings.Contains(part, "}") {
			// handle {id} style parameters
			param := strings.TrimSuffix(strings.TrimPrefix(part, "{"), "}")
			if len(param) > 0 {
				params = append(params, param)
			}
		}
	}

	return params
}
