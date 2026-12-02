package serviceiamsession_test

import (
	"testing"

	"github.com/hydroan/gst/testutil"
)

func TestMain(m *testing.M) {
	testutil.Run(m, testutil.Server{Redis: true})
}
