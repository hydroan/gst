package ggmodule

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/dsl"
	"github.com/hydroan/gst/internal/modelsource"
)

func TestMergeModuleServiceSourceCopiesWholeServiceFile(t *testing.T) {
	source := []byte(`package servicecopytest

import (
	"fmt"

	"github.com/hydroan/gst"
	modelcopytest "github.com/hydroan/gst/internal/modulemodel/copytest"
	"github.com/hydroan/gst/service"
)

const helperValue = "copied"

// ActionService starts the source action flow.
//
// It should be copied to the target service struct comment.
type ActionService struct {
	service.Base[*modelcopytest.Action, *modelcopytest.Action, *modelcopytest.ActionRsp]
}

// Create copies the source business logic.
func (s *ActionService) Create(ctx *gst.ServiceContext, req *modelcopytest.Action) (rsp *modelcopytest.ActionRsp, err error) {
	// Keep source method body comments.
	fmt.Println(helperValue)
	fmt.Println(s.describe("bind"))
	return &modelcopytest.ActionRsp{}, nil
}

// CreateAfter copies source hook logic.
func (s *ActionService) CreateAfter(ctx *gst.ServiceContext, req *modelcopytest.Action) error {
	// Keep source hook body comments.
	fmt.Println(s.describe("after"))
	return nil
}

// describe copies source receiver helpers.
func (s *ActionService) describe(step string) string {
	fmt.Println(s)
	return helperValue + ":" + step
}

// packageHelper copies ordinary package functions.
func packageHelper() string {
	return helperValue
}
`)
	shell := []byte(`package copytest

import (
	"tmpapp/model/copytest"

	"github.com/hydroan/gst"
	"github.com/hydroan/gst/service"
)

type Creator struct {
	service.Base[*copytest.CopyTest, *copytest.CopyTest, *copytest.ActionRsp]
}

func (c *Creator) Create(ctx *gst.ServiceContext, req *copytest.CopyTest) (rsp *copytest.ActionRsp, err error) {
	log := c.WithContext(ctx, ctx.Phase())
	log.Info("copytest: create")
	return rsp, nil
}

func (c *Creator) CreateAfter(ctx *gst.ServiceContext, req *copytest.CopyTest) error {
	log := c.WithContext(ctx, ctx.Phase())
	log.Info("copytest: create after")
	return nil
}
`)

	got, err := mergeModuleServiceSource(moduleServiceMergeInput{
		ProjectModulePath: "tmpapp",
		SourcePath:        "action.go",
		Source:            source,
		TargetPath:        "service/copytest/action.go",
		Shell:             shell,
		Rewrite: moduleCopyRewriteConfig{
			ModuleName:        "copytest",
			ProjectModulePath: "tmpapp",
			ModelDir:          "model",
			ServiceDir:        "service",
			TargetPackage:     "copytest",
		},
	})
	if err != nil {
		t.Fatalf("mergeModuleServiceSource() error = %v", err)
	}
	code := string(got)

	if !strings.Contains(code, "func (c *Creator) Create(ctx *gst.ServiceContext, req *copytest.CopyTest) (rsp *copytest.ActionRsp, err error)") {
		t.Fatalf("target signature was not preserved:\n%s", code)
	}
	if !strings.Contains(code, "// Creator starts the source action flow.") {
		t.Fatalf("source service struct doc was not copied and retargeted:\n%s", code)
	}
	if !strings.Contains(code, "// Creator starts the source action flow.\n//\n// It should be copied to the target service struct comment.\ntype Creator struct") {
		t.Fatalf("source service struct doc was not placed before target struct:\n%s", code)
	}
	if !strings.Contains(code, "// Create copies the source business logic.") {
		t.Fatalf("source method doc was not copied:\n%s", code)
	}
	if !strings.Contains(code, "// Create copies the source business logic.\nfunc (c *Creator) Create") {
		t.Fatalf("source method doc was not placed before target method:\n%s", code)
	}
	if !strings.Contains(code, "// Keep source method body comments.") {
		t.Fatalf("source method body comment was not copied:\n%s", code)
	}
	if !strings.Contains(code, "// CreateAfter copies source hook logic.\nfunc (c *Creator) CreateAfter") {
		t.Fatalf("source hook method was not copied onto target receiver:\n%s", code)
	}
	if !strings.Contains(code, "// Keep source hook body comments.") {
		t.Fatalf("source hook body comment was not copied:\n%s", code)
	}
	if !strings.Contains(code, "// describe copies source receiver helpers.\nfunc (c *Creator) describe(step string) string") {
		t.Fatalf("source receiver helper was not aligned to the target receiver name:\n%s", code)
	}
	if !strings.Contains(code, "fmt.Println(c)") {
		t.Fatalf("receiver reference inside the copied helper body was not renamed:\n%s", code)
	}
	if strings.Contains(code, "(s *Creator)") {
		t.Fatalf("copied helper kept the source receiver name and mixes receiver names on the target struct:\n%s", code)
	}
	if !strings.Contains(code, "// packageHelper copies ordinary package functions.\nfunc packageHelper() string") {
		t.Fatalf("ordinary package function comment was not copied:\n%s", code)
	}
	if !strings.Contains(code, `const helperValue = "copied"`) {
		t.Fatalf("ordinary source declaration was not copied:\n%s", code)
	}
	if !strings.Contains(code, "return &copytest.ActionRsp{}, nil") {
		t.Fatalf("source model selector was not rewritten:\n%s", code)
	}
	if strings.Contains(code, "modelcopytest") || strings.Contains(code, "ActionService") {
		t.Fatalf("source package artifacts leaked into target:\n%s", code)
	}
}

