// Package onlyforwards imports the public package for nothing but what it
// forwards.
package onlyforwards

import "example.com/module/core"

// Size uses a forwarded function and a forwarded constant.
func Size() core.Thing { return core.Make(core.Limit) }
