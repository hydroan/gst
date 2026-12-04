package ggmodule

import (
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/internal/gggen"
	"github.com/hydroan/gst/internal/gghelper"
	"github.com/hydroan/gst/internal/goast"
)

// moduleServiceMergeInput is what mergeModuleServiceSource copies: the
// framework's service source file, the shell gg gen generates in the project
// for the source's actions, the path the copy takes there, and the rewrite of
// the copy's imports.
type moduleServiceMergeInput struct {
	ProjectModulePath string
	SourcePath        string
	Source            []byte
	TargetPath        string
	Shell             []byte
	Rewrite           moduleCopyRewriteConfig
}

// mergeModuleServiceSource copies a framework service source file into the
// project, onto the service file gg gen generates there for the same actions,
// the shell. The copy is the source file itself, rewritten in place: its
// declarations keep their order, and its imports and package qualifiers are
// rewritten as in every copied file (see rewriteModuleCopyFile). What gg gen
// decides for the project the shell lends it: the package name, the service
// struct's name and type arguments, the receiver name and the signature of
// each action method, whose parameters and results the method's body is
// renamed to; an action method the source does not implement comes from the
// shell, after the source's declarations. The comments within what the shell
// replaces, the fields of the service struct and the parameters and results
// of an action method, go with it, as do the source's other service structs
// with their comments, their methods moved onto the one struct; every other
// comment stays where the source has it.
//
// For a project tmpapp whose model package copytest declares CopyTest, the
// source
//
//	package servicecopytest
//
//	import (
//		"github.com/hydroan/gst"
//		modelcopytest "github.com/hydroan/gst/internal/modulemodel/copytest"
//		"github.com/hydroan/gst/service"
//	)
//
//	// The limits the action holds to.
//	const (
//		actionLimit = 3
//		// actionWindow is in seconds.
//		actionWindow = 60
//	)
//
//	// ActionService runs the action.
//	type ActionService struct {
//		service.Base[*modelcopytest.Action, *modelcopytest.Action, *modelcopytest.ActionRsp]
//	}
//
//	// Create answers within the limits.
//	func (s *ActionService) Create(ctx *gst.ServiceContext, req *modelcopytest.Action) (rsp *modelcopytest.ActionRsp, err error) {
//		// The limits are checked first.
//		if actionLimit*actionWindow == 0 {
//			return nil, nil
//		}
//		return &modelcopytest.ActionRsp{}, nil
//	}
//
// copied onto the shell
//
//	package copytest
//
//	import (
//		"tmpapp/model/copytest"
//
//		"github.com/hydroan/gst"
//		"github.com/hydroan/gst/service"
//	)
//
//	type Creator struct {
//		service.Base[*copytest.CopyTest, *copytest.CopyTest, *copytest.ActionRsp]
//	}
//
//	func (c *Creator) Create(ctx *gst.ServiceContext, req *copytest.CopyTest) (rsp *copytest.ActionRsp, err error) {
//		log := c.WithContext(ctx, ctx.Phase())
//		log.Info("copytest: create")
//		return rsp, nil
//	}
//
// is the file
//
//	package copytest
//
//	import (
//		"tmpapp/model/copytest"
//
//		"github.com/hydroan/gst"
//		"github.com/hydroan/gst/service"
//	)
//
//	// The limits the action holds to.
//	const (
//		actionLimit = 3
//		// actionWindow is in seconds.
//		actionWindow = 60
//	)
//
//	// Creator runs the action.
//	type Creator struct {
//		service.Base[*copytest.CopyTest, *copytest.CopyTest, *copytest.ActionRsp]
//	}
//
//	// Create answers within the limits.
//	func (c *Creator) Create(ctx *gst.ServiceContext, req *copytest.CopyTest) (rsp *copytest.ActionRsp, err error) {
//		// The limits are checked first.
//		if actionLimit*actionWindow == 0 {
//			return nil, nil
//		}
//		return &copytest.ActionRsp{}, nil
//	}
func mergeModuleServiceSource(input moduleServiceMergeInput) ([]byte, error) {
	fset := token.NewFileSet()
	shell, err := parser.ParseFile(fset, input.TargetPath, input.Shell, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	file, err := parser.ParseFile(fset, input.SourcePath, input.Source, parser.ParseComments)
	if err != nil {
		return nil, err
	}

	selectors := rewriteSelectorPackages(file, rewriteModuleCopyFile(file, input.Rewrite, true))
	if err = selectors.requireUnshadowed(input.SourcePath, fset, file); err != nil {
		return nil, err
	}

	sourceStructs := goast.ServiceStructNames(file)
	if len(sourceStructs) == 0 {
		return nil, errors.Newf("source action service file %s has no service struct", input.SourcePath)
	}
	targetStruct := findServiceStructName(shell)
	if targetStruct == "" {
		return nil, errors.Newf("target action service file %s has no service struct", input.TargetPath)
	}
	if uniqueErr := requireUniqueSourceMethods(file, sourceStructs, input.SourcePath); uniqueErr != nil {
		return nil, uniqueErr
	}

	sourceQualifiers := moduleCopyPackageQualifiers(file)
	file.Name.Name = shell.Name.Name
	mergeImports(file, shell.Imports)
	adoptShellStruct(file, shell, sourceStructs, targetStruct)
	if err = adoptShellMethods(file, shell, sourceStructs, targetStruct); err != nil {
		return nil, errors.Wrapf(err, "source action service file %s", input.SourcePath)
	}
	dropUnusedMergedServiceImports(file, sourceQualifiers)
	if err = requireUsedModuleCopyImports(file, input.TargetPath, input.Rewrite); err != nil {
		return nil, err
	}
	if err = requirePublicFrameworkImports(input.TargetPath, file); err != nil {
		return nil, err
	}

	code, err := gghelper.FormatFile(file, fset, input.ProjectModulePath)
	if err != nil {
		return nil, err
	}
	return []byte(code), nil
}

// requireUniqueSourceMethods rejects a source file that declares the same
// method name on more than one service struct. Every source service struct is
// merged onto the single generated target struct, so two same-named methods
// would either overwrite each other or emit a duplicate declaration that stops
// the copied project from compiling. Failing here keeps the copy a preflight
// error instead of a broken project.
func requireUniqueSourceMethods(file *ast.File, sourceStructs []string, sourcePath string) error {
	sourceStructSet := make(map[string]bool, len(sourceStructs))
	for _, sourceStruct := range sourceStructs {
		sourceStructSet[sourceStruct] = true
	}
	owners := make(map[string]string)
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv == nil || fn.Name == nil {
			continue
		}
		receiver := receiverTypeName(fn)
		if !sourceStructSet[receiver] {
			continue
		}
		if owner, seen := owners[fn.Name.Name]; seen {
			return errors.Newf("source action service file %s declares method %s on both %s and %s; module copy merges every service struct onto one target struct", sourcePath, fn.Name.Name, owner, receiver)
		}
		owners[fn.Name.Name] = receiver
	}
	return nil
}