// TestMergeModuleServiceSourceKeepsTheSourceLayout pins the example in the
// documentation of mergeModuleServiceSource, word for word: the copy keeps the
// source's declarations in their order with every comment, the grouped
// declaration ahead of the service struct and the comment within it among
// them, and takes the struct's name and type arguments, the receiver name and
// the action signature from the shell.
func TestMergeModuleServiceSourceKeepsTheSourceLayout(t *testing.T) {
	source := []byte(`package servicecopytest

import (
	"github.com/hydroan/gst"
	modelcopytest "github.com/hydroan/gst/internal/modulemodel/copytest"
	"github.com/hydroan/gst/service"
)

// The limits the action holds to.
const (
	actionLimit = 3
	// actionWindow is in seconds.
	actionWindow = 60
)

// ActionService runs the action.
type ActionService struct {
	service.Base[*modelcopytest.Action, *modelcopytest.Action, *modelcopytest.ActionRsp]
}

// Create answers within the limits.
func (s *ActionService) Create(ctx *gst.ServiceContext, req *modelcopytest.Action) (rsp *modelcopytest.ActionRsp, err error) {
	// The limits are checked first.
	if actionLimit*actionWindow == 0 {
		return nil, nil
	}
	return &modelcopytest.ActionRsp{}, nil
}
`)
	shell := []byte(`package copytest

import (
	"tmpapp/model/copytest"

	"github.com/hydroan/gst"
	"github.com/hydroan/gst/service"
)

type Creator struct {
	service.Base[*copytest.CopyTest, *copytest.CopyTest, *copytest.ActionRsp]
}

func (c *Creator) Create(ctx *gst.ServiceContext, req *copytest.CopyTest) (rsp *copytest.ActionRsp, err error) {
	log := c.WithContext(ctx, ctx.Phase())
	log.Info("copytest: create")
	return rsp, nil
}
`)
	want := `package copytest

import (
	"tmpapp/model/copytest"

	"github.com/hydroan/gst"
	"github.com/hydroan/gst/service"
)

// The limits the action holds to.
const (
	actionLimit = 3
	// actionWindow is in seconds.
	actionWindow = 60
)

// Creator runs the action.
type Creator struct {
	service.Base[*copytest.CopyTest, *copytest.CopyTest, *copytest.ActionRsp]
}

// Create answers within the limits.
func (c *Creator) Create(ctx *gst.ServiceContext, req *copytest.CopyTest) (rsp *copytest.ActionRsp, err error) {
	// The limits are checked first.
	if actionLimit*actionWindow == 0 {
		return nil, nil
	}
	return &copytest.ActionRsp{}, nil
}
`

	got, err := mergeModuleServiceSource(moduleServiceMergeInput{
		ProjectModulePath: "tmpapp",
		SourcePath:        "action.go",
		Source:            source,
		TargetPath:        "service/copytest/action.go",
		Shell:             shell,
		Rewrite: moduleCopyRewriteConfig{
			ModuleName:        "copytest",
			ProjectModulePath: "tmpapp",
			ModelDir:          "model",
			ServiceDir:        "service",
			TargetPackage:     "copytest",
		},
	})
	if err != nil {
		t.Fatalf("mergeModuleServiceSource() error = %v", err)
	}
	if string(got) != want {
		t.Fatalf("merged file:\n%s\nwant:\n%s", got, want)
	}
}

