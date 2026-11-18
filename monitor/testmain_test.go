package main

import (
	"context"
	"fmt"
	"github.com/openabstractions/abstractions/mcp-gateway/product"
	"os"
	"testing"
	"time"

	facade "github.com/openabstractions/abstraction-facade/go"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	"github.com/openabstractions/abstraction-identity/testisolation/personfolders"
	"github.com/openabstractions/abstractions/monitor/internal/durabletemp"
	"github.com/openabstractions/abstractions/monitor/internal/setup"
)

// unservedRuntimeEndpoint is an endpoint no process serves.
var unservedRuntimeEndpoint = listen.Endpoint(fmt.Sprintf("oa-monitor-test-unserved-%d", os.Getpid()))

// TestMain keeps every test away from the runtime installed on the machine
// running the tests. The Panel's lookup reads two sources:
//
//   - panelMachine, facade.Discover in production, here an endpoint nobody
//     serves. macOS installed selection ignores the environment, so this seam
//     is what covers it.
//   - ABSTRACTION_RUNTIME_ENDPOINT, which installed selection on Windows and
//     Linux and the unverified default endpoint read. Set, it also stops
//     Windows discovery from starting an installed runtime that is not
//     running (bootstrap.ActivateInstalled).
//
// The MSI registration (Windows) and the installed program (macOS) remain
// readable; they name a server expectation and contact nothing. A test that
// needs a runtime starts its fixture and binds it (trustPanelRuntime,
// t.Setenv), which this default leaves in place for that test only.
//
// TestMain also keeps every test away from the person's own folders, where
// the Panel's Setup page keeps its journals and installs apps: the process's
// per-user folders lie in testPerson, a fresh temporary folder removed
// afterwards (personfolders.Enter). A test that inspects them takes its own
// (personFolders).
//
// The temporary folder lies on a file system that keeps file IDs
// (durabletemp.Enter): fixtures pin agent programs and folders by stored
// file ID.
func TestMain(m *testing.M) { os.Exit(xpcMain(func() int { return runTests(m) })) }

// runTests is TestMain's body, run inside the XPC job on macOS under the
// oa_xpctest build.
func runTests(m *testing.M) int {
	// No test reads the engine packages installed on this machine.
	product.ReadNoInstalledPackages()
	if err := os.Setenv("ABSTRACTION_RUNTIME_ENDPOINT", unservedRuntimeEndpoint); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	panelMachine = func() *facade.Machine { return facade.New(unservedRuntimeEndpoint) }
	// The apps this account's Setup packages recorded are the person's own.
	installedRecords = func() map[string]string { return map[string]string{} }
	nativeApplicationNamesRead = func(context.Context) (map[string]bool, error) { return map[string]bool{}, nil }
	// The install drive has room until a test says otherwise; no test reads
	// this PC's free space.
	setupInstallDisk = func() (string, uint64, error) { return "C:", 400 << 30, nil }
	// The runtime reads below answer from the named stand-ins until a test
	// sets its own; defaultStandInFiles lists the files that rely on them.
	setupDeclaredHosts = standInNoDeclaredHosts
	setupDeclaredNeeds = standInNoDeclaredNeeds
	temp, err := durabletemp.Enter()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	person, err := personfolders.Enter()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	testPerson = person
	code := m.Run()
	personfolders.Leave(person)
	durabletemp.Leave(temp)
	return code
}

// standInNoDeclaredHosts answers that no app declares its official program,
// in the runtime's place.
func standInNoDeclaredHosts(context.Context, setup.Catalog) map[setup.AppID]setup.OfficialProgram {
	return nil
}

// standInNoDeclaredNeeds answers that no registered app declares a model
// need, in the runtime's place.
func standInNoDeclaredNeeds(context.Context, string) ([]string, error) { return nil, nil }

// defaultStandInFiles are the test files that read a Panel page a person sees
// through the stand-ins above without setting their own. A test there checks
// rows against these answers, never against the runtime's.
// scripts/standin_count.py keeps this list complete, and its length only
// falls.
var defaultStandInFiles = []string{
	"setup_adopter_assets_test.go",
	"setup_inspection_test.go",
	"setup_native_archive_no_remove_test.go",
	"setup_overview_test.go",
	"setup_page_test.go",
}

// testPerson holds the per-user folders of a test without its own stand-in.
var testPerson string

// A test without its own stand-in finds Setup's per-user folders inside a
// temporary folder, never the person's own.
func TestATestWithoutAFixtureReachesNoPersonFolder(t *testing.T) {
	home, err := setup.CurrentHome()
	if err != nil {
		t.Fatal(err)
	}
	for what, path := range map[string]string{"data": home.Data, "config": home.Config} {
		if testPerson == "" || !identity.Inside(path, testPerson) {
			t.Errorf("Setup's %s folder %s is the person's own, outside the stand-in %q", what, path, testPerson)
		}
	}
}

// A test without a fixture finds no runtime.
func TestATestWithoutAFixtureReachesNoRuntime(t *testing.T) {
	if got := os.Getenv("ABSTRACTION_RUNTIME_ENDPOINT"); got != unservedRuntimeEndpoint {
		t.Fatalf("ABSTRACTION_RUNTIME_ENDPOINT is %q", got)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := panelMachine().ObserveCaller(ctx); err == nil {
		t.Fatal("the default Panel lookup reached a runtime")
	}
}
