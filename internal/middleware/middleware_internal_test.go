package middleware

import (
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/internal/requestctx"
	"github.com/stretchr/testify/require"
)

// TestFunctionNameNamesClosureAfterItsConstructor pins the name a registered
// middleware is logged and traced under: a handler built by a constructor is a
// closure, and it takes the constructor's name rather than a closure index.
func TestFunctionNameNamesClosureAfterItsConstructor(t *testing.T) {
	require.Equal(t, "sampleLimiter", functionName(sampleLimiter(1)))
}

// sampleLimiter builds a middleware the way a configurable one is built: a
// constructor returning a closure over its settings.
func sampleLimiter(capacity int) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Set("capacity", capacity)
	}
}

// TestAttachMountsTheFrameworksOwnFirstAndReportsARegisteredAuthMiddleware
// pins what Attach hands a router: what the framework mounts itself ahead of
// everything, the mark of a route requiring authentication on the
// authenticated group and the limit on the requests answered at once on every
// API route; then the registered middlewares, the common ones first; and
// whether one was registered for the authenticated group, which the mark is
// not.
func TestAttachMountsTheFrameworksOwnFirstAndReportsARegisteredAuthMiddleware(t *testing.T) {
	// attached is what a run of Attach handed the router: the groups in the
	// order each took a middleware, what each of the two took, and what
	// Attach reported.
	type attachment struct {
		order            []string
		onCommon, onAuth []gin.HandlerFunc
		guarded          bool
	}
	// attach runs Attach on a registry holding what register registers and
	// nothing else.
	attach := func(t *testing.T, register func()) (got attachment) {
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
		got.guarded = Attach(
			func(mid gin.HandlerFunc) {
				got.order = append(got.order, "common")
				got.onCommon = append(got.onCommon, mid)
			},
			func(mid gin.HandlerFunc) {
				got.order = append(got.order, "auth")
				got.onAuth = append(got.onAuth, mid)
			},
		)
		return got
	}
	// marks reports whether mid leaves the mark on a request it runs on.
	marks := func(mid gin.HandlerFunc) bool {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		mid(c)
		return c.GetBool(requestctx.KeyRequiresAuth)
	}
	pass := func(*gin.Context) {}

	t.Run("no middleware registered for the authenticated group", func(t *testing.T) {
		got := attach(t, func() { Register(pass) })

		require.Equal(t, []string{"auth", "common", "common"}, got.order)
		require.True(t, marks(got.onAuth[0]))
		require.Equal(t, "inFlightLimit", functionName(got.onCommon[0]))
		require.False(t, got.guarded, "the mark guards nothing")
	})

	t.Run("one registered", func(t *testing.T) {
		got := attach(t, func() {
			Register(pass)
			RegisterAuth(pass)
		})

		require.Equal(t, []string{"auth", "common", "common", "auth"}, got.order)
		require.True(t, marks(got.onAuth[0]))
		require.Equal(t, "inFlightLimit", functionName(got.onCommon[0]))
		require.True(t, got.guarded)
	})
}
