// Package stale carries a directive on an import the check reports nothing
// of.
package stale

import (
	"example.com/module/internal/core" //gst:import nothing calls for it
)

// Hidden uses the internal package alone.
func Hidden() int { return core.Hidden() }