// adoptShellStruct gives the source's first service struct the name and the
// type of the shell's, and deletes the source's other service structs, whose
// methods adoptShellMethods moves onto it. The struct's doc keeps its place,
// the name it opens with retargeted (see retargetDoc); the comments within
// the replaced struct type and within the deleted structs go with them.
func adoptShellStruct(file, shell *ast.File, sourceStructs []string, targetStruct string) {
	shellType, _ := goast.FindStructTypeSpec(shell, targetStruct).Type.(*ast.StructType)
	decls := file.Decls[:0]
	for _, decl := range file.Decls {
		genDecl, ok := decl.(*ast.GenDecl)
		if !ok || genDecl.Tok != token.TYPE {
			decls = append(decls, decl)
			continue
		}
		specs := genDecl.Specs[:0]
		for _, spec := range genDecl.Specs {
			typeSpec, ok := spec.(*ast.TypeSpec)
			switch {
			case !ok || !slices.Contains(sourceStructs, typeSpec.Name.Name):
				specs = append(specs, spec)
			case typeSpec.Name.Name == sourceStructs[0]:
				doc := typeSpec.Doc
				if doc == nil && !genDecl.Lparen.IsValid() {
					doc = genDecl.Doc
				}
				retargetDoc(doc, typeSpec.Name.Name, targetStruct)
				dropCommentsBetween(file, typeSpec.Type.Pos(), typeSpec.Type.End())
				// The struct keeps its braces where the source's stand, so
				// that its field goes on a line of its own as it did.
				sourceType, _ := typeSpec.Type.(*ast.StructType)
				placeAt(shellType, sourceType.Fields.Opening)
				shellType.Struct = sourceType.Struct
				shellType.Fields.Opening, shellType.Fields.Closing = sourceType.Fields.Opening, sourceType.Fields.Closing
				typeSpec.Name.Name = targetStruct
				typeSpec.TypeParams = nil
				typeSpec.Type = shellType
				specs = append(specs, spec)
			default:
				from, to := typeSpec.Pos(), typeSpec.End()
				if typeSpec.Doc != nil {
					from = typeSpec.Doc.Pos()
				}
				if typeSpec.Comment != nil {
					to = typeSpec.Comment.End()
				}
				dropCommentsBetween(file, from, to)
			}
		}
		if len(specs) == 0 {
			from := genDecl.Pos()
			if genDecl.Doc != nil {
				from = genDecl.Doc.Pos()
			}
			dropCommentsBetween(file, from, genDecl.End())
			continue
		}
		genDecl.Specs = specs
		decls = append(decls, genDecl)
	}
	file.Decls = decls
}

