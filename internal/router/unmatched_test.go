package router_test

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/hydroan/gst/httpclient"
	"github.com/hydroan/gst/internal/i18n"
	"github.com/hydroan/gst/internal/testutil"
	"github.com/stretchr/testify/require"
)

// TestUnmatchedRequestsAnswerInTheEnvelope pins what this server answers when a
// request reaches no handler.
//
// gin's own default is plain text carrying neither the envelope nor a trace id,
// so a client reading the documented envelope could not tell it from a
// malformed response — and mistyping a path is the most common way to reach it.
//
// The ways to match nothing are answered apart: a path no route serves is not
// found, while a path that is served under another method is method not
// allowed, carrying the Allow header that names those methods. A near miss in
// spelling, such as a trailing slash, is not redirected to the route it
// resembles; it is not found, like any other path no route serves. The
// sentences are answered in the language the process answers in.
func TestUnmatchedRequestsAnswerInTheEnvelope(t *testing.T) {
	t.Run("a path no route serves", func(t *testing.T) {
		cli, err := httpclient.New(baseURL)
		require.NoError(t, err)

		_, err = cli.Do(t.Context(), http.MethodGet, "/api/there-is-no-such-route", nil)
		respErr := testutil.RequireError(t, err, http.StatusNotFound, "not found")
		requireRefusalEnvelope(t, respErr.Body, "not found")
	})

	// Read through the standard client rather than the framework one: this case
	// asserts a response header, and the framework client reports refusals as
	// an error that carries the body but not the headers.
	t.Run("a method the path does not serve", func(t *testing.T) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, baseURL+"/-/healthz", nil)
		require.NoError(t, err)

		rsp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer rsp.Body.Close()

		body, err := io.ReadAll(rsp.Body)
		require.NoError(t, err)

		require.Equal(t, http.StatusMethodNotAllowed, rsp.StatusCode, "response body: %s", body)
		require.Equal(t, http.MethodGet, rsp.Header.Get("Allow"),
			"a method-not-allowed answer has to name the methods the path does serve")
		requireRefusalEnvelope(t, body, "method not allowed")
	})

	// A trailing slash is not forgiven with a redirect. gin writes such a
	// redirect from its router before any handler is chosen and never runs the
	// middleware chain for it, so it would carry no trace id and no CORS
	// headers. The trace id asserted here is the evidence this request went
	// through the whole chain. The client does not follow redirects, so a
	// redirect shows up as the wrong status instead of being followed to a 200.
	t.Run("a served path with a trailing slash", func(t *testing.T) {
		noRedirects := &http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, baseURL+"/-/healthz/", nil)
		require.NoError(t, err)

		rsp, err := noRedirects.Do(req)
		require.NoError(t, err)
		defer rsp.Body.Close()

		body, err := io.ReadAll(rsp.Body)
		require.NoError(t, err)

		require.Equal(t, http.StatusNotFound, rsp.StatusCode,
			"response body: %s; Location: %s", body, rsp.Header.Get("Location"))
		requireRefusalEnvelope(t, body, "not found")
	})

	t.Run("in the language of the process", func(t *testing.T) {
		require.NoError(t, i18n.SetLanguage(i18n.Chinese))
		t.Cleanup(func() { require.NoError(t, i18n.SetLanguage(i18n.English)) })
		cli, err := httpclient.New(baseURL)
		require.NoError(t, err)

		_, err = cli.Do(t.Context(), http.MethodGet, "/api/there-is-no-such-route", nil)
		testutil.RequireError(t, err, http.StatusNotFound, "未找到")

		_, err = cli.Do(t.Context(), http.MethodPost, "/-/healthz", nil)
		testutil.RequireError(t, err, http.StatusMethodNotAllowed, "不支持该请求方法")
	})
}

// requireRefusalEnvelope asserts the fields every refusal this framework writes
// carries, whichever status it carries them under.
func requireRefusalEnvelope(t *testing.T, body []byte, msg string) {
	t.Helper()

	var envelope struct {
		Msg     string           `json:"msg"`
		Data    *json.RawMessage `json:"data"`
		TraceID *string          `json:"trace_id"`
	}
	require.NoError(t, json.Unmarshal(body, &envelope), "response body: %s", body)
	require.Equal(t, msg, envelope.Msg)
	require.NotNil(t, envelope.TraceID)
	require.NotEmpty(t, *envelope.TraceID, "a refusal has to carry the trace that explains it")
}
