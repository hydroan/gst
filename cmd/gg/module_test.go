package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/internal/ggconst"
	"github.com/hydroan/gst/internal/gghelper"
	"github.com/hydroan/gst/internal/ggmodule"
	"github.com/hydroan/gst/internal/ggnew"
	"github.com/spf13/cobra"
)

func TestRunModuleListReportsCopyableModules(t *testing.T) {
	projectDir := newModuleListProjectWithFramework(t)
	writeModuleListFrameworkModule(t, projectDir, "copytest", "copytest", true)
	writeModuleListFrameworkModule(t, projectDir, "plain", "plain", false)
	t.Chdir(projectDir)

	var output bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetOut(&output)

	if err := runModuleList(cmd); err != nil {
		t.Fatalf("runModuleList() error = %v", err)
	}

	got := output.String()
	for _, want := range []string{
		"Framework Modules",
		"┌",
		"│",
		"└",
		"NAME",
		"PACKAGE",
		"ADD",
		"COPY",
		"IMPORT",
		"copytest",
		"yes",
		"plain",
		"no",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("module list output missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "ADDABLE") || strings.Contains(got, "COPYABLE") {
		t.Fatalf("module list output should use short ADD/COPY columns:\n%s", got)
	}
	if !strings.Contains(got, "copytest") || !strings.Contains(got, "github.com/hydroan/gst/module/copytest") {
		t.Fatalf("module list output should mark copytest copyable:\n%s", got)
	}
	if !strings.Contains(got, "plain") || !strings.Contains(got, "github.com/hydroan/gst/module/plain") {
		t.Fatalf("module list output should mark plain non-copyable:\n%s", got)
	}
	for _, want := range []string{
		"│ NAME",
		" NAME ",
		"│ copytest",
		" copytest ",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("module list output should pad table cells, missing %q:\n%s", want, got)
		}
	}
}

func TestRunModuleListDoesNotDependOnGoPretty(t *testing.T) {
	buildInfo, ok := debug.ReadBuildInfo()
	if !ok {
		t.Fatal("read build info")
	}
	for _, dep := range buildInfo.Deps {
		if dep.Path == "github.com/jedib0t/go-pretty/v6" {
			t.Fatalf("cmd/gg should not depend on %s", dep.Path)
		}
	}
}

func TestPrintModuleCopyPlanPreviewsStaleTargetModelFilesForDeletion(t *testing.T) {
	plan := &ggmodule.CopyPlan{
		StaleModelFiles: []string{filepath.Join("model", "copytest", "design.go")},
	}

	output := captureOutput(t, func() {
		printModuleCopyPlan(plan)
	})

	for _, want := range []string{
		"Stale Target Model Files",
		filepath.Join("model", "copytest", "design.go"),
		"no longer present in the framework source",
		"will be deleted",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("output missing %q:\n%s", want, output)
		}
	}
	if strings.Contains(output, "Stale target model files:") {
		t.Fatalf("output should not show stale model files as a normal plan group:\n%s", output)
	}
}

func TestPrintModuleCopyPlanPreviewsStaleTargetServiceFilesForDeletion(t *testing.T) {
	plan := &ggmodule.CopyPlan{
		StaleServiceFiles: []string{filepath.Join("service", "copytest", "adapter.go")},
	}

	output := captureOutput(t, func() {
		printModuleCopyPlan(plan)
	})

	for _, want := range []string{
		"Stale Target Service Files",
		filepath.Join("service", "copytest", "adapter.go"),
		"no longer produced by this module copy plan",
		"will be deleted",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("output missing %q:\n%s", want, output)
		}
	}
	if strings.Contains(output, "Stale target service files:") {
		t.Fatalf("output should not show stale service files as a normal plan group:\n%s", output)
	}
}

func TestPrintModuleCopyPlanPreviewsStaleTargetMiddlewareFilesForDeletion(t *testing.T) {
	plan := &ggmodule.CopyPlan{
		StaleMiddlewareFiles: []string{filepath.Join("middleware", "old_auth.go")},
	}

	output := captureOutput(t, func() {
		printModuleCopyPlan(plan)
	})

	for _, want := range []string{
		"Stale Target Middleware Files",
		filepath.Join("middleware", "old_auth.go"),
		"no longer declared by the module manifest",
		"will be deleted together with their register calls",
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("output missing %q:\n%s", want, output)
		}
	}
	if strings.Contains(output, "Stale target middleware files:") {
		t.Fatalf("output should not show stale middleware files as a normal plan group:\n%s", output)
	}
}

