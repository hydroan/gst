package ping_test

import (
	"testing"

	"demo/dao"
	"demo/model"

	"github.com/hydroan/gst/httpclient"
	"github.com/hydroan/gst/testutil"
	"github.com/stretchr/testify/require"
)

// TestList covers GET /api/pings, served by Lister in list.go: the route is
// public, so the request carries no session, and the answer carries the
// ticket count the component keeps.
func TestList(t *testing.T) {
	cli, err := httpclient.New(testutil.BaseURL())
	require.NoError(t, err)

	rsp, err := cli.Get[model.PingRsp](t.Context(), "/api/pings")
	require.NoError(t, err)
	require.Equal(t, "pong", rsp.Msg)
	require.Equal(t, dao.TicketCount(), rsp.Tickets)
}