// TestMergeModuleServiceSourceKeepsCommentsAfterLongerShellText pins where
// the comments of the source stay when what the shell lends runs longer than
// what it replaces: two imports the source lacks, a struct type and an action
// signature of longer names. Each comment right after one of them stays where
// the source has it, ahead of the next declaration or in the body (see
// placeAt).
func TestMergeModuleServiceSourceKeepsCommentsAfterLongerShellText(t *testing.T) {
	source := []byte(`package servicecopytest

import (
	m "github.com/hydroan/gst/internal/modulemodel/copytest"
	"github.com/hydroan/gst/service"
)

// limit sits right after the imports.
const limit = 1

type S struct {
	service.Base[*m.A, *m.A, *m.A]
}

// Create sits right after the struct.
func (s *S) Create(x *gst.ServiceContext, r *m.A) (o *m.A, e error) {
	// The body keeps its comment.
	_ = limit
	return o, e
}
`)
	shell := []byte(`package copytest

import (
	"tmpapp/model/copytest"

	"github.com/hydroan/gst"
	"github.com/hydroan/gst/database"
	"github.com/hydroan/gst/service"
)

type Creator struct {
	service.Base[*copytest.SampleRecordWithALongName, *copytest.SampleRecordWithALongName, *copytest.SampleRecordWithALongName]
}

func (c *Creator) Create(ctx *gst.ServiceContext, req *copytest.SampleRecordWithALongName) (rsp *copytest.SampleRecordWithALongName, err error) {
	log := c.WithContext(ctx, ctx.Phase())
	log.Info("copytest: create")
	return rsp, nil
}

func (c *Creator) Delete(ctx *gst.ServiceContext, req *copytest.SampleRecordWithALongName) (rsp *copytest.SampleRecordWithALongName, err error) {
	_, err = database.Database[*copytest.SampleRecordWithALongName](ctx).Count()
	return rsp, err
}
`)
	want := `package copytest

import (
	"tmpapp/model/copytest"

	"github.com/hydroan/gst"
	"github.com/hydroan/gst/database"
	"github.com/hydroan/gst/service"
)

// limit sits right after the imports.
const limit = 1

type Creator struct {
	service.Base[*copytest.SampleRecordWithALongName, *copytest.SampleRecordWithALongName, *copytest.SampleRecordWithALongName]
}

// Create sits right after the struct.
func (c *Creator) Create(ctx *gst.ServiceContext, req *copytest.SampleRecordWithALongName) (rsp *copytest.SampleRecordWithALongName, err error) {
	// The body keeps its comment.
	_ = limit
	return rsp, err
}

func (c *Creator) Delete(ctx *gst.ServiceContext, req *copytest.SampleRecordWithALongName) (rsp *copytest.SampleRecordWithALongName, err error) {
	_, err = database.Database[*copytest.SampleRecordWithALongName](ctx).Count()
	return rsp, err
}
`

	got, err := mergeModuleServiceSource(moduleServiceMergeInput{
		ProjectModulePath: "tmpapp",
		SourcePath:        "sample.go",
		Source:            source,
		TargetPath:        "service/copytest/sample.go",
		Shell:             shell,
		Rewrite: moduleCopyRewriteConfig{
			ModuleName:        "copytest",
			ProjectModulePath: "tmpapp",
			ModelDir:          "model",
			ServiceDir:        "service",
			TargetPackage:     "copytest",
		},
	})
	if err != nil {
		t.Fatalf("mergeModuleServiceSource() error = %v", err)
	}
	if string(got) != want {
		t.Fatalf("merged file:\n%s\nwant:\n%s", got, want)
	}
}

// TestMergeModuleServiceSourceDropsImportOnlyUsedByReplacedStruct covers the
// import that the target service shell strands. The shell owns the service
// struct, so a source import used only by the replaced struct declaration has
// no reference left in the merged file and must not reach the copied project.
func TestMergeModuleServiceSourceDropsImportOnlyUsedByReplacedStruct(t *testing.T) {
	source := []byte(`package servicecopytest

import (
	"github.com/hydroan/gst"
	modelcopytest "github.com/hydroan/gst/internal/modulemodel/copytest"
	"github.com/hydroan/gst/model"
	"github.com/hydroan/gst/service"
)

// ActionService runs the source action flow.
type ActionService struct {
	service.Base[*model.Empty, *modelcopytest.ActionReq, *modelcopytest.ActionRsp]
}

// Create copies the source business logic.
func (s *ActionService) Create(ctx *gst.ServiceContext, req *modelcopytest.ActionReq) (rsp *modelcopytest.ActionRsp, err error) {
	return &modelcopytest.ActionRsp{}, nil
}
`)
	shell := []byte(`package copytest

import (
	"tmpapp/model/copytest"

	"github.com/hydroan/gst"
	"github.com/hydroan/gst/service"
)

type Creator struct {
	service.Base[*copytest.Action, *copytest.ActionReq, *copytest.ActionRsp]
}

func (c *Creator) Create(ctx *gst.ServiceContext, req *copytest.ActionReq) (rsp *copytest.ActionRsp, err error) {
	return rsp, nil
}
`)

	got, err := mergeModuleServiceSource(moduleServiceMergeInput{
		ProjectModulePath: "tmpapp",
		SourcePath:        "action.go",
		Source:            source,
		TargetPath:        "service/copytest/action.go",
		Shell:             shell,
		Rewrite: moduleCopyRewriteConfig{
			ModuleName:        "copytest",
			ProjectModulePath: "tmpapp",
			ModelDir:          "model",
			ServiceDir:        "service",
			TargetPackage:     "copytest",
		},
	})
	if err != nil {
		t.Fatalf("mergeModuleServiceSource() error = %v", err)
	}

	code := string(got)
	if strings.Contains(code, `"github.com/hydroan/gst/model"`) {
		t.Fatalf("import stranded by the replaced service struct was kept:\n%s", code)
	}
	if !strings.Contains(code, "service.Base[*copytest.Action, *copytest.ActionReq, *copytest.ActionRsp]") {
		t.Fatalf("target service struct was not preserved:\n%s", code)
	}
}

