package main

import (
	"os"
	"path/filepath"
	"testing"
)

// A rollback restart proves the service process as the image its
// registration names: the console image from 0.9.1, the windowless image a
// 0.9.0 template named.
func TestRollbackRestartProvesTheImageTheServiceNames(t *testing.T) {
	tools := filepath.Join(t.TempDir(), "tools")
	if err := os.MkdirAll(tools, 0o700); err != nil {
		t.Fatal(err)
	}
	held := &heldUpgradeRuntime{}
	for _, program := range []struct {
		name string
		into *heldUpgradeProgram
	}{{upgradeConsoleProgram, &held.console}, {windowlessName, &held.supervisor}} {
		file, err := os.Create(filepath.Join(tools, program.name))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { file.Close() })
		program.into.file = file
	}
	for _, c := range []struct{ shape, image string }{
		{"0.9.1 template", upgradeConsoleProgram},
		{"0.9.0 template", windowlessName},
	} {
		command := hostServiceCommand(filepath.Join(tools, c.image))
		image := registeredSupervisorImage(tools, command)
		if image != c.image {
			t.Fatalf("%s: registered image = %q, want %q", c.shape, image, c.image)
		}
		service := heldUpgradeService{programs: held, command: command, image: image}
		if got := filepath.Base(service.serviceProgram().file.Name()); got != c.image {
			t.Fatalf("%s: the service process is proved as %s, want %s", c.shape, got, c.image)
		}
	}
	if image := registeredSupervisorImage(tools, hostServiceCommand(filepath.Join(tools, "other.exe"))); image != "" {
		t.Fatalf("a registration naming another program matched %q", image)
	}
}
