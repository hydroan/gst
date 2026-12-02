package versionmod

import (
	"testing"
	"time"

	"github.com/hydroan/gst/config"
	"github.com/stretchr/testify/require"
)

// TestVersionReportsTheBuildTime checks build_time against the build time the
// application records: a frontend compares it to tell a new release from a
// restart, so it must not follow the process start time.
func TestVersionReportsTheBuildTime(t *testing.T) {
	original := config.App.AppInfo.BuildTime
	t.Cleanup(func() { config.App.AppInfo.BuildTime = original })

	built := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	config.App.AppInfo.BuildTime = built
	rsp, err := new(versionService).List(nil, nil)
	require.NoError(t, err)
	require.Equal(t, built.Unix(), rsp.BuildTime)

	// A binary built without a recorded build time reports none.
	config.App.AppInfo.BuildTime = time.Time{}
	rsp, err = new(versionService).List(nil, nil)
	require.NoError(t, err)
	require.Zero(t, rsp.BuildTime)
}
