package router_test

import (
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/router"
	"github.com/stretchr/testify/require"
)

// The routes of the test below, one on each group: the held one answers when
// the test lets it, the prompt one at once.
const (
	heldRoute   = "/in-flight/held"
	promptRoute = "/in-flight/prompt"
)

// What the test below and the handler of heldRoute tell each other: the
// handler that it runs, the test that it may answer, which the test says
// once and need not wait on the handler to say.
var (
	inFlightEntered = make(chan struct{})
	inFlightRelease = make(chan struct{}, 1)
)

func registerInFlightRoutes() {
	router.Auth().GET(apiaction.APIPath(heldRoute), func(c *gin.Context) {
		inFlightEntered <- struct{}{}
		<-inFlightRelease
		c.Status(http.StatusNoContent)
	})
	router.Public().GET(apiaction.APIPath(promptRoute), func(c *gin.Context) { c.Status(http.StatusNoContent) })
}

// TestTheAPIRoutesShareTheSlotsAndTheListenersOwnTakeNone pins where the
// server Init builds holds its requests to server.max_in_flight_requests,
// with one slot and a request of the authenticated group holding it: a
// request to a route of the public group is refused, 503 with a Retry-After
// of one second and the sentence of the refusal, while the probes and the
// metrics, which the listener serves of its own, are answered; and the slot
// is the next request's once the one holding it is answered.
func TestTheAPIRoutesShareTheSlotsAndTheListenersOwnTakeNone(t *testing.T) {
	original := config.App.Server.MaxInFlightRequests
	config.App.Server.MaxInFlightRequests = 1
	t.Cleanup(func() { config.App.Server.MaxInFlightRequests = original })
	// get answers the status, the Retry-After and the body of a GET of path.
	get := func(path string) (status int, retryAfter string, body []byte, err error) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, baseURL+path, nil)
		if err != nil {
			return 0, "", nil, err
		}
		rsp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, "", nil, err
		}
		defer rsp.Body.Close()
		body, err = io.ReadAll(rsp.Body)
		return rsp.StatusCode, rsp.Header.Get("Retry-After"), body, err
	}
	type answer struct {
		status int
		err    error
	}
	held := make(chan answer, 1)
	go func() {
		status, _, _, err := get(apiaction.APIPath(heldRoute))
		held <- answer{status, err}
	}()
	select {
	case <-inFlightEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("the request holding the slot was not served")
	}
	release := sync.OnceFunc(func() { inFlightRelease <- struct{}{} })
	t.Cleanup(release)

	status, retryAfter, body, err := get(apiaction.APIPath(promptRoute))
	require.NoError(t, err)
	require.Equal(t, http.StatusServiceUnavailable, status)
	require.Equal(t, "1", retryAfter)
	var envelope struct {
		Msg string `json:"msg"`
	}
	require.NoError(t, json.Unmarshal(body, &envelope), string(body))
	require.Equal(t, "the server is overloaded", envelope.Msg)
	for _, own := range []string{"/-/healthz", "/-/readyz", "/metrics"} {
		status, _, _, err = get(own)
		require.NoError(t, err, own)
		require.Equal(t, http.StatusOK, status, own)
	}

	release()
	select {
	case got := <-held:
		require.NoError(t, got.err)
		require.Equal(t, http.StatusNoContent, got.status)
	case <-time.After(5 * time.Second):
		t.Fatal("the request holding the slot was not answered")
	}
	status, _, _, err = get(apiaction.APIPath(promptRoute))
	require.NoError(t, err)
	require.Equal(t, http.StatusNoContent, status)
}
