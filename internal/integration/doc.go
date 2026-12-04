// Package integration holds the framework's tests that import packages a
// project does not otherwise need, one package of tests per area: modulecopy
// runs gg module copy over the framework's real module sources, metrics pins
// the catalog of every metric the framework registers. go mod tidy keeps in a
// project's go.sum the modules the tests of each package the project builds
// import; no package imports these, so what their tests import stays out of
// every project's go.sum.
package integration
