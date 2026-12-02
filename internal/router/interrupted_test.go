package router_test

import (
	"io"
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/router"
	"github.com/stretchr/testify/require"
)

// interruptedRoute is the route of the test below: it sends the first part
// of a response and panics.
const interruptedRoute = "/interrupted/events"

func registerInterruptedRoute() {
	router.Public().GET(apiaction.APIPath(interruptedRoute), func(c *gin.Context) {
		c.Header("Content-Type", "text/event-stream")
		c.Status(http.StatusOK)
		_, _ = c.Writer.WriteString("data: one\n\n")
		c.Writer.Flush()
		panic("sample panic")
	})
}

// TestAPanicInAStartedResponseEndsTheConnection pins, through the chain Init
// mounts, what a client reads of a response a panic cut short: the part that
// was sent, and then a failure, the connection ended under it, where a
// response that ended there like a whole one would pass for complete.
func TestAPanicInAStartedResponseEndsTheConnection(t *testing.T) {
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, baseURL+apiaction.APIPath(interruptedRoute), nil)
	require.NoError(t, err)
	rsp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer rsp.Body.Close()

	body, err := io.ReadAll(rsp.Body)

	require.Error(t, err, "a response cut short must not read as one that ended")
	require.Equal(t, "data: one\n\n", string(body))
}
