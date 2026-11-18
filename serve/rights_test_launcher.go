//go:build oa_test_launcher

package main

import (
	"os"
	"path/filepath"

	credservice "github.com/openabstractions/abstraction-credentials/go/service"
	identity "github.com/openabstractions/abstraction-identity"
)

// A runtime built with -tags oa_test_launcher is a conformance fixture: its
// own program writes rules directly, as engine check's launcher does, so an
// unattended test grants without the person's popup. Release builds never
// carry this tag.
func init() {
	self, err := os.Executable()
	if err != nil {
		return
	}
	self = identity.CanonicalProgramPath(filepath.Clean(self))
	testOperatorDirect = func(peer *identity.Peer) bool {
		subject, err := credservice.SubjectFromPeer(peer)
		return err == nil && identity.SameSubjectProgram(subject.Program, self)
	}
}
