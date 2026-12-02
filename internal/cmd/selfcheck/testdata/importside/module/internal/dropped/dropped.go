// Package dropped imports the public package for nothing but what it
// forwards, beside the internal package it forwards.
package dropped

import (
	"example.com/module/facade"
	"example.com/module/internal/other"
)

// Sum reaches the one function both ways.
func Sum() int { return facade.Helper() + other.Helper() }
