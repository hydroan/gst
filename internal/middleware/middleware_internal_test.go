package middleware

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/internal/requestctx"
	"github.com/hydroan/gst/middleware/ratelimiter"
	"github.com/stretchr/testify/require"
)

// TestGetFunctionNameNamesClosureAfterItsConstructor pins the name a registered
// middleware is logged and traced under: a handler built by a constructor is a
// closure, and it takes the constructor's name rather than a closure index.
func TestGetFunctionNameNamesClosureAfterItsConstructor(t *testing.T) {
	require.Equal(t, "RateLimiter", getFunctionName(ratelimiter.RateLimiter()))
}

// TestAttachMountsTheMarkFirstAndReportsARegisteredAuthMiddleware pins what
// Attach hands a router: the mark of a route requiring authentication on the
// authenticated group ahead of everything, then the registered middlewares,
// the common ones first, and whether one was registered for the authenticated
// group, which the mark is not.
func TestAttachMountsTheMarkFirstAndReportsARegisteredAuthMiddleware(t *testing.T) {
	// attach runs Attach on a registry holding what register registers and
	// nothing else. It returns the groups in the order each took a middleware,
	// what the authenticated one took, and what Attach reported.
	attach := func(t *testing.T, register func()) (order []string, onAuth []gin.HandlerFunc, guarded bool) {
		t.Helper()
		middlewareMu.Lock()
		wasCommon, wasAuth, wasAttached := commonMiddlewares, authMiddlewares, attached
		commonMiddlewares, authMiddlewares, attached = nil, nil, false
		middlewareMu.Unlock()
		t.Cleanup(func() {
			middlewareMu.Lock()
			commonMiddlewares, authMiddlewares, attached = wasCommon, wasAuth, wasAttached
			middlewareMu.Unlock()
		})
		register()
		guarded = Attach(
			func(gin.HandlerFunc) { order = append(order, "common") },
			func(mid gin.HandlerFunc) {
				order = append(order, "auth")
				onAuth = append(onAuth, mid)
			},
		)
		return order, onAuth, guarded
	}
	// marks reports whether mid leaves the mark on a request it runs on.
	marks := func(mid gin.HandlerFunc) bool {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		mid(c)
		return c.GetBool(requestctx.KeyRequiresAuth)
	}
	pass := func(*gin.Context) {}

	t.Run("no middleware registered for the authenticated group", func(t *testing.T) {
		order, onAuth, guarded := attach(t, func() { Register(pass) })

		require.Equal(t, []string{"auth", "common"}, order)
		require.True(t, marks(onAuth[0]))
		require.False(t, guarded, "the mark guards nothing")
	})

	t.Run("one registered", func(t *testing.T) {
		order, onAuth, guarded := attach(t, func() {
			Register(pass)
			RegisterAuth(pass)
		})

		require.Equal(t, []string{"auth", "common", "auth"}, order)
		require.True(t, marks(onAuth[0]))
		require.True(t, guarded)
	})
}