func TestMergeModuleServiceSourceAllowsHookOnlySource(t *testing.T) {
	source := []byte(`package servicecopytest

import (
	"github.com/hydroan/gst"
	modelcopytest "github.com/hydroan/gst/internal/modulemodel/copytest"
	"github.com/hydroan/gst/service"
)

// ListingService filters items after the built-in list flow.
type ListingService struct {
	service.Base[*modelcopytest.CopyTest, *modelcopytest.CopyTest, *modelcopytest.CopyTest]
}

// ListAfter copies hook-only service logic.
func (l *ListingService) ListAfter(ctx *gst.ServiceContext, data *[]*modelcopytest.CopyTest) error {
	// Keep hook-only body comments.
	return l.filterByOwner(ctx, data)
}

// filterByOwner copies hook helper methods.
func (l *ListingService) filterByOwner(ctx *gst.ServiceContext, data *[]*modelcopytest.CopyTest) error {
	return nil
}
`)
	shell := []byte(`package copytest

import (
	"tmpapp/model/copytest"

	"github.com/hydroan/gst"
	"github.com/hydroan/gst/service"
)

type Lister struct {
	service.Base[*copytest.CopyTest, *copytest.CopyTest, *copytest.CopyTest]
}

func (l *Lister) List(ctx *gst.ServiceContext, req *copytest.CopyTest) (rsp *copytest.CopyTest, err error) {
	log := l.WithContext(ctx, ctx.Phase())
	log.Info("copytest: list")
	return rsp, nil
}
`)

	got, err := mergeModuleServiceSource(moduleServiceMergeInput{
		ProjectModulePath: "tmpapp",
		SourcePath:        "list.go",
		Source:            source,
		TargetPath:        "service/copytest/list.go",
		Shell:             shell,
		Rewrite: moduleCopyRewriteConfig{
			ModuleName:        "copytest",
			ProjectModulePath: "tmpapp",
			ModelDir:          "model",
			ServiceDir:        "service",
			TargetPackage:     "copytest",
		},
	})
	if err != nil {
		t.Fatalf("mergeModuleServiceSource() error = %v", err)
	}
	code := string(got)

	if !strings.Contains(code, "func (l *Lister) List(ctx *gst.ServiceContext, req *copytest.CopyTest) (rsp *copytest.CopyTest, err error)") {
		t.Fatalf("target list method was not preserved:\n%s", code)
	}
	if !strings.Contains(code, "// ListAfter copies hook-only service logic.\nfunc (l *Lister) ListAfter") {
		t.Fatalf("hook-only method was not copied:\n%s", code)
	}
	if !strings.Contains(code, "// Keep hook-only body comments.") {
		t.Fatalf("hook-only body comment was not copied:\n%s", code)
	}
	if !strings.Contains(code, "// filterByOwner copies hook helper methods.\nfunc (l *Lister) filterByOwner") {
		t.Fatalf("hook helper method was not copied:\n%s", code)
	}
	if strings.Contains(code, "modelcopytest") || strings.Contains(code, "ListingService") {
		t.Fatalf("source package artifacts leaked into target:\n%s", code)
	}
}

