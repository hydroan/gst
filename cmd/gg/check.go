package main

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/internal/clioutput"
	"github.com/hydroan/gst/internal/ggcheck"
	"github.com/hydroan/gst/internal/gghelper"
	"github.com/spf13/cobra"
)

var checkCmd = &cobra.Command{
	Use:   "check",
	Short: "Check the project against the framework's conventions",
	Long:  projectCheckHelp(),
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return checkRun()
	},
}

// projectChecks lists the checks gg check runs, in the order it runs them,
// prints their results and numbers them in its help. gg gen ts runs every
// one but Generated files; gg gen and gg module copy run subsets of it (see
// generationChecks and moduleCopyChecks).
var projectChecks = []ggcheck.Check{
	ggcheck.ArchitectureDependencies,
	ggcheck.ModelSingularNaming,
	ggcheck.ModelFileNameHyphens,
	ggcheck.JSONTagNaming,
	ggcheck.ActionTypeNaming,
	ggcheck.ActionTypeForm,
	ggcheck.ActionTypeUniqueness,
	ggcheck.ModelFileBoundaries,
	ggcheck.ServiceFileBoundaries,
	ggcheck.ModelPackageNaming,
	ggcheck.DirectoryRestrictions,
	ggcheck.DSLDesignRules,
	ggcheck.DatabaseChainTermination,
	ggcheck.TransactionClosureContext,
	ggcheck.DetachedContext,
	ggcheck.ErrorDiscipline,
	ggcheck.ServiceTestCoverage,
	ggcheck.ServiceTestOrganization,
	ggcheck.TestMainImports,
	ggcheck.LogFieldBoundedness,
	ggcheck.ModelTableNameDeclaration,
	ggcheck.GormTagIndexBan,
	ggcheck.ValidateTagBan,
	ggcheck.GormDatatypesBan,
	ggcheck.IndexDeclarations,
	ggcheck.FrameworkColumns,
	ggcheck.TenantUniqueIndexes,
	ggcheck.ColumnTypes,
	ggcheck.QueryNames,
	ggcheck.IDAccessors,
	ggcheck.VersionFieldDeclaration,
	ggcheck.ModuleAssembly,
	ggcheck.ColumnReferenceMinting,
	ggcheck.GRPCServiceContext,
	ggcheck.EventStreams,
	ggcheck.ProtobufDefinitions,
	ggcheck.GeneratedFiles,
}

// generationChecks are the project checks gg gen runs before generating:
// every one but nine. Protobuf definitions, TestMain imports and Generated
// files are work the run does itself: the definitions derived right before
// (see fillPBTags) once instead of twice, the imports synced once main.go is
// written (see syncTestMainImports), and the files the last of the three
// compares written by the run, which a project behind its models is running
// for. Index declarations, Framework columns, Tenant unique indexes, Column
// types, Query names and ID accessors ask the compiled models, while a
// project need not compile until the run has written its files: model code
// may read column references not generated yet, and the column file of a
// deleted model still names it. The six stay with gg check, and what they
// report is refused again before a table is created.
func generationChecks() []ggcheck.Check {
	return projectChecksWithout(ggcheck.ProtobufDefinitions.Name, ggcheck.TestMainImports.Name, ggcheck.GeneratedFiles.Name, ggcheck.IndexDeclarations.Name, ggcheck.FrameworkColumns.Name, ggcheck.TenantUniqueIndexes.Name, ggcheck.ColumnTypes.Name, ggcheck.QueryNames.Name, ggcheck.IDAccessors.Name)
}

// moduleCopyChecks are the project checks the gg gen run of gg module copy
// makes: the generation checks but Module assembly. The copy itself brings
// that violation about, the assembly a copied module declares needing the
// service code the copy writes only after this run, so the copy leaves the
// assembly to the project, printing what is pending once it is done (see
// printModuleCopyAssembly); gg gen and gg check enforce it from then on.
func moduleCopyChecks() []ggcheck.Check {
	return slices.DeleteFunc(generationChecks(), func(check ggcheck.Check) bool { return check.Name == ggcheck.ModuleAssembly.Name })
}

// projectChecksWithout returns projectChecks in their order but the checks
// named.
func projectChecksWithout(names ...string) []ggcheck.Check {
	checks := make([]ggcheck.Check, 0, len(projectChecks))
	for _, check := range projectChecks {
		if !slices.Contains(names, check.Name) {
			checks = append(checks, check)
		}
	}
	return checks
}

