package main

import (
	"path/filepath"
	"testing"

	identity "github.com/openabstractions/abstraction-identity"
)

func TestSelfSubjectCanonicalizesTheWindowsInvocationPath(t *testing.T) {
	exe := testProgram(t)
	want := identity.CanonicalProgramPath(filepath.Clean(exe))
	if got := probeSelf().Program; got != want {
		t.Fatalf("self program = %q, want the canonical invocation path %q", got, want)
	}
}