// adoptShellMethods moves the methods of the source's service structs onto
// the shell's struct, under the shell's receiver name, and gives each action
// method the shell's signature, renaming its parameters and results in the
// body to the shell's names; an action method of the shell the source does
// not implement is appended after the source's declarations, with no position:
// the printer puts it and its statements on lines of their own. A body already
// using a name it would be renamed to is an error, see goast.RenameIdent.
func adoptShellMethods(file, shell *ast.File, sourceStructs []string, targetStruct string) error {
	receiver := structReceiverName(shell, targetStruct)
	implemented := make(map[string]bool)
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv == nil || !slices.Contains(sourceStructs, receiverTypeName(fn)) {
			continue
		}
		if err := alignReceiverName(fn, receiver); err != nil {
			return errors.Wrapf(err, "method %s", fn.Name.Name)
		}
		retargetReceiver(fn, targetStruct)
		implemented[fn.Name.Name] = true
		shellMethod := findMethod(shell, targetStruct, fn.Name.Name)
		if shellMethod == nil {
			continue
		}
		if err := retargetMethodBodySignatureNames(fn, shellMethod); err != nil {
			return errors.Wrapf(err, "method %s", fn.Name.Name)
		}
		params, results := shellMethod.Type.Params, shellMethod.Type.Results
		resultsAt, end := fn.Type.Params.Closing, fn.Type.Params.End()
		if fn.Type.Results != nil {
			resultsAt, end = fn.Type.Results.Pos(), fn.Type.Results.End()
		}
		dropCommentsBetween(file, fn.Type.Params.Pos(), end)
		placeAt(params, fn.Type.Params.Opening)
		params.Closing = fn.Type.Params.Closing
		if results != nil {
			placeAt(results, resultsAt)
		}
		fn.Type.Params, fn.Type.Results = params, results
	}
	for _, decl := range shell.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || receiverTypeName(fn) != targetStruct || implemented[fn.Name.Name] {
			continue
		}
		placeAt(fn, token.NoPos)
		file.Decls = append(file.Decls, fn)
	}
	return nil
}

