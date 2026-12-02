// Package versionmod provides the version API module; the name avoids
// conflicting with the standard library package go/version.
package versionmod

import (
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/module"
)

// Register registers the version module.
//
// Models and results:
//   - Version, VersionRsp
//
// Routes:
//   - GET /api/version
func Register() {
	module.Use(module.NewWrapper("version", true, &versionService{}), module.Resource(apiaction.List))
}
