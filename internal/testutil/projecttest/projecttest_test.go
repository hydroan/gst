package projecttest_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hydroan/gst/internal/testutil/projecttest"
	"github.com/stretchr/testify/require"
	"golang.org/x/mod/modfile"
)

// TestTempDirWritesAProjectOnTheRepository pins the project TempDir writes:
// the framework's go.mod under the module path given, at the framework's go
// version and with every requirement of the framework, the framework required
// at the zero pseudo-version and replaced by the repository's root, and the
// framework's go.sum.
func TestTempDirWritesAProjectOnTheRepository(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	require.NoError(t, err)
	framework := parseGoMod(t, filepath.Join(root, "go.mod"))

	dir := projecttest.TempDir(t, "tmpapp")
	project := parseGoMod(t, filepath.Join(dir, "go.mod"))

	require.Equal(t, "tmpapp", project.Module.Mod.Path)
	require.Equal(t, framework.Go.Version, project.Go.Version)
	required := map[string]string{}
	for _, requirement := range project.Require {
		required[requirement.Mod.Path] = requirement.Mod.Version
	}
	for _, requirement := range framework.Require {
		require.Equal(t, requirement.Mod.Version, required[requirement.Mod.Path], requirement.Mod.Path)
	}
	require.Equal(t, "v0.0.0-00010101000000-000000000000", required["github.com/hydroan/gst"])
	replaced := map[string]string{}
	for _, replacement := range project.Replace {
		replaced[replacement.Old.Path] = replacement.New.Path
	}
	require.Equal(t, root, replaced["github.com/hydroan/gst"])

	frameworkSum, err := os.ReadFile(filepath.Join(root, "go.sum"))
	require.NoError(t, err)
	projectSum, err := os.ReadFile(filepath.Join(dir, "go.sum"))
	require.NoError(t, err)
	require.Equal(t, string(frameworkSum), string(projectSum))
}

// parseGoMod parses the go.mod file at path.
func parseGoMod(t *testing.T, path string) *modfile.File {
	t.Helper()

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	file, err := modfile.Parse(path, data, nil)
	require.NoError(t, err)
	return file
}