func TestMergeModuleServiceSourceRetargetsMethodBodyParameterNames(t *testing.T) {
	source := []byte(`package servicecopytest

import (
	"github.com/hydroan/gst"
	modelcopytest "github.com/hydroan/gst/internal/modulemodel/copytest"
	"github.com/hydroan/gst/service"
)

type BindingService struct {
	service.Base[*modelcopytest.Binding, *modelcopytest.Binding, *modelcopytest.Binding]
}

func (s *BindingService) ListAfter(ctx *gst.ServiceContext, data *[]*modelcopytest.Binding) error {
	for _, binding := range *data {
		_ = binding
	}
	return nil
}
`)
	shell := []byte(`package copytest

import (
	"tmpapp/model/copytest"

	"github.com/hydroan/gst"
	"github.com/hydroan/gst/service"
)

type Binding struct {
	service.Base[*copytest.Binding, *copytest.Binding, *copytest.Binding]
}

func (b *Binding) ListAfter(ctx *gst.ServiceContext, bindings *[]*copytest.Binding) error {
	return nil
}
`)

	got, err := mergeModuleServiceSource(moduleServiceMergeInput{
		ProjectModulePath: "tmpapp",
		SourcePath:        "binding.go",
		Source:            source,
		TargetPath:        "service/copytest/binding.go",
		Shell:             shell,
		Rewrite: moduleCopyRewriteConfig{
			ModuleName:        "copytest",
			ProjectModulePath: "tmpapp",
			ModelDir:          "model",
			ServiceDir:        "service",
			TargetPackage:     "copytest",
		},
	})
	if err != nil {
		t.Fatalf("mergeModuleServiceSource() error = %v", err)
	}
	code := string(got)
	if !strings.Contains(code, "func (b *Binding) ListAfter(ctx *gst.ServiceContext, bindings *[]*copytest.Binding) error") {
		t.Fatalf("target method signature was not preserved:\n%s", code)
	}
	if !strings.Contains(code, "for _, binding := range *bindings") {
		t.Fatalf("source body parameter reference was not retargeted:\n%s", code)
	}
	if strings.Contains(code, "*data") {
		t.Fatalf("source parameter name leaked into target body:\n%s", code)
	}
}

// TestMergeModuleServiceSourceKeepsAFieldNamedLikeTheReceiver pins the graft
// of a source body onto the shell's receiver name: the receiver's uses take
// the shell's name, a field that shares the source receiver's name does not.
func TestMergeModuleServiceSourceKeepsAFieldNamedLikeTheReceiver(t *testing.T) {
	source := []byte(`package servicecopytest

import (
	"github.com/hydroan/gst"
	modelcopytest "github.com/hydroan/gst/internal/modulemodel/copytest"
	"github.com/hydroan/gst/service"
)

type BindingService struct {
	service.Base[*modelcopytest.Binding, *modelcopytest.Binding, *modelcopytest.Binding]
}

func (s *BindingService) ListAfter(ctx *gst.ServiceContext, data *[]*modelcopytest.Binding) error {
	return s.check(ctx.s)
}
`)
	shell := []byte(`package copytest

import (
	"tmpapp/model/copytest"

	"github.com/hydroan/gst"
	"github.com/hydroan/gst/service"
)

type Binding struct {
	service.Base[*copytest.Binding, *copytest.Binding, *copytest.Binding]
}

func (b *Binding) ListAfter(ctx *gst.ServiceContext, bindings *[]*copytest.Binding) error {
	return nil
}
`)

	got, err := mergeModuleServiceSource(moduleServiceMergeInput{
		ProjectModulePath: "tmpapp",
		SourcePath:        "binding.go",
		Source:            source,
		TargetPath:        "service/copytest/binding.go",
		Shell:             shell,
		Rewrite: moduleCopyRewriteConfig{
			ModuleName:        "copytest",
			ProjectModulePath: "tmpapp",
			ModelDir:          "model",
			ServiceDir:        "service",
			TargetPackage:     "copytest",
		},
	})
	if err != nil {
		t.Fatalf("mergeModuleServiceSource() error = %v", err)
	}
	if !strings.Contains(string(got), "return b.check(ctx.s)") {
		t.Fatalf("the receiver must take the shell's name and the field keep its own:\n%s", got)
	}
}

// TestMergeModuleServiceSourceRefusesAReceiverNameTheBodyUses pins the
// refusal: a source body already using the shell's receiver name for a local
// cannot be grafted without changing what one of the two names refers to, so
// the copy fails instead of writing it.
func TestMergeModuleServiceSourceRefusesAReceiverNameTheBodyUses(t *testing.T) {
	source := []byte(`package servicecopytest

import (
	"github.com/hydroan/gst"
	modelcopytest "github.com/hydroan/gst/internal/modulemodel/copytest"
	"github.com/hydroan/gst/service"
)

type BindingService struct {
	service.Base[*modelcopytest.Binding, *modelcopytest.Binding, *modelcopytest.Binding]
}

func (s *BindingService) ListAfter(ctx *gst.ServiceContext, data *[]*modelcopytest.Binding) error {
	for _, b := range *data {
		s.note(b)
	}
	return nil
}
`)
	shell := []byte(`package copytest

import (
	"tmpapp/model/copytest"

	"github.com/hydroan/gst"
	"github.com/hydroan/gst/service"
)

type Binding struct {
	service.Base[*copytest.Binding, *copytest.Binding, *copytest.Binding]
}

func (b *Binding) ListAfter(ctx *gst.ServiceContext, bindings *[]*copytest.Binding) error {
	return nil
}
`)

	_, err := mergeModuleServiceSource(moduleServiceMergeInput{
		ProjectModulePath: "tmpapp",
		SourcePath:        "binding.go",
		Source:            source,
		TargetPath:        "service/copytest/binding.go",
		Shell:             shell,
		Rewrite: moduleCopyRewriteConfig{
			ModuleName:        "copytest",
			ProjectModulePath: "tmpapp",
			ModelDir:          "model",
			ServiceDir:        "service",
			TargetPackage:     "copytest",
		},
	})
	if err == nil || !strings.Contains(err.Error(), "ListAfter") || !strings.Contains(err.Error(), `"b"`) && !strings.Contains(err.Error(), " b ") {
		t.Fatalf("mergeModuleServiceSource() error = %v, want the refused rename of ListAfter naming b", err)
	}
}

