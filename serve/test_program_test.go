package main

import (
	"os"
	"path/filepath"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
)

// testProgram is this test process's program in the spelling the runtime
// gives a caller subject. os.Executable keeps the spelling the process was
// started with, which is an 8.3 one when the temporary folder is named that
// way, as on the public Windows runner. Every serve test that names its own
// program as a caller, an operator, a setter or a rule's subject takes it
// here; scripts/test_program_check.py refuses a direct os.Executable call in
// serve's test files.
func testProgram(t testing.TB) string {
	t.Helper()
	program, err := testProgramPath()
	if err != nil {
		t.Fatal(err)
	}
	return program
}

// testProgramPath is testProgram for a child mode of the test binary, which
// has no test to fail.
func testProgramPath() (string, error) {
	program, err := os.Executable()
	if err != nil {
		return "", err
	}
	return identity.NormalizeSubjectProgram(program), nil
}

// testObservedProgram is this test process's program as the platform
// observes it: the cleaned spelling it was started with, 8.3 components
// kept, which is what a server reads for a caller's image and what an asks
// scope is derived from (asks.ApplicationOwnerProgramScope). A subject
// takes testProgram; a scope keyed by the observed image takes this.
func testObservedProgram(t testing.TB) string {
	t.Helper()
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Clean(program)
}
