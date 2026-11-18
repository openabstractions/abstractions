package main

import (
	"path/filepath"
	"testing"
)

// The runtime's gate answers yes only for a program in OA's per-machine
// folder, writable by administrators only, on a developer machine.
func TestNewImageKeepsRulesGate(t *testing.T) {
	tools := filepath.Join(t.TempDir(), "OpenAbstractions", "tools")
	savedFolders, savedDev, savedAdmin := standingInstallFolders, developerMachine, adminOnlyProgram
	t.Cleanup(func() {
		standingInstallFolders, developerMachine, adminOnlyProgram = savedFolders, savedDev, savedAdmin
	})
	standingInstallFolders = func() []string { return []string{tools} }
	host := filepath.Join(tools, "modelhostd.exe")
	elsewhere := filepath.Join(t.TempDir(), "modelhostd.exe")
	for _, c := range []struct {
		developer, adminOnly bool
		program              string
		want                 bool
	}{
		{true, true, host, true},
		{false, true, host, false},
		{true, false, host, false},
		{true, true, elsewhere, false},
	} {
		developerMachine = func() bool { return c.developer }
		adminOnlyProgram = func(string) bool { return c.adminOnly }
		if got := newImageKeepsRules(c.program); got != c.want {
			t.Errorf("%+v: %v", c, got)
		}
	}
}
