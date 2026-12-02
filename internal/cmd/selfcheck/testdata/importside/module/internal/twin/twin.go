// Package twin imports the public package and the internal one of the same
// name.
package twin

import (
	"example.com/module/core"
	internalcore "example.com/module/internal/core"
)

// Both uses a name of each.
func Both() (string, int) { return core.Own(), internalcore.Hidden() }
