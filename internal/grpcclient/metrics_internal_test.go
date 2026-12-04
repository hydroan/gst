package grpcclient

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestServerOfReadsTheServerFromATarget pins the address and the port a call
// is labeled with, read from the canonical target of its connection the way
// otelgrpc reads it: the host and the port of the endpoint of a dns or
// passthrough target, whatever authority the dns one names; an endpoint
// without a numeric port and the path of a unix socket are the address
// alone; and a target that is no URL, or an endpoint that is no host and
// port, is its own address.
func TestServerOfReadsTheServerFromATarget(t *testing.T) {
	for target, want := range map[string]server{
		"dns:///sample.internal:443":           {address: "sample.internal", port: "443"},
		"dns://8.8.8.8:53/sample.internal:443": {address: "sample.internal", port: "443"},
		"dns:///sample.internal":               {address: "sample.internal"},
		"dns:///sample.internal:https":         {address: "sample.internal"},
		"dns:///[::1]:9090":                    {address: "::1", port: "9090"},
		"passthrough:///127.0.0.1:9090":        {address: "127.0.0.1", port: "9090"},
		"unix:///run/sample.sock":              {address: "/run/sample.sock"},
		"unix:sample.sock":                     {address: "sample.sock"},
		"sample:///records":                    {address: "records"},
		"%zz":                                  {address: "%zz"},
	} {
		require.Equal(t, want, serverOf(target), target)
	}
}
