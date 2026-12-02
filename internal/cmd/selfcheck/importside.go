package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/internal/ggconst"
	"golang.org/x/tools/go/packages"
)

// importDirective opens the line comment that lets an import stand though
// the check reports it, and says why after it: //gst:import <reason>.
const importDirective = "//gst:import"

// What tells the files written as project code from the framework's own,
// beside the module sources (see isModuleSource): the prefix a godoc example
// file is named with, the directory of the programs gg builds inside a
// project, and the manifests naming the source files gg module copy carries
// into a project beside the module sources.
const (
	exampleFilePrefix  = "example_"
	embeddedProgramDir = "internal/gghelper/program/"
	moduleManifestGlob = "module/*/module.json"
)

// moduleManifest is what the check reads of the manifest of a module: the
// source files, relative to the module root, that gg module copy carries
// into a project beside the module sources.
type moduleManifest struct {
	Copy struct {
		Middleware []struct {
			SourceFile string `json:"sourceFile"`
		} `json:"middleware"`
		Interceptors []struct {
			SourceFile string `json:"sourceFile"`
		} `json:"interceptors"`
	} `json:"copy"`
}

// forwardedName is a name a public package forwards an internal one under.
type forwardedName struct {
	// pkg is the path of the public package.
	pkg string
	// name is the name it declares.
	name string
}

// importSideFile is what the check knows of the file it is judging.
type importSideFile struct {
	// rel is the path of the file relative to the checked root.
	rel string
	// own is the package the file tests from outside, empty for any other
	// file.
	own string
	// imports are the packages of the module the file imports.
	imports []sideImport
	// uses holds the package-level names the file uses, by the path of the
	// package declaring them.
	uses map[string]map[string]bool
}

// sideImport is an import of a package of the module.
type sideImport struct {
	// path is the import path, name the name of the package.
	path, name string
	// line is the line of the import.
	line int
	// blank says the import binds no name.
	blank bool
}