func TestMergeModuleServiceSourceRejectsDuplicateMethodNames(t *testing.T) {
	source := []byte(`package servicecopytest

import (
	"github.com/hydroan/gst"
	modelcopytest "github.com/hydroan/gst/internal/modulemodel/copytest"
	"github.com/hydroan/gst/service"
)

type FirstService struct {
	service.Base[*modelcopytest.CopyTest, *modelcopytest.CopyTest, *modelcopytest.CopyTest]
}

type SecondService struct {
	service.Base[*modelcopytest.CopyTest, *modelcopytest.CopyTest, *modelcopytest.CopyTest]
}

func (f *FirstService) CreateBefore(ctx *gst.ServiceContext, req *modelcopytest.CopyTest) error {
	return nil
}

func (s *SecondService) CreateBefore(ctx *gst.ServiceContext, req *modelcopytest.CopyTest) error {
	return nil
}
`)
	shell := []byte(`package copytest

import (
	"tmpapp/model/copytest"

	"github.com/hydroan/gst"
	"github.com/hydroan/gst/service"
)

type Creator struct {
	service.Base[*copytest.CopyTest, *copytest.CopyTest, *copytest.CopyTest]
}

func (c *Creator) Create(ctx *gst.ServiceContext, req *copytest.CopyTest) (rsp *copytest.CopyTest, err error) {
	return rsp, nil
}
`)

	_, err := mergeModuleServiceSource(moduleServiceMergeInput{
		ProjectModulePath: "tmpapp",
		SourcePath:        "create.go",
		Source:            source,
		TargetPath:        "service/copytest/create.go",
		Shell:             shell,
		Rewrite: moduleCopyRewriteConfig{
			ModuleName:        "copytest",
			ProjectModulePath: "tmpapp",
			ModelDir:          "model",
			ServiceDir:        "service",
			TargetPackage:     "copytest",
		},
	})
	if err == nil {
		t.Fatal("mergeModuleServiceSource() succeeded, want an error for a method declared on two source service structs")
	}
	if !strings.Contains(err.Error(), "CreateBefore") {
		t.Fatalf("mergeModuleServiceSource() error = %v, want the conflicting method name", err)
	}
}

func TestMergeModuleServiceSourceKeepsNonServiceReceiverDoc(t *testing.T) {
	source := []byte(`package servicecopytest

import (
	"github.com/hydroan/gst"
	modelcopytest "github.com/hydroan/gst/internal/modulemodel/copytest"
	"github.com/hydroan/gst/service"
)

type ActionService struct {
	service.Base[*modelcopytest.CopyTest, *modelcopytest.CopyTest, *modelcopytest.CopyTest]
}

func (s *ActionService) CreateAfter(ctx *gst.ServiceContext, req *modelcopytest.CopyTest) error {
	return nil
}

type recordState struct{}

// describe copies the doc of a method on a non-service receiver.
func (r *recordState) describe() string {
	return "described"
}
`)
	shell := []byte(`package copytest

import (
	"tmpapp/model/copytest"

	"github.com/hydroan/gst"
	"github.com/hydroan/gst/service"
)

type Creator struct {
	service.Base[*copytest.CopyTest, *copytest.CopyTest, *copytest.CopyTest]
}

func (c *Creator) Create(ctx *gst.ServiceContext, req *copytest.CopyTest) (rsp *copytest.CopyTest, err error) {
	return rsp, nil
}
`)

	got, err := mergeModuleServiceSource(moduleServiceMergeInput{
		ProjectModulePath: "tmpapp",
		SourcePath:        "create.go",
		Source:            source,
		TargetPath:        "service/copytest/create.go",
		Shell:             shell,
		Rewrite: moduleCopyRewriteConfig{
			ModuleName:        "copytest",
			ProjectModulePath: "tmpapp",
			ModelDir:          "model",
			ServiceDir:        "service",
			TargetPackage:     "copytest",
		},
	})
	if err != nil {
		t.Fatalf("mergeModuleServiceSource() error = %v", err)
	}
	code := string(got)

	if !strings.Contains(code, "func (r *recordState) describe() string") {
		t.Fatalf("non-service receiver method was not copied:\n%s", code)
	}
	if !strings.Contains(code, "// describe copies the doc of a method on a non-service receiver.\nfunc (r *recordState) describe() string") {
		t.Fatalf("non-service receiver method doc was dropped:\n%s", code)
	}
}

