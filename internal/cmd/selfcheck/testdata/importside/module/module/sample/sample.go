// Package sample is the public package of the module sample: it forwards a
// name of its sources and declares Register itself.
package sample

import "example.com/module/internal/modulemodel/sample/part"

// Size forwards the constant of the module source.
const Size = part.Size

// Register is declared here.
func Register() {}
