// Package boot stands for what every project imports: it imports core and the
// module light.
package boot

import (
	_ "example.com/light"
	_ "example.com/module/core"
)
