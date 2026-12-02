// Package noreason lets an import stand without saying why.
package noreason

import (
	"example.com/module/core"
	internalcore "example.com/module/internal/core" //gst:import
)

// Both uses a name of each.
func Both() (string, int) { return core.Own(), internalcore.Hidden() }