// retargetDoc renames, in a doc comment, the declaration it documents: the
// name it opens with, by convention. For source ActionService and target
// Creator, "// ActionService runs the action." becomes "// Creator runs the
// action."; a doc opening with a longer name, ActionServices, or with anything
// else is left as written.
func retargetDoc(doc *ast.CommentGroup, sourceName string, targetName string) {
	if doc == nil || len(doc.List) == 0 {
		return
	}
	first := doc.List[0]
	rest, ok := strings.CutPrefix(first.Text, "// "+sourceName)
	if !ok {
		return
	}
	if next, _ := utf8.DecodeRuneInString(rest); next == '_' || unicode.IsLetter(next) || unicode.IsDigit(next) {
		return
	}
	first.Text = "// " + targetName + rest
}

// dropCommentsBetween deletes the comments of file that lie between from and
// to, the span of a node the copy deletes or replaces with one of the shell's:
// left behind, the printer would place them by their position beside whatever
// stands there now.
func dropCommentsBetween(file *ast.File, from token.Pos, to token.Pos) {
	file.Comments = slices.DeleteFunc(file.Comments, func(group *ast.CommentGroup) bool {
		return from <= group.Pos() && group.End() <= to
	})
}

// placeAt sets every position in node, one the shell lends the source file,
// to pos, the position of what it replaces there. The printer reads a position
// as a place in the file it prints: it breaks lines by them and prints each
// comment ahead of the first token past it. A position of the shell is a place
// in another file, and a token without one is placed by estimate, past where
// it stands once the shell's text runs longer than the source's; at pos every
// token of node prints where the source's stood, ahead of the comments after
// it. go/ast has no way to move the positions of a subtree, so every token.Pos
// field of every node in it is set here.
func placeAt(node ast.Node, pos token.Pos) {
	posType := reflect.TypeFor[token.Pos]()
	ast.Inspect(node, func(n ast.Node) bool {
		value := reflect.ValueOf(n)
		if !value.IsValid() || value.Kind() != reflect.Pointer || value.IsNil() || value.Elem().Kind() != reflect.Struct {
			return true
		}
		for _, field := range value.Elem().Fields() {
			if field.Type() == posType && field.CanSet() {
				field.SetInt(int64(pos))
			}
		}
		return true
	})
}

// withoutServiceStructs returns decl without the type specs of the service
// structs named in structs, nil when none is left: a second action's shell
// brings the struct the first shell already declares, which
// appendGeneratedServiceDecls takes without it.
func withoutServiceStructs(file *ast.File, decl *ast.GenDecl, structs map[string]bool) *ast.GenDecl {
	if decl.Tok != token.TYPE {
		return decl
	}
	services := goast.ServiceStructNames(file)
	specs := make([]ast.Spec, 0, len(decl.Specs))
	for _, spec := range decl.Specs {
		typeSpec, ok := spec.(*ast.TypeSpec)
		if ok && structs[typeSpec.Name.Name] && slices.Contains(services, typeSpec.Name.Name) {
			continue
		}
		specs = append(specs, spec)
	}
	if len(specs) == 0 {
		return nil
	}
	copied := *decl
	copied.Specs = specs
	return &copied
}

func retargetReceiver(fn *ast.FuncDecl, targetStruct string) {
	if fn == nil || fn.Recv == nil || len(fn.Recv.List) == 0 {
		return
	}
	recv := fn.Recv.List[0]
	switch typ := recv.Type.(type) {
	case *ast.StarExpr:
		if ident, ok := typ.X.(*ast.Ident); ok {
			ident.Name = targetStruct
		}
	case *ast.Ident:
		typ.Name = targetStruct
	}
}

// structReceiverName returns the receiver variable name the shell uses for
// methods on recvType, or "" when no method declares a named receiver.
// Generated shells name every receiver consistently, so the first named one is
// authoritative.
func structReceiverName(file *ast.File, recvType string) string {
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || receiverTypeName(fn) != recvType {
			continue
		}
		if name := methodReceiverName(fn); name != "" {
			return name
		}
	}
	return ""
}

