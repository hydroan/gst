package grpcclient

import (
	"strings"
	"testing"

	"github.com/hydroan/gst/internal/execctx"
	"github.com/stretchr/testify/require"
)

// TestTraceIDTravelsUnderTheSharedHeaderInLowerCase pins the metadata key
// of the trace id: the header the HTTP client carries it in, already in lower
// case. Metadata lowercases a key on every write, and allocates to do it for
// a key that is not, once a call here.
func TestTraceIDTravelsUnderTheSharedHeaderInLowerCase(t *testing.T) {
	require.Equal(t, strings.ToLower(execctx.HeaderTraceID), keyTraceID)
}
