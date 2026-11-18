package main

import (
	"path/filepath"

	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

// A routing label only: native Applications still binds image/enrollment/Keep.
func agentImageApplication(image agentImage, base string) string {
	return agentProgramApplication(image.Program(), base)
}

// agentProgramApplication is the enrollment name of the helper at program:
// its versioned name when that name belongs to base, otherwise base.
func agentProgramApplication(program, base string) string {
	name := nativecli.AgentApplicationName(filepath.Base(program))
	if nativecli.AgentApplicationBase(name) == base {
		return name
	}
	return base
}
