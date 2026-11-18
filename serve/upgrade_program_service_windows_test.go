package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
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
	held := &oasetup.HeldUpgradeRuntime{}
	for _, program := range []struct {
		name string
		into *oasetup.HeldUpgradeProgram
	}{{oasetup.UpgradeConsoleProgram, &held.Console}, {oasetup.WindowlessName, &held.Supervisor}} {
		file, err := os.Create(filepath.Join(tools, program.name))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { file.Close() })
		program.into.File = file
	}
	for _, c := range []struct{ shape, image string }{
		{"0.9.1 template", oasetup.UpgradeConsoleProgram},
		{"0.9.0 template", oasetup.WindowlessName},
	} {
		command := oasetup.HostServiceCommand(filepath.Join(tools, c.image))
		image := oasetup.RegisteredSupervisorImage(tools, command)
		if image != c.image {
			t.Fatalf("%s: registered image = %q, want %q", c.shape, image, c.image)
		}
		service := oasetup.HeldUpgradeService{Programs: held, Command: command, Image: image}
		if got := filepath.Base(service.ServiceProgram().File.Name()); got != c.image {
			t.Fatalf("%s: the service process is proved as %s, want %s", c.shape, got, c.image)
		}
	}
	if image := oasetup.RegisteredSupervisorImage(tools, oasetup.HostServiceCommand(filepath.Join(tools, "other.exe"))); image != "" {
		t.Fatalf("a registration naming another program matched %q", image)
	}
}
