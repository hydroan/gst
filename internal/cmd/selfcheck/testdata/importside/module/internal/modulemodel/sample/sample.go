// Package sample is a module source: project code, importing the public
// package for what it forwards and, wrongly, an internal package.
package sample

import (
	"example.com/module/core"
	"example.com/module/internal/modulemodel/sample/part"
	"example.com/module/internal/other"
)

// Thing uses a forwarded type, a module source and the internal package.
func Thing() (core.Thing, int) { return core.Make(part.Size), other.Helper() }
