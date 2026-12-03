package module_test

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/hydroan/gst/internal/testutil/golist"
	"github.com/stretchr/testify/require"
)

// Module registration calls are matched through import paths rather than by
// the qualifier spelling, so an aliased import is read correctly. A module
// registers middleware through the framework's internal registry, or through
// the public middleware package that forwards to it, and interceptors the
// same way through the gRPC server's registry or the public interceptor
// package; all four mount the handler the same way, so all four count. The
// handler itself comes from the public middleware or interceptor package,
// which is where gg module copy takes its source file from.
const (
	middlewareRegistryImportPath  = "github.com/hydroan/gst/internal/middleware"
	middlewareImportPath          = "github.com/hydroan/gst/middleware"
	interceptorRegistryImportPath = "github.com/hydroan/gst/internal/interceptor"
	interceptorImportPath         = "github.com/hydroan/gst/interceptor"
)

// The public packages a module source declares something through from an init
// function: the translations of its sentences, and its section of the
// configuration.
const (
	translationsImportPath  = "github.com/hydroan/gst/i18n"
	configurationImportPath = "github.com/hydroan/gst/config"
)

// moduleTreeImportPrefixes are the framework import prefixes whose next path
// segment names the owning module.
var moduleTreeImportPrefixes = []string{
	"github.com/hydroan/gst/internal/modulemodel/",
	"github.com/hydroan/gst/internal/moduleservice/",
}

// moduleManifestPaths returns the path of the copy manifest of every module
// that declares one, keyed by module name. The manifest of a module lies in
// the directory of its package.
func moduleManifestPaths(t *testing.T) map[string]string {
	t.Helper()

	paths := make(map[string]string)
	for _, pkg := range golist.Packages(t, frameworkImportPrefix+"module/...") {
		path := filepath.Join(pkg.Dir, moduleManifestFilename)
		if _, err := os.Stat(path); os.IsNotExist(err) {
			// Not every module is copyable; only a manifest makes it one.
			continue
		}
		paths[filepath.Base(pkg.Dir)] = path
	}
	require.NotEmpty(t, paths, "no module manifest was found to validate")

	return paths
}

// copyableModuleManifests returns every module that declares a copy manifest,
// keyed by module name. Only copyable modules are subject to the rules here:
// an add-only module is always linked through the Register call the project
// writes, so none of the copy-path hazards apply to it.
func copyableModuleManifests(t *testing.T) map[string]moduleManifest {
	t.Helper()

	manifests := make(map[string]moduleManifest)
	for name, path := range moduleManifestPaths(t) {
		raw, err := os.ReadFile(path)
		require.NoError(t, err)

		var manifest moduleManifest
		require.NoError(t, json.Unmarshal(raw, &manifest))
		manifests[name] = manifest
	}

	return manifests
}

// parseModulePackages parses the non-test sources of the packages pattern
// matches, keyed by path.
func parseModulePackages(t *testing.T, pattern string) map[string]*ast.File {
	t.Helper()

	files := make(map[string]*ast.File)
	for _, pkg := range golist.Packages(t, pattern) {
		for _, name := range pkg.GoFiles(t) {
			path := filepath.Join(pkg.Dir, name)
			file, parseErr := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
			require.NoError(t, parseErr)
			files[path] = file
		}
	}

	return files
}

