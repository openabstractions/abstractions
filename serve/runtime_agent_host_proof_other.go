//go:build !windows

package main

import (
	"context"

	registrationwire "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
)

// proveAgentHost proves no moved host image here; the host asks for its
// right to answer at its first answering attempt.
func proveAgentHost(context.Context, string, *registrationwire.AgentHost) bool { return false }