func TestPrintModuleCopyPlanListsMiddlewareTargets(t *testing.T) {
	projectDir := newModuleCopyMiddlewarePlanProject(t)
	t.Chdir(projectDir)

	plan, err := ggmodule.BuildCopyPlan("copytest", ggmodule.CopyOptions{})
	if err != nil {
		t.Fatalf("BuildCopyPlan() error = %v", err)
	}

	output := captureOutput(t, func() {
		printModuleCopyPlan(plan)
	})

	for _, want := range []string{
		"Middleware files",
		filepath.Join("middleware", "copy_auth.go"),
	} {
		if !strings.Contains(output, want) {
			t.Fatalf("copy plan output missing %q:\n%s", want, output)
		}
	}
}

// newModuleCopyMiddlewarePlanProject builds the smallest framework tree whose
// copy plan contains a middleware file: the module manifest declares one
// middleware handler while the model and service source directories stay empty.
func newModuleCopyMiddlewarePlanProject(t *testing.T) string {
	t.Helper()

	projectDir := t.TempDir()
	frameworkRoot := filepath.Join(projectDir, "internal", "gst")
	for _, dir := range []string{
		filepath.Join(frameworkRoot, "module", "copytest"),
		filepath.Join(frameworkRoot, "internal", "modulemodel", "copytest"),
		filepath.Join(frameworkRoot, "internal", "moduleservice", "copytest"),
		filepath.Join(frameworkRoot, "middleware"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path string, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(projectDir, "go.mod"), "module tmpapp\n\ngo 1.26\n\nrequire github.com/hydroan/gst v0.0.0-00010101000000-000000000000\n\nreplace github.com/hydroan/gst => ./internal/gst\n")
	write(filepath.Join(frameworkRoot, "go.mod"), "module github.com/hydroan/gst\n\ngo 1.26\n")
	write(filepath.Join(frameworkRoot, "module", "copytest", "module.json"), `{
	"copy": {
		"middleware": [
			{"sourceFile": "middleware/copy_auth.go", "scope": "auth", "handler": "CopyAuth"}
		]
	}
}`)
	write(filepath.Join(frameworkRoot, "middleware", "copy_auth.go"), `package middleware

func CopyAuth() any {
	return nil
}
`)
	return projectDir
}

func TestRunModuleCopyGenAllowsPreexistingProjectCheckViolations(t *testing.T) {
	projectDir, ok := newGenProject(t)
	if !ok {
		return
	}
	writePluralModelFile(t, projectDir, "session", "sessions.go", "SelfSession", "copytest/sessions")

	baseline := collectProjectCheckBaseline()
	if len(baseline) == 0 {
		t.Fatal("test fixture should fail project checks before module-copy generation")
	}
	module = ""

	var genErr error
	output := captureStdout(t, func() {
		genErr = runModuleCopyGen(baseline, nil, nil)
	})
	if genErr != nil {
		t.Fatalf("runModuleCopyGen() error = %v, want nil for pre-existing violations", genErr)
	}
	if strings.Contains(output, "sessions.go") {
		t.Fatalf("module-copy generation should not report pre-existing violations:\n%s", output)
	}
}

func TestRunModuleCopyGenFailsOnNewProjectCheckViolations(t *testing.T) {
	projectDir, ok := newGenProject(t)
	if !ok {
		return
	}
	writePluralModelFile(t, projectDir, "session", "sessions.go", "SelfSession", "copytest/sessions")

	baseline := collectProjectCheckBaseline()
	if len(baseline) == 0 {
		t.Fatal("test fixture should fail project checks before module-copy generation")
	}
	module = ""

	writePluralModelFile(t, projectDir, "account", "accounts.go", "Account2", "copytest/accounts")

	var genErr error
	output := captureStdout(t, func() {
		genErr = runModuleCopyGen(baseline, nil, nil)
	})
	if want := "nothing was generated: 1 violation in 1 of "; genErr == nil || !strings.HasPrefix(genErr.Error(), want) {
		t.Fatalf("runModuleCopyGen() error = %v, want one starting with %q", genErr, want)
	}
	if !strings.Contains(output, "accounts.go") {
		t.Fatalf("module-copy generation should report the newly introduced violation:\n%s", output)
	}
	if strings.Contains(output, "sessions.go") {
		t.Fatalf("module-copy generation should not report pre-existing violations:\n%s", output)
	}
}

// TestRunModuleCopyGenCreatesShellsForTheFilesItMerges pins the service
// files the gen run of module copy creates for the targets the copy merges
// the module's source onto: the struct and the action method alone, no hook
// placeholders and no test scaffolds, which are for services a project
// writes by hand; a service file outside those targets, one of a project
// model's own, is created the way gg gen creates it, hooks and scaffolds
// included.
func TestRunModuleCopyGenCreatesShellsForTheFilesItMerges(t *testing.T) {
	projectDir, ok := newGenProject(t)
	if !ok {
		return
	}
	for _, m := range []struct{ file, name, table, param string }{
		{"model/record.go", "Record", "records", "rec"},
		{"model/note.go", "Note", "notes", "note"},
	} {
		writeProjectFile(t, filepath.Join(projectDir, m.file), fmt.Sprintf(`package model

import (
	"github.com/hydroan/gst/dsl"
	"github.com/hydroan/gst/model"
)

type %[1]s struct {
	model.Base
}

func (%[1]s) TableName() string { return %[2]q }

func (%[1]s) Design() {
	dsl.Param(%[3]q)
	dsl.Create(func() {
		dsl.Service()
	})
}
`, m.name, m.table, m.param))
	}
	baseline := collectProjectCheckBaseline()
	module = ""

	var genErr error
	captureStdout(t, func() {
		genErr = runModuleCopyGen(baseline, []string{filepath.Join("service", "record", "create.go")}, nil)
	})
	if genErr != nil {
		t.Fatalf("runModuleCopyGen() error = %v", genErr)
	}

	shell, err := os.ReadFile(filepath.Join(projectDir, "service", "record", "create.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"type Creator struct", ") Create(ctx *gst.ServiceContext"} {
		if !strings.Contains(string(shell), want) {
			t.Fatalf("the shell must carry %q:\n%s", want, shell)
		}
	}
	for _, placeholder := range []string{"CreateBefore", "CreateAfter"} {
		if strings.Contains(string(shell), placeholder) {
			t.Fatalf("the shell must carry no %s placeholder:\n%s", placeholder, shell)
		}
	}
	for _, scaffold := range []string{"create_test.go", "main_test.go"} {
		if gghelper.FileExists(filepath.Join(projectDir, "service", "record", scaffold)) {
			t.Fatalf("the gen run of module copy must not scaffold %s beside a shell", scaffold)
		}
	}

	own, err := os.ReadFile(filepath.Join(projectDir, "service", "note", "create.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(own), "CreateBefore") {
		t.Fatalf("a service file outside the merge targets keeps its hooks:\n%s", own)
	}
	if !gghelper.FileExists(filepath.Join(projectDir, "service", "note", "create_test.go")) {
		t.Fatal("a service file outside the merge targets keeps its test scaffold")
	}
}

// TestRunModuleCopyTidiesTheProjectAfterWritingItsFiles pins the last step
// of module copy: once every file is written it runs go mod tidy, so the
// requirements the copied sources add, here the module providing the
// one-time password package the mfa services import, reach go.mod and go.sum
// and the project builds with no step of its own; a tidy that fails is
// reported after the files are written, with the hint for removing them.
// The copy lists the files of the module and the module files tidying
// changed, not what its gg gen run generated.
func TestRunModuleCopyTidiesTheProjectAfterWritingItsFiles(t *testing.T) {
	projectDir, ok := newGenProject(t)
	if !ok {
		return
	}
	files, err := ggnew.ProjectFiles("tmpapp")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		writeProjectFile(t, filepath.Join(projectDir, file.Path), file.Content)
	}
	// The project as gg new leaves it requires what its own sources import,
	// not what the module's sources will.
	if err := goModTidy(); err != nil {
		t.Fatal(err)
	}
	const otpModule = "github.com/pquerna/otp"
	if strings.Contains(readProjectFile(t, "go.mod"), otpModule) {
		t.Fatalf("go.mod requires %s before the copy; the fixture proves nothing", otpModule)
	}

	tidy := goModTidy
	goModTidy = func() error {
		if sources, _ := filepath.Glob(filepath.Join("service", "mfa", "*.go")); len(sources) == 0 {
			t.Error("go mod tidy ran before the service files were written")
		}
		return tidy()
	}
	t.Cleanup(func() { goModTidy = tidy })

	var copyErr error
	output := captureStdout(t, func() {
		copyErr = runModuleCopy("mfa", moduleCopyOptions{Yes: true})
	})
	if copyErr != nil {
		t.Fatalf("runModuleCopy() error = %v:\n%s", copyErr, output)
	}
	// The copy lists the module files tidying changed and ends on what it
	// wrote.
	for _, want := range []string{"  UPDATE  go.mod\n", "\n✔ Copied module mfa: "} {
		if !strings.Contains(output, want) {
			t.Fatalf("module copy output lacks %q:\n%s", want, output)
		}
	}
	// What the gg gen run of the copy generated is not in the list: the copy
	// reports the files of the module.
	if strings.Contains(output, ggconst.SuffixGenGo) {
		t.Fatalf("module copy lists a file its gg gen run generated:\n%s", output)
	}
	for _, file := range []string{"go.mod", "go.sum"} {
		if !strings.Contains(readProjectFile(t, file), otpModule) {
			t.Errorf("%s lacks %s after the copy", file, otpModule)
		}
	}
	// The project compiles as the copy left it. The check runs in the
	// read-only module mode a go command defaults to, so a requirement the
	// tidy left out of go.mod or go.sum fails it, where requireProjectCompiles
	// would write the requirement in; like that helper it type-checks rather
	// than builds, which proves as much and links nothing.
	if out, err := exec.Command("go", "vet", "-trimpath", "./...").CombinedOutput(); err != nil {
		t.Fatalf("go vet after the copy: %v\n%s", err, out)
	}

	goModTidy = func() error { return errors.New("tidy failed") }
	output = captureStdout(t, func() {
		copyErr = runModuleCopy("mfa", moduleCopyOptions{Force: true, Yes: true})
	})
	if copyErr == nil || copyErr.Error() != "go mod tidy failed: tidy failed" {
		t.Fatalf("runModuleCopy() error = %v, want the tidy failure", copyErr)
	}
	if strings.Contains(output, "Copied module") {
		t.Fatalf("a failed tidy must not report success:\n%s", output)
	}
	if !strings.Contains(output, "To remove copied module code, delete model/mfa") {
		t.Fatalf("a failed tidy should print the hint for removing the written files:\n%s", output)
	}
}

// readProjectFile returns the content of the file at path under the working
// directory, the project of the test.
func readProjectFile(t *testing.T, path string) string {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// TestRunModuleCopyOfLogmgmtLeavesAProjectThatCompiles pins that the project
// builds once module copy writes logmgmt into it: the copied operation log
// types its op column by service.Phase, which the column file the copy's
// gen run writes for it references through the public service package the
// model source imports, not the internal package reflection reports the
// type under.
func TestRunModuleCopyOfLogmgmtLeavesAProjectThatCompiles(t *testing.T) {
	projectDir, ok := newGenProject(t)
	if !ok {
		return
	}
	files, err := ggnew.ProjectFiles("tmpapp")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		writeProjectFile(t, filepath.Join(projectDir, file.Path), file.Content)
	}
	if err := goModTidy(); err != nil {
		t.Fatal(err)
	}

	var copyErr error
	output := captureStdout(t, func() {
		copyErr = runModuleCopy("logmgmt", moduleCopyOptions{Yes: true})
	})
	if copyErr != nil {
		t.Fatalf("runModuleCopy() error = %v:\n%s", copyErr, output)
	}
	columnFile := readProjectFile(t, filepath.Join("model", "logmgmt", "operationlog.gen.go"))
	for _, want := range []string{`gst.NewColumn[*OperationLog, service.Phase]("op")`, `"github.com/hydroan/gst/service"`} {
		if !strings.Contains(columnFile, want) {
			t.Fatalf("the column file of the copied operation log lacks %s:\n%s", want, columnFile)
		}
	}
	requireProjectCompiles(t)
}

// TestPrintModuleCopyAssemblyNamesThePendingCalls pins what the copy prints
// once it is done, before the module's notes: the assembly calls the copied
// modules declare and the project has yet to make, worded as gg check reports
// them, and nothing once the project makes them.
func TestPrintModuleCopyAssemblyNamesThePendingCalls(t *testing.T) {
	projectDir := newModuleCopyAssemblyProject(t)
	t.Chdir(projectDir)

	output := captureOutput(t, printModuleCopyAssembly)
	want := "module sample is copied but the project never calls authn.SetSampleGate (github.com/hydroan/gst/authn): the sample gate stays off until it is installed"
	if !strings.Contains(output, want) {
		t.Fatalf("output lacks the pending call %q:\n%s", want, output)
	}

	if err := os.WriteFile(filepath.Join(projectDir, "wiring.go"), []byte(`package tmpapp

import "github.com/hydroan/gst/authn"

func init() {
	authn.SetSampleGate(nil)
}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if output := captureOutput(t, printModuleCopyAssembly); output != "" {
		t.Fatalf("output = %q, want nothing once the project makes the call", output)
	}
}

// newModuleCopyAssemblyProject builds a project that copied the model of a
// framework module declaring one required assembly call: the framework tree
// holds the module's register.go and manifest, the project the module's model
// directory and nothing calling the declared function.
func newModuleCopyAssemblyProject(t *testing.T) string {
	t.Helper()

	projectDir := t.TempDir()
	frameworkRoot := filepath.Join(projectDir, "internal", "gst")
	write := func(path string, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(projectDir, "go.mod"), "module tmpapp\n\ngo 1.26\n\nrequire github.com/hydroan/gst v0.0.0-00010101000000-000000000000\n\nreplace github.com/hydroan/gst => ./internal/gst\n")
	write(filepath.Join(frameworkRoot, "go.mod"), "module github.com/hydroan/gst\n\ngo 1.26\n")
	write(filepath.Join(frameworkRoot, "module", "sample", "register.go"), "package sample\n\nfunc Register() {}\n")
	write(filepath.Join(frameworkRoot, "module", "sample", "module.json"), `{
	"copy": {
		"requiredAssembly": [
			{
				"import": "github.com/hydroan/gst/authn",
				"function": "SetSampleGate",
				"reason": "the sample gate stays off until it is installed"
			}
		]
	}
}`)
	write(filepath.Join(projectDir, "model", "sample", "sample.go"), "package sample\n")
	return projectDir
}

// writePluralModelFile writes a model file whose plural file name violates the
// singular-naming project check, giving tests a deterministic violation.
func writePluralModelFile(t *testing.T, projectDir, pkgName, fileName, modelName, route string) {
	t.Helper()

	dir := filepath.Join(projectDir, "model", "copytest", pkgName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, fileName), []byte(`package `+pkgName+`

import (
	"github.com/hydroan/gst/dsl"
	"github.com/hydroan/gst/model"
)

type `+modelName+` struct {
	model.Empty
}

type `+modelName+`ListRsp struct{}

func (`+modelName+`) Design() {
	dsl.Route("`+route+`", func() {
		dsl.List(func() {
			dsl.Service()
			dsl.Result[*`+modelName+`ListRsp]()
		})
	})
}
`), 0o600); err != nil {
		t.Fatal(err)
	}
}

// captureStdout returns what fn writes to standard output.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()

	return captureStream(t, &os.Stdout, fn)
}

// captureOutput returns what fn writes to standard output and to standard
// error, in the order it writes it: what a terminal shows of it.
func captureOutput(t *testing.T, fn func()) string {
	t.Helper()

	return captureStream(t, &os.Stdout, func() {
		stderr := os.Stderr
		os.Stderr = os.Stdout
		defer func() { os.Stderr = stderr }()
		fn()
	})
}

// captureStderr returns what fn writes to standard error, including what the
// programs it runs write there: gg hands a child program os.Stderr as it finds
// it when starting the program.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()

	return captureStream(t, &os.Stderr, fn)
}

// captureStream swaps *stream for a pipe while fn runs and returns what was
// written to it. The pipe is drained while fn runs, so a writer producing more
// than the pipe buffer holds cannot block on it.
func captureStream(t *testing.T, stream **os.File, fn func()) string {
	t.Helper()

	readPipe, writePipe, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	type drainResult struct {
		output []byte
		err    error
	}
	drained := make(chan drainResult, 1)
	go func() {
		output, readErr := io.ReadAll(readPipe)
		drained <- drainResult{output: output, err: readErr}
	}()

	original := *stream
	func() {
		*stream = writePipe
		defer func() { *stream = original }()
		fn()
	}()

	if closeErr := writePipe.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	result := <-drained
	if result.err != nil {
		t.Fatal(result.err)
	}
	if closeErr := readPipe.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	return string(result.output)
}

func newModuleListProjectWithFramework(t *testing.T) string {
	t.Helper()

	projectDir := t.TempDir()
	for _, path := range []string{
		filepath.Join(projectDir, "module"),
		filepath.Join(projectDir, "internal", "gst"),
	} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeProjectGoMod(t, projectDir)
	return projectDir
}

func writeModuleListFrameworkModule(t *testing.T, projectDir, name, packageName string, copyable bool) {
	t.Helper()

	moduleDir := filepath.Join(projectDir, "internal", "gst", "module", name)
	if err := os.MkdirAll(moduleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(moduleDir, "register.go"), []byte("package "+packageName+"\n\nfunc Register() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if copyable {
		if err := os.WriteFile(filepath.Join(moduleDir, "module.json"), []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
