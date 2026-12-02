// Package core holds what the public core package forwards, and Hidden,
// which it does not.
package core

// Limit is forwarded as a constant.
const Limit = 3

// Thing is forwarded as an alias.
type Thing struct{}

// Make is forwarded by a function handing its parameters on.
func Make(size int) Thing { return Thing{} }

// Hidden is the framework's alone.
func Hidden() int { return Limit }
