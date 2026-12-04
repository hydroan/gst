// Package dirs gives the tests of package listing directories from outside
// their package.
package dirs

import (
	"path/filepath"
	"runtime"
	"testing"
)

// Temp returns a directory the test made.
func Temp(tb testing.TB) string {
	return tb.TempDir()
}

// Relative returns a path relative to the directory the test runs in.
func Relative() string {
	return "testdata"
}

// Own returns the directory of this package, through the file runtime.Caller
// reports.
func Own() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Dir(file)
}

// Below returns a directory below this package's.
func Below() string {
	return filepath.Join(Own(), "testdata")
}
