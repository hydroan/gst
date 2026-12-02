package core_test

import (
	"testing"

	"example.com/module/core"
)

// TestMake tests the public package from outside, forwarded names alone.
func TestMake(t *testing.T) {
	_ = core.Make(core.Limit)
}
