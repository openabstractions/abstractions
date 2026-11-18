package nativecli

import (
	"bytes"
	"context"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/runtime/packaged"
)

// A declared program name found on PATH shows present; a package family no
// package holds, with nothing else declared, shows not found; a host that
// declares no way writes one log line.
func TestDetectionReadsTheDeclaredAgentHost(t *testing.T) {
	bin := t.TempDir()
	file := "fixture-agent"
	if runtime.GOOS == "windows" {
		file += ".exe"
	}
	if err := os.WriteFile(filepath.Join(bin, file), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	if runtime.GOOS == "windows" {
		t.Setenv("PATHEXT", ".EXE")
	}
	saved := hostPackageRegistrations
	hostPackageRegistrations = func(context.Context, string) ([]packaged.Registration, error) { return nil, nil }
	t.Cleanup(func() { hostPackageRegistrations = saved })
	if !AgentHostPresent(t.Context(), "fixture", &registration.AgentHost{Programs: []string{"fixture-agent"}}) {
		t.Fatal("a declared program on PATH shows not found")
	}
	if AgentHostPresent(t.Context(), "fixture", &registration.AgentHost{PackageFamily: "Fixture.Agent_0000000000000"}) {
		t.Fatal("a package family no package holds shows present")
	}
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	if AgentHostPresent(t.Context(), "fixture", &registration.AgentHost{Signer: "fixture"}) {
		t.Fatal("a host declaring no way shows present")
	}
	if n := strings.Count(logged.String(), "declares no way to find its program"); n != 1 {
		t.Fatalf("%d log lines: %q", n, logged.String())
	}
}

// On Windows a host found only by its program under the account's local
// application data, or only by its uninstall entry, shows present; a program
// path that leaves the folder finds nothing.
func TestDetectionFindsTheProgramPathAndUninstallEntry(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("program paths and uninstall entries are Windows declarations")
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "Programs", "fixture"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "Programs", "fixture", "Fixture.exe"), []byte("MZ"), 0o644); err != nil {
		t.Fatal(err)
	}
	savedRoot, savedEntry := hostLocalAppData, hostUninstallEntry
	hostLocalAppData = func() string { return root }
	hostUninstallEntry = func(key string) bool { return key == "fixture-key" }
	t.Cleanup(func() { hostLocalAppData, hostUninstallEntry = savedRoot, savedEntry })
	t.Setenv("PATH", t.TempDir())
	if !AgentHostPresent(t.Context(), "fixture", &registration.AgentHost{Program: "Programs/fixture/Fixture.exe"}) {
		t.Fatal("a declared program under local application data shows not found")
	}
	if AgentHostPresent(t.Context(), "fixture", &registration.AgentHost{Program: "../outside/Fixture.exe"}) {
		t.Fatal("a program path outside local application data shows present")
	}
	if !AgentHostPresent(t.Context(), "fixture", &registration.AgentHost{Program: "Programs/missing.exe", UninstallKey: "fixture-key"}) {
		t.Fatal("a declared uninstall entry shows not found")
	}
}
