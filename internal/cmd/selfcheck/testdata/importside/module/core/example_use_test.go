package core_test

import (
	"fmt"

	"example.com/module/core"
	"example.com/module/internal/other"
)

// ExampleMake is written as project code, and imports an internal package.
func ExampleMake() {
	_ = core.Make(1)
	fmt.Println(other.Helper())
	// Output: 1
}
