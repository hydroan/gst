package main

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestCheckTestImports runs the check over a fixture module whose package boot
// stands for what every project imports: boot imports core and the module
// light, and nothing imports plugin, which imports the module heavy. Reported
// are the imports of core's tests that bring heavy, directly or through
// plugin, and the directives that let nothing stand: one giving no reason, one
// on an import bringing nothing, and one in a test of plugin, which no project
// builds. Left alone are the imports of testing and light, the one of core by
// its external test, the one a directive with a reason speaks for, and the
// test of plugin importing heavy.
func TestCheckTestImports(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("testdata", "testimports", "module"))
	require.NoError(t, err)
	saved := frameworkImports
	frameworkImports = []string{"example.com/module/boot", "testing"}
	t.Cleanup(func() { frameworkImports = saved })

	violations, err := checkTestImports(root, nil)
	require.NoError(t, err)
	require.Equal(t, []violation{
		broughtViolation("core/core_test.go", 6, "example.com/heavy", "example.com/heavy"),
		{File: "core/core_test.go", Message: "//gst:testimport at core/core_test.go:7 gives no reason: say why the file needs the import after the directive"},
		{File: "core/core_test.go", Message: "//gst:testimport at core/core_test.go:10 speaks for no import the check reports: drop the directive"},
		broughtViolation("core/core_test.go", 11, "example.com/module/plugin", "example.com/heavy"),
		broughtViolation("core/core_x_test.go", 4, "example.com/heavy", "example.com/heavy"),
		{File: "plugin/plugin_test.go", Message: "//gst:testimport at plugin/plugin_test.go:3 speaks for no import the check reports: drop the directive"},
	}, violations)
}

// broughtViolation is what the check reports of the import of imported at
// line of file, which brings modules into every project.
func broughtViolation(file string, line int, imported, modules string) violation {
	return violation{File: file, Message: fmt.Sprintf(
		"Test file '%s:%d': %s brings %s into the go.sum of every project, whose go mod tidy keeps what the tests of the packages it builds import: "+
			"move the test into internal/integration, whose packages nothing imports, or say why the import stays at the end of its line: //gst:testimport <reason>",
		file, line, imported, modules,
	)}
}