// alignReceiverName renames a copied method's receiver variable, declaration
// and body references alike, to name. A blank name on either side keeps the
// source receiver untouched: an unnamed receiver has no references to rename,
// and without a shell receiver name there is nothing to align to. A body
// already using name for something else is an error, see goast.RenameIdent.
func alignReceiverName(fn *ast.FuncDecl, name string) error {
	current := methodReceiverName(fn)
	if current == "" || name == "" || current == name {
		return nil
	}
	return goast.RenameIdent(fn, fn.Recv.List[0].Names[0], name)
}

// retargetMethodBodySignatureNames renames, in the source method's body, the
// parameters and results of the source signature to the names of the target
// signature, position by position; a body already using a target name for
// something else is an error, see goast.RenameIdent.
func retargetMethodBodySignatureNames(sourceMethod *ast.FuncDecl, targetMethod *ast.FuncDecl) error {
	if sourceMethod == nil || targetMethod == nil || sourceMethod.Body == nil || sourceMethod.Type == nil || targetMethod.Type == nil {
		return nil
	}
	if err := renameFieldListIdents(sourceMethod.Body, sourceMethod.Type.Params, targetMethod.Type.Params); err != nil {
		return err
	}
	return renameFieldListIdents(sourceMethod.Body, sourceMethod.Type.Results, targetMethod.Type.Results)
}

func renameFieldListIdents(body ast.Node, sourceFields *ast.FieldList, targetFields *ast.FieldList) error {
	sourceIdents := fieldListIdents(sourceFields)
	targetIdents := fieldListIdents(targetFields)
	for idx := 0; idx < len(sourceIdents) && idx < len(targetIdents); idx++ {
		source, target := sourceIdents[idx], targetIdents[idx]
		// An unnamed or blank field has no uses to rename.
		if source == nil || target == nil || source.Name == "_" || source.Name == target.Name {
			continue
		}
		if err := goast.RenameIdent(body, source, target.Name); err != nil {
			return err
		}
	}
	return nil
}

// fieldListIdents returns the name of every field of fields in order, nil for
// a field without one, so the names of two signatures pair up by position.
func fieldListIdents(fields *ast.FieldList) []*ast.Ident {
	if fields == nil {
		return nil
	}
	idents := make([]*ast.Ident, 0, len(fields.List))
	for _, field := range fields.List {
		if len(field.Names) == 0 {
			idents = append(idents, nil)
			continue
		}
		idents = append(idents, field.Names...)
	}
	return idents
}

func findMethod(file *ast.File, recvType string, methodName string) *ast.FuncDecl {
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name == nil || fn.Name.Name != methodName {
			continue
		}
		if receiverTypeName(fn) == recvType {
			return fn
		}
	}
	return nil
}

func receiverTypeName(fn *ast.FuncDecl) string {
	if fn == nil || fn.Recv == nil || len(fn.Recv.List) == 0 {
		return ""
	}
	switch typ := fn.Recv.List[0].Type.(type) {
	case *ast.Ident:
		return typ.Name
	case *ast.StarExpr:
		if ident, ok := typ.X.(*ast.Ident); ok {
			return ident.Name
		}
	}
	return ""
}

func methodReceiverName(fn *ast.FuncDecl) string {
	if fn == nil || fn.Recv == nil || len(fn.Recv.List) == 0 || len(fn.Recv.List[0].Names) == 0 {
		return ""
	}
	return fn.Recv.List[0].Names[0].Name
}

// mergeImports adds to the first import declaration of file each of imports
// it does not hold yet, by name and path, creating the declaration when file
// has none.
func mergeImports(file *ast.File, imports []*ast.ImportSpec) {
	if len(imports) == 0 {
		return
	}
	seen := make(map[string]bool)
	var importDecl *ast.GenDecl
	for _, decl := range file.Decls {
		genDecl, ok := decl.(*ast.GenDecl)
		if !ok || genDecl.Tok != token.IMPORT {
			continue
		}
		if importDecl == nil {
			importDecl = genDecl
		}
		for _, spec := range genDecl.Specs {
			imp, ok := spec.(*ast.ImportSpec)
			if !ok {
				continue
			}
			seen[importKey(imp)] = true
		}
	}
	if importDecl == nil {
		importDecl = &ast.GenDecl{Tok: token.IMPORT}
		file.Decls = append([]ast.Decl{importDecl}, file.Decls...)
	}
	// An added import stands at the declaration's closing parenthesis, ahead
	// of the comments after it (see placeAt); a declaration without one
	// leaves it no position.
	at := importDecl.Rparen
	for _, imp := range imports {
		key := importKey(imp)
		if seen[key] {
			continue
		}
		seen[key] = true
		cloned := cloneImportSpec(imp)
		placeAt(cloned, at)
		importDecl.Specs = append(importDecl.Specs, cloned)
		// ast.File.Imports must stay in step with the import declarations, or
		// every later pass over the merged file misses the merged-in imports.
		file.Imports = append(file.Imports, cloned)
	}
}