// TestCopyableModuleServicesInstallNoHookFromInit pins the assembly rule that
// the service packages of a copied module, internal/moduleservice/<name> and
// every package below it, must not install framework hooks from init.
//
// Package init only runs when the package is linked, and on the copy path the
// only import of service/<name> comes from the generated route registrations —
// which a project removes by ignoring the module's routes in gst.yaml. A hook
// installed from init therefore survives or disappears according to unrelated
// route configuration, silently and without any build error.
//
// The inits a service package declares are the ones that register what the
// package declares and do nothing else (see registersDeclarationsAlone): the
// translations of the sentences it answers with, and the section of the
// configuration it reads. Neither is lost with a package that is not linked:
// its translations translate sentences nothing answers with, and its section
// configures code that does not run.
func TestCopyableModuleServicesInstallNoHookFromInit(t *testing.T) {
	for name := range copyableModuleManifests(t) {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join("..", "moduleservice", name)
			if _, err := os.Stat(dir); os.IsNotExist(err) {
				return
			}
			for path, file := range parseModulePackages(t, frameworkImportPrefix+"internal/moduleservice/"+name+"/...") {
				imports := importPathsByLocalName(file)
				for _, decl := range file.Decls {
					fn, ok := decl.(*ast.FuncDecl)
					if !ok || fn.Recv != nil || fn.Name == nil || fn.Name.Name != "init" {
						continue
					}
					require.Truef(t, registersDeclarationsAlone(fn, imports),
						"%s declares an init() doing more than registering translations or a configuration section: export the hook implementation and install it from Register instead", path)
				}
			}
		})
	}
}

// registersDeclarationsAlone reports whether every statement of fn is a call
// of the Register of the translations package or of the configuration
// package, by the import paths of its file, and fn has one at least. The
// Register of the configuration package is called with the type of the
// section, config.Register[Sample]().
func registersDeclarationsAlone(fn *ast.FuncDecl, imports map[string]string) bool {
	if fn.Body == nil || len(fn.Body.List) == 0 {
		return false
	}
	for _, stmt := range fn.Body.List {
		expr, ok := stmt.(*ast.ExprStmt)
		if !ok {
			return false
		}
		call, ok := expr.X.(*ast.CallExpr)
		if !ok {
			return false
		}
		callee := call.Fun
		if instantiated, generic := callee.(*ast.IndexExpr); generic {
			callee = instantiated.X
		}
		selector, ok := callee.(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != "Register" {
			return false
		}
		qualifier, ok := selector.X.(*ast.Ident)
		if !ok {
			return false
		}
		if path := imports[qualifier.Name]; path != translationsImportPath && path != configurationImportPath {
			return false
		}
	}
	return true
}

// TestRegistersDeclarationsAloneTellsAnAdmittedInitFromAHook pins what the
// assembly rule above admits, an init whose every statement registers
// translations through the public i18n package or a section through the
// public config package, under whatever name its file imports the package
// by, and what it goes on refusing: an init doing anything else, beside the
// registration or in its place, a Register of another package, and an init
// doing nothing.
func TestRegistersDeclarationsAloneTellsAnAdmittedInitFromAHook(t *testing.T) {
	for _, tc := range []struct {
		name string
		src  string
		want bool
	}{
		{
			name: "registering translations",
			src: `package sample

import "github.com/hydroan/gst/i18n"

func init() {
	i18n.Register(i18n.Chinese, map[string]string{"the sample is sealed": "样本已封存"})
}
`,
			want: true,
		},
		{
			name: "registering under another import name",
			src: `package sample

import words "github.com/hydroan/gst/i18n"

func init() {
	words.Register(words.Chinese, nil)
	words.Register(words.Chinese, nil)
}
`,
			want: true,
		},
		{
			name: "registering a configuration section",
			src: `package sample

import "github.com/hydroan/gst/config"

func init() {
	config.Register[Sample]()
}
`,
			want: true,
		},
		{
			name: "registering translations and a configuration section",
			src: `package sample

import (
	settings "github.com/hydroan/gst/config"
	"github.com/hydroan/gst/i18n"
)

func init() {
	i18n.Register(i18n.Chinese, nil)
	settings.Register[Sample]()
}
`,
			want: true,
		},
		{
			name: "calling another function of the configuration package",
			src: `package sample

import "github.com/hydroan/gst/config"

func init() { _ = config.Get[Sample]() }
`,
		},
		{
			name: "installing a hook beside the registration",
			src: `package sample

import "github.com/hydroan/gst/i18n"

func init() {
	i18n.Register(i18n.Chinese, nil)
	hook = verify
}
`,
		},
		{
			name: "installing a hook alone",
			src: `package sample

func init() { hook = verify }
`,
		},
		{
			name: "calling the Register of another package",
			src: `package sample

import "example.com/sample/i18n"

func init() { i18n.Register("zh", nil) }
`,
		},
		{
			name: "calling another function of the translations package",
			src: `package sample

import "github.com/hydroan/gst/i18n"

func init() { i18n.Install(verify) }
`,
		},
		{
			name: "doing nothing",
			src: `package sample

func init() {}
`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file, err := parser.ParseFile(token.NewFileSet(), "sample.go", tc.src, parser.SkipObjectResolution)
			require.NoError(t, err)
			var inits []*ast.FuncDecl
			for _, decl := range file.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "init" {
					inits = append(inits, fn)
				}
			}
			require.Len(t, inits, 1)
			require.Equal(t, tc.want, registersDeclarationsAlone(inits[0], importPathsByLocalName(file)))
		})
	}
}

