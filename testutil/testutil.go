// Package testutil is the test suite a gst project writes its tests against.
//
// A test package hands Run everything it needs and gets a running application
// back: the backing services come up in containers of their own, the framework
// bootstraps against them, the server starts serving, and all of it is released
// once the tests are done. Nothing has to be installed on the machine running
// the tests beyond a container runtime.
//
//	var baseURL = testutil.BaseURL()
//
//	func TestMain(m *testing.M) {
//		testutil.Run(m, testutil.Server{
//			Database: config.DBMySQL,
//			Redis:    true,
//			Routes:   router.Init,
//		})
//	}
//
//	func TestPing(t *testing.T) {
//		cli, err := httpclient.New(baseURL)
//		require.NoError(t, err)
//
//		rsp, err := cli.Get[model.PingRsp](t.Context(), "/api/pings")
//		require.NoError(t, err)
//		require.NotNil(t, rsp)
//	}
//
// A route on router.Auth, where every model action not declared Public() is
// registered, goes through the auth middleware the project registers, which
// reads the credentials the client carries: a token set with
// httpclient.WithToken, headers set with httpclient.WithHeader, and the
// cookies earlier responses set, kept in its cookie jar; a project using the
// iam module logs a test in with the iamtest package under this one.
// Rejections are asserted with RequireError. A project serving gRPC calls
// its listener on the connection NewGRPCClient returns, which the client the
// protobuf plugin generated takes; the session or token a call presents
// travels in its context, see grpc.WithBearer.
//
// Database state is asserted with the Require* family, which reads rows back
// through the framework query chain and fails the test when the state does
// not match. Writing rows is not its job: tests seed and mutate data through
// the database chain or their own seed helpers.
//
// This package forwards to the framework-internal implementation and adds no
// behavior of its own.
package testutil

import (
	"testing"

	"github.com/hydroan/gst/httpclient"
	"github.com/hydroan/gst/internal/gst"
	testutil "github.com/hydroan/gst/internal/testutil"
	"github.com/hydroan/gst/internal/testutil/swap"
	"google.golang.org/grpc"
)

// Server declares what a test package needs before its tests can run.
type Server = testutil.Server

// Run prepares what s declares, starts the test server, runs the tests and
// releases everything afterwards. It is the whole body of a test package's
// TestMain and returns once the tests have run and everything is released,
// so a call TestMain defers runs; the test binary then exits with the result
// of the tests, which testing hands to os.Exit itself once TestMain returns.
//
// The log files of the run live in a temporary directory that is removed at
// release, and their sinks are buffered, so they are not something a test can
// read back. A test that asserts on logging swaps in a scratch logger of its
// own and flushes it before reading; the cronjob package's tests show the
// pattern.
func Run(m *testing.M, s Server) {
	testutil.Run(m, s)
}

// BaseURL returns the test server base address clients are constructed with.
func BaseURL() string {
	return testutil.BaseURL()
}

// URL returns an absolute URL of the test server for path. The port is picked
// per test binary, so an endpoint can be declared as a package-level variable.
func URL(path string) string {
	return testutil.URL(path)
}

// GRPCTarget returns the address of the test server's gRPC listener, the
// target NewGRPCClient connects to, and the one to hand NewClient of the
// framework's grpc package for a connection with options of its own. The
// port is picked per test binary, so the target can be declared as a
// package-level variable. The listener comes up only when the test binary
// registers the project's gRPC services: import the project's pb package the
// way main.go does, `_ "myapp/pb"`, next to the other project imports of the
// file declaring TestMain; a test binary that registered none is told so,
// GRPCTarget panicking with that import to add.
func GRPCTarget() string {
	return testutil.GRPCTarget()
}

// NewGRPCClient returns a connection to the test server's gRPC listener, at
// GRPCTarget, in plaintext, the way the listener is served: the connection
// NewClient of the framework's grpc package gives a service to call another
// gst service on, which connects at its first call, closed when the test
// ends; the client the protobuf plugin generated takes the connection. A call
// made on it presents no credential of its own: a session id or a token
// travels in the call's context, see grpc.WithBearer.
func NewGRPCClient(t *testing.T) *grpc.ClientConn {
	t.Helper()

	return testutil.NewGRPCClient(t)
}

