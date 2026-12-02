// Package core forwards the internal core package, and declares Own itself.
package core

import "example.com/module/internal/core"

// Limit forwards the internal constant.
const Limit = core.Limit

// Thing forwards the internal type.
type Thing = core.Thing

// Make forwards the internal function.
func Make(size int) Thing { return core.Make(size) }

// Own is declared here: no internal package has it.
func Own() string { return "own" }