// TestDropUnusedMergedServiceImportsRemovesStrandedQualifier pins the narrow
// rule: an import is dropped only when the source proved its local name is the
// real package name and the merged file no longer qualifies anything with it.
func TestDropUnusedMergedServiceImportsRemovesStrandedQualifier(t *testing.T) {
	source := parseModuleCopyTestFile(t, `package servicecopytest

import "github.com/hydroan/gst/model"

type ActionService struct {
	service.Base[*model.Empty, *model.Empty, *model.Empty]
}
`)
	merged := parseModuleCopyTestFile(t, `package copytest

import (
	"github.com/hydroan/gst"
	"github.com/hydroan/gst/model"
)

func (c *Creator) Create(ctx *gst.ServiceContext) error {
	return nil
}
`)

	dropUnusedMergedServiceImports(merged, moduleCopyPackageQualifiers(source))

	if importPaths := moduleCopyTestImportPaths(merged); strings.Join(importPaths, ",") != "github.com/hydroan/gst" {
		t.Fatalf("dropUnusedMergedServiceImports() imports = %v, want only types", importPaths)
	}
}

// TestDropUnusedMergedServiceImportsKeepsImportWhosePathBaseIsNotPackageName
// guards the drop rule against paths whose last segment is not the package
// name, such as github.com/skip2/go-qrcode declaring package qrcode. The
// source never qualifies anything with "go-qrcode", so the merged file must
// keep the import instead of guessing it is unused.
func TestDropUnusedMergedServiceImportsKeepsImportWhosePathBaseIsNotPackageName(t *testing.T) {
	source := parseModuleCopyTestFile(t, `package servicecopytest

import "github.com/skip2/go-qrcode"

func encode() ([]byte, error) {
	return qrcode.Encode("payload", qrcode.Medium, 256)
}
`)
	merged := parseModuleCopyTestFile(t, `package copytest

import "github.com/skip2/go-qrcode"

func encode() ([]byte, error) {
	return qrcode.Encode("payload", qrcode.Medium, 256)
}
`)

	dropUnusedMergedServiceImports(merged, moduleCopyPackageQualifiers(source))

	if importPaths := moduleCopyTestImportPaths(merged); strings.Join(importPaths, ",") != "github.com/skip2/go-qrcode" {
		t.Fatalf("dropUnusedMergedServiceImports() imports = %v, want the qrcode import kept", importPaths)
	}
}

// TestRequireUsedModuleCopyImportsRejectsUnusedFrameworkImport is the guard
// that keeps a future rewrite from shipping a service file that cannot compile.
func TestRequireUsedModuleCopyImportsRejectsUnusedFrameworkImport(t *testing.T) {
	config := moduleCopyRewriteConfig{ProjectModulePath: "tmpapp"}

	t.Run("unused framework import", func(t *testing.T) {
		file := parseModuleCopyTestFile(t, `package copytest

import (
	"github.com/hydroan/gst"
	"github.com/hydroan/gst/model"
)

func (c *Creator) Create(ctx *gst.ServiceContext) error {
	return nil
}
`)

		err := requireUsedModuleCopyImports(file, "service/copytest/action.go", config)
		if err == nil {
			t.Fatal("requireUsedModuleCopyImports() error = nil, want an unused import error")
		}
		if !strings.Contains(err.Error(), "github.com/hydroan/gst/model") {
			t.Fatalf("requireUsedModuleCopyImports() error = %v, want it to name the unused import", err)
		}
	})

	t.Run("unused project import", func(t *testing.T) {
		file := parseModuleCopyTestFile(t, `package copytest

import (
	"tmpapp/model/copytest"
	"github.com/hydroan/gst"
)

func (c *Creator) Create(ctx *gst.ServiceContext) error {
	return nil
}
`)

		err := requireUsedModuleCopyImports(file, "service/copytest/action.go", config)
		if err == nil {
			t.Fatal("requireUsedModuleCopyImports() error = nil, want an unused import error")
		}
	})

	t.Run("third party import is not checked", func(t *testing.T) {
		file := parseModuleCopyTestFile(t, `package copytest

import (
	"github.com/skip2/go-qrcode"
	"github.com/hydroan/gst"
)

func (c *Creator) Create(ctx *gst.ServiceContext) error {
	return qrcode.Check()
}
`)

		if err := requireUsedModuleCopyImports(file, "service/copytest/action.go", config); err != nil {
			t.Fatalf("requireUsedModuleCopyImports() error = %v, want third party imports to be skipped", err)
		}
	})

	t.Run("used imports pass", func(t *testing.T) {
		file := parseModuleCopyTestFile(t, `package copytest

import (
	"tmpapp/model/copytest"

	"github.com/hydroan/gst"
)

func (c *Creator) Create(ctx *gst.ServiceContext) (*copytest.ActionRsp, error) {
	return nil, nil
}
`)

		if err := requireUsedModuleCopyImports(file, "service/copytest/action.go", config); err != nil {
			t.Fatalf("requireUsedModuleCopyImports() error = %v, want no error", err)
		}
	})
}

