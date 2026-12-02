package part_test

import (
	"testing"

	"example.com/module/module/sample"
)

// TestSize is the test of a module source, and reaches a name of the module
// sources through the public package of the module.
func TestSize(t *testing.T) {
	_ = sample.Size
}
