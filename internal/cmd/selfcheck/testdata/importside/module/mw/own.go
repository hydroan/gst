package mw

import "example.com/module/core"

// Own is declared in a file no manifest names: the framework's own, held
// to importing the internal package.
func Own() core.Thing { return core.Make(2) }
