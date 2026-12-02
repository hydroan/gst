package sample_test

import (
	"testing"

	"example.com/module/module/sample"
)

// TestRegister tests the public package of the module from outside, and
// reaches a name of the module sources through it.
func TestRegister(t *testing.T) {
	sample.Register()
	_ = sample.Size
}