// TestModuleRegistersMountNoHandlers pins add/copy parity for middleware and
// interceptors: the project mounts the handlers module.json declares itself,
// in the order it wants, on the add path as on the copy path, so Register
// mounts none — a registration in Register would mount the handler a second
// time behind the project's on the add path, and be absent on the copy path.
func TestModuleRegistersMountNoHandlers(t *testing.T) {
	for name := range copyableModuleManifests(t) {
		t.Run(name, func(t *testing.T) {
			registered := make([]string, 0)
			for _, file := range parseModulePackages(t, frameworkImportPrefix+"module/"+name) {
				registered = append(registered, handlerRegistrations(t, name, file)...)
			}
			require.Empty(t, registered, "module %s mounts %v from Register; the project mounts the handlers module.json declares", name, registered)
		})
	}
}

// handlerRegistrations returns the "<scope>:<handler>" of every middleware
// or interceptor registration the file makes.
func handlerRegistrations(t *testing.T, module string, file *ast.File) []string {
	t.Helper()

	imports := importPathsByLocalName(file)
	found := make([]string, 0)
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		scope, ok := handlerRegisterScope(call, imports)
		if !ok {
			return true
		}
		for _, arg := range call.Args {
			handler, handlerOK := handlerName(arg, imports)
			require.Truef(t, handlerOK,
				"module %s registers a handler from an expression that is not a call of the framework middleware or interceptor package, "+
					"where the implementation must live so gg module copy can carry it",
				module)
			found = append(found, scope+":"+handler)
		}

		return true
	})

	return found
}

// handlerRegisterScope reports the manifest scope a middleware or interceptor
// registration call corresponds to.
func handlerRegisterScope(call *ast.CallExpr, imports map[string]string) (string, bool) {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || selector.Sel == nil {
		return "", false
	}
	qualifier, ok := selector.X.(*ast.Ident)
	if !ok {
		return "", false
	}
	switch imports[qualifier.Name] {
	case middlewareRegistryImportPath, middlewareImportPath, interceptorRegistryImportPath, interceptorImportPath:
	default:
		return "", false
	}
	switch selector.Sel.Name {
	case "Register", "Use":
		return "global", true
	case "RegisterAuth", "UseAuth":
		return "auth", true
	default:
		return "", false
	}
}

// handlerName returns the handler name of a middleware.Xxx() or
// interceptor.Xxx() argument.
func handlerName(arg ast.Expr, imports map[string]string) (string, bool) {
	call, ok := arg.(*ast.CallExpr)
	if !ok || len(call.Args) > 0 {
		return "", false
	}
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || selector.Sel == nil {
		return "", false
	}
	qualifier, ok := selector.X.(*ast.Ident)
	if path := imports[qualifier.Name]; !ok || (path != middlewareImportPath && path != interceptorImportPath) {
		return "", false
	}

	return selector.Sel.Name, true
}