// moduleCopyPackageQualifiers collects every identifier used as a package
// qualifier, that is the X of a selector expression.
func moduleCopyPackageQualifiers(node ast.Node) map[string]bool {
	qualifiers := make(map[string]bool)
	ast.Inspect(node, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if ident, ok := sel.X.(*ast.Ident); ok {
			qualifiers[ident.Name] = true
		}
		return true
	})
	return qualifiers
}

// dropUnusedMergedServiceImports removes the imports that the merge strands.
// The shell lends the service struct's type and the action signatures, so a
// source import that only the replaced struct or signatures referenced keeps
// no reference in the merged file, and an unused import does not compile in
// the copied project.
//
// An import is dropped only when sourceQualifiers proves its local name. An
// import path base is not always the package name, github.com/skip2/go-qrcode
// declares package qrcode, and the package name cannot be recovered from the
// path alone. The source file compiles, so every package it imports appears
// there as a qualifier: a local name the source never qualified is unproven and
// the import stays. requireUsedModuleCopyImports then reports whatever this
// conservative rule leaves behind instead of shipping a broken file.
func dropUnusedMergedServiceImports(file *ast.File, sourceQualifiers map[string]bool) {
	mergedQualifiers := moduleCopyPackageQualifiers(file)
	stranded := make(map[*ast.ImportSpec]bool)
	kept := make([]*ast.ImportSpec, 0, len(file.Imports))
	for _, imp := range file.Imports {
		importPath, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			kept = append(kept, imp)
			continue
		}
		local := importLocalName(imp, importPath)
		if local == "_" || local == "." || mergedQualifiers[local] || !sourceQualifiers[local] {
			kept = append(kept, imp)
			continue
		}
		stranded[imp] = true
	}
	if len(stranded) == 0 {
		return
	}

	file.Imports = kept
	decls := make([]ast.Decl, 0, len(file.Decls))
	for _, decl := range file.Decls {
		genDecl, ok := decl.(*ast.GenDecl)
		if !ok || genDecl.Tok != token.IMPORT {
			decls = append(decls, decl)
			continue
		}
		specs := make([]ast.Spec, 0, len(genDecl.Specs))
		for _, spec := range genDecl.Specs {
			if imp, ok := spec.(*ast.ImportSpec); ok && stranded[imp] {
				continue
			}
			specs = append(specs, spec)
		}
		// An import declaration emptied by the drop would print as "import ()".
		if len(specs) == 0 {
			continue
		}
		genDecl.Specs = specs
		decls = append(decls, genDecl)
	}
	file.Decls = decls
}

// requireUsedModuleCopyImports fails the copy when a framework-owned or
// project-owned import survives the merge without a reference. Those import
// paths are owned by gst or by the copied project, so their path base is the
// package name and an unused one is a compile error in the copied project.
// Third-party paths are skipped because their package name cannot be derived
// from the path.
//
// This is the guard that keeps a future rewrite from silently shipping a
// service file that does not compile: any rewrite that strands an import either
// drops it here or fails the copy.
func requireUsedModuleCopyImports(file *ast.File, targetPath string, config moduleCopyRewriteConfig) error {
	qualifiers := moduleCopyPackageQualifiers(file)
	for _, imp := range file.Imports {
		importPath, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		if !isModuleCopyOwnedImport(importPath, config) {
			continue
		}
		local := importLocalName(imp, importPath)
		if local == "_" || local == "." || qualifiers[local] {
			continue
		}
		return errors.Newf("module copy produced %s with unused import %q; the rewrite that stranded it must drop it", targetPath, importPath)
	}
	return nil
}

