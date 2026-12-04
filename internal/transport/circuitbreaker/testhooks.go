package circuitbreaker

import "time"

// This file holds the seam the tests of the clients reach for, and nothing
// else. The breakers of package httpclient and of internal/grpcclient decide
// by the clock and the draw of this package, which Go lets no test of another
// package replace; a deployment never chooses either, so neither is a knob.
// The package is internal, so nothing outside the framework can call it, and
// no path the framework runs does.

// Stub has every breaker read the time at *now and draw *chance, both for
// the test to set as it goes, and returns the function that puts the clock
// and the draw back. A chance of 0 drops every call the arithmetic gives any
// chance of a drop.
func Stub(now *time.Time, chance *float64) (restore func()) {
	previousClock, previousDraw := clock, draw
	clock = func() time.Time { return *now }
	draw = func() float64 { return *chance }
	return func() { clock, draw = previousClock, previousDraw }
}
