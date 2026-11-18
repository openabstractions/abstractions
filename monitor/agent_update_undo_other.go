//go:build !windows

package main

import "github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"

// agentStagedCopiesSettled is false here: macOS and Linux still publish
// their staged copies.
func agentStagedCopiesSettled(applications.AgentUpdateResult) bool { return false }
