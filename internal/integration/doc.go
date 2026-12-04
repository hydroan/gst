// Package integration holds the framework's tests that import packages a
// project does not otherwise need, one package of tests per area: metrics pins
// the catalog of every metric the framework registers, modulecopy runs gg
// module copy over the framework's real module sources, provider checks every
// provider package with all of them linked, and testcontainer reaches the
// services the testcontainer setups start through their clients. go mod tidy
// keeps in a project's go.sum the modules the tests of each package the
// project builds import; no package imports these, so what their tests import
// stays out of every project's go.sum. selfcheck's testimports check holds the
// tests of the packages every project builds to that.
package integration