// checkImportSide holds every file to the one side it imports the
// framework from. What a project and the framework both use lives in an
// internal package, and a public package forwards the part a project uses:
// such a name is reachable two ways, and the check leaves each file one.
//
// A file written as project code imports no internal package but the module
// sources: a godoc example, a module source or its test, a source file a
// module manifest names for gg module copy, a program gg builds inside a
// project.
//
// Every other file, the tests among them, is the framework's own and
// imports the internal package. It imports a public package that forwards
// in two cases alone: it is an external test of that package, or it uses a
// name the package declares itself, one no internal package has. A file
// importing such a package uses it to the end: a name the package forwards
// is spelt through it, never through the internal package as well, and the
// internal package of the same name is not imported beside it at all, which
// is what would call for an alias.
//
// A name of a module source is spelt through the source itself in every
// file, never through the public package of the module forwarding it: gg
// module copy carries the sources of a module into a project and leaves
// that package behind, so nothing that may follow them leans on it.
//
// A public name forwards when it is an alias of an internal type, a
// variable or a constant initialized with an internal one, or a function
// handing its parameters, unchanged and in order, to an internal function
// (see forwardedTo). An import the check would report stands when its line
// closes with importDirective and a reason; the directive is held to its
// word, so one without a reason, or on an import the check reports nothing
// of, is reported.
func checkImportSide(root string, pkgs []*packages.Package) ([]violation, error) {
	module := pkgs[0].Module.Path
	copied, err := copiedSourceFiles(root)
	if err != nil {
		return nil, err
	}
	forwarders, forwards := publicForwards(module, plainPackages(pkgs))

	type finding struct {
		file    string
		line    int
		message string
	}
	var found []finding
	for _, p := range checkedPackages(pkgs) {
		for _, syntax := range p.Syntax {
			rel := relative(root, p.Fset.Position(syntax.Pos()).Filename)
			if filepath.IsAbs(rel) {
				continue // a file the build generated outside the tree
			}
			file := readImportSideFile(module, p, syntax, rel)
			directives := importDirectives(p.Fset, syntax)
			report := func(line int, format string, args ...any) {
				if d, ok := directives[line]; ok {
					d.used = true
					return
				}
				found = append(found, finding{file: rel, line: line, message: fmt.Sprintf(format, args...)})
			}

			findings := frameworkSideFindings(module, file, forwarders, forwards)
			if isProjectCode(module, p, rel, copied) {
				findings = projectCodeFindings(module, file, forwarders)
			}
			for _, f := range findings {
				report(f.line, "%s", f.text)
			}

			for line, d := range directives {
				switch {
				case d.reason == "":
					found = append(found, finding{file: rel, line: line, message: fmt.Sprintf(
						"%s at %s:%d gives no reason: say why the file needs the import after the directive", importDirective, rel, line,
					)})
				case !d.used:
					found = append(found, finding{file: rel, line: line, message: fmt.Sprintf(
						"%s at %s:%d speaks for no import the check reports: drop the directive", importDirective, rel, line,
					)})
				}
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

// sideFinding is what frameworkSideFindings reports of one import.
type sideFinding struct {
	// line is the line of the import.
	line int
	// text says what is wrong and how to fix it.
	text string
}

// projectCodeFindings returns what checkImportSide reports of a file written
// as project code: an internal package that is no module source, and a name
// of a module source reached through a public package forwarding it.
func projectCodeFindings(module string, file importSideFile, forwarders map[string]map[string]string) []sideFinding {
	var found []sideFinding
	for _, imp := range file.imports {
		if isInternalPackage(module, imp.path) {
			if !isModuleSource(module, imp.path) {
				found = append(found, sideFinding{line: imp.line, text: fmt.Sprintf(
					"Import '%s' at %s:%d: the file is written as project code, which imports no internal package but the module sources: import the public package forwarding it",
					imp.path, file.rel, imp.line)})
			}
			continue
		}
		if finding, ok := moduleSourceDetour(module, file, imp, forwarders); ok {
			found = append(found, finding)
		}
	}
	return found
}

// moduleSourceDetour reports the names of the module sources file reaches
// through imp, a public package forwarding them. A name of a module source
// is spelt through the source itself by every file of the tree, the tests of
// the public package among them: the public package forwards it for the
// projects registering the module without copying it.
func moduleSourceDetour(module string, file importSideFile, imp sideImport, forwarders map[string]map[string]string) (sideFinding, bool) {
	var names, sources []string
	for _, name := range slices.Sorted(maps.Keys(file.uses[imp.path])) {
		target, ok := forwarders[imp.path][name]
		if !ok {
			continue
		}
		if source := target[:strings.LastIndex(target, ".")]; isModuleSource(module, source) {
			names = append(names, imp.name+"."+name)
			if !slices.Contains(sources, source) {
				sources = append(sources, source)
			}
		}
	}
	if len(names) == 0 {
		return sideFinding{}, false
	}
	slices.Sort(sources)
	return sideFinding{line: imp.line, text: fmt.Sprintf(
		"Import '%s' at %s:%d: the file reaches %s through the public package, which forwards them from the module sources: import %s itself",
		imp.path, file.rel, imp.line, strings.Join(names, ", "), strings.Join(sources, " and "))}, true
}

// frameworkSideFindings returns what checkImportSide reports of a file of
// the framework's own: a public forwarding package imported for nothing but
// what it forwards, or for a name of a module source (see
// moduleSourceDetour); an internal package imported beside the public
// package of the same name; and a name reached through the internal package
// though the file imports the public package forwarding it.
func frameworkSideFindings(module string, file importSideFile, forwarders map[string]map[string]string, forwards map[string][]forwardedName) []sideFinding {
	var found []sideFinding
	imported := make(map[string]sideImport, len(file.imports))
	for _, imp := range file.imports {
		imported[imp.path] = imp
	}

	// The public packages the file is told to drop, which the second pass
	// then asks nothing to be spelt through.
	dropped := make(map[string]bool)
	for _, imp := range file.imports {
		forwarded, ok := forwarders[imp.path]
		if !ok || imp.blank {
			continue
		}
		if finding, ok := moduleSourceDetour(module, file, imp, forwarders); ok {
			found = append(found, finding)
			continue
		}
		if imp.path == file.own {
			continue
		}
		var targets []string
		declaresOne := false
		for _, name := range slices.Sorted(maps.Keys(file.uses[imp.path])) {
			target, ok := forwarded[name]
			if !ok {
				declaresOne = true
				break
			}
			if pkg := target[:strings.LastIndex(target, ".")]; !slices.Contains(targets, pkg) {
				targets = append(targets, pkg)
			}
		}
		if declaresOne {
			continue
		}
		slices.Sort(targets)
		dropped[imp.path] = true
		found = append(found, sideFinding{line: imp.line, text: fmt.Sprintf(
			"Import '%s' at %s:%d: the file uses nothing of the public package but what it forwards: import %s instead",
			imp.path, file.rel, imp.line, strings.Join(targets, " and "),
		)})
	}

	for _, imp := range file.imports {
		if !isInternalPackage(module, imp.path) || isModuleSource(module, imp.path) {
			continue
		}
		// The public packages the file imports as well, each with the names
		// it forwards of this one that the file spells through this one.
		through := make(map[string][]string)
		for _, name := range slices.Sorted(maps.Keys(file.uses[imp.path])) {
			for _, fw := range forwards[imp.path+"."+name] {
				if _, ok := imported[fw.pkg]; ok && !dropped[fw.pkg] {
					through[fw.pkg] = append(through[fw.pkg], imported[fw.pkg].name+"."+fw.name)
				}
			}
		}
		twin := false
		for _, other := range file.imports {
			if _, ok := forwarders[other.path]; ok && other.name == imp.name && !other.blank {
				twin = true
				found = append(found, sideFinding{line: imp.line, text: fmt.Sprintf(
					"Import '%s' at %s:%d: the file imports '%s', the public package of the same name, as well: reach the package through one of the two",
					imp.path, file.rel, imp.line, other.path,
				)})
			}
		}
		if twin {
			continue
		}
		for _, pkg := range slices.Sorted(maps.Keys(through)) {
			found = append(found, sideFinding{line: imp.line, text: fmt.Sprintf(
				"Import '%s' at %s:%d: the file imports '%s' as well, which forwards what it uses of this one: spell it %s",
				imp.path, file.rel, imp.line, pkg, strings.Join(through[pkg], ", "),
			)})
		}
	}
	return found
}

// publicForwards returns what the public packages of module forward, read
// off plain, the packages as a program builds them: for each public package
// forwarding anything, by its path, the names it forwards with what each
// stands for, the path of the internal package and the name there joined by
// a dot; and the same the other way around, the public names by what they
// stand for. A command is no public package, nothing imports it.
func publicForwards(module string, plain []*packages.Package) (forwarders map[string]map[string]string, forwards map[string][]forwardedName) {
	forwarders = make(map[string]map[string]string)
	forwards = make(map[string][]forwardedName)
	for _, p := range plain {
		if p.Module == nil || p.Module.Path != module || p.Name == ggconst.PkgMain || isInternalPackage(module, p.PkgPath) {
			continue
		}
		add := func(name *ast.Ident, target types.Object) {
			if !name.IsExported() || target == nil || target.Pkg() == nil ||
				!isInternalPackage(module, target.Pkg().Path()) || target.Parent() != target.Pkg().Scope() {
				return
			}
			if forwarders[p.PkgPath] == nil {
				forwarders[p.PkgPath] = make(map[string]string)
			}
			key := target.Pkg().Path() + "." + target.Name()
			forwarders[p.PkgPath][name.Name] = key
			forwards[key] = append(forwards[key], forwardedName{pkg: p.PkgPath, name: name.Name})
		}
		for _, file := range p.Syntax {
			for _, decl := range file.Decls {
				switch d := decl.(type) {
				case *ast.FuncDecl:
					fn, ok := p.TypesInfo.Defs[d.Name].(*types.Func)
					if !ok || d.Recv != nil || d.Body == nil {
						continue
					}
					if to, lead, ok := forwardedTo(p, d, fn); ok && len(lead) == 0 {
						add(d.Name, to)
					}
				case *ast.GenDecl:
					for _, spec := range d.Specs {
						switch s := spec.(type) {
						case *ast.TypeSpec:
							if s.Assign.IsValid() {
								add(s.Name, usedObject(p.TypesInfo, s.Type))
							}
						case *ast.ValueSpec:
							for i, name := range s.Names {
								if i < len(s.Values) {
									add(name, usedObject(p.TypesInfo, s.Values[i]))
								}
							}
						}
					}
				}
			}
		}
	}
	return forwarders, forwards
}

// readImportSideFile reads what the check judges syntax, a file of p at rel,
// by: the package it tests from outside, the packages of module it imports
// and the package-level names it uses of each.
func readImportSideFile(module string, p *packages.Package, syntax *ast.File, rel string) importSideFile {
	file := importSideFile{rel: rel, uses: make(map[string]map[string]bool)}
	if strings.HasSuffix(p.Name, ggconst.SuffixTestPkg) {
		file.own = p.ForTest
	}
	for _, spec := range syntax.Imports {
		path, _ := strconv.Unquote(spec.Path.Value)
		imported, ok := p.Imports[path]
		if !ok || (path != module && !strings.HasPrefix(path, module+"/")) {
			continue
		}
		file.imports = append(file.imports, sideImport{
			path:  path,
			name:  imported.Name,
			line:  p.Fset.Position(spec.Pos()).Line,
			blank: spec.Name != nil && spec.Name.Name == "_",
		})
	}
	ast.Inspect(syntax, func(n ast.Node) bool {
		id, ok := n.(*ast.Ident)
		if !ok {
			return true
		}
		obj := p.TypesInfo.Uses[id]
		if obj == nil || obj.Pkg() == nil || obj.Pkg() == p.Types || obj.Parent() != obj.Pkg().Scope() {
			return true
		}
		if file.uses[obj.Pkg().Path()] == nil {
			file.uses[obj.Pkg().Path()] = make(map[string]bool)
		}
		file.uses[obj.Pkg().Path()][obj.Name()] = true
		return true
	})
	return file
}

// isProjectCode reports whether the file of p at rel is written as project
// code: a module source or its test, held to what the source is so that it
// can be copied with it, a program gg builds inside a project, a godoc
// example, or a source file copied names.
func isProjectCode(module string, p *packages.Package, rel string, copied map[string]bool) bool {
	if isModuleSource(module, p.PkgPath) {
		return true
	}
	if isTestFile(rel) {
		return strings.HasPrefix(filepath.Base(rel), exampleFilePrefix)
	}
	return copied[rel] || strings.HasPrefix(rel, embeddedProgramDir)
}

// copiedSourceFiles returns the source files the manifests of the modules
// under root name for gg module copy, by their path relative to root.
func copiedSourceFiles(root string) (map[string]bool, error) {
	manifests, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(moduleManifestGlob)))
	if err != nil {
		return nil, errors.Wrap(err, "list the module manifests")
	}
	copied := make(map[string]bool)
	for _, path := range manifests {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, errors.Wrapf(err, "read %s", relative(root, path))
		}
		var manifest moduleManifest
		if err := json.Unmarshal(raw, &manifest); err != nil {
			return nil, errors.Wrapf(err, "parse %s", relative(root, path))
		}
		for _, m := range manifest.Copy.Middleware {
			copied[m.SourceFile] = true
		}
		for _, i := range manifest.Copy.Interceptors {
			copied[i.SourceFile] = true
		}
	}
	return copied, nil
}

// importNote is an importDirective comment of a file.
type importNote struct {
	// reason is what follows the directive.
	reason string
	// used says the check reported an import of the line.
	used bool
}

// importDirectives returns the importDirective comments of file, by the
// line each closes.
func importDirectives(fset *token.FileSet, file *ast.File) map[int]*importNote {
	notes := make(map[int]*importNote)
	for _, group := range file.Comments {
		for _, c := range group.List {
			rest, ok := strings.CutPrefix(c.Text, importDirective)
			if !ok || (rest != "" && !strings.HasPrefix(rest, " ")) {
				continue
			}
			notes[fset.Position(c.Slash).Line] = &importNote{reason: strings.TrimSpace(rest)}
		}
	}
	return notes
}
