package main

import (
	"cmp"
	"fmt"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/internal/ggconst"
	"github.com/hydroan/gst/internal/gggen"
	"golang.org/x/tools/go/packages"
)

// testImportDirective opens the line comment that lets an import of a test
// file stand though checkTestImports reports it, and says why after it:
// //gst:testimport <reason>.
const testImportDirective = "//gst:testimport"

// frameworkImports names what the files gg gen writes into every project
// import from outside it, gggen.FrameworkImports; the check's test points it
// at the packages of a fixture module.
var frameworkImports = gggen.FrameworkImports()

// checkTestImports reports the imports of the test files of the packages
// every project builds that bring a module into every project. A project's go
// mod tidy keeps in its go.sum, and downloads, the modules the tests of each
// package it builds import. The packages of the module every project builds
// are those frameworkImports names and those they import, and the modules
// every project needs are the modules of all of these. A test of one of those
// packages may import a package of the module only if every module that
// package's build needs is one of them, and a package of another module only
// if that module is: what it needs beyond them it would add to every
// project's go.sum. Such a test lives in internal/integration, whose packages
// nothing imports. An import that has to stay says why at the end of its
// line, //gst:testimport <reason>; the directive is held to its word, so one
// without a reason, or on an import the check reports nothing of, is
// reported, in the test files of every package of the module.
// A package frameworkImports names inside the checked module that the module
// lacks is an error; one outside it that nothing of the module reaches adds
// nothing, so a module other than the framework's has no package every
// project builds.
//
// The check loads the module once more, with every package its packages and
// tests reach and the module of each, which the packages run loads lack:
// golangci-lint's depguard denies the packages a configuration names for a
// pattern of files, and cannot tell which modules the build of a package
// needs.
func checkTestImports(root string, _ []*packages.Package) ([]violation, error) {
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedImports | packages.NeedDeps |
			packages.NeedModule | packages.NeedForTest,
		Tests: true,
		Dir:   root,
	}
	loaded, err := packages.Load(cfg, "./...")
	if err != nil {
		return nil, errors.Wrap(err, "load the packages with what they import")
	}
	module := ""
	plain := make(map[string]*packages.Package)
	packages.Visit(loaded, nil, func(p *packages.Package) {
		if p.ID != p.PkgPath {
			return
		}
		plain[p.PkgPath] = p
		if p.Module != nil && p.Module.Main {
			module = p.Module.Path
		}
	})

	everyProject := make(map[string]bool)
	needed := make(map[string]bool)
	for _, path := range frameworkImports {
		p, ok := plain[path]
		if !ok {
			if path == module || strings.HasPrefix(path, module+"/") {
				return nil, errors.Newf("%s, which every project imports, is no package of the module", path)
			}
			continue
		}
		for q := range buildClosure(p) {
			if q.Module == nil {
				continue
			}
			needed[q.Module.Path] = true
			if q.Module.Path == module {
				everyProject[q.PkgPath] = true
			}
		}
	}

	type finding struct {
		file    string
		line    int
		message string
	}
	var found []finding
	seen := make(map[string]bool)
	fset := token.NewFileSet()
	for _, p := range loaded {
		if p.ForTest == "" {
			continue
		}
		for _, path := range p.GoFiles {
			rel := relative(root, path)
			if filepath.IsAbs(rel) || !strings.HasSuffix(path, ggconst.SuffixTestFile) || seen[path] {
				continue
			}
			seen[path] = true
			file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly|parser.ParseComments)
			if err != nil {
				return nil, errors.Wrapf(err, "parse %s", rel)
			}
			directives := lineDirectives(fset, file, testImportDirective)
			for _, spec := range file.Imports {
				if !everyProject[p.ForTest] {
					break
				}
				imported, err := strconv.Unquote(spec.Path.Value)
				if err != nil {
					return nil, errors.Wrapf(err, "read an import of %s", rel)
				}
				dep := p.Imports[imported]
				if dep == nil || dep.Module == nil || dep.PkgPath == p.ForTest {
					continue
				}
				brought := map[string]bool{dep.Module.Path: true}
				if dep.Module.Path == module {
					brought = make(map[string]bool)
					for q := range buildClosure(dep) {
						if q.Module != nil {
							brought[q.Module.Path] = true
						}
					}
				}
				var added []string
				for m := range brought {
					if !needed[m] {
						added = append(added, m)
					}
				}
				if len(added) == 0 {
					continue
				}
				line := fset.Position(spec.Pos()).Line
				if d, ok := directives[line]; ok {
					d.used = true
					continue
				}
				slices.Sort(added)
				found = append(found, finding{file: rel, line: line, message: fmt.Sprintf(
					"Test file '%s:%d': %s brings %s into the go.sum of every project, whose go mod tidy keeps what the tests of the packages it builds import: "+
						"move the test into internal/integration, whose packages nothing imports, or say why the import stays at the end of its line: %s <reason>",
					rel, line, imported, strings.Join(added, ", "), testImportDirective,
				)})
			}
			for line, message := range misusedDirectives(testImportDirective, rel, directives) {
				found = append(found, finding{file: rel, line: line, message: message})
			}
		}
	}

	slices.SortFunc(found, func(a, b finding) int {
		return cmp.Or(strings.Compare(a.file, b.file), cmp.Compare(a.line, b.line), strings.Compare(a.message, b.message))
	})
	violations := make([]violation, 0, len(found))
	for _, f := range found {
		violations = append(violations, violation{File: f.file, Message: f.message})
	}
	return violations, nil
}

// buildClosure returns p and every package its build imports, directly or
// not.
func buildClosure(p *packages.Package) map[*packages.Package]bool {
	closure := make(map[*packages.Package]bool)
	pending := []*packages.Package{p}
	for len(pending) > 0 {
		q := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if closure[q] {
			continue
		}
		closure[q] = true
		for _, imported := range q.Imports {
			pending = append(pending, imported)
		}
	}
	return closure
}
