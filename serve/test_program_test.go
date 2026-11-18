package main

import (
	"os"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
)

// testProgram is this test process's program in the spelling a registration
// records. os.Executable keeps the spelling the process was started with,
// which is an 8.3 one when the temporary folder is named that way.
func testProgram(t *testing.T) string {
	t.Helper()
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return identity.NormalizeSubjectProgram(program)
}
