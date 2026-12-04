// Package projecttest makes the projects the framework's own tests run the go
// command and gg's tools in: a module in a temporary directory that depends
// on this repository's source tree the way a project depends on the
// framework.
//
// What a go command run in such a project reads of the framework, it reads in
// a child process, whose reads go test does not record: a test's cached
// result drops on a change to what the test itself read, the framework's
// go.mod and go.sum among them, not on a change to the framework's sources
// the go command compiled.
package projecttest

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"golang.org/x/mod/modfile"
)

// frameworkModulePath is the module path of the framework, the one a project
// requires.
const frameworkModulePath = "github.com/hydroan/gst"

// frameworkVersion is the version a project requires the framework at. The
// replacement by the repository's root decides what the requirement resolves
// to, so the version holds no meaning: it is the zero pseudo-version.
const frameworkVersion = "v0.0.0-00010101000000-000000000000"

// TempDir returns a new temporary directory holding a project module named
// modulePath that depends on the framework at this repository's source tree.
// Its go.mod is the framework's own under modulePath, every requirement and
// replacement kept, so that a build resolves the versions the framework pins
// instead of resolving the module graph anew, plus a requirement on the
// framework, replaced by the repository's root; its go.sum is the
// framework's. For the repository at /src/gst, TempDir(t, "tmpapp") writes a
// go.mod declaring the module tmpapp at the framework's go version, with the
// framework's requirements, the requirement github.com/hydroan/gst
// v0.0.0-00010101000000-000000000000 and the replacement
// github.com/hydroan/gst => /src/gst.
func TempDir(tb testing.TB, modulePath string) string {
	tb.Helper()

	_, file, _, ok := runtime.Caller(0)
	if !ok {
		tb.Fatal("the path of the projecttest source is unknown")
	}
	root := filepath.Join(filepath.Dir(file), "..", "..", "..")
	goModPath := filepath.Join(root, "go.mod")
	data, err := os.ReadFile(goModPath)
	if err != nil {
		tb.Fatal(err)
	}
	goMod, err := modfile.Parse(goModPath, data, nil)
	if err != nil {
		tb.Fatal(err)
	}
	if err = goMod.AddModuleStmt(modulePath); err != nil {
		tb.Fatal(err)
	}
	if err = goMod.AddRequire(frameworkModulePath, frameworkVersion); err != nil {
		tb.Fatal(err)
	}
	if err = goMod.AddReplace(frameworkModulePath, "", root, ""); err != nil {
		tb.Fatal(err)
	}
	content, err := goMod.Format()
	if err != nil {
		tb.Fatal(err)
	}
	goSum, err := os.ReadFile(filepath.Join(root, "go.sum"))
	if err != nil {
		tb.Fatal(err)
	}

	dir := tb.TempDir()
	if err = os.WriteFile(filepath.Join(dir, "go.mod"), content, 0o600); err != nil { //nolint:gosec // G703: dir is the test's own temporary directory.
		tb.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "go.sum"), goSum, 0o600); err != nil { //nolint:gosec // G703: dir is the test's own temporary directory.
		tb.Fatal(err)
	}
	return dir
}
