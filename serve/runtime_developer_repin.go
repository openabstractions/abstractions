package main

import (
	"path/filepath"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/go/trustedpath"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
)

// The facts the re-pin gate reads; tests replace them.
var (
	developerMachine = identity.DeveloperMachine
	adminOnlyProgram = func(program string) bool {
		return trustedpath.CheckExecutable(program, trustedpath.MachineOwners()) == nil
	}
)

// newImageKeepsRules answers rights' NewImageKeepsRules, the one gate under
// which a new unsigned image keeps every rule of its path
// (RULING-2026-12-13-developer-machine-repin): the machine is a developer
// machine, the program lies in OA's per-machine install folder, and the
// program and every folder above it are writable by administrators only.
// Every other program, and every machine without the signal, keeps the
// strict pin.
func newImageKeepsRules(program string) bool {
	if !filepath.IsAbs(program) || !product.Protected(filepath.Dir(program), standingInstallFolders()) {
		return false
	}
	return developerMachine() && adminOnlyProgram(program)
}