// projectCheckSkips closes the gg check help: what the checks leave out.
const projectCheckSkips = `Model and service subtrees owned by copyable framework modules are skipped by Service test coverage, Service test organization, Log field boundedness, Model table name declaration, Gorm tag index ban, Validate tag ban, Index declarations, Framework columns, Tenant unique indexes, Date columns, Query names, ID accessors, Version field declaration and Column reference minting, and their service subtrees by Detached context: copied module code is tested inside the framework repository.
Paths ignored by the project's Git ignore rules are skipped by every check, so runtime artifacts such as log directories never fail checks.`

// projectCheckHelp renders the gg check help from projectChecks: one numbered
// line per check, in the order gg check runs them and under the name its
// result prints, then projectCheckSkips. The help starts
//
//	Check the project against the framework's conventions:
//	1. Architecture dependencies: service code must not call other service code, dao code must not call service, router, controller or middleware code, and model code must not call service or dao code
//	2. Model singular naming: model directories and files must be singular
//	3. Model file name hyphens: model file names must not contain hyphens (use underscores instead)
func projectCheckHelp() string {
	var b strings.Builder
	b.WriteString("Check the project against the framework's conventions:\n")
	for i, pc := range projectChecks {
		fmt.Fprintf(&b, "%d. %s: %s\n", i+1, pc.Name, pc.Rule)
	}
	b.WriteString("\n")
	b.WriteString(projectCheckSkips)
	return b.String()
}

// checkRun runs every project check and ends on the outcome: how many
// checks the project passed and the time they took, or, as the error of the
// command, the violations they found (see runProjectChecks).
func checkRun() error {
	started := time.Now()
	// Each check reads the go.mod of the project on its own: outside a
	// project every one of them would report the same missing file.
	if _, err := gghelper.ModulePath("."); err != nil {
		return err
	}
	if err := runProjectChecks(projectChecks, true, nil); err != nil {
		return err
	}
	clioutput.Done("%s passed (%s)", counted(len(projectChecks), "check"), elapsedSince(started))
	return nil
}

// runProjectChecks runs the given project checks: projectChecks for gg check
// and gg gen ts, generationChecks for gg gen and moduleCopyChecks for the gg
// gen run of gg module copy.
//
// It prints the checks that found violations, each under its name with what
// it found a line each, and returns the outcome as an error, the last line
// of the command it fails:
//
//	✘ Column types (2)
//	  model/sample.go:9: ...
//	  model/sample.go:12: ...
//
//	12 violations in 3 of 35 checks
//
// A project every check passes returns nil; unless quiet, one line then
// counts the checks: "27 checks passed".
//
// Violations recorded in baseline are treated as pre-existing and are
// neither counted nor printed, so callers such as module copy fail only on
// violations introduced after the baseline snapshot. A nil baseline keeps
// the full check behavior.
func runProjectChecks(checks []ggcheck.Check, quiet bool, baseline map[string]struct{}) error {
	violations, failed := 0, 0
	for _, result := range filterProjectCheckResults(ggcheck.Run(checks), baseline) {
		if len(result.Violations) == 0 {
			continue
		}
		failed++
		violations += len(result.Violations)
		clioutput.Status(clioutput.StyleError, clioutput.SymbolError, "%s (%d)", result.Name, len(result.Violations))
		for _, violation := range result.Violations {
			clioutput.Detail("%s", violation)
		}
	}
	if failed > 0 {
		return errors.Newf("%s in %d of %s", counted(violations, "violation"), failed, counted(len(checks), "check"))
	}
	if !quiet {
		clioutput.Success("%s passed", counted(len(checks), "check"))
	}
	return nil
}

// collectProjectCheckBaseline snapshots the current project check violations.
// Module copy records this baseline before writing any file, so its embedded
// gg gen run fails only on violations introduced by the copied module instead
// of pre-existing project issues.
func collectProjectCheckBaseline() map[string]struct{} {
	baseline := make(map[string]struct{})
	for _, result := range ggcheck.Run(generationChecks()) {
		for _, violation := range result.Violations {
			baseline[violation] = struct{}{}
		}
	}
	return baseline
}

// filterProjectCheckResults drops violations recorded in baseline, keeping
// only violations introduced after the baseline snapshot.
func filterProjectCheckResults(results []ggcheck.Result, baseline map[string]struct{}) []ggcheck.Result {
	if len(baseline) == 0 {
		return results
	}
	filtered := make([]ggcheck.Result, 0, len(results))
	for _, result := range results {
		violations := make([]string, 0, len(result.Violations))
		for _, violation := range result.Violations {
			if _, preexisting := baseline[violation]; preexisting {
				continue
			}
			violations = append(violations, violation)
		}
		filtered = append(filtered, ggcheck.Result{Name: result.Name, Violations: violations})
	}
	return filtered
}
