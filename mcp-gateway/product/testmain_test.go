package product

import (
	"os"
	"testing"

	"github.com/openabstractions/abstraction-identity/testisolation/personfolders"
)

// TestMain runs this package's tests with the person's per-user folders
// inside a temporary folder (personfolders.Main) and reads engine package
// titles from no installed folder.
func TestMain(m *testing.M) {
	ReadNoInstalledPackages()
	os.Exit(personfolders.Main(m))
}
