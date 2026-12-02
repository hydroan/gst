// Package direct imports the public package of a module for a name it
// declares, and reaches a name of the module sources through the source.
package direct

import (
	"example.com/module/internal/modulemodel/sample/part"
	"example.com/module/module/sample"
)

// Size registers the module and uses the constant of its source.
func Size() int {
	sample.Register()
	return part.Size
}
