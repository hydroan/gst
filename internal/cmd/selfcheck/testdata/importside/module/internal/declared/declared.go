// Package declared imports the public package for a name it declares, and
// spells what it forwards through it.
package declared

import "example.com/module/core"

// Name uses Own, and Make beside it.
func Name() (string, core.Thing) { return core.Own(), core.Make(1) }
