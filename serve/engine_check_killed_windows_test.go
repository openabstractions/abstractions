//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	registration "github.com/openabstractions/abstraction-facade/go/abstraction/facade/registration"
	"github.com/openabstractions/abstraction-facade/go/programfiles/statetest"
	"golang.org/x/sys/windows"
)

// engineCheckStandInArg makes the test binary a package root's provider that
// writes its PID and account folder to the file after it, then waits. A
// second start, with that file present, ends at once.
const engineCheckStandInArg = "engine-check-standin-provider"

// engineCheckStandIn is the provider a killed check leaves behind.
func engineCheckStandIn(marker string) {
	if _, err := os.Stat(marker); err == nil {
		os.Exit(3)
	}
	line := fmt.Sprintf("%d\n%s\n", os.Getpid(), os.Getenv("LOCALAPPDATA"))
	if err := os.WriteFile(marker+".part", []byte(line), 0o600); err != nil || os.Rename(marker+".part", marker) != nil {
		os.Exit(4)
	}
	// A Go program whose every goroutine blocks forever ends with a
	// deadlock; a sleeping one runs until it is ended.
	for {
		time.Sleep(sleepsUntilEnded)
	}
}

// sleepsUntilEnded is one sleep of the stand-in provider, longer than any
// test runs; the test ends the process.
const sleepsUntilEnded = time.Duration(1 << 62)

// TestAKilledEngineCheckLeavesNoEngineRunning kills `engine check <root>`
// while the root's provider runs on the check's own runtime. The provider
// ends with the check, and the next check removes the scratch folder the
// killed one left.
func TestAKilledEngineCheckLeavesNoEngineRunning(t *testing.T) {
	t.Cleanup(statetest.ProtectTemp())
	marker := filepath.Join(t.TempDir(), "started")
	facet := registration.ProviderFacet{Name: "standin", Arguments: []string{engineCheckStandInArg, marker, "{endpoint}"}, Endpoint: "standin",
		Services: []string{"abstraction.inference/chat@1"}, Guarantees: []string{}, Activation: registration.ActivationOnDemand,
		Resources: []string{}, Models: []registration.ScopedModel{{Modality: "chat", Model: "standin"}}, RequiredExtensions: []registration.RequiredExtension{},
		Engines: []registration.EngineFact{{ID: "standin-engine", Name: "Stand-in Engine"}}, Recipes: []registration.ModelRecipe{}}
	spec := registration.RegistrationSpec{Program: "standin-provider.exe", Providers: []registration.ProviderFacet{facet},
		Servers: []registration.ServerFacet{}, Remotes: []registration.RemoteFacet{}, Applications: []registration.ApplicationFacet{}}
	entry, archive := providerPackageArchive(t, "standin", map[string][]byte{packageDeclarationFile: registration.EncodeRegistrationSpec(&spec)})
	root, err := writePackageRoot(entry, archive, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeSums(t, root)
	tools := buildOpenAbstractions(t)
	temp, account := shortTemp(t), t.TempDir()
	check := func() *exec.Cmd {
		cmd := exec.CommandContext(t.Context(), tools, "engine", "check", root, "--json")
		cmd.Env = append(os.Environ(), "TMP="+temp, "TEMP="+temp, "LOCALAPPDATA="+account)
		return cmd
	}

	first := check()
	var diagnostics strings.Builder
	first.Stdout, first.Stderr = &diagnostics, &diagnostics
	if err := first.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- first.Wait() }()
	var started []byte
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for started == nil {
		select {
		case err := <-exited:
			t.Fatalf("the check ended before its provider started: %v\n%s", err, diagnostics.String())
		case <-t.Context().Done():
			t.Fatal("the provider never started")
		case <-tick.C:
			if raw, err := os.ReadFile(marker); err == nil {
				started = raw
			}
		}
	}
	fields := strings.Split(strings.TrimSpace(string(started)), "\n")
	pid, err := strconv.Atoi(fields[0])
	if err != nil || len(fields) != 2 {
		t.Fatalf("the provider's marker: %q", started)
	}
	provider, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		t.Fatalf("open the provider (pid %d): %v", pid, err)
	}
	defer windows.CloseHandle(provider)
	if err := first.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-exited
	deadline, ok := t.Deadline()
	wait := uint32(windows.INFINITE)
	if ok {
		wait = uint32(max(time.Until(deadline)/time.Millisecond, 0))
	}
	if event, err := windows.WaitForSingleObject(provider, wait); err != nil || event != windows.WAIT_OBJECT_0 {
		t.Fatalf("the provider (pid %d) runs on after the check was killed: %v", pid, err)
	}
	scratch := fields[1]
	if _, err := os.Stat(scratch); err != nil {
		t.Fatalf("the killed check's scratch folder %s is already gone: %v", scratch, err)
	}

	second := check()
	var out strings.Builder
	second.Stdout, second.Stderr = &out, &out
	//unchecked: the stand-in ends at its second start, so this check reports a failed case
	_ = second.Run()
	if _, err := os.Stat(scratch); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the next check left the killed check's scratch folder %s: %v\n%s", scratch, err, out.String())
	}
}
