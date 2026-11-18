package plug

import (
	"os"
	"path/filepath"
	"testing"
)

// A program is running only when a process runs that exact file: a copy of
// the same name elsewhere, such as a test's stand-in, is not.
func TestProgramRunningMatchesTheFullPath(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if running, err := ProgramRunning(t.Context(), self); err != nil || !running {
		t.Fatalf("this test's own program: running %v, %v", running, err)
	}
	if running, err := ProgramRunning(t.Context(), filepath.Base(self)); err != nil || !running {
		t.Fatalf("this test's image name: running %v, %v", running, err)
	}
	other := filepath.Join(t.TempDir(), filepath.Base(self))
	if running, err := ProgramRunning(t.Context(), other); err != nil || running {
		t.Fatalf("a file of the same name elsewhere: running %v, %v", running, err)
	}
}
