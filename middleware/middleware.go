// Package middleware is the HTTP middleware a project mounts: Register adds
// middleware to every API route, RegisterAuth to the routes of the
// authenticated group, and the constructors here build the middleware the
// framework ships for either. IAMSession and Authz are the middleware of the
// iam and authz modules, whose source files gg module copy copies into a
// project.
//
// The chain the framework mounts ahead of every route itself, and the
// machinery that mounts registered middleware onto the routes, are the
// framework's own.
package middleware

import (
	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/internal/middleware"
)

// Register adds middlewares that run on every API route. Call it from an init
// function: gin fixes the chain of a route as the route registers, so a call
// once the framework has bootstrapped panics rather than leave the routes
// without the middleware. Registered that way, they run in registration
// order, and on the routes of router.Auth ahead of every middleware
// RegisterAuth adds. When tracing is enabled, each middleware runs in a span
// of its own.
func Register(middlewares ...gin.HandlerFunc) {
	middleware.Register(middlewares...)
}

// RegisterAuth adds middlewares that run only on the routes registered on
// router.Auth: the place for authentication and authorization. Call it from an
// init function: like Register, a call once the framework has bootstrapped
// panics rather than leave the routes without the middleware. Registered that
// way, they run in registration order, after every middleware Register adds.
// When tracing is enabled, each middleware runs in a span of its own.
func RegisterAuth(middlewares ...gin.HandlerFunc) {
	middleware.RegisterAuth(middlewares...)
}
