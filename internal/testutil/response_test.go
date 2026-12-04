package testutil_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/httpclient"
	"github.com/hydroan/gst/internal/testutil"
	"github.com/stretchr/testify/require"
)

func TestRequireErrorAcceptsWrappedRejectionAndReturnsIt(t *testing.T) {
	err := errors.Wrap(&httpclient.Error{
		StatusCode: http.StatusForbidden,
		Msg:        "permission denied for sample",
	}, "call sample endpoint")

	respErr := testutil.RequireError(t, err, http.StatusForbidden, "permission denied", "sample")
	require.Equal(t, http.StatusForbidden, respErr.StatusCode)
}

func TestDecodeRespReturnsDecodedPayload(t *testing.T) {
	resp := &httpclient.Envelope{
		Msg:     "success",
		Data:    json.RawMessage(`{"name":"sample","count":2}`),
		TraceID: "trace-1",
	}

	rsp := testutil.DecodeResp[struct {
		Name  string `json:"name"`
		Count int    `json:"count"`
	}](t, resp)
	require.Equal(t, "sample", rsp.Name)
	require.Equal(t, 2, rsp.Count)
}

func TestRequireDataFieldsSeesTopLevelFields(t *testing.T) {
	resp := &httpclient.Envelope{
		Data: json.RawMessage(`{"enabled":false,"device_count":0}`),
	}

	testutil.RequireDataFields(t, resp, "enabled", "device_count")
}
