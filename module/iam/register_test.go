package iam_test

import (
	"fmt"
	"net/http"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/goforj/godump"
	"github.com/hydroan/gst/authz/rbac"
	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/httpclient"
	"github.com/hydroan/gst/interceptor"
	serviceiamaccount "github.com/hydroan/gst/internal/moduleservice/iam/account"
	"github.com/hydroan/gst/internal/moduleservice/iam/iamconfig"
	"github.com/hydroan/gst/internal/testutil"
	"github.com/hydroan/gst/middleware"
	"github.com/hydroan/gst/module/iam"
	gstredis "github.com/hydroan/gst/redis"
	"github.com/stretchr/testify/require"
)

const rootPassword = "12345678"

var baseURL = testutil.BaseURL()

const (
	signupPath         = "/api/signup"
	loginPath          = "/api/login"
	logoutPath         = "/api/logout"
	changepasswordPath = "/api/iam/change-password"
	resetpasswordPath  = "/api/iam/reset-password"
	currentPath        = "/api/iam/session/current"
)

func adminUserPath(userID string) string {
	return "/api/iam/admin/users/" + userID
}

// clientNetworkSeq numbers the networks newClientNetwork hands out. TestMain
// starts it where the clock stands, so that two runs sharing one Redis within
// the window of a count do not hand out the same ones.
var clientNetworkSeq atomic.Int64

// newClientNetwork returns the /64 no other call returned, without its
// length, "2001:db8:1a2b:3c4d"; IAM counts the failed logins and the signups
// of an IPv6 client by that prefix.
func newClientNetwork() string {
	n := clientNetworkSeq.Add(1)
	return fmt.Sprintf("2001:db8:%x:%x", (n>>16)&0xffff, n&0xffff)
}

// newClientAddress returns an address of a network of its own (see
// newClientNetwork), for a client whose failed logins and signups are to be
// held against no other.
func newClientAddress() string { return newClientNetwork() + "::1" }

// from has the server take the client to be at address: the server of the
// tests trusts its loopback peers to name the client they forward for (see
// TestMain).
func from(address string) httpclient.Option {
	return httpclient.WithHeader(http.Header{"X-Forwarded-For": {address}})
}

// sessionClient returns a client that presents the given session id.
func sessionClient(t *testing.T, sessionID string) *httpclient.Client {
	t.Helper()

	cli, err := httpclient.New(baseURL, httpclient.WithCookie(&http.Cookie{
		Name:  "session_id",
		Value: sessionID,
	}))
	require.NoError(t, err)
	return cli
}

func TestMain(m *testing.M) {
	// NOTE: do not remove me
	godump.Dump()

	// The root account the tests log in as is seeded the way a deployment's
	// is, by the module from IAM_ROOT_PASSWORD at the start.
	os.Setenv(iamconfig.IAM_ROOT_PASSWORD, rootPassword)
	// The loopback peers every test connects from are trusted to forward for
	// a client, so that a test says which address it logs in or signs up
	// from (see from) rather than share the one the counts of IAM would hold
	// against all of them.
	os.Setenv(config.SERVER_TRUSTED_PROXIES, "127.0.0.1,::1")
	clientNetworkSeq.Store(time.Now().UnixNano())
	// A window of the failed logins that is not the default, for
	// TestTheEnvironmentSetsTheSectionOfTheModule to find in force.
	os.Setenv(iamconfig.IAM_LOGIN_FAILURE_WINDOW, loginFailureWindow.String())
	testutil.Run(m, testutil.Server{
		Database: config.DBMySQL,
		Redis:    true,
		Register: func() {
			iam.Register()
			// The session check, mounted the way a project mounts it, on
			// both listeners.
			middleware.RegisterAuth(middleware.IAMSession())
			interceptor.RegisterAuth(interceptor.IAMSession())
		},
		Routes: registerRequestMetadataProbe,
	})
}

// loginFailureWindow is the window of the failed logins the tests run under,
// set through the environment before the start (see TestMain).
const loginFailureWindow = 14 * time.Minute

// TestTheEnvironmentSetsTheSectionOfTheModule covers the section [iam] the
// module registers: the window its environment variable set before the start
// of this test binary is the one a failed login is kept on record for.
func TestTheEnvironmentSetsTheSectionOfTheModule(t *testing.T) {
	user := accountSignupUser(t, "register_environment", "12345678")
	accountRequireLoginRejected(t, user.Username, "wrong-password")

	ttl, err := gstredis.TTL(t.Context(), "iam:login:failure:account:"+user.Username)
	require.NoError(t, err)
	require.LessOrEqual(t, ttl, loginFailureWindow)
	require.Greater(t, ttl, loginFailureWindow-time.Minute)
}

// TestSeedRootWritesTheRootAccountOnce covers SeedRoot beyond the start of
// this test binary, which seeded the root account the tests log in as from
// IAM_ROOT_PASSWORD: run again with another password in the section it
// leaves the account alone, so the first password still logs in and the
// second does not; a password under the rule a signup's is held to is
// refused, naming the variable; a key left empty writes nothing.
func TestSeedRootWritesTheRootAccountOnce(t *testing.T) {
	section := config.Get[*iamconfig.IAM]()
	t.Cleanup(func() { section.RootPassword = rootPassword })

	section.RootPassword = "another-password"
	require.NoError(t, serviceiamaccount.SeedRoot(t.Context(), nil))
	accountLoginRoot(t)
	accountRequireLoginRejected(t, rbac.UserRoot, "another-password")

	section.RootPassword = "short"
	require.ErrorContains(t, serviceiamaccount.SeedRoot(t.Context(), nil), "IAM_ROOT_PASSWORD")

	section.RootPassword = ""
	require.NoError(t, serviceiamaccount.SeedRoot(t.Context(), nil))
}
