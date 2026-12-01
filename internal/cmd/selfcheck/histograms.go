package main

import (
	"fmt"
	"go/ast"
	"go/types"
	"slices"
	"strings"

	"github.com/hydroan/gst/internal/ggconst"
	"golang.org/x/tools/go/packages"
)

// The packages of client_golang that build a histogram: prometheus builds
// one, and promauto builds one and registers it, through its functions and
// through the methods of the Factory its With returns.
const (
	prometheusPath = "github.com/prometheus/client_golang/prometheus"
	promautoPath   = prometheusPath + "/promauto"
)

// histogramConstructors are the functions and the methods of client_golang
// that build a histogram, by package path and name: the Factory of promauto
// builds one through methods named like the functions.
var histogramConstructors = map[[2]string]bool{
	{prometheusPath, "NewHistogram"}:    true,
	{prometheusPath, "NewHistogramVec"}: true,
	{promautoPath, "NewHistogram"}:      true,
	{promautoPath, "NewHistogramVec"}:   true,
}

// histogramHome is the file under the root that may call them: the one
// declaring the constructor the framework builds its histograms by.
const histogramHome = "internal/metrics/histogram.go"

// checkHistograms reports the histograms of the framework built without a
// native histogram: every call to one of histogramConstructors from a file
// other than histogramHome. What makes a histogram native is three options a
// call of client_golang's constructors may leave out without a word, so the
// framework builds every histogram through the one constructor histogramHome
// declares, NewHistogramVec of internal/metrics, which sets them. Test files,
// which build histograms of their own to try the code on, are left alone.
func checkHistograms(root string, pkgs []*packages.Package) ([]violation, error) {
	var found []violation
	for _, p := range pkgs {
		if p.ForTest != "" {
			continue
		}
		for _, file := range p.Syntax {
			rel := relative(root, p.Fset.Position(file.Pos()).Filename)
			if strings.HasSuffix(rel, ggconst.SuffixTestFile) || rel == histogramHome {
				continue
			}
			ast.Inspect(file, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				fn, ok := p.TypesInfo.Uses[sel.Sel].(*types.Func)
				if !ok || fn.Pkg() == nil || !histogramConstructors[[2]string{fn.Pkg().Path(), fn.Name()}] {
					return true
				}
				found = append(found, violation{
					File: rel,
					Message: fmt.Sprintf("Call to %s.%s at %s:%d builds a histogram without a native one: build it with NewHistogramVec of internal/metrics (%s), the one constructor of the framework's histograms",
						fn.Pkg().Path(), fn.Name(), rel, p.Fset.Position(call.Pos()).Line, histogramHome),
				})
				return true
			})
		}
	}
	slices.SortFunc(found, func(a, b violation) int {
		return strings.Compare(a.Message, b.Message)
	})
	return found, nil
}
