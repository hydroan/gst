package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/hydroan/gst/internal/ggconst"
	"github.com/stretchr/testify/require"
)

// TestCheckImportSide runs the check over a fixture module whose public core
// package forwards the internal core package, a constant, a type and a
// function, and declares Own itself, and whose public facade package
// forwards a function of the internal package other and declares Local.
//
// Reported of the framework's own files are the public package imported for
// nothing but what it forwards (onlyforwards, and mw/own.go, which lies
// beside a copied file without being one); the internal package imported
// beside the public package of the same name (twin); and the name spelt
// through the internal package though the file imports the public package
// forwarding it (through). A file told to drop the public package is not
// asked to spell anything through it as well (dropped). Reported of the
// files written as project code is the internal package that is no module
// source: in a godoc example, a module source and its test, the source file
// the manifest of module/sample names, and a program gg builds inside a
// project. Reported on either side is the name of a module source reached
// through the public package of the module, module/sample, which forwards
// it: by the test of that package and by the test of a module source. A
// directive is reported without a reason (noreason) and on an import the
// check reports nothing of (stale).
//
// Left alone are the file using a name the public package declares
// (declared), the external test of the public package, the import a
// directive speaks for with a reason (core/forward_test.go), a module
// source importing another, and the file reaching the name of a module
// source through the source beside the public package of the module
// (direct).
func TestCheckImportSide(t *testing.T) {
	root, pkgs := loadFixture(t, "testdata/importside/module")
	violations, err := checkImportSide(root, pkgs)
	require.NoError(t, err)
	projectCode := func(file string, line int) violation {
		return violation{File: file, Message: fmt.Sprintf(
			"Import 'example.com/module/internal/other' at %s:%d: the file is written as project code, which imports no internal package but the module sources: import the public package forwarding it", file, line)}
	}
	onlyForwards := func(pkg, file string, line int, instead string) violation {
		return violation{File: file, Message: fmt.Sprintf(
			"Import 'example.com/module/%s' at %s:%d: the file uses nothing of the public package but what it forwards: import example.com/module/internal/%s instead", pkg, file, line, instead)}
	}
	detour := func(file string) violation {
		return violation{File: file, Message: fmt.Sprintf(
			"Import 'example.com/module/module/sample' at %s:6: the file reaches sample.Size through the public package, which forwards them from the module sources: import example.com/module/internal/modulemodel/sample/part itself", file)}
	}
	require.Equal(t, []violation{
		projectCode("core/example_use_test.go", 7),
		onlyForwards("facade", "internal/dropped/dropped.go", 6, "other"),
		projectCode("internal/gghelper/program/tool/main.go", 8),
		detour("internal/modulemodel/sample/part/part_test.go"),
		projectCode("internal/modulemodel/sample/sample.go", 8),
		projectCode("internal/modulemodel/sample/sample_test.go", 8),
		{File: "internal/noreason/noreason.go", Message: "//gst:import at internal/noreason/noreason.go:6 gives no reason: say why the file needs the import after the directive"},
		onlyForwards("core", "internal/onlyforwards/onlyforwards.go", 5, "core"),
		{File: "internal/stale/stale.go", Message: "//gst:import at internal/stale/stale.go:6 speaks for no import the check reports: drop the directive"},
		{File: "internal/through/through.go", Message: "Import 'example.com/module/internal/other' at internal/through/through.go:7: the file imports 'example.com/module/facade' as well, which forwards what it uses of this one: spell it facade.Helper"},
		{File: "internal/twin/twin.go", Message: "Import 'example.com/module/internal/core' at internal/twin/twin.go:7: the file imports 'example.com/module/core', the public package of the same name, as well: reach the package through one of the two"},
		detour("module/sample/sample_test.go"),
		onlyForwards("core", "mw/own.go", 3, "core"),
		projectCode("mw/sample.go", 6),
	}, violations)
}

// TestCheckImportSideReadsTheCopiedFilesFromTheManifests pins where the
// source files gg module copy carries into a project come from: the
// manifests under module at the checked root, so a manifest the check cannot
// parse stops it.
func TestCheckImportSideReadsTheCopiedFilesFromTheManifests(t *testing.T) {
	_, pkgs := loadFixture(t, "testdata/importside/module")
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, ggconst.DirModule, "broken"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(root, ggconst.DirModule, "broken", "module.json"), []byte("{"), 0o600))

	_, err := checkImportSide(root, pkgs)

	require.ErrorContains(t, err, "parse module/broken/module.json")
}
