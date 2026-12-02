package core_test

import (
	"testing"

	"example.com/module/core"
	internalcore "example.com/module/internal/core" //gst:import the test compares the two sides
)

// TestThingIsTheInternalThing holds the alias against the internal type.
func TestThingIsTheInternalThing(t *testing.T) {
	var thing core.Thing = internalcore.Thing{}
	_ = thing
}
