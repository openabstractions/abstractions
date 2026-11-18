package plugtest

import (
	"fmt"
	"path/filepath"
	"testing"
)

// startsRecorder is a testing.TB that keeps the errors it is given.
type startsRecorder struct {
	testing.TB
	errors []string
}

func (r *startsRecorder) Helper() {}

func (r *startsRecorder) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

// TestStartsScanFindsEveryStartForm: the scan finds a start under an import
// name, a dot import, an os/exec.Cmd literal and the system calls, in the
// module's nested packages too; a lookup and an ExitError are no starts.
func TestStartsScanFindsEveryStartForm(t *testing.T) {
	for form, want := range map[string]int{"selector": 1, "dot": 1, "literal": 1, "syscall": 1, "windows": 1, "clean": 1} {
		r := &startsRecorder{TB: t}
		StartsOnlyThroughRunCommand(r, filepath.Join("testdata", "starts", form))
		if len(r.errors) != want {
			t.Errorf("%s: %d findings %q, want %d", form, len(r.errors), r.errors, want)
		}
	}
	r := &startsRecorder{TB: t}
	StartsOnlyThroughRunCommand(r, filepath.Join("testdata", "starts", "clean", "sub"))
	if len(r.errors) != 1 {
		t.Errorf("a nested package: %q", r.errors)
	}
}
