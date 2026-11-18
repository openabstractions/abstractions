//go:build !windows

package oasetup

import identity "github.com/openabstractions/abstraction-identity"

// VerdictNotRead reports a verdict this system could not finish; none here.
func VerdictNotRead(identity.Code) bool { return false }