// DecodeResp asserts that resp carries a successful envelope and returns the
// decoded payload.
func DecodeResp[RSP any](t *testing.T, resp *httpclient.Envelope) RSP {
	t.Helper()

	return testutil.DecodeResp[RSP](t, resp)
}

// RequireError asserts that err is a server-side rejection with the given
// HTTP status code and that the message contains every msgContains entry.
// The rejection is returned by value for follow-up asserts, such as the raw
// body.
func RequireError(t *testing.T, err error, statusCode int, msgContains ...string) httpclient.Error {
	t.Helper()

	return testutil.RequireError(t, err, statusCode, msgContains...)
}

// RequireDataFields asserts that the raw envelope data carries every named
// top-level JSON field, guarding serialization contracts against fields
// silently vanishing behind omitempty.
func RequireDataFields(t *testing.T, resp *httpclient.Envelope, fields ...string) {
	t.Helper()

	testutil.RequireDataFields(t, resp, fields...)
}

// RequireGet asserts that the row with the given id exists and returns it.
func RequireGet[T any, M interface {
	gst.Model
	*T
}](t *testing.T, id string) M {
	t.Helper()

	return testutil.RequireGet[T, M](t, id)
}

// RequireFirst asserts that at least one row matches the query and returns
// the first match. A nil or zero-value query matches no rows: WithQuery keeps
// the framework's empty-query safety check, so a deliberate full-table read
// stays on the database chain.
func RequireFirst[T any, M interface {
	gst.Model
	*T
}](t *testing.T, query M) M {
	t.Helper()

	return testutil.RequireFirst[T, M](t, query)
}

// RequireList asserts that listing the rows matching the query succeeds and
// returns them, sorted by orders when given. An empty result is a valid
// return; length assertions stay with the caller. A nil or zero-value query
// matches no rows: WithQuery keeps the framework's empty-query safety check,
// so a deliberate full-table read stays on the database chain.
func RequireList[T any, M interface {
	gst.Model
	*T
}](t *testing.T, query M, orders ...gst.Order) []M {
	t.Helper()

	return testutil.RequireList[T, M](t, query, orders...)
}

// RequireCount asserts that counting the rows matching the query succeeds
// and returns the count. A nil or zero-value query matches no rows: WithQuery
// keeps the framework's empty-query safety check, so a deliberate full-table
// count stays on the database chain.
func RequireCount[T any, M interface {
	gst.Model
	*T
}](t *testing.T, query M) int {
	t.Helper()

	return testutil.RequireCount[T, M](t, query)
}

// RequireNoRow asserts that no row with the given id is visible through the
// regular query path. A hard-deleted and a soft-deleted row both satisfy it;
// RequireSoftDeleted additionally pins that a soft-deleted row is kept.
func RequireNoRow[T any, M interface {
	gst.Model
	*T
}](t *testing.T, id string) {
	t.Helper()

	testutil.RequireNoRow[T, M](t, id)
}

// RequireSoftDeleted asserts that the row with the given id is soft-deleted:
// gone from the regular query path while WithDeleted still finds it, both
// read across every tenant.
func RequireSoftDeleted[T any, M interface {
	gst.Model
	*T
}](t *testing.T, id string) {
	t.Helper()

	testutil.RequireSoftDeleted[T, M](t, id)
}

// SwapValue sets *field to value for the duration of the test and restores
// the previous value on cleanup, the way t.Setenv does for environment
// variables. It swaps process-wide state such as bootstrapped configuration
// fields, so the test must not run in parallel with any other: like
// t.Setenv, SwapValue panics in a test that called t.Parallel, and a later
// t.Parallel call panics too.
func SwapValue[T any](t *testing.T, field *T, value T) {
	t.Helper()

	swap.Value(t, field, value)
}

// DownloadCSV downloads path as a CSV export through cli and parses the
// attachment into records, stripping a leading UTF-8 BOM if present. The
// helper sets the CSV format parameter itself; opts carry the remaining
// query parameters, such as filters.
func DownloadCSV(t *testing.T, cli *httpclient.Client, path string, opts ...httpclient.RequestOption) [][]string {
	t.Helper()

	return testutil.DownloadCSV(t, cli, path, opts...)
}