func parseModuleCopyTestFile(t *testing.T, src string) *ast.File {
	t.Helper()

	file, err := parser.ParseFile(token.NewFileSet(), "test.go", src, parser.ParseComments)
	if err != nil {
		t.Fatalf("parser.ParseFile() error = %v", err)
	}
	return file
}

func moduleCopyTestImportPaths(file *ast.File) []string {
	paths := make([]string, 0, len(file.Imports))
	for _, imp := range file.Imports {
		paths = append(paths, strings.Trim(imp.Path.Value, `"`))
	}
	return paths
}

// TestGenerateTargetServiceShellCarriesNoHookPlaceholders pins the shell the
// merge grafts the module's source onto: the struct and the action method,
// and no hook placeholders. The hooks are the source's to define; a
// placeholder the source does not define would stay in the copy as a hook
// that runs on every request.
func TestGenerateTargetServiceShellCarriesNoHookPlaceholders(t *testing.T) {
	modelInfo := &modelsource.Model{
		ModulePath:   "tmpapp",
		ModelPkgName: "copytest",
		ModelName:    "CopyTest",
		ModelVarName: "c",
		ModelFileDir: filepath.Join("model", "copytest"),
		Design:       &dsl.Design{},
	}
	action := &dsl.Action{Service: true, Payload: "*CopyTest", Result: "*CopyTest", Phase: apiaction.Create}

	shell, err := generateTargetServiceShell([]moduleCopyAction{{
		Action:     action,
		TargetPath: filepath.Join("service", "copytest", "create.go"),
		ModelInfo:  modelInfo,
	}}, "tmpapp")
	if err != nil {
		t.Fatalf("generateTargetServiceShell() error = %v", err)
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
}

// TestFindServiceStructNameRecognizesTheFrameworkServiceBase finds the
// service struct the way the framework recognizes its service base: under an
// aliased import of the framework's service package, and never for another
// package named service or a base without its three type arguments.
func TestFindServiceStructNameRecognizesTheFrameworkServiceBase(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "aliased import",
			src: `package sample

import svc "github.com/hydroan/gst/service"

type Creator struct {
	svc.Base[*model.Record, *model.Record, *model.Record]
}`,
			want: "Creator",
		},
		{
			name: "another package named service",
			src: `package sample

import "example.com/app/service"

type Creator struct {
	service.Base[*model.Record, *model.Record, *model.Record]
}`,
		},
		{
			name: "one type argument",
			src: `package sample

import "github.com/hydroan/gst/service"

type Creator struct {
	service.Base[*model.Record]
}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file, err := parser.ParseFile(token.NewFileSet(), "sample.go", tt.src, 0)
			if err != nil {
				t.Fatal(err)
			}
			if got := findServiceStructName(file); got != tt.want {
				t.Errorf("findServiceStructName() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestRetargetDocRenamesTheNameTheDocOpensWith pins the word boundary of the
// rename: the source name is replaced where it is the whole first word, and a
// doc opening with a longer name or with anything else keeps its text.
func TestRetargetDocRenamesTheNameTheDocOpensWith(t *testing.T) {
	tests := []struct {
		name string
		text string
		want string
	}{
		{name: "followed by a word", text: "// ActionService runs the action.", want: "// Creator runs the action."},
		{name: "followed by a period", text: "// ActionService.", want: "// Creator."},
		{name: "the whole line", text: "// ActionService", want: "// Creator"},
		{name: "possessive", text: "// ActionService's hooks run first.", want: "// Creator's hooks run first."},
		{name: "longer name", text: "// ActionServices run the actions.", want: "// ActionServices run the actions."},
		{name: "name with underscore", text: "// ActionService_v2 runs the action.", want: "// ActionService_v2 runs the action."},
		{name: "another opening", text: "// Runs the action.", want: "// Runs the action."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			doc := &ast.CommentGroup{List: []*ast.Comment{{Text: tt.text}}}
			retargetDoc(doc, "ActionService", "Creator")
			if got := doc.List[0].Text; got != tt.want {
				t.Errorf("retargetDoc() = %q, want %q", got, tt.want)
			}
		})
	}

	// A declaration without a doc has nothing to retarget.
	retargetDoc(nil, "ActionService", "Creator")
}