// importPathsByLocalName maps each import's local name to its path.
func importPathsByLocalName(file *ast.File) map[string]string {
	paths := make(map[string]string, len(file.Imports))
	for _, spec := range file.Imports {
		if spec.Path == nil {
			continue
		}
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		name := path
		if _, base, found := strings.CutLast(path, "/"); found {
			name = base
		}
		if spec.Name != nil {
			name = spec.Name.Name
		}
		paths[name] = path
	}

	return paths
}

// TestCopyableModuleServiceTreesAreSelfContained pins the invariant gg module
// copy is built on: a module's service tree may reach into its own model and
// service packages and nowhere else in internal/modulemodel or
// internal/moduleservice.
//
// Copy carries internal/modulemodel/<name> and internal/moduleservice/<name>
// and computes its helper closure inside that tree. A reference to another
// module's tree therefore copies to a project that does not have it, and the
// failure lands on the project as an unresolved import rather than on the
// module that caused it.
//
// Cross-module access belongs in module/<name>, which is the adapter layer and
// is never copied: both iamAccountAdministrator and iamAccountGateway live
// there for exactly this reason. Test files are out of scope — they are not
// copied, and reaching into internals to seed a fixture is legitimate.
func TestCopyableModuleServiceTreesAreSelfContained(t *testing.T) {
	for name := range copyableModuleManifests(t) {
		t.Run(name, func(t *testing.T) {
			root := filepath.Join("..", "moduleservice", name)
			if _, err := os.Stat(root); os.IsNotExist(err) {
				return
			}

			for path, file := range parseModulePackages(t, frameworkImportPrefix+"internal/moduleservice/"+name+"/...") {
				for _, spec := range file.Imports {
					if spec.Path == nil {
						continue
					}
					importPath, unquoteErr := strconv.Unquote(spec.Path.Value)
					if unquoteErr != nil {
						continue
					}
					owner, ok := moduleTreeOwner(importPath)
					require.Truef(t, !ok || owner == name,
						"%s imports %q, which belongs to module %s; cross-module access belongs in module/%s",
						path, importPath, owner, name)
				}
			}
		})
	}
}

// TestModuleMiddlewareSourcesImportPublicFrameworkPackages pins what gg module
// copy needs from the middleware source files a manifest names. Copy carries
// each one whole into the project's middleware package, where the framework's
// internal packages are out of reach, and rewrites only the imports of the
// module's own model and service trees. Any other internal import compiles in
// the framework and fails only when a project copies the module.
func TestModuleMiddlewareSourcesImportPublicFrameworkPackages(t *testing.T) {
	for name, manifest := range copyableModuleManifests(t) {
		t.Run(name, func(t *testing.T) {
			for _, mw := range manifest.Copy.Middleware {
				source := filepath.Join("..", "..", filepath.FromSlash(mw.SourceFile))
				file, err := parser.ParseFile(token.NewFileSet(), source, nil, parser.ImportsOnly)
				require.NoError(t, err)
				for _, spec := range file.Imports {
					importPath, unquoteErr := strconv.Unquote(spec.Path.Value)
					require.NoError(t, unquoteErr)
					if !strings.HasPrefix(importPath, "github.com/hydroan/gst/internal/") {
						continue
					}
					owner, ok := moduleTreeOwner(importPath)
					require.Truef(t, ok && owner == name,
						"%s imports %q; a middleware source gg module copy carries into a project may import public framework packages and module %s's own model and service trees only",
						mw.SourceFile, importPath, name)
				}
			}
		})
	}
}

// moduleTreeOwner returns the module a framework model or service import
// belongs to, and whether the path names one at all.
func moduleTreeOwner(importPath string) (string, bool) {
	for _, prefix := range moduleTreeImportPrefixes {
		rest, found := strings.CutPrefix(importPath, prefix)
		if !found || rest == "" {
			continue
		}
		owner, _, _ := strings.Cut(rest, "/")

		return owner, owner != ""
	}

	return "", false
}
