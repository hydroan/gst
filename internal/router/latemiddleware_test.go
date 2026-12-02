package router_test

import (
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/internal/middleware"
	"github.com/stretchr/testify/require"
)

// TestRegisterOnceTheRouterIsBuiltPanics pins that a middleware registered
// once the router is built is a programming error reported at once rather
// than left off the routes quietly, the way interceptor.Register reports an
// interceptor registered late: Init attaches the registered middleware to the
// groups the routes mount on, and gin fixes the chain of a route as the route
// registers, so one arriving later would guard nothing. The router of this
// package's tests is built already.
func TestRegisterOnceTheRouterIsBuiltPanics(t *testing.T) {
	pass := func(*gin.Context) {}

	require.PanicsWithValue(t, "middleware: Register after the router was built; register middleware in package init functions", func() { middleware.Register(pass) })
	require.PanicsWithValue(t, "middleware: RegisterAuth after the router was built; register middleware in package init functions", func() { middleware.RegisterAuth(pass) })
}
