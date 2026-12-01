// Package middleware holds the middleware the framework mounts itself and the
// machinery that mounts the rest: the built-in chain ahead of every route,
// the registry Register and RegisterAuth fill, and the registries the router
// fills as routes register — route parameters and streaming routes. The
// public middleware package forwards the part a project uses.
package middleware

import (
	"fmt"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

var (
	// RouteParamNames holds the names of the path parameters of every route,
	// which the router adds as the routes register and routeParams reads.
	RouteParamNames = NewRouteParamsManager()

	// middlewareMu guards the three below: the middleware Register and
	// RegisterAuth keep for Attach, and whether Attach has run.
	middlewareMu      sync.Mutex
	commonMiddlewares []gin.HandlerFunc
	authMiddlewares   []gin.HandlerFunc
	attached          bool
)

// Register wraps each middleware for tracing, under the name of the function
// that built it, and keeps it for every API route, for Attach to mount as
// the router is built. A package init function calls it: once the router is
// built it panics, since gin fixes the chain of a route as the route
// registers and a middleware arriving later would be left off the routes.
// The public middleware.Register forwards to it and documents the contract.
func Register(middlewares ...gin.HandlerFunc) {
	middlewareMu.Lock()
	defer middlewareMu.Unlock()
	if attached {
		panic("middleware: Register after the router was built; register middleware in package init functions")
	}

	for _, middleware := range middlewares {
		if middleware == nil {
			continue
		}

		// Automatically extract function name for tracing
		name := getFunctionName(middleware)

		// Automatically wrap middleware with tracing for performance monitoring
		wrapped := middlewareWrapper(name, middleware)

		zap.S().Infow("register common middleware", "name", name)

		commonMiddlewares = append(commonMiddlewares, wrapped)
	}
}

// RegisterAuth wraps each middleware for tracing, under the name of the
// function that built it, and keeps it for the routes of the authenticated
// group, for Attach to mount as the router is built; it panics when it comes
// late like Register. The public middleware.RegisterAuth forwards to it and
// documents the contract.
func RegisterAuth(middlewares ...gin.HandlerFunc) {
	middlewareMu.Lock()
	defer middlewareMu.Unlock()
	if attached {
		panic("middleware: RegisterAuth after the router was built; register middleware in package init functions")
	}

	for _, middleware := range middlewares {
		if middleware == nil {
			continue
		}

		// Automatically extract function name for tracing
		name := getFunctionName(middleware)

		// Automatically wrap middleware with tracing for performance monitoring
		wrapped := middlewareWrapper(name, middleware)

		zap.S().Infow("register auth middleware", "name", name)

		authMiddlewares = append(authMiddlewares, wrapped)
	}
}

// Attach hands the router being built what goes on its groups: common
// attaches a middleware to every API route, auth one to the routes of the
// authenticated group. What the framework mounts on the groups itself goes
// first: the mark of a route requiring authentication on the authenticated
// group (see authMarker), and the limit on the requests answered at once on
// every API route (see inFlightLimit). The registered middlewares follow in
// registration order, the common ones ahead of the ones of the authenticated
// group. It reports whether a middleware was registered for the
// authenticated group, which the mark, guarding nothing, is not one of. It
// closes the registration: the groups take their routes next.
func Attach(common, auth func(gin.HandlerFunc)) (guarded bool) {
	middlewareMu.Lock()
	defer middlewareMu.Unlock()
	auth(authMarker())
	common(inFlightLimit())
	for _, middleware := range commonMiddlewares {
		common(middleware)
	}
	for _, middleware := range authMiddlewares {
		auth(middleware)
	}
	attached = true
	return len(authMiddlewares) > 0
}

// getFunctionName extracts the function name from a gin.HandlerFunc using
// reflection
func getFunctionName(fn gin.HandlerFunc) string {
	if fn == nil {
		return "unknown"
	}

	// Get the function pointer
	fnPtr := reflect.ValueOf(fn).Pointer()

	// Get function information from runtime
	fnInfo := runtime.FuncForPC(fnPtr)
	if fnInfo == nil {
		return "unknown"
	}

	// Get the full function name and location
	fullName := fnInfo.Name()
	file, line := fnInfo.FileLine(fnPtr)

	// Parse the function name
	// Example formats:
	// - package.FunctionName (regular function)
	// - package.Type.Method (method)
	// - package.FunctionName.func1 (closure inside FunctionName)
	// - package.glob..func1 (anonymous function at package level)

	// Remove package path, keep only the last part
	lastDot := strings.LastIndex(fullName, "/")
	if lastDot >= 0 {
		fullName = fullName[lastDot+1:]
	}

	// Split by dots to analyze structure
	parts := strings.Split(fullName, ".")
	if len(parts) < 2 {
		return cleanFunctionName(fullName)
	}

	// Get the last part (actual function/method name)
	funcName := parts[len(parts)-1]

	// Handle anonymous functions and closures
	if strings.HasPrefix(funcName, "func") || strings.Contains(funcName, "glob..func") {
		// Check if this is a closure from a named function
		if len(parts) >= 3 {
			// Check the parent context
			parentName := parts[len(parts)-2]

			// If parent is "glob" or starts with number, it's a package-level anonymous
			if parentName == "glob" || (len(parentName) > 0 && isNumeric(parentName[0])) {
				// Use file location for package-level anonymous functions
				if file != "" {
					return fmt.Sprintf("%s_L%d", filepath.Base(strings.TrimSuffix(file, ".go")), line)
				}
				return fmt.Sprintf("anonymous_L%d", line)
			}

			// If parent looks like a function name, use it
			// This handles cases like identifySession() returning a closure
			if parentName != "" && !strings.Contains(parentName, "..") {
				return parentName
			}
		}

		// Fallback to file and line for inline anonymous functions
		if file != "" {
			return fmt.Sprintf("%s_L%d", filepath.Base(strings.TrimSuffix(file, ".go")), line)
		}
		return "anonymous"
	}

	// Handle numbered functions (e.g., "1", "2" from init functions)
	if len(funcName) > 0 && isNumeric(funcName[0]) {
		if file != "" {
			return fmt.Sprintf("%s_L%d", filepath.Base(strings.TrimSuffix(file, ".go")), line)
		}
		return "func" + funcName
	}

	return cleanFunctionName(funcName)
}

// cleanFunctionName strips the "-fm" suffix the runtime gives a method value.
// It only ever receives a single name segment without dots, so closure
// suffixes such as ".func1" cannot reach it.
func cleanFunctionName(name string) string {
	return strings.TrimSuffix(name, "-fm")
}

// isNumeric checks if a byte represents a numeric character
func isNumeric(b byte) bool {
	return b >= '0' && b <= '9'
}
