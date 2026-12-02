// Package facade forwards a name of an internal package of another name,
// and declares Local itself.
package facade

import "example.com/module/internal/other"

// Helper forwards the internal function.
var Helper = other.Helper

// Local is declared here.
func Local() int { return 2 }
