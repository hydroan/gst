// Package through reaches a name through the internal package though it
// imports the public package forwarding it.
package through

import (
	"example.com/module/facade"
	"example.com/module/internal/other"
)

// Sum uses Local of the public package and Helper of the internal one.
func Sum() int { return facade.Local() + other.Helper() }
