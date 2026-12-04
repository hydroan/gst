package modulecopy_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hydroan/gst/internal/ggmodule"
	"github.com/hydroan/gst/internal/goast"
	"github.com/hydroan/gst/internal/testutil/golist"
	"github.com/hydroan/gst/internal/testutil/projecttest"
	"github.com/stretchr/testify/require"
)

// TestCopyKeepsTheServiceSources pins what gg module copy keeps of the service
// file each action of a copyable module brings into a project. The copy is
// the source file rewritten in place, so it holds the source's declarations
// in their order, an action method the project's shell adds coming after
// them, and every comment of the source, the doc of the service struct
// opening with the name the shell gives the struct. The copy drops the
// comments within what the shell replaces, the fields of the service struct
// and the parameters and results of an action method, and those of a second
// service struct, whose methods it moves onto the first: a module source
// writing one fails here, so the comments of every module source are where
// the copy keeps them. A copyable module is one declaring its copy manifest,
// module.json; the plans are built in a scratch project depending on this
// repository, and building one writes no file.
func TestCopyKeepsTheServiceSources(t *testing.T) {
	var modules []string
	for _, pkg := range golist.Packages(t, "github.com/hydroan/gst/module/...") {
		if _, err := os.Stat(filepath.Join(pkg.Dir, "module.json")); os.IsNotExist(err) {
			continue
		}
		modules = append(modules, filepath.Base(pkg.Dir))
	}
	require.NotEmpty(t, modules, "no copyable module was found to copy")

	t.Chdir(projecttest.TempDir(t, "sampleapp"))
	for _, name := range modules {
		t.Run(name, func(t *testing.T) {
			plan, err := ggmodule.BuildCopyPlan(name, ggmodule.CopyOptions{})
			require.NoError(t, err)

			sources := make(map[string]string, len(plan.Actions))
			for _, action := range plan.Actions {
				sources[action.TargetPath] = action.SourcePath
			}
			for _, file := range plan.Files {
				if source, ok := sources[file.TargetPath]; ok {
					requireCopyKeepsSource(t, source, file.Content)
				}
			}
		})
	}
}

// requireCopyKeepsSource requires that copied, the copy of the service file at
// sourcePath, holds every comment of the source and its declarations in their
// order, the service structs of the source under the name the copy gives its
// one service struct.
func requireCopyKeepsSource(t *testing.T, sourcePath string, copied []byte) {
	t.Helper()

	fset := token.NewFileSet()
	source, err := parser.ParseFile(fset, sourcePath, nil, parser.ParseComments)
	require.NoError(t, err)
	copiedFile, err := parser.ParseFile(fset, sourcePath+" copy", copied, parser.ParseComments)
	require.NoError(t, err)
	sourceStructs := goast.ServiceStructNames(source)
	copiedStruct := goast.ServiceStructNames(copiedFile)[0]

	var copiedComments []string
	for _, group := range copiedFile.Comments {
		for _, comment := range group.List {
			copiedComments = append(copiedComments, comment.Text)
		}
	}
	for _, group := range source.Comments {
		for _, comment := range group.List {
			text := comment.Text
			if rest, ok := strings.CutPrefix(text, "// "+sourceStructs[0]); ok {
				text = "// " + copiedStruct + rest
			}
			require.Containsf(t, copiedComments, text, "the copy of %s lost the comment %q", sourcePath, comment.Text)
		}
	}

	sourceDecls := declarationNames(source, sourceStructs, copiedStruct)
	copiedDecls := declarationNames(copiedFile, []string{copiedStruct}, copiedStruct)
	require.GreaterOrEqualf(t, len(copiedDecls), len(sourceDecls), "the copy of %s lost declarations", sourcePath)
	require.Equalf(t, sourceDecls, copiedDecls[:len(sourceDecls)], "the copy of %s reorders the declarations", sourcePath)
	for _, added := range copiedDecls[len(sourceDecls):] {
		require.Truef(t, strings.HasPrefix(added, copiedStruct+"."), "the copy of %s adds %s, not an action method of the shell", sourcePath, added)
	}
}

// declarationNames lists the declarations of file in their order, imports
// aside: a function by its name, a method as Receiver.Name and a declaration of
// types, constants or variables by its first name. The first of services is
// listed as service, as are the receivers of the methods of each of services,
// and a declaration of the others alone is left out: the copy merges them all
// onto one struct.
func declarationNames(file *ast.File, services []string, service string) []string {
	var names []string
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			name := d.Name.Name
			if d.Recv != nil && len(d.Recv.List) > 0 {
				receiver := d.Recv.List[0].Type
				if star, ok := receiver.(*ast.StarExpr); ok {
					receiver = star.X
				}
				if ident, ok := receiver.(*ast.Ident); ok {
					recv := ident.Name
					if slices.Contains(services, recv) {
						recv = service
					}
					name = recv + "." + name
				}
			}
			names = append(names, name)
		case *ast.GenDecl:
			if d.Tok == token.IMPORT {
				continue
			}
			var first string
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					if slices.Contains(services[1:], s.Name.Name) {
						continue
					}
					first = s.Name.Name
					if s.Name.Name == services[0] {
						first = service
					}
				case *ast.ValueSpec:
					first = s.Names[0].Name
				}
				if first != "" {
					break
				}
			}
			if first != "" {
				names = append(names, d.Tok.String()+" "+first)
			}
		}
	}
	return names
}
