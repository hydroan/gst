package sample_test

import (
	"testing"

	"example.com/module/core"
	"example.com/module/internal/modulemodel/sample"
	"example.com/module/internal/other"
)

// TestThing is the test of a module source: project code like the source,
// importing the public package for what it forwards and, wrongly, an
// internal package.
func TestThing(t *testing.T) {
	var thing core.Thing
	thing, _ = sample.Thing()
	_, _ = thing, other.Helper()
}
