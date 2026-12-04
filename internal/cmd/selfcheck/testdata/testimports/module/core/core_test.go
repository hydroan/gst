package core

import (
	"testing"

	_ "example.com/heavy"
	_ "example.com/heavy/bare"   //gst:testimport
	_ "example.com/heavy/marked" //gst:testimport the sample needs the heavy module
	_ "example.com/light"
	_ "example.com/light/extra" //gst:testimport the module light is needed already
	_ "example.com/module/plugin"
)

func TestCore(t *testing.T) {}