// isModuleCopyOwnedImport reports whether the import path belongs to the
// framework or to the project being copied into, the two prefixes whose package
// names module copy controls.
func isModuleCopyOwnedImport(importPath string, config moduleCopyRewriteConfig) bool {
	for _, prefix := range []string{frameworkModulePath, config.ProjectModulePath} {
		if prefix == "" {
			continue
		}
		if importPath == prefix || strings.HasPrefix(importPath, prefix+"/") {
			return true
		}
	}
	return false
}

func importKey(imp *ast.ImportSpec) string {
	name := ""
	if imp.Name != nil {
		name = imp.Name.Name
	}
	return name + ":" + imp.Path.Value
}

func cloneImportSpec(imp *ast.ImportSpec) *ast.ImportSpec {
	cloned := &ast.ImportSpec{
		Path: &ast.BasicLit{Kind: token.STRING, Value: imp.Path.Value},
	}
	if imp.Name != nil {
		cloned.Name = ast.NewIdent(imp.Name.Name)
	}
	return cloned
}

// generateTargetServiceShell builds the shell mergeModuleServiceSource lends
// the module's source the project's names and signatures from, for all actions
// sharing one service filename: the struct and the action methods, the shell
// the gen run of the copy creates in the project as well, without the hook
// placeholders gg gen writes for a service a project writes by hand (see
// gggen.GenerateServiceShell).
func generateTargetServiceShell(actions []moduleCopyAction, modulePath string) ([]byte, error) {
	if len(actions) == 0 {
		return nil, errors.New("failed to generate service shell: no actions")
	}
	var file *ast.File
	for _, action := range actions {
		next := gggen.GenerateServiceShell(action.ModelInfo, action.Action, action.Action.Phase, moduleCopyServicePackageName(action))
		if next == nil {
			return nil, errors.Newf("failed to generate service shell for %s", action.Action.ServiceFilename())
		}
		if file == nil {
			file = next
			continue
		}
		mergeImports(file, next.Imports)
		appendGeneratedServiceDecls(file, next)
	}
	fset := token.NewFileSet()
	code, err := gghelper.FormatFile(file, fset, modulePath)
	if err != nil {
		return nil, err
	}
	return []byte(code), nil
}

func moduleCopyServicePackageName(action moduleCopyAction) string {
	if action.Action != nil && action.Action.Flatten && action.ModelInfo != nil {
		return action.ModelInfo.ModelPkgName
	}
	if action.ModelInfo == nil {
		return ""
	}
	return strings.ToLower(action.ModelInfo.ModelName)
}

func appendGeneratedServiceDecls(targetFile *ast.File, generatedFile *ast.File) {
	targetStruct := findServiceStructName(targetFile)
	targetStructSet := map[string]bool{targetStruct: true}
	for _, decl := range generatedFile.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			if d.Tok == token.IMPORT {
				continue
			}
			filtered := withoutServiceStructs(generatedFile, d, targetStructSet)
			if filtered != nil {
				targetFile.Decls = append(targetFile.Decls, filtered)
			}
		case *ast.FuncDecl:
			if d.Recv != nil && receiverTypeName(d) == targetStruct && findMethod(targetFile, targetStruct, d.Name.Name) != nil {
				continue
			}
			targetFile.Decls = append(targetFile.Decls, d)
		default:
			targetFile.Decls = append(targetFile.Decls, d)
		}
	}
}

func findServiceStructName(file *ast.File) string {
	names := goast.ServiceStructNames(file)
	if len(names) > 0 {
		return names[0]
	}
	return ""
}

func countServiceStructsInFile(path string) (int, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
	if err != nil {
		return 0, err
	}
	return len(goast.ServiceStructNames(file)), nil
}
