// Package mw holds a source file a module manifest names: project code.
package mw

import (
	"example.com/module/core"
	"example.com/module/internal/other"
)

// Sample uses a forwarded function and the internal package.
func Sample() (core.Thing, int) { return core.Make(1), other.Helper() }
