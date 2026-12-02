// Command tool is a program gg builds inside a project: project code.
package main

import (
	"fmt"

	"example.com/module/core"
	"example.com/module/internal/other"
)

func main() {
	fmt.Println(core.Make(1), other.Helper())
}
