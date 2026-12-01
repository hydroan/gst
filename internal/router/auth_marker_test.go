package router_test

import (
	"io"
	"net/http"
	"strconv"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/requestctx"
	"github.com/hydroan/gst/internal/router"
	"github.com/stretchr/testify/require"
)

// The routes of the test below, one on each group: each answers whether its
// request carries the mark of a route requiring authentication.
const (
	markedRoute   = "/auth-marker/marked"
	unmarkedRoute = "/auth-marker/unmarked"
)

func registerAuthMarkerRoutes() {
	answer := func(c *gin.Context) {
		c.String(http.StatusOK, strconv.FormatBool(c.GetBool(requestctx.KeyRequiresAuth)))
	}
	router.Auth().GET(apiaction.APIPath(markedRoute), answer)
	router.Public().GET(apiaction.APIPath(unmarkedRoute), answer)
}

// TestTheAuthenticatedGroupMarksItsRoutes pins what tells a route requiring
// authentication from a public one: a request to a route registered on
// router.Auth carries the mark the framework reads it by,
// requestctx.KeyRequiresAuth, and a request to one registered on
// router.Public does not.
func TestTheAuthenticatedGroupMarksItsRoutes(t *testing.T) {
	for route, want := range map[string]string{markedRoute: "true", unmarkedRoute: "false"} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, baseURL+apiaction.APIPath(route), nil)
		require.NoError(t, err)
		rsp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		body, err := io.ReadAll(rsp.Body)
		require.NoError(t, err)
		require.NoError(t, rsp.Body.Close())

		require.Equal(t, http.StatusOK, rsp.StatusCode, route)
		require.Equal(t, want, string(body), route)
	}
}
