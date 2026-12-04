package listing

import (
	"os"
	"testing"

	"example.com/module/dirs"
)

// TestListsWhatAnotherPackageGives lists the directories functions of
// another package of the module give back: one the test made and a path
// relative to the directory the test runs in, which the check leaves alone,
// and that package's own directory and one below it, which it reports.
func TestListsWhatAnotherPackageGives(t *testing.T) {
	_, _ = os.ReadDir(dirs.Temp(t))
	_, _ = os.ReadDir(dirs.Relative())
	_, _ = os.ReadDir(dirs.Own())
	_, _ = os.ReadDir(dirs.Below())
}
