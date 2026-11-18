package oasetup

import (
	identity "github.com/openabstractions/abstraction-identity"
)

// SamePrograms compares subject programs using the shared identity rules.
func SamePrograms(a, b string) bool {
	return identity.SameSubjectProgram(a, b)
}
