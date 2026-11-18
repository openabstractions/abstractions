package main

import (
	"github.com/openabstractions/abstractions/serve/internal/oasetup"
	"io"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// fakeHostServices is the service manager's template and instance commands.
type fakeHostServices map[string]string

func (f fakeHostServices) access(template string) oasetup.HostCommandsAccess {
	return oasetup.HostCommandsAccess{
		List: func() ([]string, error) {
			var names []string
			for name := range f {
				if name != template {
					names = append(names, name)
				}
			}
			return names, nil
		},
		Current: func(name string) (string, error) {
			command, ok := f[name]
			if !ok {
				return "", windows.ERROR_SERVICE_DOES_NOT_EXIST
			}
			return command, nil
		},
		Change: func(name, command string) error { f[name] = command; return nil },
	}
}

// The upgrade keeps the predecessor's commands, registers its own, and the
// rollback of the same product writes the kept commands back byte for byte. A
// rollback for another product changes nothing.
func TestHostRestorePreviousWritesBackTheKeptCommands(t *testing.T) {
	path := filepath.Join(t.TempDir(), oasetup.HostPreviousFile)
	previous, secure, owner := oasetup.PreviousHostPath, oasetup.SecureHostPreviousDirectory, oasetup.RequireHostPreviousOwner
	oasetup.PreviousHostPath = func() (string, error) { return path, nil }
	oasetup.SecureHostPreviousDirectory = func(string) error { return nil }
	oasetup.RequireHostPreviousOwner = func(string) error { return nil }
	t.Cleanup(func() {
		oasetup.PreviousHostPath, oasetup.SecureHostPreviousDirectory, oasetup.RequireHostPreviousOwner = previous, secure, owner
	})

	const template = "OpenAbstractionsSupervisor"
	old := fakeHostServices{template: `"C:\old\tools\openabstractionsw.exe" serve supervisor --service`, template + "_1a2b": `"C:\old\tools\openabstractionsw.exe" serve supervisor --service`}
	services := fakeHostServices{}
	for k, v := range old {
		services[k] = v
	}
	if err := oasetup.KeepPreviousHostCommands("{NEW}", template, services.access(template)); err != nil {
		t.Fatal(err)
	}
	for name := range services {
		services[name] = `"C:\new\openabstractions.exe" serve supervisor --service`
	}
	if err := oasetup.RestorePreviousHostCommands("{OTHER}", template, []string{`C:\old`}, services.access(template), io.Discard); err != nil {
		t.Fatal(err)
	}
	if services[template] == old[template] {
		t.Fatal("another product's rollback restored the kept commands")
	}
	if err := oasetup.RestorePreviousHostCommands("{NEW}", template, []string{`C:\old`}, services.access(template), io.Discard); err != nil {
		t.Fatal(err)
	}
	for name, command := range old {
		if services[name] != command {
			t.Fatalf("%s holds %q, want %q", name, services[name], command)
		}
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("the kept record stays after the restore", err)
	}
}

// Only a command that starts a supervisor image in a recorded upgrade
// folder's tools is written back.
func TestHostRestoreAcceptsOnlySupervisorCommands(t *testing.T) {
	folders := []string{`C:\old`, `C:\Program Files\x`}
	for command, want := range map[string]bool{
		`"C:\old\tools\openabstractionsw.exe" serve supervisor --service`:            true,
		`C:\old\tools\openabstractions.exe serve supervisor --service`:               true,
		`"C:\Program Files\x\tools\openabstractions.exe" serve supervisor --service`: true,
		`"C:\old\openabstractionsw.exe" serve supervisor --service`:                  false,
		`"C:\elsewhere\tools\openabstractionsw.exe" serve supervisor --service`:      false,
		`"C:\old\tools\other.exe" serve supervisor --service`:                        false,
		`C:\old\tools\openabstractions.exe serve supervisor --service --extra`:       false,
		`openabstractions.exe serve supervisor --service`:                            false,
	} {
		if got := oasetup.SupervisorHostCommand(command, folders); got != want {
			t.Errorf("%s: %v, want %v", command, got, want)
		}
	}
}
